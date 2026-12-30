#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""免密直达令牌（direct_access_tokens）运维管理工具。

安全原则：
  - 仅使用 Python 3 标准库实现（直连模式优先使用本地 `mysql` CLI，缺省时若环境已安装
    `pymysql` 亦可兼容复用）。
  - 数据库仅存 64 位小写 SHA-256 哈希，严禁落库明文令牌。
  - 明文令牌仅在交互终端或显式传入 `--print-once` 时输出一次性保存提示；默认输出掩码，
    或写入 `--out-file` 指定的 `0600` 权限文件，避免无意刷屏 CI/运维日志。
  - MySQL 密码严禁出现在子进程命令行参数中（通过环境变量或容器内部环境变量流转）。

用法示例：
  python3 scripts/manage_cd_token.py list
  python3 scripts/manage_cd_token.py create --user lustone --remark CloudDock --out-file /tmp/cd.tok
  python3 scripts/manage_cd_token.py create --user lustone --remark CloudDock --expires-days 180 --print-once
  python3 scripts/manage_cd_token.py revoke --id 1
  python3 scripts/manage_cd_token.py revoke --user lustone --remark CloudDock
  python3 scripts/manage_cd_token.py rotate --id 1 --out-file /tmp/cd-new.tok
  python3 scripts/manage_cd_token.py --host 127.0.0.1 --port 3306 --user root list
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import secrets
import shutil
import subprocess
import sys
from pathlib import Path
from typing import Any

DEFAULT_DB_CONTAINER = "sentiment-mysql"
DEFAULT_DATABASE = "sentiment-ai"
DEFAULT_DB_USER = "root"
DEFAULT_DB_PORT = 3306
DEFAULT_REMARK = "CloudDock"
TOKEN_BYTES = 32  # 32 bytes = 64 hex chars


class TokenManageError(Exception):
    """直达令牌运维操作异常。"""


def generate_token_pair() -> tuple[str, str]:
    """生成密码学安全的 32 字节（64 hex）令牌及其小写 SHA-256 哈希。"""
    raw_token = secrets.token_hex(TOKEN_BYTES)
    token_hash = hash_token(raw_token)
    return raw_token, token_hash


def hash_token(raw_token: str) -> str:
    """计算直达令牌 SHA-256 小写十六进制摘要（与 Go 后端 HashDirectToken 严格一致）。"""
    return hashlib.sha256(raw_token.strip().encode("utf-8")).hexdigest()


def mask_token(raw_token: str, token_hash: str) -> str:
    """生成不含明文片段的脱敏展示字符串。"""
    return f"**************** (len={len(raw_token)}, hash_prefix={token_hash[:12]})"


def _sql_escape(value: str) -> str:
    """对 MySQL 单引号字符串字面量进行转义并拦截控制字符。"""
    if "\x00" in value or "\n" in value or "\r" in value:
        raise TokenManageError("输入字段包含非法控制字符")
    return (
        value.replace("\\", "\\\\")
        .replace("'", "\\'")
        .replace("\x1a", "\\Z")
    )


def _validate_text_field(name: str, value: str, max_len: int, allow_empty: bool = False) -> str:
    cleaned = value.strip()
    if not allow_empty and not cleaned:
        raise TokenManageError(f"{name} 不能为空")
    if len(cleaned) > max_len:
        raise TokenManageError(f"{name} 长度超过上限（{max_len}）")
    if any(ch in cleaned for ch in ("\x00", "\n", "\r", "\t")):
        raise TokenManageError(f"{name} 不能包含换行、制表符或空字符")
    return cleaned


def _validate_positive_int(name: str, value: int, max_value: int | None = None) -> int:
    if value <= 0:
        raise TokenManageError(f"{name} 必须为正整数")
    if max_value is not None and value > max_value:
        raise TokenManageError(f"{name} 超出允许范围（最大 {max_value}）")
    return value


