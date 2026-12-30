#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""scripts/manage_cd_token.py 单元测试（纯本地 mock，不连外网与生产库）。"""

from __future__ import annotations

import hashlib
import io
import json
import os
import re
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import manage_cd_token  # noqa: E402


class _FakeTokenBackend:
    """内存模拟 direct_access_tokens 与 sys_user，用于完整验证 CRUD 与轮换事务语义。"""

    def __init__(self) -> None:
        self.users = {
            "lustone": {"user_id": 101, "user_name": "lustone", "status": "0", "del_flag": "0"},
            "disabled_u": {"user_id": 102, "user_name": "disabled_u", "status": "1", "del_flag": "0"},
            "deleted_u": {"user_id": 103, "user_name": "deleted_u", "status": "0", "del_flag": "2"},
        }
        self.tokens: list[dict] = [
            {
                "id": 1,
                "token_hash": "b9eedb50834e" + "0" * 52,
                "user_id": 101,
                "user_name": "lustone",
                "remark": "CloudDock",
                "enabled": 1,
                "expires_at": None,
                "expired": False,
                "last_used_at": "2026-12-30 05:34:54",
                "last_used_ip": "117.62.31.2",
                "created_at": "2026-12-30 04:17:57",
            }
        ]
        self.next_id = 2
        self.executed_scripts: list[str] = []

    def query(self, sql: str) -> list[list[str]]:
        if "FROM sys_user WHERE user_name =" in sql:
            m = re.search(r"user_name = '([^']+)'", sql)
            assert m is not None
            u = self.users.get(m.group(1))
            if not u:
                return []
            return [[str(u["user_id"]), u["user_name"], u["status"], u["del_flag"]]]

        if "FROM sys_user WHERE user_id =" in sql:
            m = re.search(r"user_id = (\d+)", sql)
            assert m is not None
            uid = int(m.group(1))
            for u in self.users.values():
                if u["user_id"] == uid:
                    return [[str(u["user_id"]), u["user_name"], u["status"], u["del_flag"]]]
            return []

        if "FROM direct_access_tokens" in sql and "LEFT(token_hash, 12)" in sql and "WHERE" not in sql:
            return [
                [
                    str(t["id"]),
                    t["token_hash"][:12],
                    str(t["user_id"]),
                    t["user_name"],
                    t["remark"],
                    str(t["enabled"]),
                    t["expires_at"] or "NULL",
                    t["last_used_at"] or "NULL",
                    t["last_used_ip"],
                    t["created_at"],
                ]
                for t in self.tokens
            ]

        if "FROM direct_access_tokens" in sql and "WHERE enabled = 1" in sql:
            return [
                [
                    str(t["id"]),
                    t["token_hash"][:12],
                    str(t["user_id"]),
                    t["user_name"],
                    t["remark"],
                    str(t["enabled"]),
                    t["expires_at"] or "NULL",
                    t["last_used_at"] or "NULL",
                    t["last_used_ip"],
                    t["created_at"],
                ]
                for t in self.tokens
                if t["enabled"] == 1
            ]

        if "FROM direct_access_tokens WHERE id =" in sql and "CASE WHEN expires_at" in sql:
            m = re.search(r"WHERE id = (\d+)", sql)
            assert m is not None
            tid = int(m.group(1))
            for t in self.tokens:
                if t["id"] == tid:
                    return [[
                        str(t["id"]),
                        str(t["user_id"]),
                        t["user_name"],
                        t["remark"],
                        str(t["enabled"]),
                        t["expires_at"] or "NULL",
                        "1" if t.get("expired") else "0",
                    ]]
            return []

        if "FROM direct_access_tokens WHERE id =" in sql:
            m = re.search(r"WHERE id = (\d+)", sql)
            assert m is not None
            tid = int(m.group(1))
            return [
                [str(t["id"]), t["token_hash"][:12], t["user_name"], t["remark"], str(t["enabled"])]
                for t in self.tokens
                if t["id"] == tid
            ]

        if "FROM direct_access_tokens WHERE user_name =" in sql:
            m = re.search(r"user_name = '([^']+)' AND remark = '([^']*)'", sql)
            assert m is not None
            uname, remark = m.group(1), m.group(2)
            return [
                [str(t["id"]), t["token_hash"][:12], t["user_name"], t["remark"], str(t["enabled"])]
                for t in self.tokens
                if t["user_name"] == uname and t["remark"] == remark
            ]

        raise AssertionError(f"未模拟的查询: {sql}")

    def execute_script_and_query(self, sql: str) -> list[list[str]]:
        self.executed_scripts.append(sql)
        if "START TRANSACTION;" in sql:
            m_ins = re.search(
                r"VALUES \('([0-9a-f]{64})', (\d+), '([^']+)', '([^']*)', 1, ([^)]+(?:\([^)]*\))?)\)",
                sql,
            )
            assert m_ins is not None, sql
            new_hash, uid, uname, remark, exp_expr = m_ins.groups()
            m_upd = re.search(r"UPDATE direct_access_tokens SET enabled = 0 WHERE id = (\d+)", sql)
            assert m_upd is not None, sql
            old_id = int(m_upd.group(1))
            # 验证顺序：INSERT 必须早于 UPDATE
            self.assertLess(sql.index("INSERT INTO direct_access_tokens"), sql.index("UPDATE direct_access_tokens"))

            new_id = self.next_id
            self.next_id += 1
            exp_val = None if exp_expr == "NULL" else (
                "2027-06-30 00:00:00" if "DATE_ADD" in exp_expr else exp_expr.strip("'")
            )
            self.tokens.append({
                "id": new_id,
                "token_hash": new_hash,
                "user_id": int(uid),
                "user_name": uname,
                "remark": remark,
                "enabled": 1,
                "expires_at": exp_val,
                "expired": False,
                "last_used_at": None,
                "last_used_ip": "",
                "created_at": "2026-12-30 09:00:00",
            })
            for t in self.tokens:
                if t["id"] == old_id:
                    t["enabled"] = 0
            return [[str(new_id), exp_val or "NULL"]]

        if sql.startswith("INSERT INTO direct_access_tokens"):
            m_ins = re.search(
                r"VALUES \('([0-9a-f]{64})', (\d+), '([^']+)', '([^']*)', 1, ([^)]+(?:\([^)]*\))?)\)",
                sql,
            )
            assert m_ins is not None, sql
            new_hash, uid, uname, remark, exp_expr = m_ins.groups()
            new_id = self.next_id
            self.next_id += 1
            exp_val = None if exp_expr == "NULL" else "2027-03-30 00:00:00"
            self.tokens.append({
                "id": new_id,
                "token_hash": new_hash,
                "user_id": int(uid),
                "user_name": uname,
                "remark": remark,
                "enabled": 1,
                "expires_at": exp_val,
                "expired": False,
                "last_used_at": None,
                "last_used_ip": "",
                "created_at": "2026-12-30 09:00:00",
            })
            return [[str(new_id), exp_val or "NULL"]]

        if sql.startswith("UPDATE direct_access_tokens SET enabled = 0"):
            affected = 0
            m_id = re.search(r"WHERE id = (\d+)", sql)
            if m_id:
                tid = int(m_id.group(1))
                for t in self.tokens:
                    if t["id"] == tid and t["enabled"] == 1:
                        t["enabled"] = 0
                        affected += 1
                return [[str(affected)]]
            m_ur = re.search(r"user_name = '([^']+)' AND remark = '([^']*)'", sql)
            assert m_ur is not None, sql
            uname, remark = m_ur.groups()
            for t in self.tokens:
                if t["user_name"] == uname and t["remark"] == remark and t["enabled"] == 1:
                    t["enabled"] = 0
                    affected += 1
            return [[str(affected)]]

        raise AssertionError(f"未模拟的脚本: {sql}")

    def assertLess(self, a: int, b: int) -> None:
        if not (a < b):
            raise AssertionError(f"期望 {a} < {b}")


