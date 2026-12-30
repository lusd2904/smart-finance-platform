#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""deploy/prod/sfp-clouddock-widget-sync.py 单元测试（纯本地 mock，不连外网与生产库）。"""

from __future__ import annotations

import importlib.util
import io
import json
import os
import stat
import tempfile
import unittest
import urllib.error
from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime, timezone
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
SCRIPT_PATH = REPO_ROOT / "deploy" / "prod" / "sfp-clouddock-widget-sync.py"


def _load_widget_sync_module():
    spec = importlib.util.spec_from_file_location("sfp_clouddock_widget_sync", SCRIPT_PATH)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


widget_sync = _load_widget_sync_module()


class _FakeDB:
    """按 SQL 关键字返回预设结果集的本地 Mock DB。"""

    def __init__(
        self,
        *,
        server_code: str = "unit-test-srv-" + "0" * 8,
        push_key: str = "cdk_unit_" + "a" * 12,
        cd_token: str = "abcd" * 16,
        hk_sparkline_rows: list[list[str]] | None = None,
        comp_sparkline_rows: list[list[str]] | None = None,
    ):
        self.server_code = server_code
        self.push_key = push_key
        self.cd_token = cd_token
        self.hk_sparkline_rows = hk_sparkline_rows
        self.comp_sparkline_rows = comp_sparkline_rows
        self.queries: list[str] = []

    def query(self, sql: str) -> list[list[str]]:
        self.queries.append(sql)
        if "clouddock.system_config" in sql:
            return [[self.server_code]]
        if "clouddock.users" in sql:
            return [[self.push_key]]
        if "clouddock.apps" in sql:
            return [
                ["sfp.picks", f"https://sfp.luapi.top/app/picks?cd_token={self.cd_token}"],
                ["sfp.sentiment", f"https://sfp.luapi.top/app/sentiment?cd_token={self.cd_token}"],
                ["sfp.heat", f"https://sfp.luapi.top/app?cd_token={self.cd_token}"],
            ]
        if "market_stock_pick" in sql:
            return [
                ["US", "10", "2026-12-29"],
                ["HK", "10", "2026-12-30"],
                ["CN", "10", "2026-12-30"],
            ]
        if "sentiment_analysis" in sql:
            return [["中性", "中性", "利多", "中性"]]
        if "sentiment_news" in sql:
            return [["5420"]]
        if "market_heat_daily" in sql and "market = 'HK'" in sql:
            if self.hk_sparkline_rows is not None:
                return self.hk_sparkline_rows
            return [
                ["2026-12-30", "55.38"],
                ["2026-12-29", "53.48"],
                ["2026-12-28", "33.06"],
                ["2026-12-24", "57.58"],
                ["2026-12-23", "60.22"],
                ["2026-12-22", "47.55"],
                ["2026-12-07", "59.29"],
            ]
        if "market_heat_daily" in sql and "AVG(heat_score)" in sql:
            return self.comp_sparkline_rows or [
                ["2026-12-30", "47.55"],
                ["2026-12-29", "48.59"],
                ["2026-12-28", "38.47"],
            ]
        if "market_heat_daily" in sql:
            return [
                ["HK", "55.38"],
                ["US", "43.69"],
                ["CN", "39.72"],
            ]
        raise AssertionError(f"未预期的测试 SQL: {sql}")


class _FakeResponse:
    def __init__(self, status: int = 200, body: str = '{"ok":true}'):
        self.status = status
        self._body = body.encode("utf-8")

    def getcode(self) -> int:
        return self.status

    def read(self) -> bytes:
        return self._body

    def __enter__(self):
        return self

    def __exit__(self, exc_type, exc, tb):
        return False


