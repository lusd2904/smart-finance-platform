from __future__ import annotations

import json
import re
import sqlite3
import tempfile
import unittest
from contextlib import chdir
from pathlib import Path

from scripts import baseline_coverage_report as baseline
from scripts import sentiment_eval_benchmark as benchmark
from scripts import sql_migrate

ROOT = Path(__file__).resolve().parents[1]


class SqlMigrationTests(unittest.TestCase):
    def test_new_sql_splits_and_create_table_contracts(self) -> None:
        path = ROOT / "sql/fix-20261216-stock-selection-sentiment-opt.sql"
        text = path.read_text(encoding="utf-8")
        self.assertNotRegex(text, r"(?im)^\s*DELIMITER\b")
        statements = sql_migrate.split_mysql_statements(text)
        self.assertGreater(len(statements), 30)
        creates = re.findall(r"(?is)CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+.*?\)\s*ENGINE=InnoDB\s+DEFAULT\s+CHARSET=utf8mb4", text)
        self.assertEqual(len(creates), 5)
        self.assertEqual(len(re.findall(r"(?i)CREATE\s+TABLE\b", text)), len(creates))
        self.assertNotIn("<CHANGE_ME", text)
        self.assertNotRegex(text, r"(?is)ON\s+DUPLICATE\s+KEY\s+UPDATE[^;]*\bcreate_time\s*=")


class BaselineReportTests(unittest.TestCase):
    def test_sqlite_coverage_and_output(self) -> None:
        conn = sqlite3.connect(":memory:")
        self.addCleanup(conn.close)
        conn.executescript("""
          CREATE TABLE algo_ml_model_eval(market TEXT,horizon INT,as_of TEXT,rank_ic_mean REAL,dsr REAL,calibrated_brier REAL,psi_max REAL,fold_metrics_json TEXT,sample_days INT,gate_passed INT);
          INSERT INTO algo_ml_model_eval VALUES('US',5,'2026-01-01',0.2,0.7,0.1,0.05,'[]',30,1);
          CREATE TABLE algo_ml_prediction(market TEXT,horizon INT,trade_date TEXT,symbol TEXT);
          INSERT INTO algo_ml_prediction VALUES('US',5,'2026-01-01','ABC');
          CREATE TABLE market_price_history_daily(market TEXT,trade_date TEXT,symbol TEXT,volume REAL);
          INSERT INTO market_price_history_daily VALUES('US','2026-01-01','ABC',0),('US','2026-01-01','DEF',10);
          CREATE TABLE quant_universe_snapshot(market TEXT,trade_date TEXT,symbol TEXT);
          INSERT INTO quant_universe_snapshot VALUES('US','2026-01-01','ABC');
          CREATE TABLE sentiment_news(pub_time TEXT,create_time TEXT,analyzed_time TEXT);
          INSERT INTO sentiment_news VALUES(NULL,'2026-01-01 00:00:00','2026-01-01 01:00:00');
          CREATE TABLE sentiment_event_cluster(absa_status TEXT,create_time TEXT);
          INSERT INTO sentiment_event_cluster VALUES('pending','2026-01-01 00:00:00'),('done','2026-01-01 00:00:00');
          CREATE TABLE sentiment_entity_impact(symbol TEXT,market TEXT);
          CREATE TABLE market_instrument(instrument_id INT,symbol TEXT,market TEXT);
          INSERT INTO sentiment_entity_impact VALUES('MISS','US');
        """)
        data = baseline.collect_report(conn)
        self.assertEqual(data["markets"]["US"]["evals"]["5D"]["rank_ic_mean"], 0.2)
        self.assertEqual(data["markets"]["US"]["selected_symbols"]["5D"][0]["symbol"], "ABC")
        self.assertEqual(data["markets"]["US"]["price_history"]["days"][0]["zero_volume"], 1)
        self.assertFalse(data["promotion"]["automatic_promotion_allowed"])
        self.assertIn("不可用于自动晋升", baseline.render_markdown(data))
        self.assertEqual(data["sentiment"]["news"]["empty_pub_time_ratio"], 1.0)
        self.assertEqual(len(data["sentiment"]["absa_status_counts"]), 2)
        self.assertIn("quant_universe_snapshot", data["markets"]["US"])
        self.assertEqual(data["markets"]["US"]["quant_universe_snapshot"]["completeness_status"], "unknown_without_authoritative_point_in_time_membership")
        self.assertIn("\"markets\"", json.dumps(data, ensure_ascii=False))
        with tempfile.TemporaryDirectory() as temp_dir, chdir(temp_dir):
            self.assertEqual(baseline.main(["--sqlite-db", ":memory:"]), 0)
            self.assertTrue(Path("baseline-coverage.json").is_file())
            self.assertIn("数据覆盖与基线报告", Path("baseline-coverage.md").read_text(encoding="utf-8"))


