import datetime as dt
import json
import math
import os
import sqlite3
import sys
import unittest
from unittest import mock
from contextlib import closing

sys.path.insert(0, os.path.dirname(__file__))

import ml_ranker  # noqa: E402
import ml_stats  # noqa: E402


class TestMLStatsAndRanker(unittest.TestCase):
    def test_model_version_matches_point_in_time_23_feature_schema(self):
        self.assertEqual(ml_ranker.MODEL_VERSION, "p16-v1")
        self.assertEqual(len(ml_ranker.FEATURE_NAMES), 44)
        self.assertEqual(set(ml_ranker.FEATURE_LABELS), set(ml_ranker.FEATURE_NAMES))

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

        self.assertEqual(len(ml_ranker.FEATURE_NAMES), 44)
        self.assertEqual(set(ml_ranker.FEATURE_LABELS), set(ml_ranker.FEATURE_NAMES))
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
                    target = round(1.2 * x[1] + 0.8 * x[9] - 0.5 * x[4] + 0.4 * x[12] + 0.3 * x[13] + 0.5 * x[14] + rng.gauss(0.0, 0.4), 4)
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
        self.assertEqual({e[2] for e in res["evals"]}, {"ridge", "lgbm_ranker", "lgbm_regressor", "ensemble"})
        for evaluation in res["evals"]:
            self.assertEqual(set(json.loads(evaluation[19])), set(ml_ranker.FEATURE_NAMES))
        ens_eval = [e for e in res["evals"] if e[2] == "ensemble"][0]
        self.assertGreater(ens_eval[9], 0.25)  # rank_ic_mean 显著为正
        self.assertEqual(ens_eval[21], 1)      # gate_passed == 1

        preds = res["predictions"]
        self.assertEqual(len(preds), 24)
        for row in preds:
            self.assertEqual(row[6], ml_ranker.MODEL_VERSION)
            shap_base = row[14]
            shap_obj = json.loads(row[15])
            total_shap = sum(it["shap"] for it in shap_obj["items"])
            # 验证 TreeSHAP + 线性 SHAP 精确可加性
            self.assertAlmostEqual(shap_base + total_shap, shap_obj["predictedValue"], places=2)
            self.assertEqual(len(shap_obj["items"]), len(ml_ranker.FEATURE_NAMES))
            self.assertEqual({it["feature"] for it in shap_obj["items"]}, set(ml_ranker.FEATURE_NAMES))
            self.assertIn("LGBM", shap_obj["model"])
            self.assertIn(ml_ranker.MODEL_VERSION, shap_obj["model"])
            self.assertAlmostEqual(min(max(50.0 + 15.0 * shap_obj["predictedValue"], 1.0), 99.0), row[9], delta=0.02)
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
                return {"symbol", "total_score", "create_time"} | ({"market"} if rating_market else set())
            if table == "research_company_financials":
                return {"symbol", "period_end"}
            return set()

        def query(_c, sql, args=None):
            self.queries.append((sql, args))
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
                expected_args = (([market] if factor_market else []) + [cutoff.isoformat(), "AAA"] + ([market] if anchor and factor_market else [])) if anchor else (([market] if factor_market else []) + [cutoff.isoformat(), "2026-12-14", "AAA"])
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
                self.assertEqual(args, ["AAA", market, "2026-12-14"] if rating_market else ["AAA", "2026-12-14"])
                return [("AAA", cutoff.isoformat(), {"US": 70.0, "HK": 80.0, "CN": 90.0}[market])]
            return []

        with mock.patch.object(ml_ranker, "_q", side_effect=query), \
             mock.patch.object(ml_ranker, "_table_columns", side_effect=columns), \
             mock.patch.object(ml_ranker, "_now_utc_naive", return_value=now), \
             mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1), \
             mock.patch.object(ml_ranker, "_mad_winsorize_and_neutralize", side_effect=lambda fs, _inds: [[0.0] * len(ml_ranker.FEATURE_NAMES) for _ in fs]):
            panels, n = ml_ranker._load_market_panels(object(), market, [5], as_of_date="2026-12-14")
        self.assertEqual(n, 1)
        self.assertTrue(panels)
        return panels

    def test_anchor_prevents_false_split_gap_for_both_factor_schemas(self):
        for has_market in (True, False):
            with self.subTest(factor_market=has_market):
                panels = self._load_panels(factor_market=has_market)
                for panel in panels:
                    row = panel["rows"][0]
                    if panel is panels[0]:
                        self.assertIsNone(row["raw_features"]["ret_20d"])
                    else:
                        self.assertAlmostEqual(row["raw_features"]["ret_20d"], 0.0)
                    self.assertAlmostEqual(row["raw_features"]["vol_20d"], 0.0)
                    if row["fwd"][5] is not None:
                        self.assertLess(row["fwd"][5], 0.0)
                        self.assertGreater(row["fwd"][5], -1.0)
                self.assertEqual(sum("FROM market_adj_factor" in sql for sql, _ in self.queries), 2)

    def test_mixed_qfq_and_raw_rows_share_one_price_basis(self):
        panels = self._load_panels(mixed_sources=True)
        for panel in panels:
            row = panel["rows"][0]
            self.assertAlmostEqual(row["raw_features"]["ret_5d"], 0.0)
            if panel is panels[0]:
                self.assertIsNone(row["raw_features"]["ret_20d"])
            else:
                self.assertAlmostEqual(row["raw_features"]["ret_20d"], 0.0)
            if row["fwd"][5] is not None:
                    self.assertLess(row["fwd"][5], 0.0)
                    self.assertGreater(row["fwd"][5], -1.0)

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
        self.assertIsNone(panels[0]["rows"][0]["raw_features"]["ret_20d"])
        self.assertTrue(all(abs(p["rows"][0]["raw_features"]["ret_20d"]) < 1e-9 for p in panels[1:]))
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
        # Q-05: 早于首个因子日向后锚定到 firstFactor/latestFactor = 2.0/4.0 = 0.5（严禁置 1.0）
        self.assertEqual(ml_ranker._adj_ratios_to_latest(series, dates), [0.5, 0.5, 0.5, 1.0])
        self.assertEqual(ml_ranker._adj_ratios_to_latest(series, dates, [None, "yahoo|qfq", "stooq|QFQ", "yahoo"]), [0.5, 1.0, 1.0, 1.0])
        self.assertEqual(ml_ranker._adj_ratios_to_latest([], dates), [1.0] * 4)
        self.assertEqual(ml_ranker._adj_ratios_to_latest([("2026-01-01", 0.0), ("2026-02-01", 4.0)], ["2026-01-05", "2026-02-01"]), [1.0, 1.0])