def write_secret_file(path: Path, raw_token: str) -> None:
    """以严格 0600 权限写出一次性令牌文件（拒绝符号链接）。"""
    if path.exists() and path.is_symlink():
        raise TokenManageError(f"拒绝写入符号链接路径: {path}")
    if path.exists() and path.is_dir():
        raise TokenManageError(f"目标路径是目录而非文件: {path}")
    path.parent.mkdir(parents=True, exist_ok=True)
    flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC
    if hasattr(os, "O_NOFOLLOW"):
        flags |= os.O_NOFOLLOW
    fd = os.open(str(path), flags, 0o600)
    fd_owned = True
    try:
        os.fchmod(fd, 0o600)
        fd_owned = False
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(raw_token + "\n")
    except Exception:
        if fd_owned:
            try:
                os.close(fd)
            except OSError:
                pass
        raise
    try:
        os.chmod(path, 0o600)
    except OSError:
        pass


def emit_new_token(
    raw_token: str,
    token_hash: str,
    *,
    print_once: bool = False,
    out_file: str | None = None,
    is_tty: bool | None = None,
    stream: Any = None,
) -> None:
    """按安全策略交付新生成的直达令牌，防止无意刷屏日志。"""
    out = stream if stream is not None else sys.stdout
    tty = out.isatty() if is_tty is None else bool(is_tty)

    if out_file:
        target = Path(out_file)
        write_secret_file(target, raw_token)
        out.write(f"令牌文件: {target} (权限 0600，请妥善保管并尽快完成配置后清理)\n")

    if print_once or (tty and not out_file):
        out.write("警告: 以下明文直达令牌仅显示一次，请立即保存，切勿写入日志或代码仓库：\n")
        out.write(f"cd_token={raw_token}\n")
    else:
        out.write(f"明文令牌: {mask_token(raw_token, token_hash)}（已隐藏；如需查看请使用 --print-once 或 --out-file）\n")


def resolve_explicit_password(args: argparse.Namespace) -> str:
    """解析用户显式传入的密码（命令行参数 > MYSQL_ROOT_PASSWORD > MYSQL_PWD）。"""
    return (
        getattr(args, "password", None)
        or os.environ.get("MYSQL_ROOT_PASSWORD")
        or os.environ.get("MYSQL_PWD")
        or ""
    )


class DockerExecBackend:
    """默认后端：经 `docker exec sentiment-mysql` 执行 SQL，密码不进入进程 argv。"""

    def __init__(
        self,
        container: str,
        database: str,
        user: str = DEFAULT_DB_USER,
        password: str = "",
        timeout: int = 20,
    ):
        self.container = container
        self.database = database
        self.user = user
        self.password = password
        self.timeout = timeout

    def _run_sql(self, sql: str) -> str:
        env = os.environ.copy()
        if self.password:
            env["MYSQL_PWD"] = self.password
            cmd = [
                "docker",
                "exec",
                "-i",
                "-e",
                "MYSQL_PWD",
                self.container,
                "mysql",
                f"-u{self.user}",
                self.database,
                "-N",
                "-B",
                "--default-character-set=utf8mb4",
            ]
        else:
            if self.user != "root":
                raise TokenManageError(
                    f"容器内默认仅自动读取 root 密码；使用 --db-user {self.user} 时请提供 --password 或 MYSQL_PWD"
                )
            cmd = [
                "docker",
                "exec",
                "-i",
                self.container,
                "sh",
                "-c",
                'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -u"$1" "$2" -N -B --default-character-set=utf8mb4',
                "_",
                self.user,
                self.database,
            ]
        try:
            res = subprocess.run(
                cmd,
                input=sql,
                capture_output=True,
                text=True,
                env=env,
                timeout=self.timeout,
            )
        except FileNotFoundError as exc:
            raise TokenManageError("未找到 docker 命令，请改用 --host 直连模式或确认 Docker 已安装") from exc
        except subprocess.TimeoutExpired as exc:
            raise TokenManageError(f"MySQL 执行超时（>{self.timeout}s）") from exc

        if res.returncode != 0:
            err = (res.stderr or "").strip()
            raise TokenManageError(f"MySQL 执行失败（退出码 {res.returncode}）：{err[:240]}")
        return res.stdout

    def query(self, sql: str) -> list[list[str]]:
        out = self._run_sql(sql)
        return [line.split("\t") for line in out.splitlines() if line != ""]

    def execute_script_and_query(self, sql: str) -> list[list[str]]:
        return self.query(sql)


