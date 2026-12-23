#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Smart Finance Platform 动态主备轮换工具（Oracle lustone + 三机 Instabox v6/v7/v8）。

职责：
  1. 无 SSH HTTP 探活各计算节点（:19099/health 与 /readyz），实时掌握集群可用状态；
  2. 支持自动故障切换（check）与计划内手工无损切换（switch --target <node>）；
  3. 原子重写 Nginx upstream 配置并执行 nginx -t 校检，校验失败自动回滚原配置；
  4. 原子更新 /var/run/sfp_leader 供 sfp-healthcheck.sh 无 SSH 读取当前主节点；
  5. 内置可选运维告警（读取 /etc/sfp-alert.env）：
     - Bark：当 BARK_SERVER_URL 与 BARK_DEVICE_KEY 均非空时发送
       POST <server>/push（level="timeSensitive", group="SFP-运维告警"），为空静默跳过；
     - 飞书：当 FEISHU_WEBHOOK_URL 非空时同步推送（支持可选签名密钥），为空静默跳过。

安全约束：
  - 仅依赖 Python 3 标准库，严禁在脚本中硬编码任何真实 IP、密码、Token 或 Webhook；
  - 所有凭据仅从 /etc/sfp-alert.env（chmod 600）与外部 JSON 配置加载，日志严禁回显密钥明文。