class CloudDockWidgetSyncTests(unittest.TestCase):
    def test_pure_aes256_gcm_matches_nist_test_vectors(self) -> None:
        # NIST SP 800-38D Test Case 13 (empty plaintext, empty AAD)
        key13 = bytes.fromhex("00" * 32)
        iv13 = bytes.fromhex("00" * 12)
        ct13, tag13 = widget_sync._aes256_gcm_encrypt_pure(key13, iv13, b"", b"")
        self.assertEqual(ct13, b"")
        self.assertEqual(tag13.hex(), "530f8afbc74536b9a963b4f1c4cb738b")

        # NIST SP 800-38D Test Case 14 (16-byte zero plaintext, empty AAD)
        ct14, tag14 = widget_sync._aes256_gcm_encrypt_pure(key13, iv13, b"\x00" * 16, b"")
        self.assertEqual(ct14.hex(), "cea7403d4d606b6e074ec5d3baf39d18")
        self.assertEqual(tag14.hex(), "d0d1c8a799996bf0265b98b5d48ab919")

        # NIST SP 800-38D Test Case 15 (64-byte plaintext, empty AAD)
        key15 = bytes.fromhex("fe ff e9 92 86 65 73 1c 6d 6a 8f 94 67 30 83 08" * 2)
        iv15 = bytes.fromhex("ca fe ba be fa ce db ad de ca f8 88")
        pt15 = bytes.fromhex(
            "d9 31 32 25 f8 84 06 e5 a5 59 09 c5 af f5 26 9a "
            "86 a7 a9 53 15 34 f7 da 2e 4c 30 3d 8a 31 8a 72 "
            "1c 3c 0c 95 95 68 09 53 2f cf 0e 24 49 a6 b5 25 "
            "b1 6a ed f5 aa 0d e6 57 ba 63 7b 39 1a af d2 55"
        )
        ct15, tag15 = widget_sync._aes256_gcm_encrypt_pure(key15, iv15, pt15, b"")
        self.assertEqual(
            ct15,
            bytes.fromhex(
                "52 2d c1 f0 99 56 7d 07 f4 7f 37 a3 2a 84 42 7d "
                "64 3a 8c dc bf e5 c0 c9 75 98 a2 bd 25 55 d1 aa "
                "8c b0 8e 48 59 0d bb 3d a7 b0 8b 10 56 82 88 38 "
                "c5 f6 1e 63 93 ba 7a 0a bc c9 f6 62 89 80 15 ad"
            ),
        )
        self.assertEqual(tag15, bytes.fromhex("b0 94 da c5 d9 34 71 bd ec 1a 50 22 70 e3 cc 6c"))

        # NIST SP 800-38D Test Case 16 (60-byte plaintext + 20-byte AAD)
        pt16 = bytes.fromhex(
            "d9 31 32 25 f8 84 06 e5 a5 59 09 c5 af f5 26 9a "
            "86 a7 a9 53 15 34 f7 da 2e 4c 30 3d 8a 31 8a 72 "
            "1c 3c 0c 95 95 68 09 53 2f cf 0e 24 49 a6 b5 25 "
            "b1 6a ed f5 aa 0d e6 57 ba 63 7b 39"
        )
        aad16 = bytes.fromhex("fe ed fa ce de ad be ef fe ed fa ce de ad be ef ab ad da d2")
        ct16, tag16 = widget_sync._aes256_gcm_encrypt_pure(key15, iv15, pt16, aad16)
        self.assertEqual(
            ct16,
            bytes.fromhex(
                "52 2d c1 f0 99 56 7d 07 f4 7f 37 a3 2a 84 42 7d "
                "64 3a 8c dc bf e5 c0 c9 75 98 a2 bd 25 55 d1 aa "
                "8c b0 8e 48 59 0d bb 3d a7 b0 8b 10 56 82 88 38 "
                "c5 f6 1e 63 93 ba 7a 0a bc c9 f6 62"
            ),
        )
        self.assertEqual(tag16, bytes.fromhex("76 fc 6e ce 0f 4e 17 68 cd df 88 53 bb 2d 55 1b"))

    def test_make_clouddock_auth_header_format_and_freshness(self) -> None:
        sample_user = "cdk_sample_" + "1" * 8
        sample_code = "srv-code-000"
        h1 = widget_sync.make_clouddock_auth_header(sample_user, sample_code)
        h2 = widget_sync.make_clouddock_auth_header(sample_user, sample_code)
        self.assertNotEqual(h1, h2)
        for header in (h1, h2):
            parts = header.split(".")
            self.assertEqual(len(parts), 4)
            self.assertEqual(parts[0], "v1")
            self.assertEqual(len(parts[1]), 24)
            self.assertTrue(len(parts[2]) > 40 and len(parts[2]) % 2 == 0)
            self.assertEqual(len(parts[3]), 32)
            # 明文 userKey 不可出现于加密头中
            self.assertNotIn(sample_user, header)

        with self.assertRaises(widget_sync.WidgetSyncError):
            widget_sync.make_clouddock_auth_header("", "server-code")

    def test_market_window_schedule_boundaries(self) -> None:
        cst = widget_sync.CST_TZ
        cases = [
            # 2026-12-28 为周一
            (datetime(2026, 12, 28, 1, 0, tzinfo=cst), False),   # 周一凌晨非美股交易夜
            (datetime(2026, 12, 28, 8, 59, tzinfo=cst), False),
            (datetime(2026, 12, 28, 9, 0, tzinfo=cst), True),    # 周一开盘
            (datetime(2026, 12, 28, 16, 30, tzinfo=cst), True),  # 港股收盘边界
            (datetime(2026, 12, 28, 16, 31, tzinfo=cst), False),
            (datetime(2026, 12, 28, 20, 59, tzinfo=cst), False),
            (datetime(2026, 12, 28, 21, 0, tzinfo=cst), True),   # 美股夜盘开始
            (datetime(2026, 12, 28, 23, 59, tzinfo=cst), True),
            # 2026-12-29 为周二
            (datetime(2026, 12, 29, 0, 0, tzinfo=cst), True),    # 跨日美股盘中
            (datetime(2026, 12, 29, 5, 30, tzinfo=cst), True),   # 美股收盘边界
            (datetime(2026, 12, 29, 5, 31, tzinfo=cst), False),
            # 2027-01-02 为周六
            (datetime(2027, 1, 2, 4, 30, tzinfo=cst), True),     # 周五美股收盘延至周六凌晨
            (datetime(2027, 1, 2, 5, 30, tzinfo=cst), True),
            (datetime(2027, 1, 2, 5, 31, tzinfo=cst), False),
            (datetime(2027, 1, 2, 10, 0, tzinfo=cst), False),    # 周六白天非盘中
            # 2027-01-03 为周日
            (datetime(2027, 1, 3, 2, 0, tzinfo=cst), False),
            (datetime(2027, 1, 3, 14, 0, tzinfo=cst), False),
            # UTC 输入正确转换北京时间（UTC 02:00 = 北京 10:00 周一）
            (datetime(2026, 12, 28, 2, 0, tzinfo=timezone.utc), True),
        ]
        for dt, expected in cases:
            self.assertEqual(
                widget_sync.is_active_market_window(dt),
                expected,
                f"时间 {dt.isoformat()} 判定错误",
            )

    def test_throttling_active_and_offhours_and_force(self) -> None:
        cst = widget_sync.CST_TZ
        active_dt = datetime(2026, 12, 30, 14, 0, tzinfo=cst)  # 周三盘中
        off_dt = datetime(2026, 12, 30, 18, 0, tzinfo=cst)     # 周三晚间非盘中

        # 盘中 539s 拦截，540s 放行
        ok, mode, _, min_i = widget_sync.should_push(
            active_dt, {"last_push_ts": int(active_dt.timestamp()) - 539}
        )
        self.assertFalse(ok)
        self.assertEqual(mode, "active")
        self.assertEqual(min_i, 540)

        ok2, _, _, _ = widget_sync.should_push(
            active_dt, {"last_push_ts": int(active_dt.timestamp()) - 540}
        )
        self.assertTrue(ok2)

        # 非盘中 1739s 拦截，1740s 放行
        ok3, mode3, _, min_i3 = widget_sync.should_push(
            off_dt, {"last_push_ts": int(off_dt.timestamp()) - 1739}
        )
        self.assertFalse(ok3)
        self.assertEqual(mode3, "offhours")
        self.assertEqual(min_i3, 1740)

        ok4, _, _, _ = widget_sync.should_push(
            off_dt, {"last_push_ts": int(off_dt.timestamp()) - 1740}
        )
        self.assertTrue(ok4)

        # --force 忽略节流
        ok5, _, _, _ = widget_sync.should_push(
            off_dt, {"last_push_ts": int(off_dt.timestamp()) - 10}, force=True
        )
        self.assertTrue(ok5)

    def test_sanitize_scrubs_all_secret_patterns(self) -> None:
        tok = "abcd" * 4
        hdr = "v1." + "0" * 24 + "." + "ab" * 8 + "." + "0" * 32
        pk = "cdk_" + "x" * 12
        pw = "demo" + "pw00"
        sc = "srv" + "code00"
        raw = f"url=https://sfp.luapi.top/app/picks?cd_token={tok}&x=1 X-CloudDock-Auth: {hdr} push={pk} MYSQL_PWD={pw} server={sc}"
        cleaned = widget_sync.sanitize_text(raw, extra_secrets=(sc, pw))
        self.assertNotIn(tok, cleaned)
        self.assertNotIn("ab" * 8, cleaned)
        self.assertNotIn(pk, cleaned)
        self.assertNotIn(pw, cleaned)
        self.assertNotIn(sc, cleaned)
        self.assertIn("cd_token=***", cleaned)

    def test_dry_run_and_live_push_and_throttle_and_error_redaction(self) -> None:
        with tempfile.TemporaryDirectory(prefix="sfp-widget-test-") as tmpdir:
            state_file = Path(tmpdir) / "state.json"
            fake_db = _FakeDB()
            now_dt = datetime(2026, 12, 30, 14, 30, tzinfo=widget_sync.CST_TZ)

            # 1) --dry-run 不发送请求、不写状态、严格脱敏输出
            captured_requests = []

            def fake_opener(req, timeout=15):
                captured_requests.append((req, timeout))
                return _FakeResponse(200, '{"ok":true}')

            args_dry = widget_sync.build_parser().parse_args(
                ["--dry-run", "--state-file", str(state_file)]
            )
            buf = io.StringIO()
            with redirect_stdout(buf):
                rc = widget_sync.run_sync(args_dry, now_dt=now_dt, db=fake_db, opener=fake_opener)
            self.assertEqual(rc, 0)
            self.assertEqual(len(captured_requests), 0)
            self.assertFalse(state_file.exists())
            dry_out = buf.getvalue()
            self.assertNotIn(fake_db.cd_token, dry_out)
            self.assertNotIn(fake_db.server_code, dry_out)
            self.assertNotIn(fake_db.push_key, dry_out)
            self.assertIn("cd_token=***", dry_out)
            self.assertIn("金融快览", dry_out)
            self.assertIn("30 只", dry_out)

            # 2) 正式推送：校验请求头 UA / X-CloudDock-Auth、内存完整 jumpUrl、状态文件 0600 且无敏感信息
            args_push = widget_sync.build_parser().parse_args(
                ["--state-file", str(state_file)]
            )
            buf_push = io.StringIO()
            with redirect_stdout(buf_push):
                rc2 = widget_sync.run_sync(args_push, now_dt=now_dt, db=fake_db, opener=fake_opener)
            self.assertEqual(rc2, 0)
            self.assertEqual(len(captured_requests), 1)
            req, timeout = captured_requests[0]
            self.assertEqual(timeout, 15)
            self.assertEqual(req.full_url, "https://dock.lustonegod.com/api/v1/open/widget/push")
            self.assertIn("Mozilla/5.0", req.get_header("User-agent"))
            auth_val = req.get_header("X-clouddock-auth")
            self.assertTrue(auth_val.startswith("v1."))
            self.assertEqual(len(auth_val.split(".")), 4)

            sent_body = json.loads(req.data.decode("utf-8"))
            self.assertEqual(sent_body["id"], "sfp.picks.summary")
            self.assertEqual(sent_body["title"], "金融快览")
            self.assertEqual(sent_body["template"], "metric")
            self.assertEqual(sent_body["size"], "medium")
            self.assertEqual(sent_body["accentHex"], "#0284C7")
            self.assertEqual(sent_body["appId"], "sfp.picks")
            self.assertEqual(sent_body["payload"]["value"], "30 只")
            self.assertEqual(
                sent_body["payload"]["sparkline"],
                [59.3, 47.6, 60.2, 57.6, 33.1, 53.5, 55.4],
            )
            # 推送请求体内携带真实 jumpUrl，但 stdout 日志与状态文件绝不泄露
            self.assertIn(fake_db.cd_token, sent_body["payload"]["jumpUrl"])
            push_log = buf_push.getvalue()
            self.assertNotIn(fake_db.cd_token, push_log)
            self.assertNotIn(fake_db.server_code, push_log)
            self.assertNotIn(fake_db.push_key, push_log)

            self.assertTrue(state_file.exists())
            mode_bits = stat.S_IMODE(os.stat(state_file).st_mode)
            self.assertEqual(mode_bits, 0o600)
            state_text = state_file.read_text(encoding="utf-8")
            self.assertNotIn(fake_db.cd_token, state_text)
            self.assertNotIn(fake_db.server_code, state_text)
            self.assertNotIn(fake_db.push_key, state_text)

            # 3) 2 分钟后再次运行应被节流跳过
            buf_skip = io.StringIO()
            later_dt = datetime(2026, 12, 30, 14, 32, tzinfo=widget_sync.CST_TZ)
            with redirect_stdout(buf_skip):
                rc3 = widget_sync.run_sync(args_push, now_dt=later_dt, db=fake_db, opener=fake_opener)
            self.assertEqual(rc3, 0)
            self.assertEqual(len(captured_requests), 1)
            self.assertIn("SKIP throttled", buf_skip.getvalue())

            # 4) --force 忽略节流立即再次推送
            args_force = widget_sync.build_parser().parse_args(
                ["--force", "--state-file", str(state_file)]
            )
            buf_force = io.StringIO()
            with redirect_stdout(buf_force):
                rc4 = widget_sync.run_sync(args_force, now_dt=later_dt, db=fake_db, opener=fake_opener)
            self.assertEqual(rc4, 0)
            self.assertEqual(len(captured_requests), 2)

            # 5) HTTP 失败时错误日志强制脱敏，且不覆盖 last_push_ts
            prev_state = json.loads(state_file.read_text(encoding="utf-8"))

            def failing_opener(req, timeout=15):
                err_payload = (
                    f"bad token cd_token={fake_db.cd_token} key={fake_db.push_key} "
                    f"code={fake_db.server_code}"
                ).encode("utf-8")
                raise urllib.error.HTTPError(
                    req.full_url, 403, "Forbidden", {}, io.BytesIO(err_payload)
                )

            err_buf = io.StringIO()
            even_later = datetime(2026, 12, 30, 15, 0, tzinfo=widget_sync.CST_TZ)
            with redirect_stderr(err_buf):
                rc5 = widget_sync.run_sync(
                    args_force, now_dt=even_later, db=fake_db, opener=failing_opener
                )
            self.assertEqual(rc5, 1)
            err_text = err_buf.getvalue()
            self.assertNotIn(fake_db.cd_token, err_text)
            self.assertNotIn(fake_db.push_key, err_text)
            self.assertNotIn(fake_db.server_code, err_text)
            self.assertEqual(json.loads(state_file.read_text(encoding="utf-8")), prev_state)

    def test_sparkline_falls_back_to_composite_when_hk_insufficient(self) -> None:
        fake_db = _FakeDB(hk_sparkline_rows=[["2026-12-30", "55.0"]])
        metrics = widget_sync.fetch_sfp_metrics(fake_db)
        self.assertEqual(metrics["sparkline"], [38.5, 48.6, 47.6])


if __name__ == "__main__":
    unittest.main()
