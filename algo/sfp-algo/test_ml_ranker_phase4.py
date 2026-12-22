import math
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(__file__))
import ml_ranker
import ml_stats


class TestPhase4PurePython(unittest.TestCase):
    def test_conformal_interval_is_finite_and_80_percent_quantile(self):
        result = ml_stats.conformal_interval([1, 2, 3, 4, 5], [1, 1, 1, 1, 1])
        self.assertEqual(result["coverage"], 0.8)
        self.assertEqual(result["radius"], 4)
        self.assertEqual(ml_stats.conformal_interval([], [])["n"], 0)

    def test_quantile_monotonicity_and_block_statistic(self):
        preds = [float(i) for i in range(60)]
        targets = [float(i) + (0.01 if i % 2 else 0.0) for i in range(60)]
        dates = [f"d{i // 10}" for i in range(60)]
        result = ml_stats.evaluate_quantile_monotonicity(preds, targets, dates, bootstrap_samples=40)
        self.assertEqual(len(result["quantile_means"],), 10)
        self.assertGreater(result["top_bottom_spread"], 0)
        self.assertGreater(result["spearman"], 0.99)
        self.assertTrue(0 <= result["bootstrap_p"] <= 1)

    def test_paired_test_uses_hac_and_handles_short_series(self):
        self.assertEqual(ml_stats.paired_t_test([1.0])[0], None)
        stat, p_value = ml_stats.paired_t_test([0.2 + 0.02 * math.sin(i) for i in range(40)])
        self.assertGreater(stat, 0)
        self.assertTrue(0 <= p_value <= 1)

    def test_negative_feature_signal_is_not_automatically_gated(self):
        if ml_stats.np is None:
            self.skipTest("numpy unavailable")
        x = [[float(i)] for i in range(80)]
        y = [-float(i) for i in range(80)]
        gates = ml_stats.compute_fold_feature_gates(x, y)
        self.assertEqual(gates, [1.0])

    def test_training_target_winsorization_does_not_touch_inputs(self):
        if ml_ranker.np is None:
            self.skipTest("numpy unavailable")
        y = ml_ranker.np.asarray([-1000.0] + list(range(99)), dtype=float)
        clipped = ml_ranker._winsorize_training_targets(y)
        self.assertEqual(y[0], -1000.0)
        self.assertGreater(clipped[0], y[0])

    def test_rank_labels_use_average_rank_ties_and_ten_bins(self):
        self.assertEqual(ml_ranker._relevance_labels_5bins([0, 0, 0, 0, 0]), [2] * 5)
        labels = ml_ranker._relevance_labels_5bins(list(range(30)))
        self.assertEqual(max(labels), 9)
        self.assertEqual(min(labels), 0)

    def test_trimmed_mean_limits_outlier_influence(self):
        self.assertAlmostEqual(ml_ranker._trimmed_mean([0, 1, 2, 100]), 1.5)

    def test_execution_keeps_extreme_but_finite_returns(self):
        bars = [(f"d{i}", 100.0, 100.0, 100.0, 100.0, 1000.0, 100000.0) for i in range(8)]
        bars[1] = ("d1", 100.0, 100.0, 100.0, 100.0, 1000.0, 100000.0)
        bars[5] = ("d5", 300.0, 300.0, 300.0, 300.0, 1000.0, 100000.0)
        result = ml_ranker.simulate_holding_execution(bars, None, 0, 5, "US")
        self.assertTrue(result["filled"])
        self.assertEqual(result["gross_return_pct"], 200.0)

    def test_new_feature_names_and_optional_dependency_import(self):
        expected = {"parkinson_vol_20d", "downside_semivol_20d", "amihud_20d",
                    "volume_price_corr_20d", "idio_momentum_60d"}
        self.assertTrue(expected.issubset(set(ml_ranker.FEATURE_NAMES)))
        self.assertEqual(set(ml_ranker.FEATURE_NAMES), set(ml_ranker.FEATURE_LABELS))


if __name__ == "__main__":
    unittest.main()