class DirectCliBackend:
    """直连后端（纯标准库）：通过本地 `mysql` CLI 连接 --host/--port/--user。"""

    def __init__(
        self,
        host: str,
        port: int,
        user: str,
        password: str,
        database: str,
        timeout: int = 20,
    ):
        self.host = host
        self.port = port
        self.user = user
        self.password = password
        self.database = database
        self.timeout = timeout

    def _run_sql(self, sql: str) -> str:
        env = os.environ.copy()
        if self.password:
            env["MYSQL_PWD"] = self.password
        cmd = [
            "mysql",
            "-h",
            self.host,
            "-P",
            str(self.port),
            "-u",
            self.user,
            self.database,
            "-N",
            "-B",
            "--default-character-set=utf8mb4",
        ]
        try:
            res = subprocess.run(
                cmd,
                input=sql,
                capture_output=True,
                text=True,
                env=env,
                timeout=self.timeout,
            )
        except FileNotFoundError as exc:
            raise TokenManageError("直连模式未找到 mysql 客户端且未安装 pymysql") from exc
        except subprocess.TimeoutExpired as exc:
            raise TokenManageError(f"MySQL 直连执行超时（>{self.timeout}s）") from exc

        if res.returncode != 0:
            err = (res.stderr or "").strip()
            raise TokenManageError(f"MySQL 直连失败（退出码 {res.returncode}）：{err[:240]}")
        return res.stdout

    def query(self, sql: str) -> list[list[str]]:
        out = self._run_sql(sql)
        return [line.split("\t") for line in out.splitlines() if line != ""]

    def execute_script_and_query(self, sql: str) -> list[list[str]]:
        return self.query(sql)


class DirectPymysqlBackend:
    """直连兼容后端：当本机无 `mysql` CLI 但装有 `pymysql` 时自动启用。"""

    def __init__(self, host: str, port: int, user: str, password: str, database: str):
        import pymysql  # noqa: PLC0415

        self.conn = pymysql.connect(
            host=host,
            port=port,
            user=user,
            password=password,
            database=database,
            charset="utf8mb4",
            autocommit=True,
        )

    def _format_rows(self, rows: Any) -> list[list[str]]:
        out: list[list[str]] = []
        for row in rows:
            out.append(["NULL" if c is None else str(c) for c in row])
        return out

    def query(self, sql: str) -> list[list[str]]:
        with self.conn.cursor() as cur:
            cur.execute(sql)
            return self._format_rows(cur.fetchall())

    def execute_script_and_query(self, sql: str) -> list[list[str]]:
        stmts = _split_sql_statements(sql)
        last_rows: list[list[str]] = []
        with self.conn.cursor() as cur:
            for stmt in stmts:
                cur.execute(stmt)
                if cur.description is not None:
                    last_rows = self._format_rows(cur.fetchall())
        return last_rows


def _split_sql_statements(sql: str) -> list[str]:
    """按分号切分多条 SQL 语句（识别单引号转义，避免值内分号误切）。"""
    stmts: list[str] = []
    buf: list[str] = []
    in_single = False
    i = 0
    n = len(sql)
    while i < n:
        ch = sql[i]
        if in_single:
            buf.append(ch)
            if ch == "\\" and i + 1 < n:
                buf.append(sql[i + 1])
                i += 2
                continue
            if ch == "'":
                in_single = False
            i += 1
            continue
        if ch == "'":
            in_single = True
            buf.append(ch)
            i += 1
            continue
        if ch == ";":
            stmt = "".join(buf).strip()
            if stmt:
                stmts.append(stmt)
            buf = []
            i += 1
            continue
        buf.append(ch)
        i += 1
    tail = "".join(buf).strip()
    if tail:
        stmts.append(tail)
    return stmts


def make_backend(args: argparse.Namespace) -> Any:
    password = resolve_explicit_password(args)
    db_user = getattr(args, "db_user", None) or DEFAULT_DB_USER
    if getattr(args, "host", None):
        if shutil.which("mysql"):
            return DirectCliBackend(args.host, args.port, db_user, password, args.database)
        try:
            return DirectPymysqlBackend(args.host, args.port, db_user, password, args.database)
        except ImportError as exc:
            raise TokenManageError(
                "直连模式需要本机安装 `mysql` 客户端（或 Python `pymysql` 模块）"
            ) from exc
    return DockerExecBackend(args.db, args.database, user=db_user, password=password)


