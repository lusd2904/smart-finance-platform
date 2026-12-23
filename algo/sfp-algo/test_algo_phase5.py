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

    def test_micro_task_disabled_as_safe_skipped_alias(self):
        # Q-07: 以 market-worker 为 market_microstructure_daily 唯一真源；保留 CLI 别名安全返回 skipped 且零写库
        self.assertIn("micro", algo.TASKS)
        with mock.patch.object(algo, "q", side_effect=AssertionError("micro must not query DB")), \
             mock.patch.object(algo, "ex", side_effect=AssertionError("micro must not write DB")):
            result = algo.micro(object())
        self.assertIn("skipped", result)
        self.assertIn("market-worker", result)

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