class TestPointInTimeMarketPool(unittest.TestCase):
    def _load_panels(self, volumes, *, cap=2, sentiments=(), market="US"):
        """执行真实宽池 SQL；历史包含退市、短历史与指数标的。"""
        now = dt.datetime(2026, 12, 14)
        cutoff = now.date() - dt.timedelta(days=ml_ranker.LOOKBACK_CAL_DAYS)
        self.dates = [(cutoff + dt.timedelta(days=i)).isoformat() for i in range(max(map(len, volumes.values())))]
        self.queries = []
        with closing(sqlite3.connect(":memory:")) as db:
            db.create_function("IF", 3, lambda cond, yes, no: yes if cond else no)
            db.execute("CREATE TABLE market_price_history_daily (symbol, market, trade_date, open_price, close_price, high_price, low_price, volume, turnover)")
            db.execute("CREATE TABLE market_instrument (symbol, market, name)")
            for sym, dvs in volumes.items():
                db.executemany("INSERT INTO market_price_history_daily VALUES (?,?,?,?,?,?,?,?,?)", [
                    (sym, market, self.dates[i], 100.0, 100.0, 100.0, 100.0, dv / 100.0, dv)
                    for i, dv in enumerate(dvs)
                ])

            def query(_c, sql, args=None):
                self.queries.append((sql, args))
                if "FROM market_price_history_daily" in sql:
                    return db.execute(sql.replace("%s", "?").replace("%%", "%"), args).fetchall()
                if "FROM algo_symbol_sentiment" in sql:
                    return sentiments
                return []

            schemas = {"research_company_financials": {"symbol", "period_end"},
                       "algo_symbol_sentiment": {"symbol", "as_of", "score", "ts_zscore"}}
            with mock.patch.object(ml_ranker, "_q", side_effect=query), \
                 mock.patch.object(ml_ranker, "_table_columns", side_effect=lambda _c, table: schemas.get(table, set())), \
                 mock.patch.object(ml_ranker, "_now_utc_naive", return_value=now), \
                 mock.patch.object(ml_ranker, "POOL_CAP", cap), \
                 mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1):
                panels, self.pool_n = ml_ranker._load_market_panels(object(), market, [5], as_of_date="2026-12-14")
        pool_sql, pool_args = next((sql, args) for sql, args in self.queries if "FROM market_price_history_daily" in sql)
        self.assertNotIn("AS avg_dv", pool_sql)
        self.assertIn("trade_date <= %s", pool_sql)
        self.assertIn("symbol NOT LIKE", pool_sql)
        self.assertEqual(pool_args, [market, cutoff.isoformat(), "2026-12-14"])
        return {p["trade_date"]: p["rows"] for p in panels}

    def test_historical_liquidity_preserves_old_symbol_until_new_hot_rolls_in(self):
        volumes = {
            "OLD_LIQ": [1000.0] * 100 + [10.0] * 60,
            "NEW_HOT": [10.0] * 100 + [2000.0] * 60,
            "STEADY": [900.0] * 160,
            "SHORT": [10000.0] * 24,
            "^INDEX": [10000.0] * 160,
        }
        panels = self._load_panels(volumes)
        self.assertEqual(self.pool_n, 4)
        for idx, td in enumerate(self.dates):
            if idx < ml_ranker.MIN_VALID_DAYS - 1:
                self.assertNotIn(td, panels)
                continue
            # 逐日独立计算期望值，覆盖不足 60 日、60 日窗口及最近成交额切换。
            candidates = [sym for sym, vals in volumes.items() if not sym.startswith("^") and len(vals) > idx]
            expected = sorted(candidates, key=lambda sym: (
                -sum(volumes[sym][max(0, idx - 59):idx + 1]) / min(60, idx + 1), sym,
            ))[:2]
            self.assertEqual([r["symbol"] for r in panels[td]], expected)
            self.assertTrue(all(len(r["x"]) == len(ml_ranker.FEATURE_NAMES) for r in panels[td]))
        self.assertEqual({r["symbol"] for r in panels[self.dates[100]]}, {"OLD_LIQ", "STEADY"})
        self.assertEqual({r["symbol"] for r in panels[self.dates[119]]}, {"NEW_HOT", "STEADY"})

    def test_delisted_symbol_remains_in_early_cross_sections(self):
        panels = self._load_panels({"OLD_LIQ": [1000.0] * 80, "NEW_HOT": [10.0] * 100 + [2000.0] * 60}, cap=1)
        self.assertEqual(self.pool_n, 2)
        self.assertEqual(panels[self.dates[20]][0]["symbol"], "OLD_LIQ")
        self.assertEqual(panels[self.dates[79]][0]["symbol"], "OLD_LIQ")
        self.assertEqual(panels[self.dates[80]][0]["symbol"], "NEW_HOT")

    def test_sentiment_index_preserves_same_day_and_expiry_rules(self):
        cutoff = dt.date(2026, 12, 14) - dt.timedelta(days=ml_ranker.LOOKBACK_CAL_DAYS)
        day = lambda idx: (cutoff + dt.timedelta(days=idx)).isoformat()
        for market in ("US", "HK", "CN"):
            with self.subTest(market=market):
                panels = self._load_panels({"AAA": [1000.0] * 40}, sentiments=[
                    ("AAA", day(21), 60.0, 1.5), ("AAA", day(23), 80.0, 2.5),
                ], market=market)
                for idx in range(20, 40):
                    # Q-07: US/HK/CN 全部执行严格点时截断 as_of < td
                    known = [j for j in (21, 23) if j < idx]
                    last = known[-1] if known else None
                    expected = ((60.0, 1.5) if last == 21 else (80.0, 2.5)) if last is not None and idx - last <= 5 else (None, None)
                    raw = panels[day(idx)][0]["raw_features"]
                    self.assertEqual((raw["sent_score"], raw["sent_ts_z"]), expected)


