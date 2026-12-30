#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Smart Finance Platform — CloudDock 主屏小组件自动定时刷新脚本。

功能说明：
  1. 通过 `docker exec sentiment-mysql` 在内存中读取 CloudDock 凭据/直达入口与
     `sentiment-ai` 实盘最新指标（严禁将凭据或含 cd_token 的 URL 落盘或打印）。
  2. 按北京时间（Asia/Shanghai）执行分时段节流：
     - 盘中活跃时段（周一至周五 09:00–16:30、21:00–23:59，以及周二至周六 00:00–05:30）：
       允许每 10 分钟推送（最小间隔 540 秒）；
     - 非盘中 / 周末时段：每 30 分钟推送一次（最小间隔 1740 秒）；
     - 通过 `/var/lib/sfp-clouddock-widget/state.json` 持久化最近推送时间戳。
  3. 遵循 https://dock.lustonegod.com/docs/api.md AES-256-GCM 鉴权规范：
     `X-CloudDock-Auth: v1.<iv_hex(24)>.<cipher_hex>.<authTag_hex(32)>`，
     优先使用 `cryptography` 的 `AESGCM`，无该库时自动回退至内置标准库纯 Python
     AES-256-GCM 实现，确保零额外依赖稳定运行。
  4. 调用 `POST https://dock.lustonegod.com/api/v1/open/widget/push` 增量刷新
     `sfp.picks.summary` 主屏小组件。

用法：
  sfp-clouddock-widget-sync.py             # 按时段节流执行
  sfp-clouddock-widget-sync.py --force     # 忽略节流立即推送
  sfp-clouddock-widget-sync.py --dry-run   # 仅构造并打印脱敏后的 payload 摘要，不发请求
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone
from decimal import Decimal, ROUND_HALF_UP
from pathlib import Path
from typing import Any, Iterable, Sequence

try:
    from zoneinfo import ZoneInfo

    CST_TZ = ZoneInfo("Asia/Shanghai")
except Exception:  # pragma: no cover - 极旧环境回退固定 UTC+8
    CST_TZ = timezone(timedelta(hours=8))

DEFAULT_BASE_URL = "https://dock.lustonegod.com"
DEFAULT_WIDGET_PUSH_PATH = "/api/v1/open/widget/push"
DEFAULT_DB_CONTAINER = "sentiment-mysql"
DEFAULT_CLOUDDOCK_USER = "lustone"
DEFAULT_WIDGET_ID = "sfp.picks.summary"
DEFAULT_STATE_FILE = "/var/lib/sfp-clouddock-widget/state.json"
DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 SFP-WidgetSync/1.0"
)

ACTIVE_MIN_INTERVAL_SEC = 540   # 盘中每 10 分钟（留 60s cron 抖动余量）
OFFHOURS_MIN_INTERVAL_SEC = 1740  # 非盘中/周末每 30 分钟（留 60s cron 抖动余量）

DEFAULT_FALLBACK_URLS = {
    "sfp.picks": "https://sfp.luapi.top/app/picks",
    "sfp.sentiment": "https://sfp.luapi.top/app/sentiment",
    "sfp.heat": "https://sfp.luapi.top/app",
}

_REDACT_PATTERNS = (
    (re.compile(r"(cd_token=)[^&\s\"'<>\\]+", re.IGNORECASE), r"\1***"),
    (
        re.compile(r"(X-CloudDock-Auth\s*[:=]\s*)v[12]\.[0-9a-fA-F.]+", re.IGNORECASE),
        r"\1***",
    ),
    (re.compile(r"\b(v[12]\.[0-9a-fA-F]{24}\.[0-9a-fA-F]+\.[0-9a-fA-F]{32})\b"), "***"),
    (re.compile(r"\b(cdk_)[A-Za-z0-9_-]{8,}\b"), r"\1***"),
    (re.compile(r"(MYSQL_PWD=)[^\s'\"\\]+"), r"\1***"),
    (re.compile(r"(\"userKey\"\s*:\s*\")[^\"]+(\")", re.IGNORECASE), r"\1***\2"),
)


class WidgetSyncError(Exception):
    """小组件同步异常（错误消息必须经过脱敏）。"""


def sanitize_text(text: str, extra_secrets: Iterable[str] = ()) -> str:
    """对任意日志/异常文本执行强制脱敏，确保不泄露任何 token、密钥或密码。"""
    cleaned = str(text)
    for secret in extra_secrets:
        if secret and len(secret) >= 4:
            cleaned = cleaned.replace(secret, "***")
    for pattern, repl in _REDACT_PATTERNS:
        cleaned = pattern.sub(repl, cleaned)
    return cleaned


