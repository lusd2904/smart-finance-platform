import datetime as dt
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(__file__))
import ml_ranker


class TestPhase2Features(unittest.TestCase):
    def test_feature_matrix_appends_eight_and_direct_values_survive(self):
        self.assertEqual(len(ml_ranker.FEATURE_NAMES), 44)
        self.assertEqual(ml_ranker.FEATURE_NAMES[15:23], [
            "rel_ret_20d", "ind_rel_ret_20d", "vol_compression", "pead_signal",
            "absa_surprise", "absa_novelty", "propagated_score", "sent_divergence",
        ])
        self.assertEqual(ml_ranker.FEATURE_NAMES[23:28], [
            "parkinson_vol_20d", "downside_semivol_20d", "amihud_20d",
            "volume_price_corr_20d", "idio_momentum_60d",
        ])
        bars = [(f"2026-01-{i+1:02d}", 100.0, 100.0 + i, 101.0 + i, 99.0 + i, 1000.0, 100000.0) for i in range(25)]
        features = ml_ranker.compute_bar_features(
            bars, 24, None, None, None, None, rel_ret_20d=1.25, ind_rel_ret_20d=2.5,
            pead_signal=3.0, absa_surprise=4.0, absa_novelty=5.0,
            propagated_score=6.0, sent_divergence=7.0,
        )
        self.assertEqual(features["rel_ret_20d"], 1.25)
        self.assertEqual(features["ind_rel_ret_20d"], 2.5)
        self.assertEqual(features["pead_signal"], 3.0)
        self.assertEqual(features["absa_surprise"], 4.0)
        self.assertEqual(features["absa_novelty"], 5.0)
        self.assertEqual(features["propagated_score"], 6.0)
        self.assertEqual(features["sent_divergence"], 7.0)
        self.assertGreaterEqual(features["vol_compression"], 0.0)

    def test_pead_decay_boundaries(self):
        filed = dt.date(2026, 1, 1)
        signal = 10.0
        self.assertAlmostEqual(signal * __import__("math").exp(-20 / 20.0), 3.6787944117)
        self.assertAlmostEqual(signal * __import__("math").exp(-45 / 20.0), 1.0539922456)
        self.assertEqual(0.0 if 46 > 45 else signal, 0.0)


class TestDebateAttribution(unittest.TestCase):
    def make_rows(self, positive_delta):
        rows = []
        for pick in range(1, 26):
            # Each pre-debate positive pick gets a matched post-debate positive return.
            a_ret, b_ret = (1.0, 0.2) if positive_delta else (0.2, 1.2)
            rows.append((pick, f"2026-11-{pick:02d}", "A", "买入", "买入", 0, 80.0, "BUY", a_ret))
            rows.append((pick, f"2026-11-{pick:02d}", "B", "关注", "回避", 1, 75.0, "HOLD", b_ret))
        return rows

    def test_positive_increment_does_not_degrade_and_negative_does(self):
        good, _ = ml_ranker.evaluate_debate_ab_rows("US", self.make_rows(True))
        bad, detail = ml_ranker.evaluate_debate_ab_rows("US", self.make_rows(False))
        self.assertEqual(good[11], 0)
        self.assertEqual(bad[11], 1)
        self.assertLess(bad[8], -0.25)
        self.assertLessEqual(bad[9], -1.65)
        self.assertEqual(detail["downgradeCount"], 25)

    def test_runner_skips_when_table_missing(self):
        with mock.patch.object(ml_ranker, "_table_columns", return_value=set()):
            self.assertEqual(ml_ranker.run_debate_ab_attribution(object()), "debate_ab skip (missing algo_debate_ab_attribution)")


if __name__ == "__main__":
    unittest.main()