# ---------------------------------------------------------------------------
# 业务查询与命令实现
# ---------------------------------------------------------------------------

def _lookup_active_user(backend: Any, user_name: str) -> tuple[int, str]:
    escaped = _sql_escape(user_name)
    rows = backend.query(
        f"SELECT user_id, user_name, status, del_flag "
        f"FROM sys_user WHERE user_name = '{escaped}' LIMIT 1;"
    )
    if not rows or len(rows[0]) < 4:
        raise TokenManageError(f"用户不存在: {user_name}")
    uid_str, uname, status, del_flag = rows[0][:4]
    if del_flag != "0":
        raise TokenManageError(f"用户已删除，禁止签发直达令牌: {uname}")
    if status != "0":
        raise TokenManageError(f"用户已停用（status={status}），禁止签发直达令牌: {uname}")
    return int(uid_str), uname


def _verify_user_active_by_id(backend: Any, user_id: int) -> None:
    rows = backend.query(
        f"SELECT user_id, user_name, status, del_flag "
        f"FROM sys_user WHERE user_id = {int(user_id)} LIMIT 1;"
    )
    if not rows or len(rows[0]) < 4:
        raise TokenManageError(f"绑定用户不存在（user_id={user_id}），拒绝轮换")
    _, uname, status, del_flag = rows[0][:4]
    if del_flag != "0" or status != "0":
        raise TokenManageError(f"绑定用户已停用或删除（{uname}），拒绝轮换")


def _norm_nullable(val: str) -> str:
    return "-" if val in ("", "NULL", "None") else val


def cmd_list(args: argparse.Namespace, backend: Any, stream: Any = None) -> int:
    out = stream if stream is not None else sys.stdout
    where_clause = "WHERE enabled = 1 " if getattr(args, "enabled_only", False) else ""
    rows = backend.query(
        "SELECT id, LEFT(token_hash, 12), user_id, user_name, COALESCE(remark, ''), "
        "       enabled, "
        "       COALESCE(DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s'), 'NULL'), "
        "       COALESCE(DATE_FORMAT(last_used_at, '%Y-%m-%d %H:%i:%s'), 'NULL'), "
        "       COALESCE(last_used_ip, ''), "
        "       COALESCE(DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s'), 'NULL') "
        f"FROM direct_access_tokens {where_clause}"
        "ORDER BY id ASC;"
    )
    headers = (
        "id",
        "token_hash(12)",
        "user_id",
        "user_name",
        "remark",
        "enabled",
        "expires_at",
        "last_used_at",
        "last_used_ip",
        "created_at",
    )
    records = []
    for row in rows:
        padded = (row + [""] * 10)[:10]
        records.append({
            "id": int(padded[0]),
            "token_hash_prefix": padded[1],
            "user_id": int(padded[2]),
            "user_name": padded[3],
            "remark": padded[4],
            "enabled": int(padded[5]),
            "expires_at": None if padded[6] in ("", "NULL") else padded[6],
            "last_used_at": None if padded[7] in ("", "NULL") else padded[7],
            "last_used_ip": padded[8],
            "created_at": None if padded[9] in ("", "NULL") else padded[9],
        })

    if getattr(args, "json_output", False):
        out.write(json.dumps(records, ensure_ascii=False, indent=2) + "\n")
        return 0

    if not records:
        out.write("（direct_access_tokens 暂无记录）\n")
        return 0

    table_rows = [
        [
            str(r["id"]),
            r["token_hash_prefix"],
            str(r["user_id"]),
            r["user_name"],
            r["remark"] or "-",
            str(r["enabled"]),
            r["expires_at"] or "-",
            r["last_used_at"] or "-",
            r["last_used_ip"] or "-",
            r["created_at"] or "-",
        ]
        for r in records
    ]
    widths = [
        max(len(headers[i]), *(len(tr[i]) for tr in table_rows))
        for i in range(len(headers))
    ]
    fmt = "  ".join(f"{{:<{w}}}" for w in widths)
    out.write(fmt.format(*headers) + "\n")
    out.write(fmt.format(*("-" * w for w in widths)) + "\n")
    for tr in table_rows:
        out.write(fmt.format(*tr) + "\n")
    return 0


