import datetime as dt
import json
import math
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(__file__))

import ml_ranker  # noqa: E402
import ml_stats  # noqa: E402


class TestMLStatsAndRanker(unittest.TestCase):
    def test_purged_embargoed_walk_forward_zero_leakage(self):
        splits = ml_stats.purged_embargoed_walk_forward_splits(
            n_dates=100, n_splits=4, purge_days=5, embargo_days=2, min_train_days=30, min_test_days=8
        )
        self.assertGreaterEqual(len(splits), 3)
        for i, sp in enumerate(splits):
            tr = sp["train_idx"]
            te = sp["test_idx"]
            self.assertGreater(len(tr), 0)
            self.assertGreaterEqual(len(te), 8)
            # 严格 5D Purge 间隔：训练集最大索引与测试起点的索引差严格 > 5
            self.assertLessEqual(max(tr), te[0] - 6)
            self.assertEqual(set(tr) & set(te), set())
            if i > 0:
                prev_te = splits[i - 1]["test_idx"]
                # 折间至少保留 2D Embargo
                self.assertGreaterEqual(te[0] - prev_te[-1] - 1, 2)

    def test_purged_embargoed_cv_splits(self):
        splits = ml_stats.purged_embargoed_cv_splits(n_dates=80, n_splits=4, purge_days=5, embargo_days=2)
        self.assertEqual(len(splits), 4)
        for sp in splits:
            tr_set = set(sp["train_idx"])
            ts, te = sp["test_idx"][0], sp["test_idx"][-1] + 1
            for purged in range(max(0, ts - 5), ts):
                self.assertNotIn(purged, tr_set)
            for embargoed in range(te, min(80, te + 2)):
                self.assertNotIn(embargoed, tr_set)

    def test_deflated_sharpe_monotonic_with_trials(self):
        # 贴近实盘的温和正向日超额信号（均值约 +0.10%/日，日波动约 0.8%，年化 Sharpe ~ 2.0）
        rets = [0.0010 + 0.0080 * math.sin(i * 1.3) for i in range(90)]
        r1 = ml_stats.deflated_sharpe_ratio(rets, n_trials=1)
        r20 = ml_stats.deflated_sharpe_ratio(rets, n_trials=20)
        r200 = ml_stats.deflated_sharpe_ratio(rets, n_trials=200)
        self.assertGreater(r1["sharpe"], 1.0)
        self.assertGreater(r1["dsr"], r20["dsr"])
        self.assertGreater(r20["dsr"], r200["dsr"])
        # 高波动噪声在大量试探下 DSR 应显著受罚低于 0.5
        noise = [0.0004 + 0.015 * math.sin(i * 1.7) for i in range(60)]
        r_noise = ml_stats.deflated_sharpe_ratio(noise, n_trials=100)
        self.assertLess(r_noise["dsr"], 0.50)

    def test_benjamini_hochberg_fdr(self):
        qs = ml_stats.benjamini_hochberg_fdr([0.01, 0.04, 0.03, 0.50])
        self.assertAlmostEqual(qs[0], 0.04, places=5)
        self.assertAlmostEqual(qs[1], 0.053333, places=5)
        self.assertAlmostEqual(qs[2], 0.053333, places=5)
        self.assertAlmostEqual(qs[3], 0.5, places=5)

    def test_psi_distribution_drift(self):
        base = [((i * 17) % 100) / 100.0 for i in range(200)]
        same = [((i * 19) % 100) / 100.0 for i in range(100)]
        shifted = [0.75 + ((i * 7) % 25) / 100.0 for i in range(100)]
        psi_res = ml_stats.compute_feature_psi(
            {"f_stable": base, "f_drift": base},
            {"f_stable": same, "f_drift": shifted},
        )
        self.assertLess(psi_res["features"]["f_stable"]["psi"], 0.10)
        self.assertEqual(psi_res["features"]["f_stable"]["status"], "ok")
        self.assertGreaterEqual(psi_res["features"]["f_drift"]["psi"], 0.25)
        self.assertEqual(psi_res["features"]["f_drift"]["status"], "drift")
        self.assertEqual(psi_res["status"], "drift")

    @unittest.skipIf(ml_stats.IsotonicRegression is None or ml_stats.LogisticRegression is None, "scikit-learn unavailable on host")
    def test_calibration_improves_or_keeps_valid_brier(self):
        # 构造未校准但与正类强正相关的打分，校准后 Brier 应低且单调合理
        scores = []
        ys = []
        for i in range(160):
            s = -3.0 + 6.0 * (i / 159.0)
            y = 1 if (s > 0.2 or (abs(s) <= 0.2 and i % 3 == 0)) else 0
            scores.append(s)
            ys.append(y)
        res = ml_stats.evaluate_calibration_oos(scores, ys)
        self.assertIn(res["method"], ("isotonic", "platt"))
        self.assertIsNotNone(res["raw_brier"])
        self.assertIsNotNone(res["calibrated_brier"])
        self.assertLess(res["calibrated_brier"], 0.15)
        probs = ml_stats.apply_calibrator(res["calibrator"], [-2.5, 0.0, 2.5])
        self.assertLess(probs[0], probs[2])

    @unittest.skipIf(
        ml_ranker.np is None or ml_ranker.Ridge is None or ml_ranker.lgb is None,
        "numpy/sklearn/lightgbm unavailable on host",
    )
    def test_end_to_end_ridge_lgbm_shap_additive(self):
        import random

        rng = random.Random(20261206)
        panels = []
        # 生成 75 个交易日 × 24 只标的，行业中性收益主要由 ret_20d (+1.2) 与 sent_score (+0.8) 驱动
        for d in range(75):
            td = f"2026-{(d // 25) + 1:02d}-{(d % 25) + 1:02d}"
            rows = []
            for s in range(24):
                x = [round(rng.gauss(0.0, 1.0), 4) for _ in ml_ranker.FEATURE_NAMES]
                raw_f = {feat: x[j] for j, feat in enumerate(ml_ranker.FEATURE_NAMES)}
                # 最后一个交易日留作无标签最新预测截面，前 70 天有标签
                target = None
                if d < 70:
                    target = round(1.2 * x[1] + 0.8 * x[9] - 0.5 * x[4] + rng.gauss(0.0, 0.4), 4)
                rows.append(
                    {
                        "symbol": f"S{s:02d}",
                        "name": f"标的{s:02d}",
                        "industry": "Tech" if s < 12 else "Finance",
                        "raw_features": raw_f,
                        "x": x,
                        "target_excess": target,
                    }
                )
            panels.append({"trade_date": td, "rows": rows})

        res = ml_ranker.train_and_evaluate_panel("US", 5, panels, purge_days=5, embargo_days=2)
        self.assertGreaterEqual(len(res["evals"]), 3)  # ridge, lgbm_ranker, ensemble
        ens_eval = [e for e in res["evals"] if e[2] == "ensemble"][0]
        self.assertGreater(ens_eval[9], 0.25)  # rank_ic_mean 显著为正
        self.assertEqual(ens_eval[21], 1)      # gate_passed == 1

        preds = res["predictions"]
        self.assertEqual(len(preds), 24)
        for row in preds:
            shap_base = row[14]
            shap_obj = json.loads(row[15])
            total_shap = sum(it["shap"] for it in shap_obj["items"])
            # 验证 TreeSHAP + 线性 SHAP 精确可加性
            self.assertAlmostEqual(shap_base + total_shap, shap_obj["predictedValue"], places=2)
            self.assertEqual(len(shap_obj["items"]), len(ml_ranker.FEATURE_NAMES))
            self.assertTrue(math.isfinite(row[9]))  # ensemble_score

    def test_ai_ab_attribution_triggers_degrade_and_recovers(self):
        # 场景 1：AI 覆写长期显著跑输纯规则（25 期，每期 AI 上调差股、规则选优股）-> 触发 ai_degraded=1
        bad_rows = []
        for pid in range(1, 26):
            td = f"2026-10-{pid:02d}"
            # AI 把低分股覆写为 买入（负超额 -2.5%），把高分股降级为 回避（正超额 +1.8%）
            bad_rows.append((pid, td, "BAD1", "ai", "买入", "观望", 48.0, "HOLD", -2.5))
            bad_rows.append((pid, td, "BAD2", "ai", "关注", "回避", 42.0, "HOLD", -2.0))
            bad_rows.append((pid, td, "GOOD1", "ai", "回避", "买入", 78.0, "BUY", 1.8))
            bad_rows.append((pid, td, "GOOD2", "ai", "观望", "关注", 66.0, "HOLD", 1.5))

        db_bad, _ = ml_ranker.evaluate_ai_ab_rows("US", bad_rows)
        self.assertEqual(db_bad[13], 1)  # ai_degraded == 1
        self.assertLess(db_bad[8], -0.30)  # delta_alpha
        self.assertLess(db_bad[11], -1.65)  # t_stat

        # 场景 2：AI 覆写正增益 -> ai_degraded=0
        good_rows = []
        for pid in range(1, 26):
            td = f"2026-10-{pid:02d}"
            good_rows.append((pid, td, "WIN1", "ai", "买入", "观望", 52.0, "HOLD", 2.4))
            good_rows.append((pid, td, "LOSE1", "ai", "回避", "买入", 74.0, "BUY", -1.2))
        db_good, _ = ml_ranker.evaluate_ai_ab_rows("CN", good_rows)
        self.assertEqual(db_good[13], 0)
        self.assertGreater(db_good[8], 0.0)


