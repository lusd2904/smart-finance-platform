import copy
import datetime as dt
import json
import os
import sqlite3
import sys
import unittest
from contextlib import closing
from unittest import mock

sys.path.insert(0, os.path.dirname(__file__))
import ml_ranker  # noqa: E402
import ml_stats  # noqa: E402


class TestExecutionSimulation(unittest.TestCase):
    @staticmethod
    def bars(closes, *, opens=None, volumes=None, highs=None, lows=None):
        opens = opens or closes
        volumes = volumes or [1000.0] * len(closes)
        highs = highs or [max(a, b) for a, b in zip(opens, closes)]
        lows = lows or [min(a, b) for a, b in zip(opens, closes)]
        return [
            (f"2026-01-{i + 1:02d}", float(opens[i]) if opens[i] is not None else None, float(closes[i]),
             float(highs[i]) if highs[i] is not None else None, float(lows[i]) if lows[i] is not None else None,
             float(volumes[i]) if volumes[i] is not None else None,
             float(closes[i] * volumes[i]) if volumes[i] and closes[i] else 0.0)
            for i in range(len(closes))
        ]

    def test_halts_delay_entry_and_exit_and_never_fake_unfilled_exit(self):
        bars = self.bars([100, 100, 100, 100, 110, 111, 112], opens=[100, 100, 100, 100, 105, 110, 111], volumes=[1000, 0, 0, 1000, 1000, 0, 1000])
        result = ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US")
        self.assertTrue(result["filled"])
        self.assertEqual(result["entry_date"], bars[3][0])
        self.assertEqual(result["exit_date"], bars[3][0])
        self.assertEqual(result["actual_holding_days"], 1)

        no_exit = self.bars([100, 100, 100, 100, 100], volumes=[1000, 1000, 0, 0, 0])
        failed = ml_ranker.simulate_holding_execution(no_exit, None, 0, 2, "US")
        self.assertFalse(failed["filled"])
        self.assertEqual(failed["unfilled_reason"], "unfilled_exit")
        self.assertIsNone(failed["net_return_pct"])

    def test_cn_limit_up_entry_and_limit_down_exit_are_deferred(self):
        up = self.bars([100, 110, 111, 112, 113], opens=[100, 110, 111, 112, 113], highs=[100, 110, 111, 112, 113], lows=[100, 110, 111, 112, 113])
        entry = ml_ranker.simulate_holding_execution(up, None, 0, 2, "CN")
        self.assertTrue(entry["filled"])
        self.assertEqual(entry["entry_date"], up[2][0])

        down = self.bars([100, 100, 90, 91, 92], opens=[100, 100, 90, 91, 92], highs=[100, 100, 90, 91, 92], lows=[100, 100, 90, 91, 92])
        exit_result = ml_ranker.simulate_holding_execution(down, None, 0, 2, "CN")
        self.assertTrue(exit_result["filled"])
        self.assertEqual(exit_result["exit_date"], down[3][0])

    def test_costs_are_versioned_and_scale_monotonically(self):
        bars = self.bars([100, 100, 105, 105, 105], opens=[100, 100, 100, 100, 100])
        low = ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US", signal_adv20=100_000)
        high = ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US", signal_adv20=100_000_000)
        cheap = ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US", cost_scale=0.75, signal_adv20=100_000)
        expensive = ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US", cost_scale=1.25, signal_adv20=100_000)
        self.assertGreater(low["impact_pct"], high["impact_pct"])
        self.assertLess(cheap["cost_pct"], low["cost_pct"])
        self.assertGreater(expensive["cost_pct"], low["cost_pct"])
        self.assertAlmostEqual(ml_ranker.COST_PCT_MAP["US"], 0.14)

    def test_zero_turnover_missing_open_and_exit_delay_limit(self):
        bars = self.bars([100] * 9)
        bars[1] = (*bars[1][:6], 0.0)
        bars[2] = (bars[2][0], None, *bars[2][2:])
        result = ml_ranker.simulate_holding_execution(bars, None, 0, 4, "US")
        self.assertEqual(result["entry_date"], bars[3][0])
        for i in range(4, 8):
            bars[i] = (*bars[i][:5], 0.0, 0.0)
        result = ml_ranker.simulate_holding_execution(bars, None, 0, 4, "US")
        self.assertEqual(result["unfilled_reason"], "unfilled_exit")
        bars[7] = (*bars[7][:5], 1000.0, 100000.0)
        result = ml_ranker.simulate_holding_execution(bars, None, 0, 4, "US")
        self.assertEqual(result["exit_date"], bars[7][0])
        self.assertEqual(result["actual_holding_days"], 5)

    def test_unfilled_entry_and_market_cost_components(self):
        bars = self.bars([100] * 6, volumes=[1000, 0, 0, 0, 0, 0])
        self.assertEqual(ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US")["unfilled_reason"], "unfilled_entry")
        for market, cfg in ml_ranker.COST_MODEL_CONFIG.items():
            with self.subTest(market=market):
                bars = self.bars([100, 100, 105])
                result = ml_ranker.simulate_holding_execution(bars, None, 0, 2, market, signal_adv20=cfg["adv_ref"])
                self.assertAlmostEqual(result["slippage_pct"], 2 * cfg["slippage_bps"] / 100)
                self.assertAlmostEqual(result["impact_pct"], 2 * cfg["impact_coeff"] / 100)
                self.assertAlmostEqual(result["cost_pct"], ml_ranker.COST_PCT_MAP[market] + result["impact_pct"])
                self.assertAlmostEqual(result["net_return_pct"], result["gross_return_pct"] - result["cost_pct"])
                for scale in (0.75, 1.25):
                    scaled = ml_ranker.simulate_holding_execution(bars, None, 0, 2, market, cost_scale=scale, signal_adv20=cfg["adv_ref"])
                    self.assertAlmostEqual(scaled["cost_pct"], result["cost_pct"] * scale)

    def test_nonfinite_volume_cannot_fill(self):
        bars = self.bars([100] * 5)
        for i in (1, 2, 3):
            bars[i] = (*bars[i][:5], float("nan"), bars[i][6])
        result = ml_ranker.simulate_holding_execution(bars, None, 0, 2, "US")
        self.assertFalse(result["filled"])
        self.assertEqual(result["unfilled_reason"], "unfilled_entry")


class TestHistoricalUniverseAndFeatures(unittest.TestCase):
    start = dt.date(2026, 1, 1)

    @classmethod
    def day(cls, i):
        return (cls.start + dt.timedelta(days=i)).isoformat()

    @classmethod
    def price_rows(cls, symbol, first=0, last=80, dv=100000.0):
        return [(symbol, "US", cls.day(i), 100.0, 100.0, 100.0, 100.0, dv / 100.0, dv) for i in range(first, last)]

    def load(self, prices, *, tables=None, as_of=None, market="US", cap=160, persist=False):
        tables = tables or {}
        schemas = {"market_price_history_daily": ("symbol", "market", "trade_date", "open_price", "close_price", "high_price", "low_price", "volume", "turnover")}
        self.queries = []
        self.persisted = []
        sink = mock.MagicMock()
        sink.cursor.return_value.__enter__.return_value.executemany.side_effect = lambda sql, rows: self.persisted.extend(rows)
        with closing(sqlite3.connect(":memory:")) as db:
            db.create_function("DATE_FORMAT", 2, lambda value, _fmt: str(value)[:10] if value is not None else None)
            for table, (cols, rows) in tables.items():
                schemas[table] = cols
            for table, cols in schemas.items():
                db.execute(f"CREATE TABLE {table} ({','.join(cols)})")
                rows = prices if table == "market_price_history_daily" else tables[table][1]
                db.executemany(f"INSERT INTO {table} VALUES ({','.join('?' for _ in cols)})", rows)
            if persist:
                schemas["algo_ml_universe_snapshot"] = ("market", "trade_date", "symbol", "universe_version", "eligible", "exclude_reason", "rolling_dv_60", "valid_days", "symbol_name", "create_time")

            def query(_c, sql, args=None):
                self.queries.append((sql, args))
                return db.execute(sql.replace("%s", "?").replace("%%", "%"), args or []).fetchall()

            with mock.patch.object(ml_ranker, "_q", side_effect=query), \
                 mock.patch.object(ml_ranker, "_table_columns", side_effect=lambda _c, table: set(schemas.get(table, ()))), \
                 mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1), \
                 mock.patch.object(ml_ranker, "POOL_CAP", cap):
                panels, count = ml_ranker._load_market_panels(sink, market, [5], as_of_date=as_of)
        return {p["trade_date"]: p for p in panels}, count

    def test_future_hot_ipo_does_not_change_earlier_pool_or_features(self):
        old = self.price_rows("OLD", last=70) + self.price_rows("SECOND", last=70, dv=90000)
        baseline, _ = self.load(old, as_of=self.day(69), cap=1)
        changed, _ = self.load(old + self.price_rows("FUTURE_HOT", first=45, last=70, dv=1e12), as_of=self.day(69), cap=1)
        for td in baseline:
            if td < self.day(64):
                self.assertEqual(baseline[td]["rows"][0]["symbol"], changed[td]["rows"][0]["symbol"])
                self.assertEqual(baseline[td]["rows"][0]["raw_features"], changed[td]["rows"][0]["raw_features"])
        self.assertEqual(changed[self.day(64)]["rows"][0]["symbol"], "FUTURE_HOT")

    def test_ipo_twentieth_valid_day_and_delisting_retention(self):
        prices = self.price_rows("OLD", last=50) + self.price_rows("IPO", first=25, last=80, dv=200000)
        panels, count = self.load(prices, as_of=self.day(79), persist=True)
        self.assertEqual(count, 2)
        self.assertNotIn("IPO", [r["symbol"] for r in panels[self.day(43)]["rows"]])
        self.assertIn("IPO", [r["symbol"] for r in panels[self.day(44)]["rows"]])
        self.assertIn("OLD", [r["symbol"] for r in panels[self.day(49)]["rows"]])
        self.assertNotIn("OLD", [r["symbol"] for r in panels[self.day(50)]["rows"]])
        persisted = {(r[1], r[2]): r for r in self.persisted}
        self.assertEqual(persisted[(self.day(43), "IPO")][5], "insufficient_valid_days")
        self.assertEqual(persisted[(self.day(44), "IPO")][7], 20)
        self.assertFalse(panels[self.day(44)]["pit_meta"]["pit_verified"])

    def test_snapshot_historical_name_st_filter_and_coverage_are_causal(self):
        cols = ("market", "as_of_date", "symbol", "symbol_name", "active")
        prices = [(sym, "CN", *r[2:]) for sym in ("GOOD", "BAD") for r in self.price_rows(sym)]
        snapshots = [("CN", self.day(i), sym, name, 1) for i in range(81) for sym, name in (("GOOD", "正常证券"), ("BAD", "*ST风险"))]
        tables = {"quant_universe_snapshot": (cols, snapshots), "market_instrument": (("symbol", "market", "name"), [("GOOD", "CN", "ST当前名"), ("BAD", "CN", "当前正常名")])}
        panels, _ = self.load(prices, tables=tables, as_of=self.day(79), market="CN")
        panel = panels[self.day(30)]
        self.assertEqual([r["symbol"] for r in panel["rows"]], ["GOOD"])
        self.assertEqual(panel["rows"][0]["name"], "正常证券")
        self.assertEqual(panel["pit_meta"]["coverage_ratio"], 1.0)
        self.assertTrue(panel["pit_meta"]["pit_verified"])
        tables["quant_universe_snapshot"] = (cols, [r for r in snapshots if r[1] <= self.day(30)])
        changed, _ = self.load(prices, tables=tables, as_of=self.day(79), market="CN")
        self.assertEqual(panel["pit_meta"], changed[self.day(30)]["pit_meta"])
        self.assertFalse(changed[self.day(79)]["pit_meta"]["pit_verified"])

    def test_market_latest_default_and_explicit_historical_window(self):
        prices = self.price_rows("AAA", last=50)
        panels, _ = self.load(prices)
        self.assertEqual(max(panels), self.day(49))
        panels, _ = self.load(prices, as_of=self.day(35))
        self.assertEqual(max(panels), self.day(35))
        args = next(args for sql, args in self.queries if "SELECT symbol, trade_date, open_price" in sql)
        self.assertEqual(args[1], (dt.date.fromisoformat(self.day(35)) - dt.timedelta(days=420)).isoformat())
        self.assertEqual(args[2], self.day(35))

    def test_flat_prices_have_negative_net_excess_and_use_signal_adv20(self):
        prices = self.price_rows("AAA", last=40, dv=1e8) + self.price_rows("AAA", first=40, last=80, dv=1e5)
        panels, _ = self.load(prices, as_of=self.day(79))
        row = panels[self.day(60)]["rows"][0]
        execution = row["execution"][5]
        self.assertEqual(execution["signal_adv20"], 1e5)
        self.assertAlmostEqual(execution["benchmark_return_pct"], 0.0)
        self.assertLess(row["targets"][5], 0.0)
        self.assertAlmostEqual(row["targets"][5], -execution["cost_pct"], places=4)

    def test_loader_preserves_explicit_zero_turnover_as_unfilled(self):
        prices = self.price_rows("AAA", last=50)
        prices = [r if r[2] <= self.day(30) else (*r[:8], 0.0) for r in prices]
        panels, _ = self.load(prices, as_of=self.day(49))
        execution = panels[self.day(30)]["rows"][0]["execution"][5]
        self.assertFalse(execution["filled"])
        self.assertEqual(execution["unfilled_reason"], "unfilled_entry")

    def test_financial_quality_and_future_source_changes_do_not_rewrite_t(self):
        financial_cols = ("symbol", "market", "period_end", "period_type", "revenue_yoy", "gross_margin", "eps_surprise_pct", "filed_date")
        factor_cols = ("symbol", "market", "trade_date", "total_adj_factor")
        rating_cols = ("symbol", "market", "total_score", "create_time")
        sent_cols = ("symbol", "market", "as_of", "score", "ts_zscore")
        prices = self.price_rows("AAA", last=100)
        tables = {
            "research_company_financials": (financial_cols, [("AAA", "US", "2025-11-30", "quarterly", 10, 20, 30, None), ("AAA", "US", "2025-12-31", "quarterly", 99, 99, 99, self.day(70))]),
            "market_adj_factor": (factor_cols, [("AAA", "US", self.day(0), 1.0), ("AAA", "US", self.day(70), 2.0)]),
            "research_company_rating": (rating_cols, [("AAA", "US", 50, self.day(10)), ("AAA", "US", 99, self.day(70))]),
            "algo_symbol_sentiment": (sent_cols, [("AAA", "US", self.day(40), 60, 1), ("AAA", "US", self.day(70), 99, 9)]),
        }
        baseline, _ = self.load(prices, tables=tables, as_of=self.day(99))
        historical, _ = self.load(prices, tables=tables, as_of=self.day(40))
        changed_tables = copy.deepcopy(tables)
        for table, (cols, rows) in changed_tables.items():
            updated = list(rows[-1])
            if table == "research_company_financials":
                updated[4:7] = [-999, -999, -999]
            elif table == "market_adj_factor":
                updated[3] = 500
            elif table == "research_company_rating":
                updated[2] = -999
            else:
                updated[3:5] = [-999, -999]
            rows[-1] = tuple(updated)
        changed_prices = [r if r[2] <= self.day(40) else (*r[:3], 200.0, 200.0, 200.0, 200.0, 9000.0, 1800000.0) for r in prices]
        changed, _ = self.load(changed_prices, tables=changed_tables, as_of=self.day(99))
        for panels in (historical, changed):
            self.assertEqual(panels[self.day(40)]["rows"][0]["raw_features"], baseline[self.day(40)]["rows"][0]["raw_features"])
            self.assertEqual(panels[self.day(40)]["rows"][0]["x"], baseline[self.day(40)]["rows"][0]["x"])
            self.assertEqual(panels[self.day(40)]["pit_meta"], baseline[self.day(40)]["pit_meta"])
        model = ml_ranker._fit_ridge(ml_ranker.np.eye(15), ml_ranker.np.arange(15), ml_ranker.np.ones(15), 10.0)
        expected_prediction = model.predict([baseline[self.day(40)]["rows"][0]["x"]])
        for panels in (historical, changed):
            actual = model.predict([panels[self.day(40)]["rows"][0]["x"]])
            self.assertEqual(list(expected_prediction), list(actual))
        self.assertEqual(baseline[self.day(40)]["pit_meta"]["financial_filed_coverage"], 0.0)
        self.assertEqual(baseline[self.day(80)]["pit_meta"]["financial_filed_coverage"], 0.5)
        self.assertTrue(baseline[self.day(40)]["pit_meta"]["degraded_financial_source"])


