#!/usr/bin/env python3
"""仓库架构与契约静态门禁。

将原本分散在非结构化文档中的可执行约束固化为 CI/本地检查：
1. QuoteContext 单例约束（禁止 quote_pool.go 以外调用 quote.NewFromCfg）
2. jobspec.JobGroups <-> sfp-scheduler catalog <-> 三大 Go Worker 原生任务注册一致
3. SQL 迁移命名、BASELINE_FILES 与 compose initdb 同步、DELIMITER 与占位符检查
4. Docker Compose 与 Nginx 路由顺序、Redis noeviction、SCHEDULER_TZ、无已删 Python/Influx 服务
5. Go 代码禁用已废弃 paper flag、Python 脚本不引用已删后端、嵌入式产品指南完整性
6. 活跃文档相对链接与过时引用防腐烂检查（可用 --skip-docs 跳过）
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path
from typing import Iterable

GUIDE_MODULES = ("ai", "analysis", "market", "quant", "sentiment", "trade")
LEGACY_DELIMITER_SQL_ALLOWLIST = frozenset({
    "platform-optimization-202611.sql",
    "prune-procedure-expand.sql",
})
LEGACY_PLACEHOLDER_SQL_EXCLUDES = frozenset({
    "ruoyi-fastapi-pg.sql",
    "fix-20261122-db-least-privilege.sql",
})
LEGACY_DDL_SQL_EXEMPTIONS = frozenset({
    "ruoyi-fastapi.sql",
    "ruoyi-fastapi-pg.sql",
    "fix-20261122-db-least-privilege.sql",
})
BANNED_COMPOSE_SERVICES = (
    "sentiment-influxdb",
    "sentiment-data",
    "sentiment-trade",
    "sentiment-backend",
    "sentiment-jobs",
    "sentiment-intel",
)
BANNED_GO_TOKENS = (
    "LONGPORT_PAPERTRADING",
    "require_paper",
    "longport_trading_enabled",
)
BANNED_DOC_REFS = (
    "ruoyi-fastapi-backend",
    "apps/frontend/web-portal",
    "sentiment-influxdb",
    "docker-compose.sentiment.scheduler-python.yml",
    "docker-compose.sentiment.intel-python-fallback.yml",
    "scripts/up_slim_influx_phase.sh",
    "scripts/backfill_heat_top50_last.py",
    "scripts/seed_real_klines.py",
    "scripts/sync_klines_slow.py",
    "scripts/sync_market_listings.py",
)

QUEUE_CONST_TO_NAME = {
    "QueueMarket": "market",
    "QueueQuant": "quant",
    "QueueLLM": "llm",
}


def _strip_go_comments(text: str) -> str:
    """移除 Go 单行与块级注释，避免注释中的示例文本误报。"""
    text = re.sub(r"/\*.*?\*/", "", text, flags=re.S)
    text = re.sub(r"//.*", "", text)
    return text


def _iter_go_files(root: Path, include_tests: bool = False) -> Iterable[Path]:
    """遍历 services/ 与 workers/ 下的 Go 源文件。"""
    for base_name in ("services", "workers"):
        base = root / base_name
        if not base.exists():
            continue
        for p in sorted(base.rglob("*.go")):
            if "vendor" in p.parts:
                continue
            if not include_tests and p.name.endswith("_test.go"):
                continue
            yield p


def _extract_braced_block(text: str, anchor_pattern: str) -> str | None:
    """从匹配 anchor_pattern 的位置起提取完整 {...} 代码块。"""
    m = re.search(anchor_pattern, text)
    if not m:
        return None
    brace_start = text.find("{", m.end() - 1)
    if brace_start < 0:
        return None
    depth = 0
    for i in range(brace_start, len(text)):
        ch = text[i]
        if ch == "{":
            depth += 1
        elif ch == "}":
            depth -= 1
            if depth == 0:
                return text[brace_start + 1 : i]
    return None


def check_quote_context_singleton(root: Path) -> list[str]:
    """确保 quote.NewFromCfg 仅在 services/trade-exec/quote_pool.go 中调用。"""
    errors: list[str] = []
    allowed = (root / "services/trade-exec/quote_pool.go").resolve()
    for p in _iter_go_files(root, include_tests=False):
        if p.resolve() == allowed:
            continue
        cleaned = _strip_go_comments(p.read_text(encoding="utf-8", errors="ignore"))
        if re.search(r"\bquote\.NewFromCfg\s*\(", cleaned):
            rel = p.relative_to(root).as_posix()
            errors.append(f"[quote-singleton] {rel} 违规调用 quote.NewFromCfg（必须复用 trade-exec 共享 QuoteContext 池）")
    return errors


def _parse_native_jobs(path: Path) -> set[str]:
    """解析 worker handler.go 中 nativeJobs map 注册的任务名集合。"""
    cleaned = _strip_go_comments(path.read_text(encoding="utf-8"))
    block = _extract_braced_block(cleaned, r"\bvar\s+nativeJobs\s*=\s*map\[string\]bool\s*\{")
    if block is None:
        raise ValueError(f"未找到 nativeJobs map: {path}")
    return set(re.findall(r'"([a-z0-9_]+)"\s*:\s*true', block))


def check_jobspec_alignment(root: Path) -> list[str]:
    """校验 jobspec.JobGroups、scheduler catalog 与三个 Go worker 原生注册表双向一致。"""
    errors: list[str] = []
    jobspec_path = root / "services/sfpshared/jobspec/jobspec.go"
    catalog_path = root / "services/sfp-scheduler/internal/jobs/catalog.go"
    worker_paths = {
        "market": root / "workers/market-worker/internal/handler/handler.go",
        "quant": root / "workers/quant-worker/internal/handler/handler.go",
        "llm": root / "workers/notify-worker/internal/handler/handler.go",
    }

    for p in [jobspec_path, catalog_path, *worker_paths.values()]:
        if not p.exists():
            errors.append(f"[jobspec] 缺少必需文件: {p.relative_to(root).as_posix()}")
    if errors:
        return errors

    jobspec_clean = _strip_go_comments(jobspec_path.read_text(encoding="utf-8"))
    block = _extract_braced_block(jobspec_clean, r"\bvar\s+JobGroups\s*=\s*map\[string\]QueueName\s*\{")
    if block is None:
        return ["[jobspec] 无法解析 services/sfpshared/jobspec/jobspec.go 中的 JobGroups"]

    job_groups: dict[str, str] = {}
    for jt, qconst in re.findall(r'"([a-z0-9_]+)"\s*:\s*(QueueMarket|QueueQuant|QueueLLM)', block):
        job_groups[jt] = QUEUE_CONST_TO_NAME[qconst]
    if not job_groups:
        return ["[jobspec] JobGroups 解析结果为空"]

    # 1. 校验 catalog.go 中显式返回的所有 JobType 均在 JobGroups 中
    catalog_clean = _strip_go_comments(catalog_path.read_text(encoding="utf-8"))
    for jt in sorted(set(re.findall(r'JobType\s*:\s*"([a-z0-9_]+)"', catalog_clean))):
        if jt not in job_groups:
            errors.append(f"[jobspec] sfp-scheduler catalog 返回了未在 jobspec.JobGroups 登记的 JobType: {jt}")

    # 2. 校验三个 worker 的 nativeJobs 与 JobGroups 按队列严格一一对应
    worker_jobs: dict[str, set[str]] = {}
    for qname, wpath in worker_paths.items():
        try:
            worker_jobs[qname] = _parse_native_jobs(wpath)
        except ValueError as exc:
            errors.append(f"[jobspec] {exc}")
            return errors

    for qname, jset in worker_jobs.items():
        expected = {jt for jt, q in job_groups.items() if q == qname}
        missing = sorted(expected - jset)
        extra = sorted(jset - expected)
        if missing:
            errors.append(f"[jobspec] {qname}-worker 缺少 jobspec 已登记任务: {', '.join(missing)}")
        if extra:
            errors.append(f"[jobspec] {qname}-worker 注册了不属于队列 {qname} 的任务: {', '.join(extra)}")

    return errors


def check_sql_migrations(root: Path) -> list[str]:
    """校验 sql/*.sql 命名、BASELINE_FILES 与 compose 同步、禁用 DELIMITER/占位符。"""
    errors: list[str] = []
    sql_dir = root / "sql"
    migrate_py = root / "scripts/sql_migrate.py"
    compose_yml = root / "docker-compose.sentiment.yml"

    if not sql_dir.is_dir():
        return ["[sql] 缺少 sql/ 目录"]

    name_re = re.compile(r"^[a-z0-9][a-z0-9-]*\.sql$")
    sql_files = sorted(sql_dir.glob("*.sql"))
    for p in sql_files:
        if not name_re.match(p.name):
            errors.append(f"[sql] 文件名不符合小写 kebab-case 规范: sql/{p.name}")
        content = p.read_text(encoding="utf-8", errors="ignore")
        if p.name not in LEGACY_DELIMITER_SQL_ALLOWLIST and re.search(r"(?im)^\s*DELIMITER\b", content):
            errors.append(f"[sql] 新增/非豁免脚本禁止使用 DELIMITER 存储过程指令: sql/{p.name}")
        if p.name not in LEGACY_PLACEHOLDER_SQL_EXCLUDES and "<CHANGE_ME" in content:
            errors.append(f"[sql] 自动迁移脚本禁止包含 <CHANGE_ME 占位符: sql/{p.name}")
        if p.name not in LEGACY_DDL_SQL_EXEMPTIONS and re.search(r"(?i)\bCREATE\s+TABLE\b", content):
            if re.search(r"(?i)\bCREATE\s+TABLE\s+(?!IF\s+NOT\s+EXISTS\b)", content):
                errors.append(f"[sql] 新增/非豁免 CREATE TABLE 必须使用 IF NOT EXISTS: sql/{p.name}")
            if "ENGINE=InnoDB" not in content and "engine=InnoDB" not in content.replace(" ", ""):
                errors.append(f"[sql] 新增 CREATE TABLE 必须显式指定 ENGINE=InnoDB: sql/{p.name}")
            if "utf8mb4" not in content.lower():
                errors.append(f"[sql] 新增 CREATE TABLE 必须显式指定 utf8mb4 字符集: sql/{p.name}")
        for dup_clause in re.findall(r"(?is)ON\s+DUPLICATE\s+KEY\s+UPDATE\b([^;]*)", content):
            if re.search(r"(?i)\bcreate_time\s*=", dup_clause):
                errors.append(f"[sql] ON DUPLICATE KEY UPDATE 禁止重写 create_time: sql/{p.name}")

    if migrate_py.exists() and compose_yml.exists():
        m_text = migrate_py.read_text(encoding="utf-8")
        m_block = re.search(r"BASELINE_FILES\s*=\s*\((.*?)\)", m_text, flags=re.S)
        c_text = compose_yml.read_text(encoding="utf-8")
        compose_baselines = set(re.findall(r"\./sql/([A-Za-z0-9_.-]+\.sql):/docker-entrypoint-initdb\.d/", c_text))
        if not m_block:
            errors.append("[sql] scripts/sql_migrate.py 缺少 BASELINE_FILES 定义")
        else:
            py_baselines = set(re.findall(r'"([A-Za-z0-9_.-]+\.sql)"', m_block.group(1)))
            only_py = sorted(py_baselines - compose_baselines)
            only_compose = sorted(compose_baselines - py_baselines)
            if only_py:
                errors.append(f"[sql] sql_migrate.py BASELINE_FILES 多出未在 compose initdb 挂载的文件: {', '.join(only_py)}")
            if only_compose:
                errors.append(f"[sql] compose initdb 多出未在 BASELINE_FILES 登记的文件: {', '.join(only_compose)}")
    return errors


def check_compose_and_nginx_invariants(root: Path) -> list[str]:
    """校验 Compose 无已下线 Python/Influx 服务、Redis noeviction、SCHEDULER_TZ 与 Nginx 路由优先级。"""
    errors: list[str] = []

    for fname in ("docker-compose.sentiment.yml", "docker-compose.sentiment.slim.yml"):
        p = root / fname
        if not p.exists():
            errors.append(f"[compose] 缺少编排文件: {fname}")
            continue
        text = p.read_text(encoding="utf-8")
        for svc in BANNED_COMPOSE_SERVICES:
            if re.search(rf"(?m)^  {re.escape(svc)}:\s*$", text):
                errors.append(f"[compose] {fname} 禁止恢复已下线服务 {svc}")
        if re.search(r"\bINFLUX_(URL|TOKEN|ORG|BUCKET)\b", text):
            errors.append(f"[compose] {fname} 禁止残留 INFLUX_* 环境变量")
        if "maxmemory-policy noeviction" not in text:
            errors.append(f"[compose] {fname} 中 ruoyi-redis 必须配置 maxmemory-policy noeviction")

    base_compose = root / "docker-compose.sentiment.yml"
    if base_compose.exists() and "SCHEDULER_TZ" not in base_compose.read_text(encoding="utf-8"):
        errors.append("[compose] docker-compose.sentiment.yml 中 sfp-scheduler 必须显式配置 SCHEDULER_TZ")

    for nginx_rel in (
        "ruoyi-fastapi-frontend/bin/nginx.dockersentiment.conf",
        "ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf",
    ):
        np = root / nginx_rel
        if not np.exists():
            errors.append(f"[nginx] 缺少配置: {nginx_rel}")
            continue
        ntext = np.read_text(encoding="utf-8")
        if re.search(r"proxy_pass\s+http://sentiment-(backend|data|trade|intel)[:/]", ntext):
            errors.append(f"[nginx] {nginx_rel} 存在已删除的 Python upstream proxy_pass")
        for prefix in ("/docker-api", "/prod-api"):
            specific = f"location {prefix}/trade/auto/run"
            general = f"location {prefix}/trade/"
            pos_spec = ntext.find(specific)
            pos_gen = ntext.find(general)
            if pos_spec < 0 or pos_gen < 0:
                errors.append(f"[nginx] {nginx_rel} 缺少 {specific} 或 {general}")
            elif pos_spec > pos_gen:
                errors.append(f"[nginx] {nginx_rel} 中 {specific} 必须排在 {general} 之前以防长超时被覆盖")

    return errors


def check_banned_legacy_refs(root: Path) -> list[str]:
    """检查 Go 代码禁用旧 paper 开关、Python 脚本无已删后端导入、嵌入式指南完整。"""
    errors: list[str] = []
    allowed_paper_detector = (root / "services/trade-exec/paper.go").resolve()

    for p in _iter_go_files(root, include_tests=False):
        if p.resolve() == allowed_paper_detector:
            continue
        cleaned = _strip_go_comments(p.read_text(encoding="utf-8", errors="ignore"))
        for tok in BANNED_GO_TOKENS:
            if tok in cleaned:
                rel = p.relative_to(root).as_posix()
                errors.append(f"[legacy] {rel} 禁止引用已废弃参数/变量 {tok}")

    scripts_dir = root / "scripts"
    if scripts_dir.is_dir():
        for py in sorted(scripts_dir.glob("*.py")):
            if py.name in {"repo_guard.py", "test_repo_guard.py"}:
                continue
            text = py.read_text(encoding="utf-8", errors="ignore")
            if "ruoyi-fastapi-backend" in text or re.search(r"^\s*(from|import)\s+module_", text, flags=re.M):
                errors.append(f"[legacy] scripts/{py.name} 引用了已删除的 ruoyi-fastapi-backend/module_*")

    guides_dir = root / "services/sfp-backend/internal/guides/resources"
    for mod in GUIDE_MODULES:
        gp = guides_dir / f"{mod}.md"
        if not gp.is_file() or gp.stat().st_size == 0:
            errors.append(f"[guides] 缺少嵌入式用户指南资源: services/sfp-backend/internal/guides/resources/{mod}.md")

    return errors


def _iter_active_markdown_files(root: Path) -> Iterable[Path]:
    """遍历仓库中参与防腐烂校验的活跃 Markdown 文档（排除归档、CHANGELOG 与产品内嵌指南）。"""
    ignore_dirs = {"node_modules", ".git", "dist", ".next", "__pycache__", "vendor"}
    for p in sorted(root.rglob("*.md")):
        if any(part in ignore_dirs for part in p.parts):
            continue
        rel = p.relative_to(root).as_posix()
        if rel == "CHANGELOG.md":
            continue
        if rel.startswith("docs/archive/"):
            continue
        if rel.startswith("services/sfp-backend/internal/guides/resources/"):
            continue
        yield p


def check_docs_hygiene(root: Path) -> list[str]:
    """检查活跃 Markdown 文档的相对链接有效性及无已删除服务/路径死引用。"""
    errors: list[str] = []
    link_re = re.compile(r"!?\[[^\]]*\]\(([^)]+)\)")

    for md in _iter_active_markdown_files(root):
        rel = md.relative_to(root).as_posix()
        raw = md.read_text(encoding="utf-8", errors="ignore")

        for ref in BANNED_DOC_REFS:
            if ref in raw:
                errors.append(f"[docs] {rel} 包含已删除/失效引用: {ref}")

        # 去掉 fenced code block 后校验相对链接
        stripped = re.sub(r"```.*?```", "", raw, flags=re.S)
        for target in link_re.findall(stripped):
            target = target.strip()
            if not target or target.startswith(("http://", "https://", "mailto:", "#")):
                continue
            path_part = target.split("#", 1)[0].split("?", 1)[0].strip()
            if not path_part:
                continue
            resolved = (md.parent / path_part).resolve()
            if not resolved.exists():
                errors.append(f"[docs] {rel} 存在断链: ({target})")

    return errors


def check_go_anti_patterns(root: Path) -> list[str]:
    """拦截消融评估中反复出现的 Go 编码反模式（空操作自赋值、LimitReader+MaxBytesError 死代码）。"""
    errors: list[str] = []
    noop_re = re.compile(r"\bif\s+([A-Za-z_][A-Za-z0-9_]*)\s*==\s*0\s*\{\s*\1\s*=\s*0\s*\}")

    for p in _iter_go_files(root, include_tests=False):
        cleaned = _strip_go_comments(p.read_text(encoding="utf-8", errors="ignore"))
        rel = p.relative_to(root).as_posix()
        if noop_re.search(cleaned):
            errors.append(f"[go-lint] {rel} 存在无意义空操作自赋值 `if x == 0 {{ x = 0 }}`（若需清理 -0.0 应返回字面量 0）")
        if "io.LimitReader(r.Body" in cleaned and "http.MaxBytesError" in cleaned:
            errors.append(f"[go-lint] {rel} 混用 io.LimitReader(r.Body) 与 http.MaxBytesError（MaxBytesError 分支为死代码，应改用 http.MaxBytesReader）")

    return errors


def run_all_checks(root: Path, skip_docs: bool = False) -> list[str]:
    """执行全部仓库门禁检查并返回错误消息列表。"""
    errors: list[str] = []
    errors.extend(check_quote_context_singleton(root))
    errors.extend(check_jobspec_alignment(root))
    errors.extend(check_sql_migrations(root))
    errors.extend(check_compose_and_nginx_invariants(root))
    errors.extend(check_banned_legacy_refs(root))
    errors.extend(check_go_anti_patterns(root))
    if not skip_docs:
        errors.extend(check_docs_hygiene(root))
    return errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Smart Finance Platform 仓库静态门禁")
    parser.add_argument(
        "--root",
        type=Path,
        default=Path(__file__).resolve().parent.parent,
        help="仓库根目录路径（默认自动推断）",
    )
    parser.add_argument(
        "--skip-docs",
        action="store_true",
        help="仅执行代码/SQL/Compose/Nginx 门禁，跳过活跃文档防腐烂检查",
    )
    args = parser.parse_args(argv)
    errors = run_all_checks(args.root.resolve(), skip_docs=args.skip_docs)
    if errors:
        for err in errors:
            print(f"FAIL: {err}", file=sys.stderr)
        print(f"repo_guard: 发现 {len(errors)} 项违规", file=sys.stderr)
        return 1
    mode = "code-only" if args.skip_docs else "full"
    print(f"repo_guard: ok ({mode})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
