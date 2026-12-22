import datetime as dt
import json
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(__file__))
import ml_ranker
import ml_stats


class _Cursor:
    def __init__(self, owner):
        self.owner = owner

    def __enter__(self):
        return self

    def __exit__(self, *_args):
        return False

    def executemany(self, sql, rows):
        self.owner.writes.append((sql, list(rows)))


class _Connection:
    def __init__(self):
        self.writes = []

    def cursor(self):
        return _Cursor(self)


class TestFeatureGates(unittest.TestCase):
    def test_dead_negative_positive_and_neutral_features(self):
        xs, ys, dates = [], [], []
        for day in range(12):
            for rank in range(12):
                y = rank + day * 0.01
                xs.append([2.0, -rank, rank, ((rank * 5 + day * 3) % 12)])
                ys.append(y)
                dates.append(f"2026-01-{day + 1:02d}")
        gates = ml_stats.compute_fold_feature_gates(xs, ys, dates)
        self.assertEqual(gates, [0.0, 1.0, 1.0, 1.0])

    def test_invalid_input_is_safe(self):
        self.assertEqual(ml_stats.compute_fold_feature_gates([], []), [])
        self.assertEqual(ml_stats.compute_fold_feature_gates([[1, 2]], [1, 2]), [1.0, 1.0])
        gates = ml_stats.compute_fold_feature_gates([[float('nan'), 1], [float('inf'), 2]], [1, 2])
        self.assertEqual(gates, [0.0, 0.0])


@unittest.skipIf(ml_ranker.np is None, "numpy unavailable")
class TestFoldGateLeakage(unittest.TestCase):
    @staticmethod
    def panels(flip_test):
        panels = []
        for day in range(51):
            rows = []
            for stock in range(12):
                x = [float(((stock * (j + 3) + day * (j + 1)) % 17) - 8) for j in range(len(ml_ranker.FEATURE_NAMES))]
                target = sum((j + 1) * x[j] for j in range(5)) / 8.0 + stock * 0.03
                if day < 50:
                    if flip_test and day in range(29, 35):
                        target = -target
                else:
                    target = None
                rows.append({"symbol": f"S{stock:02d}", "name": "", "industry": "I",
                             "raw_features": {name: x[j] for j, name in enumerate(ml_ranker.FEATURE_NAMES)},
                             "x": x, "target_excess": target})
            panels.append({"trade_date": (dt.date(2026, 1, 1) + dt.timedelta(days=day)).isoformat(), "rows": rows})
        return panels

    def test_test_labels_do_not_change_first_fold_gates_alpha_or_weights(self):
        if ml_ranker.Ridge is None:
            self.skipTest("scikit-learn unavailable")
        with mock.patch.object(ml_ranker, "_fit_lgbm_ranker", return_value=None), \
             mock.patch.object(ml_ranker, "_fit_lgbm_regressor", return_value=None):
            a = ml_ranker.train_and_evaluate_panel("US", 5, self.panels(False), purge_days=2, embargo_days=1)
            b = ml_ranker.train_and_evaluate_panel("US", 5, self.panels(True), purge_days=2, embargo_days=1)
        self.assertTrue(a["evals"] and b["evals"])
        eval_a = next(row for row in a["evals"] if row[2] == "ensemble")
        eval_b = next(row for row in b["evals"] if row[2] == "ensemble")
        first_a, first_b = json.loads(eval_a[20])[0], json.loads(eval_b[20])[0]
        for key in ("featureGates", "activeFeatures", "shrunkFeatures", "alpha", "ensembleRidgeWeight"):
            self.assertEqual(first_a[key], first_b[key])


class TestMultiHorizonAttribution(unittest.TestCase):
    def _run(self, runner, include_10):
        conn = _Connection()
        backtest_cols = {"item_id", "ret_5d", "bench_5d"}
        if include_10:
            backtest_cols |= {"ret_10d", "bench_10d"}
        table_name = "algo_debate_ab_attribution" if runner is ml_ranker.run_debate_ab_attribution else "algo_ai_ab_attribution"
        table_cols = ({"market", "horizon", "as_of", "window_days", "sample_picks", "downgrade_count",
                       "pre_debate_avg_excess", "post_debate_avg_excess", "delta_alpha", "t_stat", "p_value",
                       "debate_degraded", "degrade_reason", "detail_json", "update_time"} if table_name.startswith("algo_debate")
                      else {"market"})
        item_cols = {"pick_id", "item_id", "symbol", "recommendation", "pick_score", "signal",
                     "pre_debate_recommendation", "debate_downgraded", "market", "source", "rule_recommendation"}

        def columns(_conn, table):
            return table_cols if table == table_name else backtest_cols if table == "algo_pick_backtest" else item_cols

        def query(_conn, sql, _args=None):
            horizon = 10 if "ret_10d" in sql else 5
            return [(1, "2026-11-01", "A", "买入", "买入", 0, 80.0, "BUY", float(horizon))]

        with mock.patch.object(ml_ranker, "_table_columns", side_effect=columns), mock.patch.object(ml_ranker, "_q", side_effect=query):
            runner(conn)
        return [int(row[1]) for _, batch in conn.writes for row in batch]

    def test_both_horizons_when_available_and_five_day_fallback(self):
        for runner in (ml_ranker.run_ai_ab_attribution, ml_ranker.run_debate_ab_attribution):
            with self.subTest(runner=runner.__name__):
                self.assertEqual(self._run(runner, True), [5, 10] * 3)
                self.assertEqual(self._run(runner, False), [5] * 3)


class TestCrossSectionZArrayLike(unittest.TestCase):
    def test_accepts_array_like_raising_on_bool(self):
        class _FakeNdarray:
            def __init__(self, data):
                self._data = data

            def __bool__(self):
                raise ValueError("The truth value of an array with more than one element is ambiguous")

            def __iter__(self):
                return iter(self._data)

        zs, mu, sd = ml_ranker._cross_section_z(_FakeNdarray([1.0, 2.0, 3.0]))
        self.assertAlmostEqual(mu, 2.0, places=6)
        self.assertGreater(sd, 0.0)
        self.assertAlmostEqual(sum(zs), 0.0, places=6)
        self.assertAlmostEqual(zs[0], -zs[2], places=6)
        self.assertEqual(ml_ranker._cross_section_z(_FakeNdarray([])), ([], 0.0, 1.0))


if __name__ == "__main__":
    unittest.main()