"""
from __future__ import annotations

import argparse
import base64
import fcntl
import hashlib
import hmac
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

DEFAULT_CONFIG_PATH = "/etc/sfp-rotate/config.json"
DEFAULT_ALERT_ENV_PATH = "/etc/sfp-alert.env"
DEFAULT_BARK_GROUP = "SFP-运维告警"
DEFAULT_BARK_LEVEL = "timeSensitive"


def _is_placeholder(val: str) -> bool:
    v = (val or "").strip()
    if not v:
        return True
    return ("<" in v and ">" in v) or "CHANGE_ME" in v.upper()


def load_alert_env(env_path: str | Path = DEFAULT_ALERT_ENV_PATH) -> dict[str, str]:
    """从 /etc/sfp-alert.env 解析 KEY=VALUE（已存在的进程环境变量优先）。"""
    parsed: dict[str, str] = {}
    path = Path(env_path)
    if path.is_file():
        for raw_line in path.read_text(encoding="utf-8", errors="ignore").splitlines():
            line = raw_line.strip()
            if not line or line.startswith("#"):
                continue
            if line.startswith("export "):
                line = line[len("export ") :].strip()
            if "=" not in line:
                continue
            key, val = line.split("=", 1)
            key = key.strip()
            val = val.strip()
            if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
                val = val[1:-1]
            if key:
                parsed[key] = val

    # 允许通过进程环境变量覆盖，便于单元测试与临时演练
    merged = dict(parsed)
    for key in (
        "BARK_SERVER_URL",
        "BARK_DEVICE_KEY",
        "BARK_GROUP",
        "BARK_LEVEL",
        "FEISHU_WEBHOOK_URL",
        "FEISHU_WEBHOOK_SECRET",
    ):
        env_val = os.environ.get(key)
        if env_val is not None and env_val != "":
            merged[key] = env_val
    return merged


def send_bark_alert(
    title: str,
    body: str,
    *,
    env: dict[str, str] | None = None,
    env_path: str | Path = DEFAULT_ALERT_ENV_PATH,
    level: str = DEFAULT_BARK_LEVEL,
    group: str = DEFAULT_BARK_GROUP,
    timeout: int = 8,
) -> bool:
    """发送可选 Bark 告警：BARK_SERVER_URL 与 BARK_DEVICE_KEY 均非空时推送，为空静默跳过。"""
    cfg = env if env is not None else load_alert_env(env_path)
    server_url = (cfg.get("BARK_SERVER_URL") or "").strip().rstrip("/")
    device_key = (cfg.get("BARK_DEVICE_KEY") or "").strip()
    if _is_placeholder(server_url) or _is_placeholder(device_key):
        return False

    eff_level = (cfg.get("BARK_LEVEL") or level or DEFAULT_BARK_LEVEL).strip()
    eff_group = (cfg.get("BARK_GROUP") or group or DEFAULT_BARK_GROUP).strip()
    endpoint = f"{server_url}/push"
    payload = {
        "device_key": device_key,
        "title": title,
        "body": body,
        "level": eff_level,
        "group": eff_group,
    }
    req = urllib.request.Request(
        endpoint,
        data=json.dumps(payload, ensure_ascii=False).encode("utf-8"),
        headers={"Content-Type": "application/json; charset=utf-8"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return 200 <= getattr(resp, "status", 200) < 300
    except Exception as exc:  # noqa: BLE001 —— 告警失败绝不阻断轮换主流程
        print(f"WARN: Bark 运维告警推送失败: {type(exc).__name__}", file=sys.stderr)
        return False


def send_feishu_alert(
    title: str,
    body: str,
    *,
    env: dict[str, str] | None = None,
    env_path: str | Path = DEFAULT_ALERT_ENV_PATH,
    timeout: int = 8,
) -> bool:
    """发送可选飞书自定义机器人告警；FEISHU_WEBHOOK_URL 为空或占位符时静默跳过。"""
    cfg = env if env is not None else load_alert_env(env_path)
    webhook = (cfg.get("FEISHU_WEBHOOK_URL") or "").strip()
    if _is_placeholder(webhook):
        return False

    secret = (cfg.get("FEISHU_WEBHOOK_SECRET") or "").strip()
    payload: dict[str, Any] = {
        "msg_type": "text",
        "content": {"text": f"[{title}]\n{body}"},
    }
    if secret and not _is_placeholder(secret):
        ts = str(int(time.time()))
        sign_str = f"{ts}\n{secret}".encode("utf-8")
        sig = base64.b64encode(hmac.new(sign_str, b"", digestmod=hashlib.sha256).digest()).decode("ascii")
        payload["timestamp"] = ts
        payload["sign"] = sig

    req = urllib.request.Request(
        webhook,
        data=json.dumps(payload, ensure_ascii=False).encode("utf-8"),
        headers={"Content-Type": "application/json; charset=utf-8"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return 200 <= getattr(resp, "status", 200) < 300
    except Exception as exc:  # noqa: BLE001
        print(f"WARN: 飞书运维告警推送失败: {type(exc).__name__}", file=sys.stderr)
        return False


def notify_ops(config: dict[str, Any], title: str, body: str) -> dict[str, bool]:
    """同时触发已启用的 Bark 与飞书告警通道，未配置项静默跳过。"""
    alert_cfg = config.get("alert") or {}
    env_path = alert_cfg.get("env_file") or DEFAULT_ALERT_ENV_PATH
    timeout = int(alert_cfg.get("timeout_sec") or 8)
    bark_group = str(alert_cfg.get("bark_group") or DEFAULT_BARK_GROUP)
    bark_level = str(alert_cfg.get("bark_level") or DEFAULT_BARK_LEVEL)
    env = load_alert_env(env_path)
    return {
        "bark": send_bark_alert(
            title,
            body,
            env=env,
            level=bark_level,
            group=bark_group,
            timeout=timeout,
        ),
        "feishu": send_feishu_alert(title, body, env=env, timeout=timeout),
    }


def load_config(path: str | Path) -> dict[str, Any]:
    cfg_path = Path(path)
    if not cfg_path.is_file():
        raise FileNotFoundError(f"未找到轮换配置文件: {cfg_path}")
    data = json.loads(cfg_path.read_text(encoding="utf-8"))
    if not isinstance(data.get("nodes"), list) or not data["nodes"]:
        raise ValueError("配置文件缺少有效的 nodes 列表")
    return data


def probe_http(url: str, timeout: int = 5) -> tuple[bool, str]:
    req = urllib.request.Request(url, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            code = getattr(resp, "status", 200)
            if 200 <= code < 300:
                return True, f"HTTP {code}"
            return False, f"HTTP {code}"
    except urllib.error.HTTPError as exc:
        return False, f"HTTP {exc.code}"
    except Exception as exc:  # noqa: BLE001
        return False, type(exc).__name__


def probe_node(node: dict[str, Any], rotation_cfg: dict[str, Any]) -> tuple[bool, str]:
    ip = str(node.get("tailscale_ip") or "").strip()
    if _is_placeholder(ip):
        return False, "未配置有效节点 IP"
    backend_port = int(node.get("backend_port") or 19099)
    health_path = str(rotation_cfg.get("health_path") or "/health")
    ready_path = str(rotation_cfg.get("ready_path") or "/readyz")
    timeout = int(rotation_cfg.get("probe_timeout_sec") or 5)
    retries = max(1, int(rotation_cfg.get("probe_retries") or 3))
    interval = max(0, int(rotation_cfg.get("probe_retry_interval_sec") or 2))

    last_detail = "unknown"
    for attempt in range(1, retries + 1):
        ok_h, msg_h = probe_http(f"http://{ip}:{backend_port}{health_path}", timeout=timeout)
        ok_r, msg_r = probe_http(f"http://{ip}:{backend_port}{ready_path}", timeout=timeout)
        if ok_h and ok_r:
            return True, f"health={msg_h}, readyz={msg_r}"
        last_detail = f"health={msg_h}, readyz={msg_r}"
        if attempt < retries and interval > 0:
            time.sleep(interval)
    return False, last_detail


def read_current_leader(config: dict[str, Any]) -> str:
    leader_file = Path((config.get("oracle") or {}).get("leader_file") or "/var/run/sfp_leader")
    if not leader_file.is_file():
        return ""
    first = leader_file.read_text(encoding="utf-8", errors="ignore").strip().splitlines()
    if not first:
        return ""
    return first[0].strip().split()[0]


def atomic_write_text(path: Path, content: str, mode: int = 0o644) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(f".{path.name}.tmp.{os.getpid()}")
    tmp.write_text(content, encoding="utf-8")
    os.chmod(tmp, mode)
    os.replace(tmp, path)


def render_nginx_upstream(node: dict[str, Any]) -> str:
    ip = str(node["tailscale_ip"]).strip()
    frontend_port = int(node.get("frontend_port") or 12580)
    backend_port = int(node.get("backend_port") or 19099)
    ts = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    return (
        f"# Auto-generated by sfp-rotate at {ts} (active={node['name']})\n"
        f"upstream sfp_frontend_active {{\n"
        f"    server {ip}:{frontend_port} max_fails=3 fail_timeout=15s;\n"
        f"    keepalive 16;\n"
        f"}}\n\n"
        f"upstream sfp_backend_active {{\n"
        f"    server {ip}:{backend_port} max_fails=3 fail_timeout=15s;\n"
        f"    keepalive 16;\n"
        f"}}\n"
    )


def apply_switch(
    config: dict[str, Any],
    target: dict[str, Any],
    *,
    reason: str,
    dry_run: bool = False,
) -> None:
    oracle = config.get("oracle") or {}
    rotation_cfg = config.get("rotation") or {}
    upstream_conf = Path(oracle.get("nginx_upstream_conf") or "/etc/nginx/conf.d/sfp-upstream.conf")
    leader_file = Path(oracle.get("leader_file") or "/var/run/sfp_leader")
    state_file = Path(rotation_cfg.get("state_file") or "/var/lib/sfp-rotate/state.json")

    prev_leader = read_current_leader(config)
    rendered = render_nginx_upstream(target)

    if dry_run:
        print(f"[DRY-RUN] 切换主节点: {prev_leader or '<none>'} -> {target['name']} ({reason})")
        print(f"[DRY-RUN] 目标 upstream 配置 ({upstream_conf}):\n{rendered}")
        return

    backup_content = upstream_conf.read_text(encoding="utf-8") if upstream_conf.is_file() else None
    try:
        atomic_write_text(upstream_conf, rendered, mode=0o644)
        test_cmd = rotation_cfg.get("nginx_test_cmd") or ["nginx", "-t"]
        reload_cmd = rotation_cfg.get("nginx_reload_cmd") or ["systemctl", "reload", "nginx"]
        subprocess.run(test_cmd, check=True, capture_output=True, text=True)
        subprocess.run(reload_cmd, check=True, capture_output=True, text=True)
    except Exception as exc:
        if backup_content is not None:
            atomic_write_text(upstream_conf, backup_content, mode=0o644)
        notify_ops(
            config,
            "SFP 主备切换失败并已回滚",
            f"目标节点: {target['name']}\n原主节点: {prev_leader or 'unknown'}\n原因: {reason}\n错误: {exc}",
        )
        raise

    atomic_write_text(leader_file, f"{target['name']} {target['tailscale_ip']}\n", mode=0o644)
    state_payload = {
        "active_node": target["name"],
        "previous_node": prev_leader,
        "reason": reason,
        "switched_at_utc": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    }
    atomic_write_text(state_file, json.dumps(state_payload, ensure_ascii=False, indent=2) + "\n", mode=0o644)
    notify_ops(
        config,
        f"SFP 主节点已切换至 {target['name']}",
        f"原主节点: {prev_leader or 'none'}\n新主节点: {target['name']}\n触发原因: {reason}\n时间(UTC): {state_payload['switched_at_utc']}",
    )


def acquire_process_lock(lock_path: Path):
    lock_path.parent.mkdir(parents=True, exist_ok=True)
    fp = lock_path.open("w", encoding="utf-8")
    try:
        fcntl.flock(fp.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError as exc:
        fp.close()
        raise RuntimeError(f"已有另一个 sfp-rotate 实例正在运行 ({lock_path})") from exc
    return fp


def cmd_status(config: dict[str, Any]) -> int:
    current = read_current_leader(config)
    rotation_cfg = config.get("rotation") or {}
    print(f"当前 sfp_leader: {current or '<未设置>'}")
    all_failed = True
    for node in sorted(config["nodes"], key=lambda item: int(item.get("priority", 999))):
        ok, detail = probe_node(node, rotation_cfg)
        if ok:
            all_failed = False
        mark = "*" if node["name"] == current else " "
        state = "HEALTHY" if ok else "UNHEALTHY"
        print(f"  {mark} {node['name']:<6} priority={node.get('priority', 999):<3} state={state:<9} ({detail})")
    return 0 if not all_failed else 1


def cmd_check(config: dict[str, Any], dry_run: bool) -> int:
    rotation_cfg = config.get("rotation") or {}
    nodes = sorted(config["nodes"], key=lambda item: int(item.get("priority", 999)))
    by_name = {n["name"]: n for n in nodes}
    current_name = read_current_leader(config)

    if current_name in by_name:
        ok, detail = probe_node(by_name[current_name], rotation_cfg)
        if ok:
            print(f"OK: 主节点 {current_name} 健康 ({detail})")
            return 0
        print(f"WARN: 当前主节点 {current_name} 探活失败 ({detail})，开始寻找健康备节点...", file=sys.stderr)
    else:
        print("WARN: sfp_leader 缺失或指向未知节点，开始选择健康主节点...", file=sys.stderr)

    for candidate in nodes:
        if candidate["name"] == current_name:
            continue
        ok, detail = probe_node(candidate, rotation_cfg)
        if ok:
            apply_switch(
                config,
                candidate,
                reason=f"主节点 {current_name or 'none'} 不可达，自动故障切换",
                dry_run=dry_run,
            )
            print(f"OK: 已自动切换至健康节点 {candidate['name']} ({detail})")
            return 0

    notify_ops(
        config,
        "SFP 集群无可用计算节点（紧急）",
        f"当前主节点 {current_name or 'none'} 异常，且所有候选节点 ({', '.join(n['name'] for n in nodes)}) 探活均失败，请立即介入排查！",
    )
    print("ERROR: 所有候选节点均不可达，无法完成自动切换", file=sys.stderr)
    return 2


def cmd_switch(config: dict[str, Any], target_name: str, force: bool, dry_run: bool) -> int:
    rotation_cfg = config.get("rotation") or {}
    matches = [n for n in config["nodes"] if n["name"] == target_name]
    if not matches:
        print(f"ERROR: 未知目标节点 {target_name}", file=sys.stderr)
        return 1
    target = matches[0]
    ok, detail = probe_node(target, rotation_cfg)
    if not ok and not force:
        print(f"ERROR: 目标节点 {target_name} 未通过健康检查 ({detail})；如需强制切换请加 --force", file=sys.stderr)
        return 1
    apply_switch(config, target, reason="人工计划内切换", dry_run=dry_run)
    print(f"OK: 已切换主节点至 {target_name}")
    return 0


def cmd_test_alert(config: dict[str, Any]) -> int:
    res = notify_ops(
        config,
        "SFP 运维告警通道自检",
        f"集群: {config.get('cluster_name', 'sfp-prod')}\n时间(UTC): {datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')}\n状态: 测试推送",
    )
    print(f"告警自检完成: bark={'sent' if res['bark'] else 'skipped/failed'}, feishu={'sent' if res['feishu'] else 'skipped/failed'}")
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="Smart Finance Platform 动态主备轮换工具")
    parser.add_argument("--config", default=DEFAULT_CONFIG_PATH, help="轮换 JSON 配置文件路径")
    sub = parser.add_subparsers(dest="command", required=True)

    sub.add_parser("status", help="查看当前 sfp_leader 与全部节点探活状态")

    p_check = sub.add_parser("check", help="检查当前主节点，异常时自动切换到最高优先级健康备节点")
    p_check.add_argument("--dry-run", action="store_true", help="仅预演，不修改 Nginx 配置或 sfp_leader")

    p_switch = sub.add_parser("switch", help="手工无损切换至指定目标节点")
    p_switch.add_argument("--target", required=True, help="目标节点名（如 v6/v7/v8）")
    p_switch.add_argument("--force", action="store_true", help="跳过目标节点健康检查强制切换")
    p_switch.add_argument("--dry-run", action="store_true", help="仅预演，不修改 Nginx 配置或 sfp_leader")

    sub.add_parser("test-alert", help="验证 /etc/sfp-alert.env 中的 Bark 与飞书运维告警通道")
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    config = load_config(args.config)
    if args.command == "status":
        return cmd_status(config)
    if args.command == "test-alert":
        return cmd_test_alert(config)

    lock_file = Path((config.get("rotation") or {}).get("lock_file") or "/var/lock/sfp-rotate.lock")
    lock_fp = None
    if not getattr(args, "dry_run", False):
        lock_fp = acquire_process_lock(lock_file)
    try:
        if args.command == "check":
            return cmd_check(config, dry_run=bool(args.dry_run))
        return cmd_switch(config, target_name=args.target, force=bool(args.force), dry_run=bool(args.dry_run))
    finally:
        if lock_fp is not None:
            try:
                fcntl.flock(lock_fp.fileno(), fcntl.LOCK_UN)
                lock_fp.close()
            except OSError:
                pass


if __name__ == "__main__":
    raise SystemExit(main())