def cmd_create(args: argparse.Namespace, backend: Any, stream: Any = None, is_tty: bool | None = None) -> int:
    out = stream if stream is not None else sys.stdout
    user_name = _validate_text_field("--user", args.target_user, 64)
    remark = _validate_text_field("--remark", args.remark, 128, allow_empty=True)
    expires_sql = "NULL"
    expires_desc = "永不过期"
    if args.expires_days is not None:
        days = _validate_positive_int("--expires-days", args.expires_days, max_value=36500)
        expires_sql = f"DATE_ADD(NOW(), INTERVAL {days} DAY)"
        expires_desc = f"{days} 天后过期"

    user_id, canonical_user = _lookup_active_user(backend, user_name)
    raw_token, token_hash = generate_token_pair()

    escaped_user = _sql_escape(canonical_user)
    escaped_remark = _sql_escape(remark)
    sql = (
        "INSERT INTO direct_access_tokens "
        "(token_hash, user_id, user_name, remark, enabled, expires_at) "
        f"VALUES ('{token_hash}', {user_id}, '{escaped_user}', '{escaped_remark}', 1, {expires_sql});\n"
        "SELECT LAST_INSERT_ID(), COALESCE(DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s'), 'NULL') "
        "FROM direct_access_tokens WHERE id = LAST_INSERT_ID();"
    )
    rows = backend.execute_script_and_query(sql)
    if not rows or not rows[0]:
        raise TokenManageError("写入 direct_access_tokens 后未能读取新建记录 ID")
    new_id = int(rows[0][0])
    expires_at = _norm_nullable(rows[0][1] if len(rows[0]) > 1 else "NULL")

    out.write(
        f"已创建直达令牌: id={new_id} user_id={user_id} user_name={canonical_user} "
        f"remark={remark or '-'} hash_prefix={token_hash[:12]} expires_at={expires_at} ({expires_desc})\n"
    )
    emit_new_token(
        raw_token,
        token_hash,
        print_once=bool(args.print_once),
        out_file=args.out_file,
        is_tty=is_tty,
        stream=out,
    )
    return 0


def cmd_revoke(args: argparse.Namespace, backend: Any, stream: Any = None) -> int:
    out = stream if stream is not None else sys.stdout
    has_id = args.id is not None
    has_user = args.target_user is not None
    has_remark = args.remark is not None

    if has_id and (has_user or has_remark):
        raise TokenManageError("--id 与 --user/--remark 不能同时指定")
    if not has_id and not (has_user and has_remark):
        raise TokenManageError("请指定 --id <id>，或同时指定 --user <user_name> 与 --remark <remark>")

    if has_id:
        tid = _validate_positive_int("--id", args.id)
        where_sql = f"id = {tid}"
        desc = f"id={tid}"
    else:
        uname = _validate_text_field("--user", args.target_user, 64)
        remark = _validate_text_field("--remark", args.remark, 128)
        where_sql = f"user_name = '{_sql_escape(uname)}' AND remark = '{_sql_escape(remark)}'"
        desc = f"user_name={uname}, remark={remark}"

    existing = backend.query(
        f"SELECT id, LEFT(token_hash, 12), user_name, remark, enabled "
        f"FROM direct_access_tokens WHERE {where_sql} ORDER BY id ASC;"
    )
    if not existing:
        raise TokenManageError(f"未找到匹配的直达令牌记录（{desc}）")

    active_ids = [int(r[0]) for r in existing if len(r) >= 5 and r[4] == "1"]
    if not active_ids:
        out.write(f"目标记录均已处于吊销状态（{desc}，共 {len(existing)} 条）。\n")
        return 0

    sql = (
        f"UPDATE direct_access_tokens SET enabled = 0 WHERE {where_sql} AND enabled = 1;\n"
        "SELECT ROW_COUNT();"
    )
    res_rows = backend.execute_script_and_query(sql)
    affected = int(res_rows[0][0]) if res_rows and res_rows[0] else len(active_ids)
    out.write(
        f"已吊销 {affected} 条直达令牌（{desc}，ids={','.join(str(i) for i in active_ids)}）。\n"
    )
    return 0