def sanitize_obj(obj: Any, extra_secrets: Iterable[str] = ()) -> Any:
    """递归脱敏嵌套数据结构，供 --dry-run 安全打印。"""
    if isinstance(obj, str):
        return sanitize_text(obj, extra_secrets=extra_secrets)
    if isinstance(obj, list):
        return [sanitize_obj(item, extra_secrets=extra_secrets) for item in obj]
    if isinstance(obj, dict):
        return {k: sanitize_obj(v, extra_secrets=extra_secrets) for k, v in obj.items()}
    return obj


# ---------------------------------------------------------------------------
# AES-256-GCM：优先使用 cryptography，缺失时回退标准库纯 Python 实现（NIST SP 800-38D）
# ---------------------------------------------------------------------------

_AES_SBOX = (
    0x63, 0x7C, 0x77, 0x7B, 0xF2, 0x6B, 0x6F, 0xC5, 0x30, 0x01, 0x67, 0x2B, 0xFE, 0xD7, 0xAB, 0x76,
    0xCA, 0x82, 0xC9, 0x7D, 0xFA, 0x59, 0x47, 0xF0, 0xAD, 0xD4, 0xA2, 0xAF, 0x9C, 0xA4, 0x72, 0xC0,
    0xB7, 0xFD, 0x93, 0x26, 0x36, 0x3F, 0xF7, 0xCC, 0x34, 0xA5, 0xE5, 0xF1, 0x71, 0xD8, 0x31, 0x15,
    0x04, 0xC7, 0x23, 0xC3, 0x18, 0x96, 0x05, 0x9A, 0x07, 0x12, 0x80, 0xE2, 0xEB, 0x27, 0xB2, 0x75,
    0x09, 0x83, 0x2C, 0x1A, 0x1B, 0x6E, 0x5A, 0xA0, 0x52, 0x3B, 0xD6, 0xB3, 0x29, 0xE3, 0x2F, 0x84,
    0x53, 0xD1, 0x00, 0xED, 0x20, 0xFC, 0xB1, 0x5B, 0x6A, 0xCB, 0xBE, 0x39, 0x4A, 0x4C, 0x58, 0xCF,
    0xD0, 0xEF, 0xAA, 0xFB, 0x43, 0x4D, 0x33, 0x85, 0x45, 0xF9, 0x02, 0x7F, 0x50, 0x3C, 0x9F, 0xA8,
    0x51, 0xA3, 0x40, 0x8F, 0x92, 0x9D, 0x38, 0xF5, 0xBC, 0xB6, 0xDA, 0x21, 0x10, 0xFF, 0xF3, 0xD2,
    0xCD, 0x0C, 0x13, 0xEC, 0x5F, 0x97, 0x44, 0x17, 0xC4, 0xA7, 0x7E, 0x3D, 0x64, 0x5D, 0x19, 0x73,
    0x60, 0x81, 0x4F, 0xDC, 0x22, 0x2A, 0x90, 0x88, 0x46, 0xEE, 0xB8, 0x14, 0xDE, 0x5E, 0x0B, 0xDB,
    0xE0, 0x32, 0x3A, 0x0A, 0x49, 0x06, 0x24, 0x5C, 0xC2, 0xD3, 0xAC, 0x62, 0x91, 0x95, 0xE4, 0x79,
    0xE7, 0xC8, 0x37, 0x6D, 0x8D, 0xD5, 0x4E, 0xA9, 0x6C, 0x56, 0xF4, 0xEA, 0x65, 0x7A, 0xAE, 0x08,
    0xBA, 0x78, 0x25, 0x2E, 0x1C, 0xA6, 0xB4, 0xC6, 0xE8, 0xDD, 0x74, 0x1F, 0x4B, 0xBD, 0x8B, 0x8A,
    0x70, 0x3E, 0xB5, 0x66, 0x48, 0x03, 0xF6, 0x0E, 0x61, 0x35, 0x57, 0xB9, 0x86, 0xC1, 0x1D, 0x9E,
    0xE1, 0xF8, 0x98, 0x11, 0x69, 0xD9, 0x8E, 0x94, 0x9B, 0x1E, 0x87, 0xE9, 0xCE, 0x55, 0x28, 0xDF,
    0x8C, 0xA1, 0x89, 0x0D, 0xBF, 0xE6, 0x42, 0x68, 0x41, 0x99, 0x2D, 0x0F, 0xB0, 0x54, 0xBB, 0x16,
)
_AES_RCON = (0x00, 0x01, 0x02, 0x04, 0x08, 0x10, 0x20, 0x40, 0x80)


def _xtime(a: int) -> int:
    return ((a << 1) ^ 0x1B) & 0xFF if (a & 0x80) else (a << 1)