class TestFoldTuningAndPromotionGate(unittest.TestCase):
    @staticmethod
    def panels(n_days=60):
        result = []
        for day in range(n_days):
            rows = []
            for stock in range(12):
                x = [((day + 2) * (stock + 3) * (j + 1) % 97) / 97 for j in range(len(ml_ranker.FEATURE_NAMES))]
                execution = {"filled": True, "net_return_pct": 1.0, "signal_adv20": 1000000, "sensitivity": {"0.75x": 1.1, "1.00x": 1.0, "1.25x": 0.9}}
                rows.append({"symbol": f"S{stock}", "x": x, "raw_features": {name: x[i] for i, name in enumerate(ml_ranker.FEATURE_NAMES)}, "target_excess": float(stock) + day * 0.001, "execution": execution})
            result.append({"trade_date": (dt.date(2026, 1, 1) + dt.timedelta(days=day)).isoformat(), "rows": rows})
        return result

    def test_outer_test_labels_cannot_change_that_folds_alpha(self):
        panels = self.panels()
        split = {"fold": 0, "train_idx": list(range(0, 34)), "test_idx": list(range(40, 46))}
        with mock.patch.object(ml_stats, "purged_embargoed_walk_forward_splits", return_value=[split]):
            first = ml_ranker.train_and_evaluate_panel("US", 5, panels)
            changed = copy.deepcopy(panels)
            for day in split["test_idx"]:
                for row in changed[day]["rows"]:
                    row["target_excess"] *= -1000
            second = ml_ranker.train_and_evaluate_panel("US", 5, changed)
        self.assertEqual(first["fold_alpha"][0], second["fold_alpha"][0])

    def test_pit_fill_and_net_return_gates_fail_closed(self):
        panels = self.panels()
        for panel in panels:
            for row in panel["rows"]:
                row["target_excess"] = -2.0
                row["execution"] = {"filled": False, "net_return_pct": None, "signal_adv20": 0, "sensitivity": {}}
        result = ml_ranker.train_and_evaluate_panel("US", 5, panels, pit_meta={"pit_verified": False, "coverage_ratio": 0.0, "pit_gate_reason": "snapshot gap"})
        self.assertTrue(result["evals"])
        for evaluation in result["evals"]:
            self.assertEqual(evaluation[21], 0)
            self.assertIn("snapshot gap", evaluation[22])
            self.assertIn("可成交率=0.000<0.70", evaluation[22])
            self.assertIn("净Top-5超额收益=", evaluation[22])
        self.assertIn("net_top5_excess", result["portfolio_metrics"]["ridge"])

    def test_extended_eval_schema_maps_all_metrics_and_legacy_schema_stays_compatible(self):
        base = tuple(range(24))
        extra_cols = ["coverage_ratio", "pit_verified", "pit_gate_reason", "net_top5_excess", "fill_rate", "net_top10_excess", "win_rate", "max_drawdown", "turnover_rate", "capacity_est", "sensitivity_json", "regime_metrics_json", "financial_filed_coverage", "model_version", "universe_version", "cost_model_version"]
        values = (0.9, False, "reason", -1, 0.5, -2, 0.2, 0.3, 0.4, 500, "{}", "{}", 0.25, "p12-v1", "pit-v1", "cost-v1")
        class Cursor:
            def __init__(self): self.sql = None; self.rows = None
            def __enter__(self): return self
            def __exit__(self, *_args): pass
            def executemany(self, sql, rows): self.sql, self.rows = sql, rows
        class Connection:
            def __init__(self): self.cur = Cursor()
            def cursor(self): return self.cur
        conn = Connection()
        extended = set(extra_cols) | {"market", "horizon", "model_name", "as_of", "sample_days", "sample_rows", "n_folds", "purge_days", "embargo_days", "rank_ic_mean", "rank_ic_ir", "sharpe", "dsr", "bh_fdr_p", "raw_brier", "calibrated_brier", "calibration_method", "psi_max", "psi_status", "psi_json", "fold_metrics_json", "gate_passed", "gate_reason", "update_time"}
        with mock.patch.object(ml_ranker, "_table_columns", return_value=extended):
            ml_ranker._atomic_upsert_eval(conn, [base + values])
        self.assertEqual(len(conn.cur.rows[0]), 24 + len(extra_cols))
        self.assertEqual(conn.cur.rows[0][24:], values)
        conn = Connection()
        with mock.patch.object(ml_ranker, "_table_columns", return_value=set()):
            ml_ranker._atomic_upsert_eval(conn, [base + values])
        self.assertEqual(len(conn.cur.rows[0]), 24)


if __name__ == "__main__":
    unittest.main()