class SentimentBenchmarkTests(unittest.TestCase):
    def sample(self, i: int, title: str | None = None, group: str | None = None) -> dict:
        return {"id":f"i{i}","market":"US","pub_time":f"2026-01-{i+1:02d}T00:00:00Z","title":title or f"独立事项样本标题{i}","reprint_group":group,"gold_entities":[{"symbol":f"S{i}","market":"US"}],"gold_event_type":"announcement","gold_sentiment":"positive","gold_high_risk":i < 5}

    def test_time_split_and_reprint_leakage(self) -> None:
        rows=[self.sample(i) for i in range(10)]
        rows[0]["title"] = "公司发布季度经营业绩公告"; rows[8]["title"] = "公司发布季度经营业绩公告 更新版"
        rows[0]["reprint_group"] = rows[8]["reprint_group"] = "same-event"
        splits=benchmark.time_split(rows,.6,.2)
        self.assertTrue(any(x["id"]=="i0" for x in splits["train"] ) == any(x["id"]=="i8" for x in splits["train"]))
        if splits["train"] and splits["validation"]:
            self.assertLessEqual(max(x["pub_time"] for x in splits["train"]), min(x["pub_time"] for x in splits["validation"]))
        with self.assertRaises(ValueError): benchmark.verify_no_leakage({"train":[rows[0]],"test":[rows[8]]})

    def test_metrics_and_gate(self) -> None:
        rows=[self.sample(i) for i in range(100)]
        for i, row in enumerate(rows): row["gold_high_risk"] = i < 20
        preds={r["id"]:{"entities":[{"symbol":r["gold_entities"][0]["symbol"],"market":"US"}],"event_type":"announcement","sentiment":"positive","high_risk":r["gold_high_risk"]} for r in rows}
        report=benchmark.evaluate(rows,preds)
        self.assertEqual(report["markets"]["ALL"]["entity_precision"],1.0)
        self.assertEqual(report["markets"]["ALL"]["event_macro_f1"],1.0)
        self.assertTrue(report["markets"]["ALL"]["gate_passed"])
        # 1 FP among 101 entities remains above the 99% entity precision floor.
        preds["i0"]["entities"].append({"symbol":"FALSE","market":"US"})
        just_above = benchmark.evaluate(rows, preds)["markets"]["ALL"]
        self.assertGreaterEqual(just_above["entity_precision"], .99)
        self.assertTrue(just_above["gate_passed"])
        preds["i0"]["entities"].append({"symbol":"FALSE2","market":"US"})
        below = benchmark.evaluate(rows, preds)["markets"]["ALL"]
        self.assertLess(below["entity_precision"], .99)
        self.assertFalse(below["gate_passed"])
        preds["i0"]["entities"]=[{"symbol":r["gold_entities"][0]["symbol"],"market":"US"} for r in rows if r["id"]=="i0"]
        # 19/20 true positives plus one false alarm gives exactly 95% precision and recall.
        preds["i0"]["high_risk"] = False
        preds["i20"]["high_risk"] = True
        p95 = benchmark.evaluate(rows,preds)["markets"]["ALL"]
        self.assertAlmostEqual(p95["high_risk_precision"], .95)
        self.assertAlmostEqual(p95["high_risk_recall"], .95)
        self.assertTrue(p95["gate_passed"])
        preds["i21"]["high_risk"] = True
        self.assertFalse(benchmark.evaluate(rows,preds)["markets"]["ALL"]["gate_passed"])
        preds["i21"]["high_risk"] = False
        preds["i1"]["high_risk"] = False
        preds["i2"]["high_risk"] = False
        self.assertAlmostEqual(benchmark.evaluate(rows,preds)["markets"]["ALL"]["high_risk_recall"], .85)
        preds["i3"]["high_risk"] = False
        preds["i4"]["high_risk"] = False
        self.assertFalse(benchmark.evaluate(rows,preds)["markets"]["ALL"]["gate_passed"])

    def test_sample_dataset_contract(self) -> None:
        rows=benchmark.load_jsonl(ROOT / "docs/optimization/sentiment_eval_sample.jsonl")
        self.assertGreaterEqual(len(rows),18)
        self.assertEqual({row["market"] for row in rows},{"US","HK","CN"})
        for row in rows:
            self.assertTrue(row["gold_entities"])
            self.assertIn("role",row["gold_entities"][0])
            self.assertTrue(row["adjudicated"])
        split=benchmark.time_split(rows)
        benchmark.verify_no_leakage(split)


if __name__ == "__main__":
    unittest.main()