def _aes256_expand_key(key: bytes) -> list[bytes]:
    if len(key) != 32:
        raise ValueError("AES-256 密钥长度必须为 32 字节")
    words = [list(key[i : i + 4]) for i in range(0, 32, 4)]
    for i in range(8, 60):
        temp = words[i - 1][:]
        if i % 8 == 0:
            temp = [_AES_SBOX[temp[1]], _AES_SBOX[temp[2]], _AES_SBOX[temp[3]], _AES_SBOX[temp[0]]]
            temp[0] ^= _AES_RCON[i // 8]
        elif i % 8 == 4:
            temp = [_AES_SBOX[b] for b in temp]
        prev = words[i - 8]
        words.append([prev[j] ^ temp[j] for j in range(4)])
    round_keys: list[bytes] = []
    for r in range(15):
        rk = bytearray()
        for c in range(4):
            rk.extend(words[r * 4 + c])
        round_keys.append(bytes(rk))
    return round_keys


def _aes256_encrypt_block(block: bytes, round_keys: Sequence[bytes]) -> bytes:
    s = [block[i] ^ round_keys[0][i] for i in range(16)]
    for r in range(1, 15):
        # SubBytes + ShiftRows
        s = [
            _AES_SBOX[s[0]], _AES_SBOX[s[5]], _AES_SBOX[s[10]], _AES_SBOX[s[15]],
            _AES_SBOX[s[4]], _AES_SBOX[s[9]], _AES_SBOX[s[14]], _AES_SBOX[s[3]],
            _AES_SBOX[s[8]], _AES_SBOX[s[13]], _AES_SBOX[s[2]], _AES_SBOX[s[7]],
            _AES_SBOX[s[12]], _AES_SBOX[s[1]], _AES_SBOX[s[6]], _AES_SBOX[s[11]],
        ]
        # MixColumns (除最后一轮)
        if r != 14:
            for c in range(0, 16, 4):
                a0, a1, a2, a3 = s[c], s[c + 1], s[c + 2], s[c + 3]
                t = a0 ^ a1 ^ a2 ^ a3
                s[c] = a0 ^ t ^ _xtime(a0 ^ a1)
                s[c + 1] = a1 ^ t ^ _xtime(a1 ^ a2)
                s[c + 2] = a2 ^ t ^ _xtime(a2 ^ a3)
                s[c + 3] = a3 ^ t ^ _xtime(a3 ^ a0)
        rk = round_keys[r]
        for i in range(16):
            s[i] ^= rk[i]
    return bytes(s)


def _gf128_mul(x: int, y: int) -> int:
    z = 0
    v = x
    for i in range(128):
        if (y >> (127 - i)) & 1:
            z ^= v
        if v & 1:
            v = (v >> 1) ^ (0xE1 << 120)
        else:
            v >>= 1
    return z


def _ghash(h_int: int, aad: bytes, ciphertext: bytes) -> bytes:
    y = 0
    for data in (aad, ciphertext):
        pad_len = (-len(data)) % 16
        padded = data + (b"\x00" * pad_len)
        for i in range(0, len(padded), 16):
            blk = int.from_bytes(padded[i : i + 16], "big")
            y = _gf128_mul(y ^ blk, h_int)
    len_block = ((len(aad) * 8) << 64) | (len(ciphertext) * 8)
    y = _gf128_mul(y ^ len_block, h_int)
    return y.to_bytes(16, "big")


def _aes256_gcm_encrypt_pure(
    key: bytes, iv: bytes, plaintext: bytes, aad: bytes = b""
) -> tuple[bytes, bytes]:
    if len(key) != 32:
        raise ValueError("AES-256-GCM 密钥必须为 32 字节")
    if len(iv) != 12:
        raise ValueError("AES-256-GCM 仅支持 12 字节随机 IV")

    round_keys = _aes256_expand_key(key)
    h_int = int.from_bytes(_aes256_encrypt_block(b"\x00" * 16, round_keys), "big")
    j0 = iv + b"\x00\x00\x00\x01"
    s0 = _aes256_encrypt_block(j0, round_keys)

    out = bytearray()
    counter = 2
    for offset in range(0, len(plaintext), 16):
        ctr_block = iv + (counter & 0xFFFFFFFF).to_bytes(4, "big")
        keystream = _aes256_encrypt_block(ctr_block, round_keys)
        chunk = plaintext[offset : offset + 16]
        out.extend(chunk[i] ^ keystream[i] for i in range(len(chunk)))
        counter += 1

    ciphertext = bytes(out)
    gh = _ghash(h_int, aad, ciphertext)
    tag = bytes(gh[i] ^ s0[i] for i in range(16))
    return ciphertext, tag


def aes256_gcm_encrypt(
    key: bytes, iv: bytes, plaintext: bytes, aad: bytes = b""
) -> tuple[bytes, bytes]:
    """AES-256-GCM 加密，返回 (ciphertext, auth_tag_16bytes)。"""
    try:
        from cryptography.hazmat.primitives.ciphers.aead import AESGCM  # noqa: PLC0415

        encrypted = AESGCM(key).encrypt(iv, plaintext, aad if aad else None)
        return encrypted[:-16], encrypted[-16:]
    except ImportError:
        return _aes256_gcm_encrypt_pure(key, iv, plaintext, aad)


def make_clouddock_auth_header(
    push_key: str,
    server_code: str,
    *,
    now_ts: int | None = None,
    iv: bytes | None = None,
    nonce: str | None = None,
) -> str:
    """按 CloudDock Open API v1 规范构造 X-CloudDock-Auth 请求头。"""
    if not push_key or not server_code:
        raise WidgetSyncError("CloudDock 凭据缺失（push_key 或 server_code 为空）")
    key = hashlib.sha256(server_code.encode("utf-8")).digest()
    iv_bytes = iv if iv is not None else os.urandom(12)
    if len(iv_bytes) != 12:
        raise WidgetSyncError("IV 长度必须为 12 字节")
    nonce_hex = nonce if nonce is not None else os.urandom(8).hex()
    ts = int(time.time()) if now_ts is None else int(now_ts)
    plaintext = json.dumps(
        {"userKey": push_key, "ts": ts, "nonce": nonce_hex},
        separators=(",", ":"),
        ensure_ascii=False,
    ).encode("utf-8")
    ciphertext, tag = aes256_gcm_encrypt(key, iv_bytes, plaintext, b"")
    return f"v1.{iv_bytes.hex()}.{ciphertext.hex()}.{tag.hex()}"


# ---------------------------------------------------------------------------
# 北京时间分时段节流与状态持久化
# ---------------------------------------------------------------------------

def is_active_market_window(dt: datetime) -> bool:
    """判断给定时间对应的北京时间是否处于盘中活跃时段。

    活跃时段（Asia/Shanghai）：
      - 周一至周五 09:00–16:30（A 股 + 港股盘中及收盘）
      - 周一至周五 21:00–23:59（美股盘前/盘中）
      - 周二至周六 00:00–05:30（覆盖美股盘中与收盘）
    """
    cst = dt.astimezone(CST_TZ) if dt.tzinfo is not None else dt.replace(tzinfo=CST_TZ)
    wd = cst.weekday()  # 0=Mon .. 5=Sat, 6=Sun
    minute_of_day = cst.hour * 60 + cst.minute

    if 0 <= wd <= 4:
        if 9 * 60 <= minute_of_day <= 16 * 60 + 30:
            return True
        if 21 * 60 <= minute_of_day <= 23 * 60 + 59:
            return True
    if 1 <= wd <= 5:
        if 0 <= minute_of_day <= 5 * 60 + 30:
            return True
    return False


def get_min_interval_seconds(dt: datetime) -> tuple[str, int]:
    """返回 (时段模式, 最小推送间隔秒数)。"""
    if is_active_market_window(dt):
        return "active", ACTIVE_MIN_INTERVAL_SEC
    return "offhours", OFFHOURS_MIN_INTERVAL_SEC


def load_state(state_path: Path) -> dict[str, Any]:
    """读取节流状态文件（缺失或损坏时回退为空状态）。"""
    if not state_path.is_file():
        return {}
    try:
        data = json.loads(state_path.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else {}
    except Exception:
        return {}


def save_state(state_path: Path, state: dict[str, Any]) -> None:
    """原子写入非敏感节流状态文件（目录 0700，文件 0600）。"""
    state_path.parent.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(state_path.parent, 0o700)
    except OSError:
        pass
    payload = json.dumps(state, ensure_ascii=False, indent=2) + "\n"
    fd, tmp_name = tempfile.mkstemp(prefix=".state.", dir=str(state_path.parent))
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(payload)
        os.replace(tmp_name, state_path)
        try:
            os.chmod(state_path, 0o600)
        except OSError:
            pass
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def should_push(
    now_dt: datetime,
    state: dict[str, Any],
    *,
    force: bool = False,
) -> tuple[bool, str, int, int]:
    """判定当前是否应推送。返回 (allowed, mode, elapsed_sec, min_interval_sec)。"""
    mode, min_interval = get_min_interval_seconds(now_dt)
    now_ts = int(now_dt.timestamp())
    last_ts = int(state.get("last_push_ts") or 0)
    elapsed = max(0, now_ts - last_ts) if last_ts > 0 else min_interval
    if force or last_ts <= 0:
        return True, mode, elapsed, min_interval
    return elapsed >= min_interval, mode, elapsed, min_interval


# ---------------------------------------------------------------------------
# MySQL 读取（通过 docker exec sentiment-mysql，密码不出现在命令行参数中）
# ---------------------------------------------------------------------------

class DockerMysqlClient:
    """经 docker exec 在容器内执行只读 MySQL 查询，密码仅在容器内部环境变量流转。"""

    def __init__(self, container: str = DEFAULT_DB_CONTAINER, timeout: int = 15):
        self.container = container
        self.timeout = timeout

    def query(self, sql: str) -> list[list[str]]:
        cmd = [
            "docker",
            "exec",
            "-i",
            self.container,
            "sh",
            "-c",
            'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot -N -B --default-character-set=utf8mb4',
        ]
        try:
            res = subprocess.run(
                cmd,
                input=sql,
                capture_output=True,
                text=True,
                timeout=self.timeout,
            )
        except subprocess.TimeoutExpired as exc:
            raise WidgetSyncError(f"MySQL 查询超时（>{self.timeout}s）") from exc
        except FileNotFoundError as exc:
            raise WidgetSyncError("未找到 docker 命令") from exc

        if res.returncode != 0:
            err = sanitize_text((res.stderr or "").strip())
            raise WidgetSyncError(f"MySQL 查询失败（退出码 {res.returncode}）：{err[:200]}")

        rows: list[list[str]] = []
        for line in res.stdout.splitlines():
            if line == "":
                continue
            rows.append(line.split("\t"))
        return rows


def _sql_escape(value: str) -> str:
    return value.replace("\\", "\\\\").replace("'", "\\'")


def _safe_int(value: str, default: int = 0) -> int:
    try:
        if value in ("", "NULL", "None"):
            return default
        return int(float(value))
    except (TypeError, ValueError):
        return default


def _safe_float(value: str) -> float | None:
    try:
        if value in ("", "NULL", "None"):
            return None
        return float(value)
    except (TypeError, ValueError):
        return None


def _round1(value: float) -> float:
    return float(Decimal(str(value)).quantize(Decimal("0.1"), rounding=ROUND_HALF_UP))


def fetch_clouddock_runtime_config(
    db: Any, clouddock_user: str = DEFAULT_CLOUDDOCK_USER
) -> dict[str, Any]:
    """在内存中读取 server_code、push_key 与三大 SFP 应用入口 URL。"""
    escaped_user = _sql_escape(clouddock_user)
    sc_rows = db.query(
        "SELECT cfg_value FROM clouddock.system_config "
        "WHERE cfg_key = 'server_code' LIMIT 1;"
    )
    if not sc_rows or not sc_rows[0] or not sc_rows[0][0].strip():
        raise WidgetSyncError("未在 clouddock.system_config 找到 server_code")
    server_code = sc_rows[0][0].strip()

    uk_rows = db.query(
        f"SELECT push_key FROM clouddock.users "
        f"WHERE username = '{escaped_user}' AND status = 'active' LIMIT 1;"
    )
    if not uk_rows or not uk_rows[0] or not uk_rows[0][0].strip() or uk_rows[0][0] == "NULL":
        raise WidgetSyncError(f"未在 clouddock.users 找到活跃用户 {clouddock_user} 的 push_key")
    push_key = uk_rows[0][0].strip()

    app_rows = db.query(
        "SELECT id, entry_url FROM clouddock.apps "
        "WHERE id IN ('sfp.picks', 'sfp.sentiment', 'sfp.heat');"
    )
    entry_urls = dict(DEFAULT_FALLBACK_URLS)
    for row in app_rows:
        if len(row) >= 2 and row[0] in entry_urls and row[1] and row[1] != "NULL":
            entry_urls[row[0]] = row[1].strip()

    return {
        "server_code": server_code,
        "push_key": push_key,
        "entry_urls": entry_urls,
    }


def fetch_sfp_metrics(db: Any) -> dict[str, Any]:
    """从 sentiment-ai 实盘库聚合三市选股、舆情研判、近 24h 资讯与市场热度指标。"""
    # 1. 三市（US/HK/CN）最近一次成功选股数
    pick_rows = db.query(
        "SELECT market, picked_count, trade_date "
        "FROM ("
        "  SELECT market, picked_count, trade_date, "
        "         ROW_NUMBER() OVER ("
        "           PARTITION BY market "
        "           ORDER BY trade_date DESC, COALESCE(run_time, create_time) DESC, pick_id DESC"
        "         ) AS rn "
        "  FROM `sentiment-ai`.market_stock_pick "
        "  WHERE market IN ('US', 'HK', 'CN') AND status IN ('ok', 'partial')"
        ") t WHERE rn = 1;"
    )
    picks = {"US": 0, "HK": 0, "CN": 0}
    for row in pick_rows:
        if len(row) >= 2 and row[0] in picks:
            picks[row[0]] = max(0, _safe_int(row[1], 0))

    # 2. 最新已完成舆情研判（status='0'）
    sent_rows = db.query(
        "SELECT COALESCE(stance, ''), COALESCE(us_direction, ''), "
        "       COALESCE(hk_direction, ''), COALESCE(a_direction, '') "
        "FROM `sentiment-ai`.sentiment_analysis "
        "WHERE status = '0' "
        "ORDER BY create_time DESC, analysis_id DESC "
        "LIMIT 1;"
    )
    stance = "中性"
    directions: list[str] = []
    if sent_rows and sent_rows[0]:
        row = sent_rows[0]
        if row[0] and row[0] != "NULL":
            stance = row[0].strip()
        for col in row[1:4]:
            val = (col or "").strip()
            if val and val != "NULL" and val not in directions:
                directions.append(val)

    # 3. 近 24 小时资讯数
    news_rows = db.query(
        "SELECT COUNT(*) FROM `sentiment-ai`.sentiment_news "
        "WHERE create_time >= NOW() - INTERVAL 24 HOUR;"
    )
    news_24h = _safe_int(news_rows[0][0], 0) if news_rows and news_rows[0] else 0

    # 4. 最新三市热度
    heat_rows = db.query(
        "SELECT market, heat_score "
        "FROM ("
        "  SELECT market, heat_score, "
        "         ROW_NUMBER() OVER (PARTITION BY market ORDER BY trade_date DESC, id DESC) AS rn "
        "  FROM `sentiment-ai`.market_heat_daily "
        "  WHERE market IN ('US', 'HK', 'CN') AND status = 'ok' AND heat_score IS NOT NULL"
        ") t WHERE rn = 1;"
    )
    heats: dict[str, float] = {}
    for row in heat_rows:
        if len(row) >= 2 and row[0] in ("US", "HK", "CN"):
            val = _safe_float(row[1])
            if val is not None:
                heats[row[0]] = _round1(val)

    # 5. 港股近 7 日热度 sparkline（不足 2 点时回退至三市综合近 7 日均热）
    hk_spark_rows = db.query(
        "SELECT trade_date, heat_score "
        "FROM ("
        "  SELECT trade_date, heat_score, "
        "         ROW_NUMBER() OVER (PARTITION BY trade_date ORDER BY id DESC) AS rn "
        "  FROM `sentiment-ai`.market_heat_daily "
        "  WHERE market = 'HK' AND status = 'ok' AND heat_score IS NOT NULL"
        ") t WHERE rn = 1 "
        "ORDER BY trade_date DESC LIMIT 7;"
    )
    sparkline = [
        _round1(v)
        for row in reversed(hk_spark_rows)
        if len(row) >= 2 and (v := _safe_float(row[1])) is not None
    ]
    if len(sparkline) < 2:
        comp_rows = db.query(
            "SELECT trade_date, AVG(heat_score) "
            "FROM `sentiment-ai`.market_heat_daily "
            "WHERE market IN ('US', 'HK', 'CN') AND status = 'ok' AND heat_score IS NOT NULL "
            "GROUP BY trade_date "
            "ORDER BY trade_date DESC LIMIT 7;"
        )
        sparkline = [
            _round1(v)
            for row in reversed(comp_rows)
            if len(row) >= 2 and (v := _safe_float(row[1])) is not None
        ]

    return {
        "picks": picks,
        "total_picks": picks["US"] + picks["HK"] + picks["CN"],
        "stance": stance,
        "directions": directions,
        "news_24h": news_24h,
        "heats": heats,
        "sparkline": sparkline,
    }


def _compute_trend(avg_heat: float | None, stance: str) -> str:
    if avg_heat is not None:
        if avg_heat >= 55.0:
            return "up"
        if avg_heat <= 40.0:
            return "down"
    if stance in ("利多", "偏多"):
        return "up"
    if stance in ("利空", "偏空"):
        return "down"
    return "flat"


def _fmt_heat(heats: dict[str, float], key: str) -> str:
    val = heats.get(key)
    return f"{val:.1f}" if val is not None else "--"


def build_widget_request(
    metrics: dict[str, Any],
    entry_urls: dict[str, str],
    now_dt: datetime,
    widget_id: str = DEFAULT_WIDGET_ID,
) -> dict[str, Any]:
    """构造 CloudDock /api/v1/open/widget/push 增量更新请求体。"""
    cst = now_dt.astimezone(CST_TZ) if now_dt.tzinfo is not None else now_dt.replace(tzinfo=CST_TZ)
    hhmm = cst.strftime("%H:%M")

    picks = metrics["picks"]
    us_n = int(picks.get("US", 0))
    hk_n = int(picks.get("HK", 0))
    cn_n = int(picks.get("CN", 0))
    total_picks = int(metrics.get("total_picks", us_n + hk_n + cn_n))

    heats: dict[str, float] = metrics.get("heats") or {}
    heat_vals = [heats[m] for m in ("US", "HK", "CN") if m in heats]
    avg_heat = _round1(sum(heat_vals) / len(heat_vals)) if heat_vals else None

    stance = metrics.get("stance") or "中性"
    directions = metrics.get("directions") or [stance]
    dir_text = "/".join(directions)
    news_24h = int(metrics.get("news_24h", 0))

    sparkline = list(metrics.get("sparkline") or [])
    if not sparkline and avg_heat is not None:
        sparkline = [avg_heat]

    delta_parts = [f"美{us_n} · 港{hk_n} · A{cn_n}"]
    if avg_heat is not None:
        delta_parts.append(f"综合热度 {avg_heat:.1f}")
    delta_text = " · ".join(delta_parts)

    picks_url = entry_urls.get("sfp.picks", DEFAULT_FALLBACK_URLS["sfp.picks"])
    sentiment_url = entry_urls.get("sfp.sentiment", DEFAULT_FALLBACK_URLS["sfp.sentiment"])
    heat_url = entry_urls.get("sfp.heat", DEFAULT_FALLBACK_URLS["sfp.heat"])
    has_direct = "cd_token=" in picks_url
    footer_suffix = "免密直达已启用" if has_direct else "自动定时刷新"

    return {
        "id": widget_id,
        "title": "金融快览",
        "subtitle": f"SFP 三市精选 · {hhmm} CST",
        "template": "metric",
        "size": "medium",
        "accentHex": "#0284C7",
        "appId": "sfp.picks",
        "payload": {
            "value": f"{total_picks} 只",
            "unit": "三市最新精选",
            "delta": delta_text,
            "trend": _compute_trend(avg_heat, stance),
            "sparkline": sparkline,
            "items": [
                {
                    "label": "精选选股",
                    "value": f"{total_picks}只 (美{us_n} · 港{hk_n} · A{cn_n})",
                    "jumpUrl": picks_url,
                },
                {
                    "label": "舆情热度",
                    "value": f"{stance} · 24h {news_24h}条",
                    "jumpUrl": sentiment_url,
                },
                {
                    "label": "市场状态",
                    "value": (
                        f"港{_fmt_heat(heats, 'HK')} / "
                        f"美{_fmt_heat(heats, 'US')} / "
                        f"A{_fmt_heat(heats, 'CN')} ({dir_text})"
                    ),
                    "jumpUrl": heat_url,
                },
            ],
            "footer": f"更新于 {hhmm} · {footer_suffix}",
            "jumpUrl": picks_url,
        },
    }


def push_widget(
    base_url: str,
    widget_body: dict[str, Any],
    push_key: str,
    server_code: str,
    *,
    timeout: int = 15,
    user_agent: str = DEFAULT_USER_AGENT,
    opener: Any = None,
) -> tuple[int, str]:
    """向 CloudDock Open API 推送小组件，返回 (http_status, sanitized_body_preview)。"""
    url = base_url.rstrip("/") + DEFAULT_WIDGET_PUSH_PATH
    raw_body = json.dumps(widget_body, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    auth_header = make_clouddock_auth_header(push_key, server_code)
    req = urllib.request.Request(
        url,
        data=raw_body,
        method="POST",
        headers={
            "Content-Type": "application/json; charset=utf-8",
            "Accept": "application/json",
            "User-Agent": user_agent,
            "X-CloudDock-Auth": auth_header,
        },
    )
    secrets = (push_key, server_code, auth_header)
    open_fn = opener if opener is not None else urllib.request.urlopen
    try:
        with open_fn(req, timeout=timeout) as resp:
            status = int(getattr(resp, "status", resp.getcode()))
            body_text = resp.read().decode("utf-8", errors="replace")
            return status, sanitize_text(body_text[:240], extra_secrets=secrets)
    except urllib.error.HTTPError as exc:
        err_body = ""
        try:
            err_body = exc.read().decode("utf-8", errors="replace")
        except Exception:
            pass
        safe_detail = sanitize_text(err_body[:240], extra_secrets=secrets)
        raise WidgetSyncError(f"CloudDock 推送返回 HTTP {exc.code}: {safe_detail}") from exc
    except urllib.error.URLError as exc:
        safe_reason = sanitize_text(str(exc.reason), extra_secrets=secrets)
        raise WidgetSyncError(f"CloudDock 网络请求失败: {safe_reason}") from exc


def _log(msg: str, now_dt: datetime, extra_secrets: Iterable[str] = (), stream: Any = None) -> None:
    cst = now_dt.astimezone(CST_TZ) if now_dt.tzinfo is not None else now_dt.replace(tzinfo=CST_TZ)
    ts_str = cst.strftime("%Y-%m-%d %H:%M:%S CST")
    out = stream if stream is not None else sys.stdout
    out.write(f"[{ts_str}] {sanitize_text(msg, extra_secrets=extra_secrets)}\n")
    out.flush()


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Smart Finance Platform CloudDock 主屏小组件自动定时刷新脚本"
    )
    parser.add_argument(
        "--force",
        action="store_true",
        help="忽略时段节流立即推送",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="构造并打印脱敏后的非敏感 payload 摘要，不发送 HTTP 请求、不更新状态文件",
    )
    parser.add_argument(
        "--db",
        default=DEFAULT_DB_CONTAINER,
        help=f"MySQL 容器名（默认 {DEFAULT_DB_CONTAINER}）",
    )
    parser.add_argument(
        "--base-url",
        default=DEFAULT_BASE_URL,
        help=f"CloudDock 服务地址（默认 {DEFAULT_BASE_URL}）",
    )
    parser.add_argument(
        "--clouddock-user",
        default=DEFAULT_CLOUDDOCK_USER,
        help=f"CloudDock 用户名（默认 {DEFAULT_CLOUDDOCK_USER}）",
    )
    parser.add_argument(
        "--widget-id",
        default=DEFAULT_WIDGET_ID,
        help=f"目标小组件 ID（默认 {DEFAULT_WIDGET_ID}）",
    )
    parser.add_argument(
        "--state-file",
        default=DEFAULT_STATE_FILE,
        help=f"节流状态文件路径（默认 {DEFAULT_STATE_FILE}）",
    )
    parser.add_argument(
        "--timeout",
        type=int,
        default=15,
        help="MySQL 与 HTTP 请求超时秒数（默认 15）",
    )
    return parser


def run_sync(
    args: argparse.Namespace,
    *,
    now_dt: datetime | None = None,
    db: Any = None,
    opener: Any = None,
) -> int:
    current = now_dt if now_dt is not None else datetime.now(CST_TZ)
    state_path = Path(args.state_file)
    state = load_state(state_path)

    allowed, mode, elapsed, min_interval = should_push(
        current, state, force=(args.force or args.dry_run)
    )
    if not allowed:
        _log(
            f"SKIP throttled (mode={mode}, elapsed={elapsed}s < min={min_interval}s)",
            current,
        )
        return 0

    client = db if db is not None else DockerMysqlClient(args.db, timeout=args.timeout)
    secrets: list[str] = []
    try:
        cd_cfg = fetch_clouddock_runtime_config(client, clouddock_user=args.clouddock_user)
        secrets.extend([cd_cfg["server_code"], cd_cfg["push_key"]])
        metrics = fetch_sfp_metrics(client)
        widget_body = build_widget_request(
            metrics,
            cd_cfg["entry_urls"],
            current,
            widget_id=args.widget_id,
        )

        if args.dry_run:
            safe_preview = sanitize_obj(widget_body, extra_secrets=secrets)
            _log(
                f"DRY-RUN mode={mode} min_interval={min_interval}s widget_id={args.widget_id}",
                current,
                extra_secrets=secrets,
            )
            sys.stdout.write(json.dumps(safe_preview, ensure_ascii=False, indent=2) + "\n")
            return 0

        status, resp_preview = push_widget(
            args.base_url,
            widget_body,
            cd_cfg["push_key"],
            cd_cfg["server_code"],
            timeout=args.timeout,
            opener=opener,
        )
        if not (200 <= status < 300):
            raise WidgetSyncError(f"CloudDock 返回非 2xx 状态码: HTTP {status} ({resp_preview})")

        save_state(
            state_path,
            {
                "last_push_ts": int(current.timestamp()),
                "last_push_cst": current.astimezone(CST_TZ).strftime("%Y-%m-%d %H:%M:%S CST"),
                "mode": mode,
                "http_status": status,
                "widget_id": args.widget_id,
            },
        )
        _log(
            f"OK pushed widget={args.widget_id} http={status} mode={mode} "
            f"picks={metrics['total_picks']} news24h={metrics['news_24h']} stance={metrics['stance']}",
            current,
            extra_secrets=secrets,
        )
        return 0
    except WidgetSyncError as exc:
        _log(f"ERROR {exc}", current, extra_secrets=secrets, stream=sys.stderr)
        return 1
    except Exception as exc:  # noqa: BLE001 - 兜底拦截避免堆栈泄露敏感内存值
        _log(
            f"ERROR unexpected {type(exc).__name__}: {exc}",
            current,
            extra_secrets=secrets,
            stream=sys.stderr,
        )
        return 1


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    return run_sync(args)


if __name__ == "__main__":
    sys.exit(main())
