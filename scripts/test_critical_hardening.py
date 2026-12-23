from __future__ import annotations

import hashlib
import io
import math
import os
import re
import sqlite3
import stat
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr
from datetime import date, datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import patch

from scripts import baseline_coverage_report as baseline
from scripts import sentiment_return_calibration as calibration
from scripts import sql_migrate
from scripts import stock_pick_ablation_benchmark as ablation

ROOT = Path(__file__).resolve().parents[1]
HARDENING_SQL = ROOT / "sql/fix-20261223-critical-review-hardening.sql"


class _FakeBackend:
    """用于测试 sql_migrate 锁、sha256 列升级与指纹校验的内存后端。"""

    def __init__(
        self,
        *,
        lock_ok: bool = True,
        table_exists: bool = True,
        has_sha256: bool = True,
        applied: dict[str, str] | None = None,
        fail_on_script: bool = False,
    ) -> None:
        self.lock_ok = lock_ok
        self.table_exists = table_exists
        self.has_sha256 = has_sha256
        self.applied: dict[str, str] = dict(applied or {})
        self.fail_on_script = fail_on_script
        self.lock_acquired = False
        self.lock_released = False
        self.queries: list[str] = []
        self.executed: list[str] = []
        self.scripts: list[bytes] = []

    def query(self, sql: str) -> list[list[str]]:
        self.queries.append(sql)
        if "GET_LOCK" in sql:
            if self.lock_ok:
                self.lock_acquired = True
                return [["1"]]
            return [["0"]]
        if "RELEASE_LOCK" in sql:
            self.lock_released = True
            return [["1"]]
        if "information_schema.tables" in sql and "schema_version" in sql:
            return [["1" if self.table_exists else "0"]]
        if "information_schema.columns" in sql and "sha256" in sql:
            return [["1" if self.has_sha256 else "0"]]
        if "SELECT name, COALESCE(sha256" in sql:
            return [[k, v] for k, v in self.applied.items()]
        if "SELECT name FROM schema_version" in sql:
            return [[k] for k in self.applied]
        return []

    def execute(self, sql: str) -> None:
        self.executed.append(sql)
        if "CREATE TABLE IF NOT EXISTS schema_version" in sql:
            if not self.table_exists:
                self.table_exists = True
                if "sha256" in sql:
                    self.has_sha256 = True
        if "ALTER TABLE schema_version ADD COLUMN sha256" in sql:
            self.has_sha256 = True
        m = re.search(
            r"INSERT INTO schema_version \(name, applied_at, sha256\) VALUES \('([^']+)', NOW\(\), '([^']+)'\)",
            sql,
        )
        if m:
            self.applied[m.group(1)] = m.group(2)

    def run_script(self, content: bytes) -> None:
        self.scripts.append(content)
        if self.fail_on_script:
            raise sql_migrate.MigrationError("simulated failure")


