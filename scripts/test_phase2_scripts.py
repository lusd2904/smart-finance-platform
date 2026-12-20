from __future__ import annotations

import json
import re
import sqlite3
import tempfile
import unittest
from datetime import date, timedelta
from pathlib import Path

from scripts import sentiment_return_calibration as calibration
from scripts.sql_migrate import split_mysql_statements

ROOT = Path(__file__).resolve().parents[1]
SQL_PATH = ROOT / "sql/fix-20261217-stock-selection-sentiment-phase2.sql"


class Phase2MigrationTests(unittest.TestCase):
    def test_migration_splits_and_uses_idempotent_table_ddl(self) -> None:
        sql = SQL_PATH.read_text(encoding="utf-8")
        statements = split_mysql_statements(sql)
        self.assertGreater(len(statements), 50)
        self.assertNotRegex(sql, r"(?im)^\s*DELIMITER\b")
        self.assertNotIn("<CHANGE_ME", sql)
        creates = re.findall(r"(?is)CREATE\s+TABLE\s+.*?;", sql)
        self.assertEqual(len(creates), 3)
        for statement in creates:
            self.assertRegex(statement, r"(?i)^CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS")
            self.assertIn("ENGINE=InnoDB", statement)
            self.assertIn("utf8mb4", statement.lower())
        alters = [stmt for stmt in statements if re.search(r"(?i)\bALTER\s+TABLE\b", stmt)]
        self.assertTrue(alters)
        for statement in alters:
            self.assertIn("information_schema", sql.lower())
            self.assertIn("PREPARE stmt FROM @sql", sql)


