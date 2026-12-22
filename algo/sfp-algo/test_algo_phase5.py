"""Phase 5 microstructure and signal integration regressions."""
import datetime as dt
import sys
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import algo  # noqa: E402


class Phase5Tests(unittest.TestCase):
    def test_micro_features_calculates_factors_and_bounds_score(self):
        bars = []
        for i in range(60):
            price = 100 + i * (0.1 if i < 30 else 0.25)
            bars.append((dt.datetime(2026, 12, 21, 9, i), price, price + .2, price - .1, price + .1, 100 + i))
        features = algo.micro_features(bars)
        for name in ("open30_ret", "close30_ret", "open_close_div", "vwap_dev_pct",
                     "vwap_support_ratio", "realized_jump_vol", "vol_concentration_hhi", "micro_score"):
            self.assertIn(name, features)
        self.assertGreater(features["close30_ret"], features["open30_ret"])
        self.assertGreater(features["vwap_support_ratio"], .5)
        self.assertGreater(features["vol_concentration_hhi"], 0)
        self.assertGreaterEqual(features["micro_score"], -50)
        self.assertLessEqual(features["micro_score"], 50)

    def test_micro_features_jump_volatility_and_empty_input(self):
        bars = [(i, 100, 102, 98, close, 10) for i, close in enumerate((100, 100, 110, 100, 100))]
        self.assertGreater(algo.micro_features(bars)["realized_jump_vol"], 0)
        self.assertEqual(algo.micro_features([])["micro_score"], 0)

    def test_micro_skips_when_either_table_is_missing(self):
        with mock.patch.object(algo, "table_columns", return_value=set()):
            self.assertIn("schema unavailable", algo.micro(object()))

    def test_micro_persists_bar_count_and_refreshes_only_with_more_bars(self):
        daily_cols = {"market", "symbol", "trade_date", "bar_count", "open30_ret", "close30_ret",
                      "open_close_div", "vwap_dev_pct", "vwap_support_ratio", "realized_jump_vol",
                      "vol_concentration_hhi", "micro_score"}
        minute_cols = {"market", "symbol", "trade_date", "bar_time", "open_price", "high_price",
                       "low_price", "close_price", "volume"}
        bars = [(i, 100, 101, 99, 100 + i / 10, 10) for i in range(4)]
        statements, writes = [], []

        def query(_conn, sql, args=None):
            statements.append(sql)
            if sql.startswith("SELECT DISTINCT trade_date"):
                return [("2026-12-22",)]
            if sql.startswith("SELECT m.symbol,COUNT(*)"):
                return [("AAA", 4)]
            if sql.startswith("SELECT bar_time"):
                return bars
            return []

        def execute(_conn, sql, rows):
            writes.extend(rows)
            statements.append(sql)

        def columns(_conn, table):
            return daily_cols if table == "market_microstructure_daily" else minute_cols

        with mock.patch.object(algo, "table_columns", side_effect=columns), \
             mock.patch.object(algo, "q", side_effect=query), \
             mock.patch.object(algo, "ex", side_effect=execute):
            result = algo.micro(object())

        self.assertEqual(result, "micro rows=3")
        self.assertEqual(len(writes[0]), 12)
        self.assertEqual(writes[0][3], 4)
        insert_sql = next(sql for sql in statements if sql.startswith("INSERT INTO market_microstructure_daily"))
        self.assertIn("bar_count", insert_sql)
        self.assertIn("VALUES(bar_count)>bar_count", insert_sql)
        self.assertIn("COUNT(*)>=4", next(sql for sql in statements if sql.startswith("SELECT m.symbol")))

    def test_news_debate_converges_sentiment_and_increases_disagreement(self):
        # Verify the signal policy directly while keeping DB-backed sentiment inputs out of this test.
        converged, disagreement = algo.adjust_sentiment_for_news(80, [{"burst_z": 1, "direction": "多空激辩", "disagreement": .7}])
        self.assertEqual(converged, 24.0)
        self.assertEqual(disagreement, .7)
        self.assertEqual(algo.adjust_sentiment_for_news(-80, [{"burst_z": 3, "direction": "利好爆发", "disagreement": .4}]), (-44.0, .4))
        self.assertEqual(algo.adjust_sentiment_for_news(80, [{"disagreement": .2}]), (80, .2))

    def test_anomaly_microstructure_thresholds(self):
        base = algo.classify_anomaly_features(3, .1, 1, .3, 0, False)
        self.assertEqual(base["anomaly_type"], "breakout_up")
        self.assertEqual(algo.apply_micro_anomaly_type("stalling_distribution", .8, 1.2), "breakout_up")
        self.assertEqual(algo.apply_micro_anomaly_type("breakout_up", -.8, -1.2), "stalling_distribution")
        self.assertEqual(algo.apply_micro_anomaly_type("breakout_up", .8, -1.2), "breakout_up")
        self.assertEqual(algo.apply_micro_anomaly_type("breakout_up", None, -1.2), "breakout_up")


if __name__ == "__main__":
    unittest.main()