class TestMarketPanelAdjustments(unittest.TestCase):
    def _load_panels(self, *, market="US", factor_market=True, source_column=True,
                     mixed_sources=False, short_rows=False, factors_missing=False,
                     factor_error=None, rating_market=True):
        now = dt.datetime(2026, 12, 14)
        cutoff = now.date() - dt.timedelta(days=ml_ranker.LOOKBACK_CAL_DAYS)
        split_day = (cutoff + dt.timedelta(days=23)).isoformat()
        self.queries = []

        def columns(_c, table):
            if table == "market_adj_factor":
                return set() if factors_missing else {"symbol", "trade_date", "total_adj_factor"} | ({"market"} if factor_market else set())
            if table == "market_price_history_daily":
                return {"source"} if source_column else set()
            if table == "research_company_rating":
                return {"symbol", "total_score"} | ({"market"} if rating_market else set())
            return set()

        def query(_c, sql, args=None):
            self.queries.append((sql, args))
            if "AS avg_dv" in sql:
                return [("AAA", "示例")]
            if "FROM market_price_history_daily" in sql:
                self.assertEqual(", source" in sql, source_column)
                rows = []
                for i in range(31):
                    adjusted = mixed_sources and i % 2 == 0
                    price = 50.0 if adjusted or i >= 23 else 100.0
                    row = ("AAA", (cutoff + dt.timedelta(days=i)).isoformat(), price, price, price, price, 1000.0, 100000.0)
                    if source_column and not short_rows:
                        row += ("yahoo|QfQ" if adjusted else "yahoo",)
                    rows.append(row)
                return rows
            if "FROM market_adj_factor" in sql:
                anchor = "INNER JOIN" in sql
                if factor_error == ("anchor" if anchor else "window"):
                    raise RuntimeError("模拟因子查询失败")
                expected_args = ([market] if factor_market else []) + [cutoff.isoformat(), "AAA"]
                if anchor and factor_market:
                    expected_args.append(market)
                self.assertEqual(args, expected_args)
                if factor_market:
                    self.assertIn("WHERE market=%s AND trade_date", sql)
                    if anchor:
                        self.assertIn("WHERE a.market=%s AND", sql)
                else:
                    self.assertNotIn("market=%s", sql)
                if anchor:
                    self.assertIn("SELECT symbol, MAX(trade_date)", sql)
                    self.assertIn("GROUP BY symbol", sql)
                    self.assertIn("total_adj_factor>0", sql)
                    return [("AAA", (cutoff - dt.timedelta(days=10)).isoformat(), 2.0)]
                # 重复同日因子也不能改变复权序列。
                return [("AAA", split_day, 4.0), ("AAA", split_day, 4.0)]
            if "FROM research_company_rating" in sql:
                self.assertEqual("AND market=%s" in sql, rating_market)
                self.assertEqual(args, ["AAA", market] if rating_market else ["AAA"])
                return [("AAA", {"US": 70.0, "HK": 80.0, "CN": 90.0}[market])]
            return []

        with mock.patch.object(ml_ranker, "_q", side_effect=query), \
             mock.patch.object(ml_ranker, "_table_columns", side_effect=columns), \
             mock.patch.object(ml_ranker, "_now_utc_naive", return_value=now), \
             mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1), \
             mock.patch.object(ml_ranker, "_mad_winsorize_and_neutralize", side_effect=lambda fs, _inds: [[0.0] * len(ml_ranker.FEATURE_NAMES) for _ in fs]):
            panels, n = ml_ranker._load_market_panels(object(), market, [5])
        self.assertEqual(n, 1)
        self.assertTrue(panels)
        return panels

    def test_anchor_prevents_false_split_gap_for_both_factor_schemas(self):
        for has_market in (True, False):
            with self.subTest(factor_market=has_market):
                panels = self._load_panels(factor_market=has_market)
                for panel in panels:
                    row = panel["rows"][0]
                    self.assertAlmostEqual(row["raw_features"]["ret_20d"], 0.0)
                    self.assertAlmostEqual(row["raw_features"]["vol_20d"], 0.0)
                    if row["fwd"][5] is not None:
                        self.assertAlmostEqual(row["fwd"][5], 0.0)
                self.assertEqual(sum("FROM market_adj_factor" in sql for sql, _ in self.queries), 2)

    def test_mixed_qfq_and_raw_rows_share_one_price_basis(self):
        panels = self._load_panels(mixed_sources=True)
        for panel in panels:
            row = panel["rows"][0]
            self.assertAlmostEqual(row["raw_features"]["ret_5d"], 0.0)
            self.assertAlmostEqual(row["raw_features"]["ret_20d"], 0.0)
            if row["fwd"][5] is not None:
                self.assertAlmostEqual(row["fwd"][5], 0.0)

    def test_ratings_are_market_scoped_and_support_legacy_schema(self):
        for market, score in (("US", 70.0), ("HK", 80.0), ("CN", 90.0)):
            with self.subTest(market=market):
                panels = self._load_panels(market=market)
                self.assertEqual(panels[0]["rows"][0]["raw_features"]["fundamental_score"], score)
        self._load_panels(rating_market=False)

    def test_missing_factor_table_and_source_column_degrade(self):
        self._load_panels(factors_missing=True, source_column=False)
        self.assertFalse(any("FROM market_adj_factor" in sql for sql, _ in self.queries))
        panels = self._load_panels(source_column=False)
        self.assertTrue(all(abs(p["rows"][0]["raw_features"]["ret_20d"]) < 1e-9 for p in panels))
        self._load_panels(short_rows=True)

    def test_factor_query_errors_log_warning_and_degrade(self):
        for query in ("window", "anchor"):
            with self.subTest(query=query), self.assertLogs("ml_ranker", level="WARNING") as logs:
                self._load_panels(factor_error=query)
            self.assertIn("模拟因子查询失败", logs.output[0])
            self.assertIn("market=US", logs.output[0])

    def test_ratio_lookup_conservative_fallback_and_qfq(self):
        series = [("2026-01-01", 2.0), ("2026-02-01", 4.0)]
        dates = ["2025-12-31", "2026-01-01", "2026-01-31", "2026-02-01"]
        self.assertEqual(ml_ranker._adj_ratios_to_latest(series, dates), [1.0, 0.5, 0.5, 1.0])
        self.assertEqual(ml_ranker._adj_ratios_to_latest(series, dates, [None, "yahoo|qfq", "stooq|QFQ", "yahoo"]), [1.0, 1.0, 1.0, 1.0])
        self.assertEqual(ml_ranker._adj_ratios_to_latest([], dates), [1.0] * 4)
        self.assertEqual(ml_ranker._adj_ratios_to_latest([("2026-01-01", 0.0), ("2026-02-01", 4.0)], ["2026-01-05", "2026-02-01"]), [1.0, 1.0])


if __name__ == "__main__":
    unittest.main()