class SqlMigrateHardeningTests(unittest.TestCase):
    def test_split_preserves_mysql_conditional_comments_and_strips_regular_comments(self) -> None:
        raw = """
        /* 普通单行注释应被剥离 */
        /*!40101 SET NAMES utf8mb4 */;
        /*
         * 多行普通注释
         * 也应被剥离
         */
        /*!50003 CREATE TABLE IF NOT EXISTS demo_cond (
          id INT PRIMARY KEY,
          note VARCHAR(16) DEFAULT '*/'
        ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 */;
        SELECT /* inline */ 1;
        """
        stmts = [s.strip() for s in sql_migrate.split_mysql_statements(raw)]
        self.assertEqual(len(stmts), 3)
        self.assertEqual(stmts[0], "/*!40101 SET NAMES utf8mb4 */")
        self.assertIn("/*!50003 CREATE TABLE IF NOT EXISTS demo_cond", stmts[1])
        self.assertIn("DEFAULT '*/'", stmts[1])
        self.assertTrue(stmts[1].endswith("*/"))
        self.assertEqual(" ".join(stmts[2].split()), "SELECT 1")
        for s in stmts:
            self.assertNotIn("普通单行注释", s)
            self.assertNotIn("多行普通注释", s)
            self.assertNotIn("inline", s)

    def test_split_supports_backslash_d_delimiter(self) -> None:
        raw = """
        DROP PROCEDURE IF EXISTS demo_p;
        \\d ;;
        CREATE PROCEDURE demo_p()
        BEGIN
          SELECT 1;
          SELECT 2;
        END;;
        \\d ;
        SELECT 3;
        """
        stmts = [s.strip() for s in sql_migrate.split_mysql_statements(raw)]
        self.assertEqual(len(stmts), 3)
        self.assertEqual(stmts[0], "DROP PROCEDURE IF EXISTS demo_p")
        self.assertIn("CREATE PROCEDURE demo_p()", stmts[1])
        self.assertIn("SELECT 1;", stmts[1])
        self.assertIn("SELECT 2;", stmts[1])
        self.assertEqual(stmts[2], "SELECT 3")

    def test_apply_acquires_and_releases_lock_and_upgrades_sha256(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sql_file = Path(tmp) / "fix-demo.sql"
            sql_file.write_text("SELECT 1;\n", encoding="utf-8")
            expected_sha = hashlib.sha256(sql_file.read_bytes()).hexdigest()

            backend = _FakeBackend(lock_ok=True, table_exists=True, has_sha256=False)
            with (
                patch.object(sql_migrate, "make_backend", return_value=backend),
                patch.object(sql_migrate, "resolve_password", return_value="dummy"),
            ):
                rc = sql_migrate.main(["apply", "--file", str(sql_file)])
            self.assertEqual(rc, 0)
            self.assertTrue(backend.lock_acquired)
            self.assertTrue(backend.lock_released)
            self.assertTrue(any("GET_LOCK('sfp_sql_migrate', 30)" in q for q in backend.queries))
            self.assertTrue(any("RELEASE_LOCK('sfp_sql_migrate')" in q for q in backend.queries))
            self.assertTrue(any("ADD COLUMN sha256 CHAR(64)" in e for e in backend.executed))
            self.assertEqual(backend.applied["fix-demo.sql"], expected_sha)

    def test_apply_lock_failure_exits_nonzero_without_running_scripts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sql_file = Path(tmp) / "fix-demo.sql"
            sql_file.write_text("SELECT 1;\n", encoding="utf-8")
            backend = _FakeBackend(lock_ok=False)
            buf = io.StringIO()
            with (
                patch.object(sql_migrate, "make_backend", return_value=backend),
                patch.object(sql_migrate, "resolve_password", return_value="dummy"),
                redirect_stderr(buf),
            ):
                rc = sql_migrate.main(["apply", "--file", str(sql_file)])
            self.assertNotEqual(rc, 0)
            self.assertEqual(backend.scripts, [])
            self.assertIn("sfp_sql_migrate", buf.getvalue())

    def test_apply_releases_lock_on_script_failure(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sql_file = Path(tmp) / "fix-fail.sql"
            sql_file.write_text("SELECT 1;\n", encoding="utf-8")
            backend = _FakeBackend(lock_ok=True, fail_on_script=True)
            with (
                patch.object(sql_migrate, "make_backend", return_value=backend),
                patch.object(sql_migrate, "resolve_password", return_value="dummy"),
                redirect_stderr(io.StringIO()),
            ):
                rc = sql_migrate.main(["apply", "--file", str(sql_file)])
            self.assertEqual(rc, 1)
            self.assertTrue(backend.lock_acquired)
            self.assertTrue(backend.lock_released)

    def test_checksum_drift_warns_and_strict_mode_blocks(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            sql_file = Path(tmp) / "fix-old.sql"
            sql_file.write_text("SELECT 2;\n", encoding="utf-8")
            old_sha = "0" * 64

            # 非严格模式：输出 WARN，返回 0（无新增待执行文件）
            backend_warn = _FakeBackend(applied={"fix-old.sql": old_sha})
            err_warn = io.StringIO()
            with (
                patch.object(sql_migrate, "make_backend", return_value=backend_warn),
                patch.object(sql_migrate, "resolve_password", return_value="dummy"),
                redirect_stderr(err_warn),
            ):
                rc_warn = sql_migrate.main(["apply", "--file", str(sql_file)])
            self.assertEqual(rc_warn, 0)
            self.assertIn("WARN:", err_warn.getvalue())
            self.assertIn("fix-old.sql", err_warn.getvalue())

            # 严格模式：输出 WARN 并阻断退出非 0
            backend_strict = _FakeBackend(applied={"fix-old.sql": old_sha})
            err_strict = io.StringIO()
            with (
                patch.object(sql_migrate, "make_backend", return_value=backend_strict),
                patch.object(sql_migrate, "resolve_password", return_value="dummy"),
                redirect_stderr(err_strict),
            ):
                rc_strict = sql_migrate.main(["apply", "--strict-checksum", "--file", str(sql_file)])
            self.assertEqual(rc_strict, 1)
            self.assertIn("WARN:", err_strict.getvalue())
            self.assertTrue(backend_strict.lock_released)


class HardeningSqlContractTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.sql = HARDENING_SQL.read_text(encoding="utf-8")

    def test_static_idempotency_and_repo_guard_contract(self) -> None:
        sql = self.sql
        self.assertNotRegex(sql, r"(?im)^\s*DELIMITER\b")
        self.assertNotIn("<CHANGE_ME", sql)
        self.assertNotRegex(sql, r"(?is)ON\s+DUPLICATE\s+KEY\s+UPDATE[^;]*\bcreate_time\s*=")
        self.assertIn("CREATE TABLE IF NOT EXISTS trade_halt_state", sql)
        self.assertIn("PRIMARY KEY (halt_key)", sql)
        self.assertIn("ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci", sql)
        self.assertIn("ix_mphm_mkt_date_sym_time", sql)
        self.assertIn("DROP INDEX ix_qfqh_key_mkt", sql)
        self.assertIn("DROP INDEX ix_rcf_sym_mkt", sql)
        self.assertIn("DROP INDEX ix_amp_mkt_h_date", sql)
        self.assertIn("DROP INDEX ix_ass_mkt_asof", sql)
        self.assertIn("CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci", sql)
        self.assertIn("quant_universe_snapshot", sql)
        self.assertIn("DROP PROCEDURE IF EXISTS sp_sfp_prune_old_data", sql)
        self.assertIn("CREATE PROCEDURE sp_sfp_prune_old_data()", sql)

        stmts = sql_migrate.split_mysql_statements(sql)
        self.assertGreater(len(stmts), 100)
        proc_stmts = [s for s in stmts if "CREATE PROCEDURE sp_sfp_prune_old_data()" in s]
        self.assertEqual(len(proc_stmts), 1)
        for tbl in (
            "market_price_history_minute",
            "algo_ml_universe_snapshot",
            "market_sector_daily",
            "market_smart_money_daily",
            "market_microstructure_daily",
            "market_macro_event",
            "market_stock_pick_falsification",
        ):
            self.assertIn(f"TABLE_NAME='{tbl}'", proc_stmts[0])

    def test_holidays_and_sys_job_utc_calibration(self) -> None:
        sql = self.sql
        # 2026-2027 关键补齐节假日
        for entry in (
            "('CN', '2026-09-25'",
            "('CN', '2027-02-05'",
            "('US', '2026-07-03'",
            "('US', '2027-12-24'",
            "('HK', '2027-05-13'",
            "('HK', '2027-06-09'",
            "('HK', '2027-09-16'",
            "('HK', '2027-10-08'",
        ):
            self.assertIn(entry, sql)

        # 7 个 sys_job 北京时间 -> UTC 幂等校准（必须校验旧 cron）
        expected_updates = [
            ("job_id=110", "0 35 16 * * ?", "0 35 8 * * ?"),
            ("job_id=111", "0 15 5 * * ?", "0 15 21 * * ?"),
            ("job_id=164", "0 10 2 * * ?", "0 10 18 * * ?"),
            ("job_id=165", "0 20 2 * * ?", "0 20 18 * * ?"),
            ("job_id=166", "0 30 2 * * ?", "0 30 18 * * ?"),
            ("job_id=167", "0 40 2 * * ?", "0 40 18 * * ?"),
            ("job_id=168", "0 0/30 9-16 * * ?", "0 0/30 1-8 * * ?"),
        ]
        for job_tag, old_cron, new_cron in expected_updates:
            self.assertIn(job_tag, sql)
            self.assertIn(f"cron_expression=''{new_cron}''", sql)
            self.assertIn(f"cron_expression=''{old_cron}''", sql)


class BackupAndDeployContractTests(unittest.TestCase):
    def test_backup_loop_uses_bash(self) -> None:
        text = (ROOT / "scripts/backup_loop.sh").read_text(encoding="utf-8")
        self.assertIn('bash "$SCRIPT_DIR/backup_data.sh"', text)
        self.assertNotRegex(text, r'(?<![A-Za-z])sh\s+"\$SCRIPT_DIR/backup_data\.sh"')

    def test_backup_data_contract_and_atomic_execution(self) -> None:
        script = ROOT / "scripts/backup_data.sh"
        text = script.read_text(encoding="utf-8")
        self.assertIn("set -euo pipefail", text)
        self.assertIn(".tmp", text)
        self.assertIn("gzip -t", text)
        self.assertIn('mv "$TMP" "$TARGET"', text)
        self.assertIn("BACKUP_RETENTION_DAYS:-14", text)
        self.assertIn("RCLONE_REMOTE", text)

        # 使用临时 mock docker 验证原子落盘、gzip 校验与过期文件清理
        with tempfile.TemporaryDirectory() as tmp:
            tmp_path = Path(tmp)
            bin_dir = tmp_path / "bin"
            bin_dir.mkdir()
            backup_dir = tmp_path / "backups"
            backup_dir.mkdir()

            old_file = backup_dir / "mysql-2020-01-01_000000.sql.gz"
            old_file.write_bytes(b"old")
            old_ts = (datetime.now(timezone.utc) - timedelta(days=20)).timestamp()
            os.utime(old_file, (old_ts, old_ts))

            mock_docker = bin_dir / "docker"
            mock_docker.write_text("#!/usr/bin/env bash\necho '-- mock dump'\n", encoding="utf-8")
            mock_docker.chmod(mock_docker.stat().st_mode | stat.S_IXUSR)

            env = os.environ.copy()
            env["PATH"] = f"{bin_dir}:{env.get('PATH', '')}"
            env["SKIP_CD"] = "1"
            env["BACKUP_DIR"] = str(backup_dir)
            env["MYSQL_ROOT_PASSWORD"] = "mock-only-not-real"
            env.pop("RCLONE_REMOTE", None)

            res = subprocess.run(["bash", str(script)], env=env, capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            self.assertFalse(old_file.exists(), "超过保留期的旧备份应被清理")
            gz_files = list(backup_dir.glob("mysql-*.sql.gz"))
            self.assertEqual(len(gz_files), 1)
            self.assertEqual(list(backup_dir.glob("*.tmp")), [])

    def test_deploy_scripts_migrate_after_build_before_up_and_fail_fast(self) -> None:
        for rel in ("scripts/deploy_and_verify.sh", "scripts/deploy_and_verify_slim.sh"):
            text = (ROOT / rel).read_text(encoding="utf-8")
            self.assertNotIn("--keep-going", text, rel)
            self.assertNotRegex(text, r"sql_migrate\.py[^\n]*\|\|\s*true", rel)
            pos_build = text.find("$COMPOSE build")
            pos_migrate = text.find("python3 scripts/sql_migrate.py apply")
            pos_up = text.find("$COMPOSE up -d")
            self.assertGreater(pos_build, 0, rel)
            self.assertGreater(pos_migrate, pos_build, f"{rel}: 迁移必须在 build 之后")
            self.assertGreater(pos_up, pos_migrate, f"{rel}: 迁移必须在替换业务容器 up -d 之前")


class EvaluationScriptFixTests(unittest.TestCase):
    def test_baseline_coverage_sqlite_ingest_to_analysis_join_branch(self) -> None:
        conn = sqlite3.connect(":memory:")
        self.addCleanup(conn.close)
        now = datetime.now(timezone.utc).replace(tzinfo=None)
        t0 = (now - timedelta(hours=2)).strftime("%Y-%m-%d %H:%M:%S")
        t1 = (now - timedelta(hours=1)).strftime("%Y-%m-%d %H:%M:%S")
        conn.executescript(f"""
          CREATE TABLE sentiment_news(news_id INTEGER, pub_time TEXT, create_time TEXT);
          CREATE TABLE sentiment_analysis(news_ids TEXT, create_time TEXT);
          INSERT INTO sentiment_news VALUES (101, '{t0}', '{t0}');
          INSERT INTO sentiment_analysis VALUES ('100,101,102', '{t1}');
        """)
        report = baseline.collect_report(conn)
        ingest = report["sentiment"]["news"].get("ingest_to_analysis")
        self.assertIsNotNone(ingest)
        self.assertAlmostEqual(ingest["avg_hours"], 1.0, places=3)
        self.assertAlmostEqual(ingest["max_hours"], 1.0, places=3)

    def test_ablation_annualization_nw_lags_and_market_close_cutoff(self) -> None:
        # 1. 年化 IR 应按 sqrt(252 / horizon) 缩放
        series = [
            {"market": "US", "trade_date": f"2026-01-{d:02d}", "excess": v}
            for d, v in enumerate([1.0, 2.0, 1.5, 2.5, 1.8, 2.2, 1.6, 2.4, 1.9, 2.1], 1)
        ]
        m5 = ablation._metrics(series, cost=0.0, horizon=5)
        m10 = ablation._metrics(series, cost=0.0, horizon=10)
        self.assertAlmostEqual(m5["annualized_ir"] / m10["annualized_ir"], math.sqrt(2.0), places=6)

        # 2. Newey-West lags >= horizon - 1：正自相关序列在 horizon=5 时方差更大，t_stat 更保守
        ar_vals = [0.5 + 0.1 * i for i in range(16)]
        t_h1 = ablation._nw_t_stat(ar_vals, horizon=1)
        t_h5 = ablation._nw_t_stat(ar_vals, horizon=5)
        t_explicit_lag4 = ablation._nw_t_stat(ar_vals, lags=4, horizon=1)
        self.assertAlmostEqual(t_h5, t_explicit_lag4, places=10)
        self.assertLess(t_h5, t_h1)

        # 3. 缺决策时间按市场收盘前 UTC 截断而非 time.max
        self.assertEqual(ablation._market_close_cutoff_utc(date(2026, 12, 17), "CN"), datetime(2026, 12, 17, 7, 0))
        self.assertEqual(ablation._market_close_cutoff_utc(date(2026, 12, 17), "HK"), datetime(2026, 12, 17, 8, 0))
        self.assertEqual(ablation._market_close_cutoff_utc(date(2026, 12, 17), "US"), datetime(2026, 12, 17, 21, 0))
        self.assertEqual(ablation._market_close_cutoff_utc(date(2026, 7, 15), "US"), datetime(2026, 7, 15, 20, 0))

        conn = sqlite3.connect(":memory:")
        self.addCleanup(conn.close)
        conn.executescript("""
          CREATE TABLE market_stock_pick(pick_id INTEGER PRIMARY KEY, trade_date TEXT);
          CREATE TABLE market_stock_pick_item(item_id INTEGER PRIMARY KEY, pick_id INTEGER, symbol TEXT, market TEXT, recommendation TEXT);
          CREATE TABLE algo_pick_backtest(item_id INTEGER PRIMARY KEY, ret_5d REAL, bench_5d REAL);
          CREATE TABLE sentiment_entity_impact(symbol TEXT, market TEXT, event_time TEXT, high_risk INTEGER, revoked INTEGER);
          INSERT INTO market_stock_pick VALUES (1, '2026-12-17');
          INSERT INTO market_stock_pick_item VALUES (1, 1, '600519.SH', 'CN', '买入');
          INSERT INTO algo_pick_backtest VALUES (1, 2.0, 0.0);
          -- UTC 12:00 = 北京 20:00（A 股 15:00 收盘之后），不得被泄漏进当日 24h 高危过滤
          INSERT INTO sentiment_entity_impact VALUES ('600519.SH', 'CN', '2026-12-17 12:00:00', 1, 0);
        """)
        rows, _ = ablation.collect_rows(conn, "CN", 30)
        self.assertEqual(len(rows), 1)
        self.assertFalse(rows[0]["high_risk_24h"])

    def test_sentiment_calibration_marginal_half_life_and_strict_alignment(self) -> None:
        # 边际增量半衰期：1日冲击后零延续不再误判为 720h；反转不再因 abs 误判为 720h
        self.assertEqual(calibration._half_life_hours(0.05, 0.05, 0.05), 6)
        self.assertEqual(calibration._half_life_hours(0.03, 0.06, -0.06), 24)
        self.assertEqual(calibration._half_life_hours(-0.01, -0.02, -0.04), 6)
        self.assertEqual(calibration._half_life_hours(0.01, 0.05, 0.10), 720)
        self.assertEqual(calibration._half_life_hours(0.0107, 0.0607, 0.0207), 72)

        # 严格方向性（排除 sentiment=0）与行业中性对齐（缺同行业对照标的不回退 0.0）
        as_of = date(2026, 4, 1)
        days = [date(2026, 1, 2) + timedelta(days=i) for i in range(15) if (date(2026, 1, 2) + timedelta(days=i)).weekday() < 5][:10]
        impacts = [
            {"market": "US", "symbol": "NEUTRAL", "event_type": "general", "sentiment": 0.0, "event_time": "2026-01-01T10:00:00"},
            {"market": "US", "symbol": "NO_PEER", "event_type": "earnings_beat", "sentiment": 1.0, "event_time": "2026-01-01T10:00:00"},
            {"market": "US", "symbol": "ALIGNED", "event_type": "earnings_beat", "sentiment": -1.0, "event_time": "2026-01-01T10:00:00"},
        ]
        industries = [
            {"market": "US", "symbol": "NEUTRAL", "industry": "tech"},
            {"market": "US", "symbol": "NO_PEER", "industry": "isolated"},
            {"market": "US", "symbol": "ALIGNED", "industry": "tech"},
            {"market": "US", "symbol": "PEER1", "industry": "tech"},
        ]
        prices = []
        for sym, close in (("NEUTRAL", 105.0), ("NO_PEER", 110.0), ("ALIGNED", 95.0), ("PEER1", 101.0)):
            for d in days:
                prices.append({"market": "US", "symbol": sym, "trade_date": d.isoformat(), "open_price": 100.0, "close_price": close})
        out = calibration.collect_event_returns(impacts, prices, industries, as_of)
        self.assertEqual([row["symbol"] for row in out], ["ALIGNED"])
        # 负向情绪：行业同行包含 NEUTRAL(+5%) 与 PEER1(+1%)，均值 +3%；-1 * (-0.05 - 0.03) = +0.08
        self.assertAlmostEqual(out[0]["directional_excess"]["5"], 0.08, places=6)


if __name__ == "__main__":
    unittest.main()
