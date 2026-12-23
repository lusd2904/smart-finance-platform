import math
import os
import sys
import unittest
import datetime as dt
import json
from unittest import mock

sys.path.insert(0, os.path.dirname(__file__))
import ml_ranker


class TestPhase5Features(unittest.TestCase):
    def test_feature_schema_and_monotone_constraints(self):
        expected = {
            "sent_mom", "sent_acc", "disagreement", "clv", "atr_ratio", "chip_z",
            "news_resonance", "stalling_flag", "open_close_div", "vwap_dev_pct",
            "realized_jump_vol", "vol_concentration_hhi", "smart_money_score",
            "piotroski_fscore", "accruals", "filing_text_change",
        }
        self.assertTrue(expected.issubset(ml_ranker.FEATURE_NAMES))
        self.assertEqual(set(ml_ranker.FEATURE_NAMES), set(ml_ranker.FEATURE_LABELS))
        constraints = dict(zip(ml_ranker.FEATURE_NAMES, ml_ranker._monotone_constraints()))
        self.assertEqual(constraints["piotroski_fscore"], 1)
        self.assertEqual(constraints["accruals"], -1)
        self.assertEqual(constraints["smart_money_score"], 1)
        self.assertEqual(constraints["stalling_flag"], -1)
        self.assertEqual(len(ml_ranker._monotone_constraints(3)), 3)

    def test_idio_momentum_subtracts_cross_sectional_median(self):
        features = [{"ret_60d": 10.0}, {"ret_60d": 20.0}, {"ret_60d": 40.0}, {"ret_60d": None}]
        ml_ranker._apply_cross_sectional_idio_momentum(features)
        self.assertEqual([row["idio_momentum_60d"] for row in features], [-10.0, 0.0, 20.0, None])

    def test_fold_reference_volatility_uses_training_indices_only(self):
        days = [{"y_scale": value} for value in (1.0, 3.0, 5.0, 1000.0)]
        ref = ml_ranker._training_reference_volatility(days, [0, 1, 2])
        days[3]["y_scale"] = 1e9
        self.assertEqual(ref, 3.0)
        self.assertEqual(ml_ranker._training_reference_volatility(days, [0, 1, 2]), ref)

    def test_new_features_are_nan_safe_and_missing_as_none(self):
        bars = [(f"2026-01-{i+1:02d}", 100.0, 100.0 + i, 101.0 + i, 99.0 + i, 1000.0, 100000.0) for i in range(25)]
        features = ml_ranker.compute_bar_features(bars, 24, None, None, None, None,
            extra_feature_values={"stalling_flag": 1, "piotroski_fscore": 4})
        self.assertEqual(features["stalling_flag"], 1.0)
        self.assertEqual(features["piotroski_fscore"], 4.0)
        self.assertIsNone(features["accruals"])
        self.assertTrue(math.isfinite(features["ret_20d"]))

    def _load_optional_sources(self, schemas, source_rows):
        upper = "2026-12-10"
        start = dt.date(2026, 11, 15)
        bars = [("AAA", (start + dt.timedelta(days=i)).isoformat(), 100.0, 100.0 + i / 10,
                 102.0 + i / 10, 98.0 + i / 10, 1000.0, 100000.0) for i in range(26)]
        queries = []

        def columns(_c, table):
            return set(schemas.get(table, ()))

        def query(_c, sql, args=None):
            queries.append((sql, args))
            if "FROM market_price_history_daily" in sql:
                return bars
            for table, rows in source_rows.items():
                if f"FROM {table} " in sql:
                    if table == "research_company_financials" and "raw_json" not in sql:
                        return []
                    return rows
            return []

        with mock.patch.object(ml_ranker, "_q", side_effect=query), \
             mock.patch.object(ml_ranker, "_table_columns", side_effect=columns), \
             mock.patch.object(ml_ranker, "_now_utc_naive"), \
             mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1):
            panels, _ = ml_ranker._load_market_panels(object(), "US", [5], as_of_date=upper)
        row = next(r for p in panels if p["trade_date"] == upper for r in p["rows"])
        return row["raw_features"], queries

    def test_five_sources_are_loaded_point_in_time(self):
        schemas = {
            "algo_heat_anomaly": {"symbol", "trade_date", "clv", "atr_ratio", "chip_z", "news_resonance", "anomaly_type"},
            "market_microstructure_daily": {"symbol", "trade_date", "open_close_div", "vwap_dev_pct", "realized_jump_vol", "vol_concentration_hhi"},
            "market_smart_money_daily": {"symbol", "trade_date", "smart_money_score"},
            "research_company_financials": {"symbol", "period_end", "filed_date", "raw_json"},
            "research_filing_diff": {"symbol", "filed_date", "text_change_score"},
        }
        rows = {
            "algo_heat_anomaly": [("AAA", "2026-12-09", 0.1, 1.2, 2.3, 3.4, "stalling_distribution"),
                                  ("AAA", "2026-12-10", 9, 9, 9, 9, "other")],
            "market_microstructure_daily": [("AAA", "2026-12-09", 0.2, 0.3, 0.4, 0.5),
                                             ("AAA", "2026-12-10", 9, 9, 9, 9)],
            "market_smart_money_daily": [("AAA", "2026-12-09", 0.6), ("AAA", "2026-12-10", 9)],
            "research_company_financials": [("AAA", "2026-12-10", json.dumps({"quality": {"piotroskiFScore": 7, "accruals": -0.2}}))],
            "research_filing_diff": [("AAA", "2026-12-10", 0.8), ("AAA", "2026-12-11", 9)],
        }
        raw, queries = self._load_optional_sources(schemas, rows)
        expected = {"clv": 0.1, "atr_ratio": 1.2, "chip_z": 2.3, "news_resonance": 3.4,
                    "stalling_flag": 1.0, "open_close_div": 0.2, "vwap_dev_pct": 0.3,
                    "realized_jump_vol": 0.4, "vol_concentration_hhi": 0.5,
                    "smart_money_score": 0.6, "piotroski_fscore": 7.0, "accruals": -0.2,
                    "filing_text_change": 0.8}
        for name, value in expected.items():
            self.assertEqual(raw[name], value, name)
        for table in ("algo_heat_anomaly", "market_microstructure_daily", "market_smart_money_daily"):
            sql = next(q for q, _ in queries if f"FROM {table} " in q)
            self.assertIn("trade_date<%s", sql)
        for table in ("research_company_financials", "research_filing_diff"):
            sql = next(q for q, _ in queries if f"FROM {table} " in q and "filed_date" in q)
            self.assertIn("filed_date<=%s", sql)

    def test_missing_optional_tables_or_columns_leave_features_none(self):
        schemas = {
            "algo_heat_anomaly": {"symbol", "trade_date", "clv"},
            "market_microstructure_daily": {"symbol", "trade_date"},
            "market_smart_money_daily": {"symbol", "trade_date", "smart_money_score"},
            "research_company_financials": {"symbol", "period_end"},
            "research_filing_diff": {"symbol", "filed_date"},
        }
        raw, queries = self._load_optional_sources(schemas, {})
        for name in ("clv", "atr_ratio", "open_close_div", "smart_money_score", "piotroski_fscore", "accruals", "filing_text_change"):
            self.assertIsNone(raw[name], name)
        self.assertFalse(any("FROM algo_heat_anomaly " in sql for sql, _ in queries))
        self.assertFalse(any("FROM market_microstructure_daily " in sql for sql, _ in queries))
        self.assertFalse(any("raw_json" in sql for sql, _ in queries))

    def test_universe_snapshot_exclude_reason_never_none(self):
        upper = "2026-12-10"
        start = dt.date(2026, 11, 15)
        bars = [("AAA", (start + dt.timedelta(days=i)).isoformat(), 100.0, 100.0 + i / 10,
                 102.0 + i / 10, 98.0 + i / 10, 1000.0, 100000.0) for i in range(26)]
        captured = []

        class FakeCursor:
            def __enter__(self):
                return self

            def __exit__(self, *_exc):
                return False

            def executemany(self, sql, rows):
                if "algo_ml_universe_snapshot" in sql:
                    captured.extend(rows)

        class FakeConn:
            def cursor(self):
                return FakeCursor()

        universe_cols = {"market", "trade_date", "symbol", "universe_version", "eligible",
                         "exclude_reason", "rolling_dv_60", "valid_days", "symbol_name", "create_time"}
        with mock.patch.object(ml_ranker, "_q", side_effect=lambda _c, sql, _args=None: bars if "FROM market_price_history_daily" in sql else []), \
             mock.patch.object(ml_ranker, "_table_columns", side_effect=lambda _c, t: universe_cols if t == "algo_ml_universe_snapshot" else set()), \
             mock.patch.object(ml_ranker, "_now_utc_naive", return_value="2026-12-10 00:00:00"), \
             mock.patch.object(ml_ranker, "MIN_CROSS_SECTION", 1):
            ml_ranker._load_market_panels(FakeConn(), "US", [5], as_of_date=upper)

        eligible_rows = [row for row in captured if row[4] == 1]
        self.assertTrue(eligible_rows)
        self.assertTrue(all(row[5] == "" for row in eligible_rows))


if __name__ == "__main__":
    unittest.main()