class TestPointInTimeFundamentals(unittest.TestCase):
    def _load_panels(self, *, ratings=(), versions=(), financials=(), schemas=None, market="US", failures=()):
        """内存 SQL 执行真实评级/财报 SELECT，仅替换 MySQL 的日期格式与参数占位符。"""
        now = dt.datetime(2026, 12, 14)
        cutoff = now.date() - dt.timedelta(days=ml_ranker.LOOKBACK_CAL_DAYS)
        default_schemas = {
            "research_company_rating": ("symbol", "market", "total_score", "create_time", "analyzed_at"),
            "research_company_rating_version": ("symbol", "market", "total_score", "create_time"),
            "research_company_financials": ("symbol", "market", "period_end", "period_type", "revenue_yoy", "gross_margin", "eps_surprise_pct", "filed_date"),
        }
        schemas = default_schemas if schemas is None else schemas
        self.queries = []
        bars = []
        for i in range(ml_ranker.LOOKBACK_CAL_DAYS + 1):
            td = (cutoff + dt.timedelta(days=i)).isoformat()
            bars.append(("AAA", td, 100.0, 100.0, 100.0, 100.0, 1000.0, 100000.0))
        with closing(sqlite3.connect(":memory:")) as db:
            db.create_function("DATE_FORMAT", 2, lambda value, _fmt: str(value)[:10] if value is not None else None)
            for table, cols in schemas.items():
                db.execute(f"CREATE TABLE {table} ({', '.join(cols)})")
            for table, rows in (("research_company_rating", ratings), ("research_company_rating_version", versions), ("research_company_financials", financials)):
                for row in rows:
                    keys = list(row)
                    db.execute(f"INSERT INTO {table} ({', '.join(keys)}) VALUES ({', '.join('?' for _ in keys)})", [row[k] for k in keys])

            def query(_c, sql, args=None):
                self.queries.append((sql, args))
                if "FROM market_price_history_daily" in sql:
                    return bars
                for table in schemas:
                    if f"FROM {table} " in sql:
                        if table in failures:
                            raise RuntimeError("模拟数据源不可用")
                        return db.execute(sql.replace("%s", "?").replace("%%", "%"), args or []).fetchall()
                return []

            with mock.patch.object(ml_ranker, "_q", side_effect=query), \
                 mock.patch.object(ml_ranker, "_table_columns", side_effect=lambda _c, table: set(schemas.get(table, ()))), \
                 mock.patch.object(ml_ranker, "_now_utc_naive", return_value=now), \
                 mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1):
                panels, n = ml_ranker._load_market_panels(object(), market, [5], as_of_date="2026-12-14")
        self.assertEqual(n, 1)
        self.assertTrue(panels)
        return {p["trade_date"]: p["rows"][0] for p in panels}

    def test_lookup_pit_value_boundaries_and_age(self):
        series = [("2026-01-01", 0.0), ("2026-02-01", 80.0), ("2026-02-01", 90.0)]
        self.assertIsNone(ml_ranker._lookup_pit_value([], "2026-01-01"))
        self.assertIsNone(ml_ranker._lookup_pit_value(series, "2025-12-31"))
        self.assertEqual(ml_ranker._lookup_pit_value(series, "2026-01-01"), 0.0)
        self.assertEqual(ml_ranker._lookup_pit_value(series, "2026-01-31"), 0.0)
        self.assertEqual(ml_ranker._lookup_pit_value(series, "2026-02-01"), 90.0)
        self.assertEqual(ml_ranker._lookup_pit_value(series, "2026-02-02", max_age_days=1), 90.0)
        self.assertIsNone(ml_ranker._lookup_pit_value(series, "2026-02-03", max_age_days=1))

    def test_current_and_version_ratings_do_not_backfill_future(self):
        for source in ("ratings", "versions"):
            for market in ("US", "HK", "CN"):
                with self.subTest(source=source, market=market):
                    rows = [
                        {"symbol": "AAA", "market": market, "total_score": 80.0, "create_time": "2026-03-01 12:00:00"},
                        {"symbol": "AAA", "market": market, "total_score": 99.0, "create_time": "2026-12-15 00:00:00"},
                        {"symbol": "AAA", "market": "OTHER", "total_score": 999.0, "create_time": "2025-01-01"},
                    ]
                    panels = self._load_panels(market=market, **{source: rows})
                    for td, row in panels.items():
                        self.assertEqual(row["raw_features"]["fundamental_score"], 80.0 if td >= "2026-03-01" else None)

    def test_version_history_precedes_current_and_is_sorted(self):
        panels = self._load_panels(
            versions=[
                {"symbol": "AAA", "market": "US", "total_score": 70.0, "create_time": "2026-03-01 15:00:00"},
                {"symbol": "AAA", "market": "US", "total_score": 30.0, "create_time": "2025-01-01"},
                {"symbol": "AAA", "market": "US", "total_score": 60.0, "create_time": "2026-03-01 09:00:00"},
            ],
            ratings=[{"symbol": "AAA", "market": "US", "total_score": 90.0, "create_time": "2026-03-01"}],
        )
        for td, row in panels.items():
            self.assertEqual(row["raw_features"]["fundamental_score"], 70.0 if td >= "2026-03-01" else 30.0)

    def test_reanalysis_effective_date_cannot_precede_analyzed_at(self):
        for analyzed_at, effective in (("2026-06-01 23:59:00", "2026-06-01"), (None, "2026-01-01"), ("2025-12-01", "2026-01-01")):
            with self.subTest(analyzed_at=analyzed_at):
                panels = self._load_panels(
                    versions=[{"symbol": "AAA", "market": "US", "total_score": 40.0, "create_time": "2025-01-01"}],
                    ratings=[{"symbol": "AAA", "market": "US", "total_score": 95.0, "create_time": "2026-01-01", "analyzed_at": analyzed_at}],
                )
                for td, row in panels.items():
                    self.assertEqual(row["raw_features"]["fundamental_score"], 95.0 if td >= effective else 40.0)

    def test_financials_respect_45_and_90_day_lags(self):
        periods = (("quarterly", "2026-03-31"), ("H1", "2026-06-30"), ("annual", "2025-12-31"))
        lags = {"US": {"quarterly": 45, "H1": 62, "annual": 90},
                "HK": {"quarterly": 45, "H1": 62, "annual": 120},
                "CN": {"quarterly": 31, "H1": 62, "annual": 120}}
        for kind, period_end in periods:
            for market in ("US", "HK", "CN"):
                with self.subTest(kind=kind, market=market):
                    effective = (dt.date.fromisoformat(period_end) + dt.timedelta(days=lags[market][kind])).isoformat()
                    panels = self._load_panels(market=market, financials=[
                        {"symbol": "AAA", "market": market, "period_end": period_end, "period_type": kind, "revenue_yoy": 15.0, "gross_margin": 45.0, "eps_surprise_pct": -12.0},
                        {"symbol": "AAA", "market": "OTHER", "period_end": "2025-01-01", "period_type": "quarterly", "revenue_yoy": 999.0},
                    ])
                    for td, row in panels.items():
                        expected = (15.0, 45.0, -12.0) if td >= effective else (None, None, None)
                        self.assertEqual(tuple(row["raw_features"][f] for f in ("rev_yoy", "gross_margin", "eps_surprise")), expected)

    def test_filed_date_blocks_restatement_until_actual_filing_date(self):
        filed = "2026-08-10"
        panels = self._load_panels(financials=[{
            "symbol": "AAA", "market": "US", "period_end": "2025-12-31",
            "period_type": "annual", "revenue_yoy": 88.0, "filed_date": filed,
        }])
        for td, row in panels.items():
            self.assertEqual(row["raw_features"]["rev_yoy"], 88.0 if td >= filed else None)
        financial_sql = next(sql for sql, _ in self.queries if "FROM research_company_financials " in sql)
        self.assertIn("DATE_FORMAT(filed_date", financial_sql)

    def test_missing_filed_date_column_uses_conservative_period_lag(self):
        schemas = {
            "research_company_rating": ("symbol", "market", "total_score", "create_time", "analyzed_at"),
            "research_company_rating_version": ("symbol", "market", "total_score", "create_time"),
            "research_company_financials": ("symbol", "market", "period_end", "period_type", "revenue_yoy"),
        }
        panels = self._load_panels(schemas=schemas, financials=[
            {"symbol": "AAA", "market": "US", "period_end": "2026-03-31", "period_type": "quarterly", "revenue_yoy": 45.0},
            {"symbol": "AAA", "market": "US", "period_end": "2025-12-31", "period_type": "annual", "revenue_yoy": 90.0},
        ])
        for td, row in panels.items():
            expected = 45.0 if td >= "2026-05-15" else (90.0 if td >= "2026-03-31" else None)
            self.assertEqual(row["raw_features"]["rev_yoy"], expected)
        financial_sql = next(sql for sql, _ in self.queries if "FROM research_company_financials " in sql)
        self.assertIn("NULL", financial_sql)
        self.assertNotIn("DATE_FORMAT(filed_date", financial_sql)

    def test_financials_expire_after_400_days(self):
        panels = self._load_panels(financials=[{"symbol": "AAA", "market": "US", "period_end": "2024-12-31", "period_type": "annual", "revenue_yoy": 12.0}])
        effective = dt.date(2025, 3, 31)
        for age in (399, 400, 401):
            td = (effective + dt.timedelta(days=age)).isoformat()
            self.assertEqual(panels[td]["raw_features"]["rev_yoy"], 12.0 if age <= 400 else None)

    def test_latest_effective_report_keeps_its_missing_values(self):
        panels = self._load_panels(financials=[
            {"symbol": "AAA", "market": "US", "period_end": "2026-03-31", "period_type": "quarterly", "revenue_yoy": 20.0, "eps_surprise_pct": -3.0},
            {"symbol": "AAA", "market": "US", "period_end": "2025-12-31", "period_type": "annual", "revenue_yoy": 10.0, "gross_margin": 50.0, "eps_surprise_pct": 6.0},
            {"symbol": "AAA", "market": "US", "period_end": "2026-12-31", "period_type": "annual", "revenue_yoy": 999.0},
        ])
        for td, row in panels.items():
            expected = (20.0, None, -3.0) if td >= "2026-05-15" else ((10.0, 50.0, 6.0) if td >= "2026-03-31" else (None, None, None))
            self.assertEqual(tuple(row["raw_features"][f] for f in ("rev_yoy", "gross_margin", "eps_surprise")), expected)

    def test_same_effective_date_tie_breaks_by_newer_period_end(self):
        panels = self._load_panels(financials=[
            {"symbol": "AAA", "market": "US", "period_end": "2026-02-14", "period_type": "quarterly", "revenue_yoy": 22.0, "gross_margin": 55.0, "eps_surprise_pct": 4.0},
            {"symbol": "AAA", "market": "US", "period_end": "2025-12-31", "period_type": "annual", "revenue_yoy": 11.0, "gross_margin": 44.0, "eps_surprise_pct": -2.0},
        ])
        for td, row in panels.items():
            expected = (22.0, 55.0, 4.0) if td >= "2026-03-31" else (None, None, None)
            self.assertEqual(tuple(row["raw_features"][f] for f in ("rev_yoy", "gross_margin", "eps_surprise")), expected)

    def test_legacy_columns_and_undated_ratings_degrade_safely(self):
        schemas = {
            "research_company_rating": ("symbol", "total_score"),
            "research_company_rating_version": ("symbol", "total_score"),
            "research_company_financials": ("symbol", "period_end"),
        }
        with self.assertLogs("ml_ranker", level="WARNING"):
            panels = self._load_panels(schemas=schemas, ratings=[{"symbol": "AAA", "total_score": 100.0}], versions=[{"symbol": "AAA", "total_score": 100.0}], financials=[{"symbol": "AAA", "period_end": "2026-03-31"}])
        for row in panels.values():
            for feat in ("fundamental_score", "rev_yoy", "gross_margin", "eps_surprise"):
                self.assertIsNone(row["raw_features"][feat])
                self.assertEqual(row["x"][ml_ranker.FEATURE_NAMES.index(feat)], 0.0)
            self.assertEqual(len(row["x"]), len(ml_ranker.FEATURE_NAMES))

    def test_legacy_marketless_and_analyzed_only_schemas(self):
        schemas = {
            "research_company_rating": ("symbol", "total_score", "analyzed_at"),
            "research_company_rating_version": ("symbol", "total_score", "create_time"),
            "research_company_financials": ("symbol", "period_end", "revenue_yoy", "gross_margin", "eps_surprise_pct"),
        }
        panels = self._load_panels(schemas=schemas,
            ratings=[{"symbol": "AAA", "total_score": 80.0, "analyzed_at": "2026-06-01"}],
            versions=[{"symbol": "AAA", "total_score": 40.0, "create_time": "2025-01-01"}],
            financials=[{"symbol": "AAA", "period_end": "2026-03-31", "revenue_yoy": 0.0, "gross_margin": 45.0, "eps_surprise_pct": None}],
        )
        for td, row in panels.items():
            self.assertEqual(row["raw_features"]["fundamental_score"], 80.0 if td >= "2026-06-01" else 40.0)
            self.assertEqual(row["raw_features"]["rev_yoy"], 0.0 if td >= "2026-05-15" else None)
        for sql, _args in self.queries:
            if "FROM research_company_" in sql:
                self.assertNotIn("market=%s", sql)

    def test_missing_tables_and_query_failures_log_and_degrade(self):
        for schemas in ({}, {"research_company_financials": ("symbol",)}):
            with self.subTest(schemas=schemas), self.assertLogs("ml_ranker", level="WARNING"):
                panels = self._load_panels(schemas=schemas)
            self.assertTrue(all(row["raw_features"]["rev_yoy"] is None for row in panels.values()))
        with self.assertLogs("ml_ranker", level="WARNING") as logs:
            panels = self._load_panels(failures=("research_company_rating_version", "research_company_financials"), ratings=[{"symbol": "AAA", "market": "US", "total_score": 80.0, "create_time": "2026-01-01"}])
        self.assertEqual(len(logs.output), 2)
        self.assertTrue(all("模拟数据源不可用" in message for message in logs.output))
        self.assertEqual(panels["2026-01-01"]["raw_features"]["fundamental_score"], 80.0)
        self.assertIsNone(panels["2026-01-01"]["raw_features"]["rev_yoy"])

    def test_compute_bar_features_remains_backward_compatible(self):
        bars = [(f"2026-01-{i + 1:02d}", 100.0, 100.0, 100.0, 100.0, 1000.0, 100000.0) for i in range(21)]
        raw = ml_ranker.compute_bar_features(bars, 20, None, None, None, 70.0)
        self.assertEqual(set(raw), set(ml_ranker.FEATURE_NAMES))
        self.assertEqual(raw["fundamental_score"], 70.0)
        self.assertTrue(all(raw[f] is None for f in ("rev_yoy", "gross_margin", "eps_surprise")))


if __name__ == "__main__":
    unittest.main()
