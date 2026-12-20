from __future__ import annotations

import json
import sqlite3
import tempfile
import unittest
from pathlib import Path

from scripts import stock_pick_ablation_benchmark as benchmark


class StockPickAblationTests(unittest.TestCase):
    def database(self, legacy: bool = False) -> sqlite3.Connection:
        conn = sqlite3.connect(":memory:")
        item_cols = "item_id INTEGER PRIMARY KEY,pick_id INTEGER,symbol TEXT,market TEXT,recommendation TEXT,source TEXT,rule_recommendation TEXT"
        back_cols = "item_id INTEGER PRIMARY KEY,ret_5d REAL,bench_5d REAL"
        if not legacy:
            item_cols += ",pre_debate_recommendation TEXT,debate_downgraded INTEGER"
            back_cols += ",ret_10d REAL,bench_10d REAL"
        conn.executescript(f"""
          CREATE TABLE market_stock_pick(pick_id INTEGER PRIMARY KEY,trade_date TEXT,run_time TEXT);
          CREATE TABLE market_stock_pick_item({item_cols});
          CREATE TABLE algo_pick_backtest({back_cols});
        """)
        if not legacy:
            conn.execute("CREATE TABLE sentiment_entity_impact(symbol TEXT,market TEXT,event_time TEXT,high_risk INTEGER,revoked INTEGER)")
        samples = [
            ("US", "KEEP", "买入", "买入", 0, 3.0, 4.0, None),
            ("US", "DOWN", "买入", "观望", 1, -5.0, -6.0, None),
            ("US", "RISK", "关注", "关注", 0, -8.0, -8.0, "2026-12-16 20:00:00"),
            ("US", "REVOKED", "关注", "关注", 0, -2.0, -3.0, "2026-12-16 20:00:00"),
            ("CN", "CN1", "买入", "买入", 0, 2.0, 2.0, None),
            ("HK", "HK1", "买入", "买入", 0, 1.0, 1.0, None),
        ]
        for idx, (mkt, sym, rule, final, downgraded, excess5, excess10, event) in enumerate(samples, 1):
            day = "2026-12-17"
            conn.execute("INSERT INTO market_stock_pick VALUES(?,?,?)", (idx, day, "2026-12-17 12:00:00"))
            if legacy:
                conn.execute("INSERT INTO market_stock_pick_item VALUES(?,?,?,?,?,?,?)", (idx, idx, sym, mkt, final, "ai", rule))
                conn.execute("INSERT INTO algo_pick_backtest VALUES(?,?,?)", (idx, excess5, 0.0))
            else:
                before = rule
                conn.execute("INSERT INTO market_stock_pick_item VALUES(?,?,?,?,?,?,?,?,?)", (idx, idx, sym, mkt, final, "ai", rule, before, downgraded))
                conn.execute("INSERT INTO algo_pick_backtest VALUES(?,?,?,?,?)", (idx, excess5, 0.0, excess10, 0.0))
                if event:
                    conn.execute("INSERT INTO sentiment_entity_impact VALUES(?,?,?,?,?)", (sym, mkt, event, 1, 0 if sym == "RISK" else 1))
        conn.commit()
        return conn

    def test_debate_risk_filter_cost_matrix_and_cli_exports(self) -> None:
        conn = self.database()
        self.addCleanup(conn.close)
        report = benchmark.evaluate(conn, "ALL", 90, 5)
        self.assertEqual(report["layers"]["debate_downgraded"]["avg_excess"], -5.0)
        self.assertEqual(report["layers"]["high_risk_filtered"]["n"], 4)
        self.assertGreater(report["layers"]["high_risk_filtered"]["avg_gross_excess"], report["layers"]["debate_final"]["avg_gross_excess"])
        costs = [row["avg_excess"] for row in report["cost_sensitivity"].values()]
        self.assertGreaterEqual(costs[0], costs[1]); self.assertGreaterEqual(costs[1], costs[2])
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "picks.db"
            file_conn = sqlite3.connect(path)
            conn.backup(file_conn); file_conn.close()
            json_path, md_path = Path(tmp) / "report.json", Path(tmp) / "report.md"
            self.assertEqual(benchmark.main(["--sqlite", str(path), "--json-out", str(json_path), "--md-out", str(md_path)]), 0)
            self.assertIn(10, [r["horizon"] for r in json.loads(json_path.read_text())["reports"]])
            self.assertIn("成本压力矩阵", md_path.read_text())

    def test_legacy_schema_reports_available_layers(self) -> None:
        conn = self.database(legacy=True)
        self.addCleanup(conn.close)
        report = benchmark.build_report(conn)
        self.assertEqual([row["horizon"] for row in report["reports"]], [5])
        result = report["reports"][0]
        self.assertFalse(result["schema"]["has_pre_debate"])
        self.assertFalse(result["schema"]["high_risk_filter_available"])
        self.assertEqual(result["layers"]["ai_override"]["n"], 5)
        self.assertEqual(result["layers"]["high_risk_filtered"]["n"], 0)


if __name__ == "__main__":
    unittest.main()
