from __future__ import annotations

import sqlite3
import unittest
from datetime import date
from pathlib import Path
from unittest.mock import patch

from scripts import sentiment_eval_benchmark as evaluation
from scripts import sentiment_return_calibration as calibration
from scripts import stock_pick_ablation_benchmark as ablation
from scripts import sql_migrate

ROOT = Path(__file__).resolve().parents[1]
MIGRATION = ROOT / "sql/fix-20261221-phase4-stock-sentiment-algo.sql"
EVENTS = ("earnings_beat", "earnings_miss", "guidance_up", "guidance_down", "regulatory_probe", "litigation", "delisting_risk", "shareholder_reduce", "buyback", "ma", "policy", "supply_chain", "rumor", "general")


class Phase4MigrationTests(unittest.TestCase):
    def test_discovery_orders_initializers_before_fix_migrations(self) -> None:
        names = ["fix-z.sql", "base.sql", "00-init.sql", "fix-a.sql", "00-early.sql"]
        with patch("pathlib.Path.glob", return_value=[sql_migrate.SQL_DIR / name for name in names]):
            self.assertEqual(sql_migrate.discover_files(), ["00-early.sql", "00-init.sql", "base.sql", "fix-a.sql", "fix-z.sql"])

    def test_migration_static_idempotency_and_contract(self) -> None:
        sql = MIGRATION.read_text(encoding="utf-8")
        self.assertNotRegex(sql, r"(?im)^\s*DELIMITER\b")
        self.assertNotIn("<CHANGE_ME", sql)
        self.assertIn("CREATE TABLE IF NOT EXISTS market_sector_daily", sql)
        self.assertIn("uk_msd_mkt_date_type_name", sql)
        self.assertIn("ix_msd_mkt_date_score", sql)
        self.assertGreaterEqual(sql.count("PREPARE stmt FROM @sql"), 50)
        self.assertGreater(len(sql_migrate.split_mysql_statements(sql)), 150)
        for index_name in ("ix_sei_revoked_time", "ix_sn_skip_ctime", "ix_qfq_mkt_asof_ctime", "ix_mspi_pick_mkt_rank", "ix_mhs_mkt_sym_date", "ix_aha_mkt_sym_date", "ix_sec_status_claimed", "ix_amp_mkt_h_date_score", "ix_ass_mkt_asof_cnt"):
            self.assertIn(index_name, sql)
        self.assertIn("'learner_run'", sql)
        self.assertIn("'1'", sql)


class Phase4ScriptTests(unittest.TestCase):
    def test_calibration_rollout_structure_and_adjusted_prices(self) -> None:
        config = calibration.rollout_config([{"market": "US", "event_type": "earnings_beat", "as_of": "2026-01-02", "recommended_weight": .9, "recommended_half_life_hours": 72, "calibrated": 1, "sample_count": 20}])
        self.assertEqual(config["default"], .7)
        self.assertEqual(config["markets"]["US"]["event_types"]["earnings_beat"], .9)
        self.assertEqual(config["markets"]["US"]["half_life_hours"]["earnings_beat"], 72)
        self.assertIn("US:earnings_beat", config["config"])

        conn = sqlite3.connect(":memory:")
        self.addCleanup(conn.close)
        conn.executescript("""
          CREATE TABLE market_price_history_daily(market TEXT,symbol TEXT,trade_date TEXT,open_price REAL,close_price REAL,source TEXT);
          CREATE TABLE market_adj_factor(market TEXT,symbol TEXT,trade_date TEXT,total_adj_factor REAL,source TEXT);
          CREATE TABLE market_symbol_industry(market TEXT,symbol TEXT,industry TEXT);
          INSERT INTO market_symbol_industry VALUES('US','ABC','software');
          INSERT INTO market_price_history_daily VALUES('US','ABC','2026-01-01',100,110,'raw');
          INSERT INTO market_price_history_daily VALUES('US','ABC','2026-01-02',50,55,'vendor|adjusted');
          INSERT INTO market_adj_factor VALUES('US','ABC','2026-01-01',0.5,'feed');
          INSERT INTO market_adj_factor VALUES('US','ABC','2026-01-02',1.0,'feed');
        """)
        rows = calibration._read_relevant_prices(conn, True, [{"market": "US", "symbol": "ABC"}], [{"market": "US", "symbol": "ABC", "industry": "software"}], date(2026, 1, 1), date(2026, 1, 2))
        by_day = {row["trade_date"]: row for row in rows}
        self.assertEqual(by_day["2026-01-01"]["open_price"], 50)
        self.assertEqual(by_day["2026-01-02"]["open_price"], 50)

    def test_event_enum_and_idempotent_eval_write(self) -> None:
        self.assertEqual(evaluation.EVENTS, EVENTS)
        conn = sqlite3.connect(":memory:")
        self.addCleanup(conn.close)
        conn.execute("CREATE TABLE sentiment_eval_run(run_id INTEGER PRIMARY KEY AUTOINCREMENT,dataset_version TEXT,model_name TEXT,prompt_version TEXT,market TEXT,sample_count INTEGER,entity_precision REAL,entity_recall REAL,event_macro_f1 REAL,sentiment_macro_f1 REAL,high_risk_precision REAL,high_risk_recall REAL,gate_passed INTEGER,metrics_json TEXT)")
        report = {"dataset_version": "v1", "model_name": "m", "prompt_version": "p", "markets": {"US": {"sample_count": 2, "entity_precision": .9, "entity_recall": .8, "event_macro_f1": .7, "sentiment_macro_f1": .6, "high_risk_precision": .9, "high_risk_recall": .8, "gate_passed": False}}}
        evaluation.write_report(conn, True, report)
        evaluation.write_report(conn, True, report)
        self.assertEqual(conn.execute("SELECT COUNT(*) FROM sentiment_eval_run").fetchone()[0], 1)

    def test_ablation_costs_are_charged_per_market(self) -> None:
        rows = [{"market": "US", "trade_date": "2026-01-01", "excess": 1.0}, {"market": "HK", "trade_date": "2026-01-01", "excess": 1.0}]
        metrics = ablation._metrics(rows, ablation.BASE_COST)
        self.assertAlmostEqual(metrics["avg_excess"], .81)


if __name__ == "__main__":
    unittest.main()
