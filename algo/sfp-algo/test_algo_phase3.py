"""三期回测、多市场评级与情绪衰减回归覆盖。"""
import datetime as dt
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import algo  # noqa: E402
from test_algo import MockConn  # noqa: E402


class Phase3Tests(unittest.TestCase):
    def test_backtest_10d_and_old_table_fallback(self):
        dates = [f"2026-01-{day:02d}" for day in range(1, 16)]
        item = (1, 2, dates[0], "US", "intraday", "AAPL", "Apple", "US", "推荐", 80, 100.0, None)

        def run(has_10d):
            def handler(sql, args, many):
                if "FROM market_stock_pick_item" in sql:
                    return [item]
                if "FROM market_heat_daily" in sql:
                    return [(d, 0.1) for d in dates]
                if "SHOW COLUMNS" in sql and "algo_pick_backtest" in sql:
                    return [("ret_10d",), ("bench_10d",)] if has_10d else []
                if "FROM market_price_history_daily" in sql:
                    return [("AAPL", d, 99.0, 100.0 + i) for i, d in enumerate(dates)]
                if "SHOW COLUMNS" in sql:
                    return [(name,) for name in ("median_ret", "profit_loss_ratio", "ret_std", "excess_ir")]
                return []
            c = MockConn(handler)
            algo.backtest(c)
            bt_sql, bt_rows = next((sql, rows) for sql, rows in c.executed_many if "algo_pick_backtest" in sql and "summary" not in sql)
            summaries = next(rows for sql, rows in c.executed_many if "algo_pick_backtest_summary" in sql)
            return bt_sql, bt_rows[0], summaries

        sql, row, summaries = run(True)
        self.assertIn("ret_10d", sql)
        self.assertIn("bench_10d", sql)
        self.assertAlmostEqual(row[12], round((110 / 99 - 1) * 100 - algo.BT_COST_PCT["US"], 4))
        self.assertIn(10, {summary[2] for summary in summaries})
        sql, row, summaries = run(False)
        self.assertNotIn("ret_10d", sql)
        self.assertEqual(len(row), 17)
        self.assertNotIn(10, {summary[2] for summary in summaries})

    def test_exit_delay_classification(self):
        down = ("d1", 9, 9, 9, 9, 100)
        halt = ("d2", 9, 9, 9, 9, 0)
        trade = ("d3", 9.2, 9.5, 9.6, 9.1, 100)
        self.assertTrue(algo._is_untradable_exit(down, 10, "CN"))
        self.assertTrue(algo._is_untradable_exit(halt, 9, "CN"))
        self.assertFalse(algo._is_untradable_exit(down, 10, "US"))
        self.assertFalse(algo._is_untradable_exit(trade, 9, "CN"))
        after = [down, halt, trade]
        selected = algo._find_exit_bar(after, 1, "CN", 10)
        self.assertEqual(selected, trade)
        dates = ["d0", down[0], halt[0], trade[0]]
        bench = {"d0": 0.0, down[0]: 1.0, halt[0]: 1.0, trade[0]: 2.0}
        self.assertAlmostEqual(algo.compound_range(dates, bench, "d0", selected[0]), 4.0502, places=3)
        continuous = [(f"x{i}", 9, 9, 9, 9, 0) for i in range(6)]
        self.assertIsNone(algo._find_exit_bar(continuous, 1, "CN", 10))

    def test_dynamic_impact_cost_and_no_volume_fallback(self):
        self.assertEqual(algo._backtest_cost_pct([], "2026-01-10", "US"), algo.BT_COST_PCT["US"])
        self.assertEqual(algo._backtest_cost_pct([("2026-01-01", 1, 2, 2, 2, None)], "2026-01-10", "US"), algo.BT_COST_PCT["US"])
        liquid = [(f"2026-01-{i:02d}", 10, 10, 10, 10, 1e8) for i in range(1, 10)]
        illiquid = [(f"2026-01-{i:02d}", 10, 10, 10, 10, 1) for i in range(1, 10)]
        self.assertGreater(algo._backtest_cost_pct(illiquid, "2026-01-10", "US"), algo._backtest_cost_pct(liquid, "2026-01-10", "US"))

    def test_rating_history_isolated_by_market(self):
        versions = [
            (1, "ABC", 1, "持有", 50, "auto", dt.datetime(2026, 1, 1), "US"),
            (2, "ABC", 2, "买入", 80, "auto", dt.datetime(2026, 1, 2), "US"),
            (3, "ABC", 1, "回避", 20, "auto", dt.datetime(2026, 1, 1), "HK"),
            (4, "ABC", 2, "持有", 50, "auto", dt.datetime(2026, 1, 2), "HK"),
        ]
        def handler(sql, args, many):
            if "SHOW COLUMNS" in sql:
                return [("market",)]
            if "FROM research_company_rating_version" in sql:
                return versions
            return []
        c = MockConn(handler)
        self.assertEqual(algo.rating(c), "rating changes=2")
        rows = next(rows for sql, rows in c.executed_many if "algo_rating_change" in sql)
        self.assertEqual({row[10] for row in rows}, {"US", "HK"})

    def test_weekend_decay_integral(self):
        friday = dt.datetime(2026, 12, 18, 12)
        monday = dt.datetime(2026, 12, 21, 12)
        self.assertAlmostEqual(algo._effective_decay_hours(friday, monday, "US"), 36.0)
        self.assertEqual(algo._effective_decay_hours(monday, friday, "US"), 0.0)

    def test_clarification_damps_but_hard_enforcement_does_not(self):
        plain = algo.polarity("公司调查处罚并诉讼")
        self.assertLess(plain, 0)
        self.assertAlmostEqual(algo.polarity("公司调查处罚并诉讼，澄清公告称传闻不属实"), plain * 0.25)
        hard = algo.polarity("公司澄清公告，但已收到行政处罚并被罚款")
        self.assertLessEqual(hard, plain)

    def test_sql_static_contract(self):
        parents = Path(__file__).resolve().parents
        if len(parents) <= 2:
            self.skipTest("仓库根目录不可见（容器隔离冒烟环境），跳过 SQL 静态契约检查")
        path = parents[2] / "sql/fix-20261217-stock-selection-sentiment-phase3.sql"
        if not path.is_file():
            self.skipTest(f"未挂载 SQL 迁移文件 ({path})，跳过 SQL 静态契约检查")
        sql = path.read_text(encoding="utf-8")
        self.assertRegex(path.name, r"^[a-z0-9]+(?:-[a-z0-9]+)*\.sql$")
        self.assertNotRegex(sql, r"(?im)^\s*DELIMITER\b")
        self.assertNotIn("<CHANGE_ME", sql)
        self.assertIn("information_schema", sql.lower())
        self.assertIn("PREPARE stmt FROM @sql", sql)
        self.assertIn("ret_10d DOUBLE NULL", sql)
        self.assertIn("bench_10d DOUBLE NULL", sql)
        self.assertIn("PRIMARY KEY (market,symbol,day)", sql)
        self.assertIn("ix_ane_mkt_day", sql)
        self.assertIn("ix_arc_mkt_time", sql)


if __name__ == "__main__":
    unittest.main()