class Phase2CalibrationTests(unittest.TestCase):
    def setUp(self) -> None:
        self.conn = sqlite3.connect(":memory:")
        self.conn.executescript("""
          CREATE TABLE sentiment_entity_impact(
            id INTEGER PRIMARY KEY, symbol TEXT, market TEXT, event_type TEXT, sentiment REAL,
            event_time TEXT, revoked INTEGER NOT NULL DEFAULT 0
          );
          CREATE TABLE market_price_history_daily(
            symbol TEXT, market TEXT, trade_date TEXT, open_price REAL, close_price REAL
          );
          CREATE TABLE market_symbol_industry(market TEXT, symbol TEXT, industry TEXT);
          CREATE TABLE sentiment_event_calibration(
            market TEXT NOT NULL, event_type TEXT NOT NULL, as_of TEXT NOT NULL,
            sample_count INTEGER NOT NULL DEFAULT 0, avg_excess_1d REAL, avg_excess_5d REAL,
            avg_excess_10d REAL, t_stat_5d REAL, recommended_weight REAL NOT NULL,
            recommended_half_life_hours REAL NOT NULL, calibrated INTEGER NOT NULL,
            detail_json TEXT, update_time TEXT NOT NULL, PRIMARY KEY(market,event_type,as_of)
          );
        """)
        self.as_of = date(2026, 4, 1)
        trade_days = []
        day = date(2026, 1, 2)
        while len(trade_days) < 10:
            if day.weekday() < 5:
                trade_days.append(day)
            day += timedelta(days=1)

        for idx in range(15):
            symbol = f"EARN{idx:02d}"
            industry = f"positive-sector-{idx}"
            peer = f"EPEER{idx:02d}"
            self.conn.execute("INSERT INTO sentiment_entity_impact VALUES(?,?,?,?,?,?,0)", (idx + 1, symbol, "US", "earnings_beat", 1.0, "2026-01-01T10:00:00"))
            self.conn.execute("INSERT INTO market_symbol_industry VALUES(?,?,?)", ("US", symbol, industry))
            self.conn.execute("INSERT INTO market_symbol_industry VALUES(?,?,?)", ("US", peer, industry))
            for day_idx, trade_day in enumerate(trade_days):
                target_close = {0: 102.0 + idx * 0.01, 4: 108.0 + idx * 0.01, 9: 104.0 + idx * 0.01}.get(day_idx, 103.0 + idx * 0.01)
                self.conn.execute("INSERT INTO market_price_history_daily VALUES(?,?,?,?,?)", (symbol, "US", trade_day.isoformat(), 100.0, target_close))
                peer_close = {0: 101.0, 4: 102.0, 9: 102.0}.get(day_idx, 101.5)
                self.conn.execute("INSERT INTO market_price_history_daily VALUES(?,?,?,?,?)", (peer, "US", trade_day.isoformat(), 100.0, peer_close))

        for idx in range(15):
            symbol = f"RUMOR{idx:02d}"
            industry = f"noise-sector-{idx}"
            peer = f"RPEER{idx:02d}"
            self.conn.execute("INSERT INTO sentiment_entity_impact VALUES(?,?,?,?,?,?,0)", (100 + idx, symbol, "US", "rumor", 1.0, "2026-01-01T11:00:00"))
            self.conn.execute("INSERT INTO market_symbol_industry VALUES(?,?,?)", ("US", symbol, industry))
            self.conn.execute("INSERT INTO market_symbol_industry VALUES(?,?,?)", ("US", peer, industry))
            for day_idx, trade_day in enumerate(trade_days):
                target_close = {0: 99.0 - idx * 0.01, 4: 98.0 - idx * 0.01, 9: 96.0 - idx * 0.01}.get(day_idx, 98.0 - idx * 0.01)
                self.conn.execute("INSERT INTO market_price_history_daily VALUES(?,?,?,?,?)", (symbol, "US", trade_day.isoformat(), 100.0, target_close))
                peer_close = {0: 100.0, 4: 100.0, 9: 102.0}.get(day_idx, 100.0)
                self.conn.execute("INSERT INTO market_price_history_daily VALUES(?,?,?,?,?)", (peer, "US", trade_day.isoformat(), 100.0, peer_close))

        self.conn.execute("INSERT INTO sentiment_entity_impact VALUES(999,'REVOKED','US','earnings_beat',1,'2026-01-01T12:00:00',1)")
        self.conn.commit()

    def tearDown(self) -> None:
        self.conn.close()

    def test_point_in_time_industry_neutral_calibration_and_exports(self) -> None:
        results = calibration.run_calibration(self.conn, True, self.as_of, lookback_days=120, min_samples=15)
        by_type = {row["event_type"]: row for row in results}
        beat = by_type["earnings_beat"]
        rumor = by_type["rumor"]

        self.assertEqual(beat["sample_count"], 15)
        self.assertAlmostEqual(beat["avg_excess_1d"], 0.0107, places=5)
        self.assertAlmostEqual(beat["avg_excess_5d"], 0.0607, places=5)
        self.assertAlmostEqual(beat["avg_excess_10d"], 0.0207, places=5)
        self.assertEqual(beat["recommended_half_life_hours"], 72)
        self.assertEqual(beat["calibrated"], 1)
        self.assertGreater(beat["recommended_weight"], 0.0)
        self.assertEqual(rumor["sample_count"], 15)
        self.assertLess(rumor["avg_excess_5d"], 0.0)
        self.assertEqual(rumor["calibrated"], 0)
        self.assertEqual(rumor["recommended_weight"], 0.0)
        self.assertNotIn("REVOKED", {row["symbol"] for row in beat["details"]})
        self.assertEqual(beat["details"][0]["entry_date"], "2026-01-02")

        calibration.write_results(self.conn, True, results)
        self.assertEqual(self.conn.execute("SELECT COUNT(*) FROM sentiment_event_calibration").fetchone()[0], 2)
        config = calibration.rollout_config(results)
        report = calibration.markdown_report(results)
        with tempfile.TemporaryDirectory() as tmp:
            json_path = Path(tmp) / "weights.json"
            md_path = Path(tmp) / "report.md"
            json_path.write_text(json.dumps(config, ensure_ascii=False), encoding="utf-8")
            md_path.write_text(report, encoding="utf-8")
            self.assertEqual(json.loads(json_path.read_text(encoding="utf-8"))["module"], "sentiment_weights")
            self.assertIn("舆情事件收益校准报告", md_path.read_text(encoding="utf-8"))
            self.assertIn("US:earnings_beat", json_path.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
