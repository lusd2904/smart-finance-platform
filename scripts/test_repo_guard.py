#!/usr/bin/env python3
"""scripts/repo_guard.py 的单元测试，覆盖正反例门禁拦截行为。"""

from __future__ import annotations

import shutil
import tempfile
import unittest
from pathlib import Path

import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import repo_guard  # noqa: E402


def _make_minimal_valid_repo(tmp: Path) -> None:
    """构造通过全部 repo_guard 检查的最小合成仓库骨架。"""
    (tmp / "services/trade-exec").mkdir(parents=True)
    (tmp / "services/trade-exec/quote_pool.go").write_text(
        'package tradeexec\nfunc dial() { _, _ = quote.NewFromCfg(cfg) }\n',
        encoding="utf-8",
    )

    (tmp / "services/sfpshared/jobspec").mkdir(parents=True)
    (tmp / "services/sfpshared/jobspec/jobspec.go").write_text(
        'package jobspec\nvar JobGroups = map[string]QueueName{\n'
        '  "m1": QueueMarket,\n  "q1": QueueQuant,\n  "l1": QueueLLM,\n}\n',
        encoding="utf-8",
    )

    (tmp / "services/sfp-scheduler/internal/jobs").mkdir(parents=True)
    (tmp / "services/sfp-scheduler/internal/jobs/catalog.go").write_text(
        'package jobs\nfunc r() Spec { return Spec{JobType: "m1"} }\n',
        encoding="utf-8",
    )

    for wdir, jname in (
        ("workers/market-worker", "m1"),
        ("workers/quant-worker", "q1"),
        ("workers/notify-worker", "l1"),
    ):
        (tmp / wdir / "internal/handler").mkdir(parents=True)
        (tmp / wdir / "internal/handler/handler.go").write_text(
            f'package handler\nvar nativeJobs = map[string]bool{{"{jname}": true}}\n',
            encoding="utf-8",
        )

    (tmp / "sql").mkdir()
    (tmp / "sql/00-base.sql").write_text(
        "CREATE TABLE IF NOT EXISTS t (id INT) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;\n",
        encoding="utf-8",
    )
    (tmp / "scripts").mkdir()
    (tmp / "scripts/sql_migrate.py").write_text('BASELINE_FILES = ("00-base.sql",)\n', encoding="utf-8")

    (tmp / "docker-compose.sentiment.yml").write_text(
        "services:\n"
        "  sfp-scheduler:\n    environment:\n      SCHEDULER_TZ: UTC\n"
        "  ruoyi-redis:\n    command: maxmemory-policy noeviction\n"
        "  sentiment-mysql:\n    volumes:\n      - ./sql/00-base.sql:/docker-entrypoint-initdb.d/01-base.sql:ro\n",
        encoding="utf-8",
    )
    (tmp / "docker-compose.sentiment.slim.yml").write_text(
        "services:\n  ruoyi-redis:\n    command: maxmemory-policy noeviction\n",
        encoding="utf-8",
    )

    (tmp / "ruoyi-fastapi-frontend/bin").mkdir(parents=True)
    nginx_ok = (
        "location /docker-api/trade/auto/run { proxy_pass http://sentiment-trade-api:8080; }\n"
        "location /docker-api/trade/ { proxy_pass http://sentiment-trade-api:8080; }\n"
        "location /prod-api/trade/auto/run { proxy_pass http://sentiment-trade-api:8080; }\n"
        "location /prod-api/trade/ { proxy_pass http://sentiment-trade-api:8080; }\n"
    )
    (tmp / "ruoyi-fastapi-frontend/bin/nginx.dockersentiment.conf").write_text(nginx_ok, encoding="utf-8")
    (tmp / "ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf").write_text(nginx_ok, encoding="utf-8")

    guides_dir = tmp / "services/sfp-backend/internal/guides/resources"
    guides_dir.mkdir(parents=True)
    for mod in repo_guard.GUIDE_MODULES:
        (guides_dir / f"{mod}.md").write_text(f"# {mod}\n", encoding="utf-8")

    (tmp / "README.md").write_text("# SFP\n", encoding="utf-8")


class RepoGuardTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = Path(tempfile.mkdtemp(prefix="repo-guard-test-"))
        _make_minimal_valid_repo(self.tmp)

    def tearDown(self) -> None:
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_valid_repo_passes(self) -> None:
        self.assertEqual(repo_guard.run_all_checks(self.tmp), [])

    def test_rejects_quote_new_from_cfg_outside_pool(self) -> None:
        (self.tmp / "services/trade-api/internal/bad").mkdir(parents=True)
        (self.tmp / "services/trade-api/internal/bad/leak.go").write_text(
            "package bad\nfunc f() { quote.NewFromCfg(nil) }\n", encoding="utf-8"
        )
        errs = repo_guard.check_quote_context_singleton(self.tmp)
        self.assertTrue(any("quote-singleton" in e for e in errs), errs)

    def test_rejects_jobspec_worker_drift(self) -> None:
        (self.tmp / "workers/market-worker/internal/handler/handler.go").write_text(
            "package handler\nvar nativeJobs = map[string]bool{}\n", encoding="utf-8"
        )
        errs = repo_guard.check_jobspec_alignment(self.tmp)
        self.assertTrue(any("缺少 jobspec 已登记任务: m1" in e for e in errs), errs)

    def test_rejects_sql_bad_name_delimiter_and_baseline_drift(self) -> None:
        (self.tmp / "sql/Bad_Name.sql").write_text("DELIMITER ;;\nSELECT '<CHANGE_ME>';\n", encoding="utf-8")
        errs = repo_guard.check_sql_migrations(self.tmp)
        self.assertTrue(any("kebab-case" in e for e in errs), errs)
        self.assertTrue(any("DELIMITER" in e for e in errs), errs)
        self.assertTrue(any("<CHANGE_ME" in e for e in errs), errs)

        (self.tmp / "scripts/sql_migrate.py").write_text(
            'BASELINE_FILES = ("00-base.sql", "missing.sql")\n', encoding="utf-8"
        )
        errs2 = repo_guard.check_sql_migrations(self.tmp)
        self.assertTrue(any("BASELINE_FILES" in e for e in errs2), errs2)

    def test_rejects_compose_and_nginx_violations(self) -> None:
        (self.tmp / "docker-compose.sentiment.slim.yml").write_text(
            "services:\n  sentiment-influxdb:\n    image: influxdb\n", encoding="utf-8"
        )
        (self.tmp / "ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf").write_text(
            "location /docker-api/trade/ { proxy_pass http://sentiment-trade:9099; }\n"
            "location /docker-api/trade/auto/run { proxy_pass http://sentiment-trade-api:8080; }\n",
            encoding="utf-8",
        )
        errs = repo_guard.check_compose_and_nginx_invariants(self.tmp)
        self.assertTrue(any("sentiment-influxdb" in e for e in errs), errs)
        self.assertTrue(any("Python upstream" in e for e in errs), errs)
        self.assertTrue(any("必须排在" in e for e in errs), errs)

    def test_rejects_banned_go_tokens_and_doc_rot(self) -> None:
        (self.tmp / "services/trade-exec/bad.go").write_text(
            'package tradeexec\nconst x = "LONGPORT_PAPERTRADING"\n', encoding="utf-8"
        )
        (self.tmp / "README.md").write_text(
            "# SFP\nSee [missing](docs/nope.md) and ruoyi-fastapi-backend\n", encoding="utf-8"
        )
        errs_legacy = repo_guard.check_banned_legacy_refs(self.tmp)
        errs_docs = repo_guard.check_docs_hygiene(self.tmp)
        self.assertTrue(any("LONGPORT_PAPERTRADING" in e for e in errs_legacy), errs_legacy)
        self.assertTrue(any("ruoyi-fastapi-backend" in e for e in errs_docs), errs_docs)
        self.assertTrue(any("断链" in e for e in errs_docs), errs_docs)

    def test_rejects_sql_ddl_and_go_anti_patterns(self) -> None:
        (self.tmp / "sql/new-feature.sql").write_text(
            "CREATE TABLE bad_tbl (id INT);\n"
            "INSERT INTO bad_tbl (id) VALUES (1) ON DUPLICATE KEY UPDATE create_time = NOW();\n",
            encoding="utf-8",
        )
        errs_sql = repo_guard.check_sql_migrations(self.tmp)
        self.assertTrue(any("IF NOT EXISTS" in e for e in errs_sql), errs_sql)
        self.assertTrue(any("ENGINE=InnoDB" in e for e in errs_sql), errs_sql)
        self.assertTrue(any("utf8mb4" in e for e in errs_sql), errs_sql)
        self.assertTrue(any("create_time" in e for e in errs_sql), errs_sql)

        (self.tmp / "services/trade-exec/noop.go").write_text(
            "package tradeexec\nfunc f(x float64) float64 { if x == 0 { x = 0 }; return x }\n",
            encoding="utf-8",
        )
        (self.tmp / "services/trade-api/internal/handlers").mkdir(parents=True, exist_ok=True)
        (self.tmp / "services/trade-api/internal/handlers/dead.go").write_text(
            "package handlers\nfunc h(r *http.Request) { _, _ = io.ReadAll(io.LimitReader(r.Body, 10)); var _ *http.MaxBytesError }\n",
            encoding="utf-8",
        )
        errs_go = repo_guard.check_go_anti_patterns(self.tmp)
        self.assertTrue(any("空操作自赋值" in e for e in errs_go), errs_go)
        self.assertTrue(any("MaxBytesError" in e for e in errs_go), errs_go)


if __name__ == "__main__":
    unittest.main()