def cmd_rotate(args: argparse.Namespace, backend: Any, stream: Any = None, is_tty: bool | None = None) -> int:
    out = stream if stream is not None else sys.stdout
    old_id = _validate_positive_int("--id", args.id)

    rows = backend.query(
        "SELECT id, user_id, user_name, COALESCE(remark, ''), enabled, "
        "       COALESCE(DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s'), 'NULL'), "
        "       CASE WHEN expires_at IS NOT NULL AND expires_at <= NOW() THEN 1 ELSE 0 END "
        f"FROM direct_access_tokens WHERE id = {old_id} LIMIT 1;"
    )
    if not rows or len(rows[0]) < 7:
        raise TokenManageError(f"未找到待轮换的直达令牌记录: id={old_id}")

    _, uid_str, user_name, remark, old_enabled, old_expires_at, old_expired_flag = rows[0][:7]
    user_id = int(uid_str)
    _verify_user_active_by_id(backend, user_id)

    if args.expires_days is not None and args.clear_expiry:
        raise TokenManageError("--expires-days 与 --clear-expiry 不能同时使用")

    if args.expires_days is not None:
        days = _validate_positive_int("--expires-days", args.expires_days, max_value=36500)
        new_expires_sql = f"DATE_ADD(NOW(), INTERVAL {days} DAY)"
    elif args.clear_expiry:
        new_expires_sql = "NULL"
    elif old_expires_at in ("", "NULL"):
        new_expires_sql = "NULL"
    else:
        if old_expired_flag == "1":
            raise TokenManageError(
                f"旧令牌 id={old_id} 已过期（{old_expires_at}），轮换时请显式指定 --expires-days N 或 --clear-expiry"
            )
        new_expires_sql = f"'{_sql_escape(old_expires_at)}'"

    raw_token, token_hash = generate_token_pair()
    escaped_user = _sql_escape(user_name)
    escaped_remark = _sql_escape(remark)

    # 原子事务：先插入新令牌哈希，再吊销旧记录，保证零空窗且异常自动回滚
    sql = (
        "START TRANSACTION;\n"
        "INSERT INTO direct_access_tokens "
        "(token_hash, user_id, user_name, remark, enabled, expires_at) "
        f"VALUES ('{token_hash}', {user_id}, '{escaped_user}', '{escaped_remark}', 1, {new_expires_sql});\n"
        "SET @sfp_new_cd_token_id = LAST_INSERT_ID();\n"
        f"UPDATE direct_access_tokens SET enabled = 0 WHERE id = {old_id};\n"
        "COMMIT;\n"
        "SELECT @sfp_new_cd_token_id, "
        "       COALESCE(DATE_FORMAT(expires_at, '%Y-%m-%d %H:%i:%s'), 'NULL') "
        "FROM direct_access_tokens WHERE id = @sfp_new_cd_token_id;"
    )
    res_rows = backend.execute_script_and_query(sql)
    if not res_rows or not res_rows[0]:
        raise TokenManageError("轮换事务执行后未能读取新建令牌 ID")
    new_id = int(res_rows[0][0])
    new_expires_at = _norm_nullable(res_rows[0][1] if len(res_rows[0]) > 1 else "NULL")

    old_status_note = "已吊销" if old_enabled == "1" else "原已吊销"
    out.write(
        f"已完成零空窗轮换: old_id={old_id}({old_status_note}) -> new_id={new_id} "
        f"user_id={user_id} user_name={user_name} remark={remark or '-'} "
        f"hash_prefix={token_hash[:12]} expires_at={new_expires_at}\n"
    )
    emit_new_token(
        raw_token,
        token_hash,
        print_once=bool(args.print_once),
        out_file=args.out_file,
        is_tty=is_tty,
        stream=out,
    )
    return 0