class ManageCdTokenTests(unittest.TestCase):
    def test_token_generation_and_hash_parity(self) -> None:
        raw1, hash1 = manage_cd_token.generate_token_pair()
        raw2, hash2 = manage_cd_token.generate_token_pair()
        self.assertEqual(len(raw1), 64)
        self.assertRegex(raw1, r"^[0-9a-f]{64}$")
        self.assertEqual(len(hash1), 64)
        self.assertEqual(hash1, hashlib.sha256(raw1.encode("utf-8")).hexdigest())
        self.assertNotEqual(raw1, raw2)
        self.assertNotEqual(hash1, hash2)

    def test_cli_argument_parsing_supports_docker_and_direct_modes(self) -> None:
        p = manage_cd_token.build_parser()

        a1 = p.parse_args(["--host", "10.0.0.2", "--port", "3307", "--user", "dba", "create", "--user", "lustone"])
        self.assertEqual(a1.host, "10.0.0.2")
        self.assertEqual(a1.port, 3307)
        self.assertEqual(a1.db_user, "dba")
        self.assertEqual(a1.target_user, "lustone")
        self.assertEqual(a1.remark, "CloudDock")

        a2 = p.parse_args(["list", "--host", "127.0.0.1", "--port", "3306", "--user", "ops"])
        self.assertEqual(a2.host, "127.0.0.1")
        self.assertEqual(a2.db_user, "ops")

        a3 = p.parse_args(["revoke", "--user", "lustone", "--remark", "CloudDock", "--db", "my-mysql"])
        self.assertEqual(a3.target_user, "lustone")
        self.assertEqual(a3.remark, "CloudDock")
        self.assertEqual(a3.db, "my-mysql")

        a4 = p.parse_args(["rotate", "--id", "7", "--expires-days", "90"])
        self.assertEqual(a4.id, 7)
        self.assertEqual(a4.expires_days, 90)

    def test_list_displays_only_12char_hash_prefix_and_all_required_fields(self) -> None:
        backend = _FakeTokenBackend()
        parser = manage_cd_token.build_parser()

        out_tbl = io.StringIO()
        rc = manage_cd_token.cmd_list(parser.parse_args(["list"]), backend, stream=out_tbl)
        self.assertEqual(rc, 0)
        text = out_tbl.getvalue()
        for col in ("id", "token_hash(12)", "user_id", "user_name", "remark", "enabled", "expires_at", "last_used_at", "last_used_ip", "created_at"):
            self.assertIn(col, text)
        self.assertIn("b9eedb50834e", text)
        self.assertNotIn(backend.tokens[0]["token_hash"], text)

        out_json = io.StringIO()
        rc2 = manage_cd_token.cmd_list(parser.parse_args(["list", "--json"]), backend, stream=out_json)
        self.assertEqual(rc2, 0)
        parsed = json.loads(out_json.getvalue())
        self.assertEqual(len(parsed), 1)
        self.assertEqual(parsed[0]["token_hash_prefix"], "b9eedb50834e")
        self.assertEqual(parsed[0]["last_used_ip"], "117.62.31.2")

    def test_create_masks_by_default_and_writes_0600_out_file(self) -> None:
        backend = _FakeTokenBackend()
        parser = manage_cd_token.build_parser()

        # 1) 非交互终端默认输出掩码，绝不打印明文令牌
        out_masked = io.StringIO()
        args1 = parser.parse_args(["create", "--user", "lustone", "--remark", "CloudDock", "--expires-days", "90"])
        rc1 = manage_cd_token.cmd_create(args1, backend, stream=out_masked, is_tty=False)
        self.assertEqual(rc1, 0)
        self.assertEqual(len(backend.tokens), 2)
        inserted_hash = backend.tokens[1]["token_hash"]
        self.assertRegex(inserted_hash, r"^[0-9a-f]{64}$")
        self.assertIn("DATE_ADD(NOW(), INTERVAL 90 DAY)", backend.executed_scripts[-1])
        self.assertNotIn("cd_token=", out_masked.getvalue())
        self.assertIn("已隐藏", out_masked.getvalue())

        # 2) --out-file 写出 0600 权限文件，stdout 保持掩码
        with tempfile.TemporaryDirectory(prefix="cd-tok-test-") as tmpdir:
            out_path = Path(tmpdir) / "tok.secret"
            out_buf = io.StringIO()
            args2 = parser.parse_args(["create", "--user", "lustone", "--out-file", str(out_path)])
            rc2 = manage_cd_token.cmd_create(args2, backend, stream=out_buf, is_tty=True)
            self.assertEqual(rc2, 0)
            self.assertTrue(out_path.is_file())
            self.assertEqual(stat.S_IMODE(os.stat(out_path).st_mode), 0o600)
            raw_from_file = out_path.read_text(encoding="utf-8").strip()
            self.assertEqual(len(raw_from_file), 64)
            # 数据库存入的是该明文的 SHA-256 哈希，而非明文
            self.assertEqual(manage_cd_token.hash_token(raw_from_file), backend.tokens[2]["token_hash"])
            self.assertNotIn(raw_from_file, backend.executed_scripts[-1])
            self.assertNotIn(raw_from_file, out_buf.getvalue())

            # 拒绝写入符号链接
            sym_path = Path(tmpdir) / "link.secret"
            sym_path.symlink_to(out_path)
            with self.assertRaises(manage_cd_token.TokenManageError):
                manage_cd_token.write_secret_file(sym_path, raw_from_file)

        # 3) --print-once 显式一次性输出明文与提示
        out_once = io.StringIO()
        args3 = parser.parse_args(["create", "--user", "lustone", "--print-once"])
        rc3 = manage_cd_token.cmd_create(args3, backend, stream=out_once, is_tty=False)
        self.assertEqual(rc3, 0)
        m = re.search(r"cd_token=([0-9a-f]{64})", out_once.getvalue())
        self.assertIsNotNone(m)
        assert m is not None
        self.assertEqual(manage_cd_token.hash_token(m.group(1)), backend.tokens[3]["token_hash"])

    def test_create_rejects_missing_disabled_and_deleted_users(self) -> None:
        backend = _FakeTokenBackend()
        parser = manage_cd_token.build_parser()
        for bad_user in ("ghost", "disabled_u", "deleted_u"):
            with self.assertRaises(manage_cd_token.TokenManageError):
                manage_cd_token.cmd_create(
                    parser.parse_args(["create", "--user", bad_user]),
                    backend,
                    stream=io.StringIO(),
                    is_tty=False,
                )

    def test_revoke_by_id_and_by_user_remark(self) -> None:
        backend = _FakeTokenBackend()
        parser = manage_cd_token.build_parser()

        # 缺少参数或仅传 --user 未传 --remark 时 fail-closed
        with self.assertRaises(manage_cd_token.TokenManageError):
            manage_cd_token.cmd_revoke(parser.parse_args(["revoke"]), backend, stream=io.StringIO())
        with self.assertRaises(manage_cd_token.TokenManageError):
            manage_cd_token.cmd_revoke(
                parser.parse_args(["revoke", "--user", "lustone"]), backend, stream=io.StringIO()
            )

        # 按 --id 吊销
        out1 = io.StringIO()
        rc1 = manage_cd_token.cmd_revoke(parser.parse_args(["revoke", "--id", "1"]), backend, stream=out1)
        self.assertEqual(rc1, 0)
        self.assertEqual(backend.tokens[0]["enabled"], 0)
        self.assertIn("已吊销 1 条", out1.getvalue())

        # 幂等重复吊销
        out2 = io.StringIO()
        rc2 = manage_cd_token.cmd_revoke(parser.parse_args(["revoke", "--id", "1"]), backend, stream=out2)
        self.assertEqual(rc2, 0)
        self.assertIn("均已处于吊销状态", out2.getvalue())

        # 新建后再按 --user + --remark 吊销
        manage_cd_token.cmd_create(
            parser.parse_args(["create", "--user", "lustone", "--remark", "BackupDock"]),
            backend,
            stream=io.StringIO(),
            is_tty=False,
        )
        out3 = io.StringIO()
        rc3 = manage_cd_token.cmd_revoke(
            parser.parse_args(["revoke", "--user", "lustone", "--remark", "BackupDock"]),
            backend,
            stream=out3,
        )
        self.assertEqual(rc3, 0)
        self.assertEqual(backend.tokens[1]["enabled"], 0)

    def test_rotate_atomic_insert_first_then_revoke_old(self) -> None:
        backend = _FakeTokenBackend()
        parser = manage_cd_token.build_parser()

        with tempfile.TemporaryDirectory(prefix="cd-rot-test-") as tmpdir:
            out_path = Path(tmpdir) / "rotated.tok"
            out_buf = io.StringIO()
            args = parser.parse_args(["rotate", "--id", "1", "--out-file", str(out_path)])
            rc = manage_cd_token.cmd_rotate(args, backend, stream=out_buf, is_tty=False)
            self.assertEqual(rc, 0)

            # 旧记录被吊销，新记录保持同用户同备注且启用
            self.assertEqual(backend.tokens[0]["enabled"], 0)
            self.assertEqual(backend.tokens[1]["enabled"], 1)
            self.assertEqual(backend.tokens[1]["user_id"], 101)
            self.assertEqual(backend.tokens[1]["user_name"], "lustone")
            self.assertEqual(backend.tokens[1]["remark"], "CloudDock")
            self.assertNotEqual(backend.tokens[0]["token_hash"], backend.tokens[1]["token_hash"])

            # 验证事务顺序：START TRANSACTION -> INSERT -> UPDATE -> COMMIT
            script = backend.executed_scripts[-1]
            self.assertIn("START TRANSACTION;", script)
            self.assertIn("COMMIT;", script)
            self.assertLess(script.index("INSERT INTO direct_access_tokens"), script.index("UPDATE direct_access_tokens"))

            new_raw = out_path.read_text(encoding="utf-8").strip()
            self.assertEqual(manage_cd_token.hash_token(new_raw), backend.tokens[1]["token_hash"])
            self.assertNotIn(new_raw, out_buf.getvalue())

        # 已过期旧令牌未指定新有效期时 fail-closed
        backend.tokens.append({
            "id": 99,
            "token_hash": "a" * 64,
            "user_id": 101,
            "user_name": "lustone",
            "remark": "OldExp",
            "enabled": 1,
            "expires_at": "2020-01-01 00:00:00",
            "expired": True,
            "last_used_at": None,
            "last_used_ip": "",
            "created_at": "2019-01-01 00:00:00",
        })
        with self.assertRaises(manage_cd_token.TokenManageError):
            manage_cd_token.cmd_rotate(
                parser.parse_args(["rotate", "--id", "99"]),
                backend,
                stream=io.StringIO(),
                is_tty=False,
            )

    def test_backends_never_pass_password_in_argv(self) -> None:
        secret_pw = "SuperSecretDbPassword_999"
        captured = {}

        def fake_run(cmd, **kwargs):
            captured["cmd"] = cmd
            captured["env"] = kwargs.get("env", {})
            return subprocess.CompletedProcess(cmd, 0, stdout="1\n", stderr="")

        with mock.patch("subprocess.run", side_effect=fake_run):
            b1 = manage_cd_token.DockerExecBackend("sentiment-mysql", "sentiment-ai", "root", secret_pw)
            self.assertEqual(b1.query("SELECT 1;"), [["1"]])
            self.assertTrue(all(secret_pw not in arg for arg in captured["cmd"]))
            self.assertEqual(captured["env"].get("MYSQL_PWD"), secret_pw)

            b2 = manage_cd_token.DirectCliBackend("127.0.0.1", 3306, "root", secret_pw, "sentiment-ai")
            self.assertEqual(b2.query("SELECT 1;"), [["1"]])
            self.assertTrue(all(secret_pw not in arg for arg in captured["cmd"]))
            self.assertEqual(captured["env"].get("MYSQL_PWD"), secret_pw)


if __name__ == "__main__":
    unittest.main()