def _add_db_args(
    parser: argparse.ArgumentParser,
    *,
    include_user_alias: bool,
    suppress_defaults: bool = False,
) -> None:
    d = argparse.SUPPRESS if suppress_defaults else None
    parser.add_argument(
        "--db",
        default=d if suppress_defaults else DEFAULT_DB_CONTAINER,
        help=f"MySQL 容器名（默认 {DEFAULT_DB_CONTAINER}）",
    )
    parser.add_argument(
        "--database",
        default=d if suppress_defaults else DEFAULT_DATABASE,
        help=f"目标数据库名（默认 {DEFAULT_DATABASE}）",
    )
    parser.add_argument(
        "--password",
        default=d,
        help="MySQL 密码；缺省回退 MYSQL_ROOT_PASSWORD / MYSQL_PWD / 容器内部环境变量",
    )
    parser.add_argument(
        "--host",
        default=d,
        help="提供则改用直连模式（不经 docker exec）",
    )
    parser.add_argument(
        "--port",
        type=int,
        default=d if suppress_defaults else DEFAULT_DB_PORT,
        help=f"直连端口（默认 {DEFAULT_DB_PORT}）",
    )
    user_flags = ("--db-user", "--user") if include_user_alias else ("--db-user",)
    parser.add_argument(
        *user_flags,
        dest="db_user",
        default=d if suppress_defaults else DEFAULT_DB_USER,
        help=f"MySQL 连接用户名（默认 {DEFAULT_DB_USER}）",
    )


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Smart Finance Platform 免密直达令牌（direct_access_tokens）运维工具"
    )
    # 顶层支持 --host/--port/--user/--db/--database/--password，不与 create/revoke 的 --user <user_name> 冲突
    _add_db_args(parser, include_user_alias=True, suppress_defaults=False)

    sub = parser.add_subparsers(dest="command", required=True)

    p_list = sub.add_parser("list", help="列出 direct_access_tokens 记录（仅展示 12 位哈希前缀）")
    _add_db_args(p_list, include_user_alias=True, suppress_defaults=True)
    p_list.add_argument("--enabled-only", action="store_true", help="仅显示启用中的记录")
    p_list.add_argument("--json", dest="json_output", action="store_true", help="以 JSON 格式输出")

    p_create = sub.add_parser("create", help="创建 32 字节（64 hex）高熵直达令牌，仅落库 SHA-256 哈希")
    _add_db_args(p_create, include_user_alias=False, suppress_defaults=True)
    p_create.add_argument("--user", dest="target_user", required=True, help="绑定 sys_user.user_name")
    p_create.add_argument("--remark", default=DEFAULT_REMARK, help=f"用途备注（默认 {DEFAULT_REMARK}）")
    p_create.add_argument("--expires-days", type=int, default=None, help="可选过期天数（缺省永不过期）")
    p_create.add_argument("--print-once", action="store_true", help="显式一次性打印明文令牌（非交互终端默认掩码）")
    p_create.add_argument("--out-file", default=None, help="将明文令牌写入指定 0600 文件（stdout 默认输出掩码）")

    p_revoke = sub.add_parser("revoke", help="吊销指定直达令牌（置 enabled=0）")
    _add_db_args(p_revoke, include_user_alias=False, suppress_defaults=True)
    p_revoke.add_argument("--id", type=int, default=None, help="按主键 ID 吊销")
    p_revoke.add_argument("--user", dest="target_user", default=None, help="按 user_name 吊销（需与 --remark 同用）")
    p_revoke.add_argument("--remark", default=None, help="按 remark 吊销（需与 --user 同用）")

    p_rotate = sub.add_parser("rotate", help="原子事务零空窗轮换：先建同用户同备注新哈希，再吊销旧记录")
    _add_db_args(p_rotate, include_user_alias=True, suppress_defaults=True)
    p_rotate.add_argument("--id", type=int, required=True, help="待轮换的旧令牌 ID")
    p_rotate.add_argument("--expires-days", type=int, default=None, help="重设新令牌过期天数（缺省继承旧值）")
    p_rotate.add_argument("--clear-expiry", action="store_true", help="将新令牌设为永不过期（expires_at=NULL）")
    p_rotate.add_argument("--print-once", action="store_true", help="显式一次性打印新明文令牌")
    p_rotate.add_argument("--out-file", default=None, help="将新明文令牌写入指定 0600 文件")

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        backend = make_backend(args)
        if args.command == "list":
            return cmd_list(args, backend)
        if args.command == "create":
            return cmd_create(args, backend)
        if args.command == "revoke":
            return cmd_revoke(args, backend)
        if args.command == "rotate":
            return cmd_rotate(args, backend)
        parser.error(f"未知子命令: {args.command}")
        return 2
    except TokenManageError as exc:
        sys.stderr.write(f"ERROR: {exc}\n")
        return 1


if __name__ == "__main__":
    sys.exit(main())
