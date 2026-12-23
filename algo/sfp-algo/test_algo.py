#!/usr/bin/env python3
"""sfp-algo 全面单元测试（纯标准库 unittest，不依赖外部 MySQL）。"""
import datetime as dt
import json
import math
import os
import sys
import unittest
from pathlib import Path
from unittest import mock

# 确保直接从当前目录导入 algo 模块
sys.path.insert(0, str(Path(__file__).resolve().parent))
import algo  # noqa: E402


class MockCursor:
    def __init__(self, conn):
        self.conn = conn
        self._result = []

    def __enter__(self):
        return self

    def __exit__(self, exc_type, exc, tb):
        return False

    def execute(self, sql, args=None):
        self.conn.executed.append((sql, args))
        self._result = self.conn._dispatch(sql, args, many=False)
        return len(self._result) if isinstance(self._result, list) else 0

    def executemany(self, sql, rows):
        rows_list = list(rows)
        self.conn.executed_many.append((sql, rows_list))
        self.conn._dispatch(sql, rows_list, many=True)
        return len(rows_list)

    def fetchall(self):
        return self._result


class MockConn:
    """支持路由模拟结果、记录 SQL 与校验显式事务生命周期的轻量连接 Mock。"""

    def __init__(self, handler):
        self._handler = handler
        self.executed = []
        self.executed_many = []
        self.tx_events = []
        self.closed = False

    def cursor(self):
        return MockCursor(self)

    def begin(self):
        self.tx_events.append("begin")

    def commit(self):
        self.tx_events.append("commit")

    def rollback(self):
        self.tx_events.append("rollback")

    def close(self):
        self.closed = True

    def _dispatch(self, sql, args, many=False):
        return self._handler(sql, args, many)


# ==============================================================================
# 1. 选股回测 (backtest) 测试
# ==============================================================================
class TestBacktest(unittest.TestCase):
    def test_resolve_entry_price_close_uses_t1_open(self):
        # 收盘版严禁使用 T 日收盘价（防前视），强制按 T+1 开盘价 25.2 入场
        bars = [
            ("2026-11-01", 24.5, 25.0),
            ("2026-11-02", 25.2, 27.5),
            ("2026-11-03", 27.0, 30.0),
        ]
        entry, after = algo.resolve_entry_price("close", "2026-11-01", 100.0, bars, adj_series=None, market="US")
        self.assertAlmostEqual(entry, 25.2)
        self.assertEqual(len(after), 2)
        ret_1d = (after[0][2] / entry - 1.0) * 100.0
        self.assertAlmostEqual(ret_1d, (27.5 / 25.2 - 1.0) * 100.0, places=4)

    def test_resolve_entry_price_close_missing_same_day_falls_back_to_t1_open(self):
        # 当日无日线，同样采用 T+1 开盘价作为同源可成交入场价
        bars = [
            ("2026-11-02", 26.0, 28.6),
        ]
        entry, after = algo.resolve_entry_price("close", "2026-11-01", 100.0, bars, adj_series=None, market="US")
        self.assertAlmostEqual(entry, 26.0)
        self.assertAlmostEqual((after[0][2] / entry - 1.0) * 100.0, 10.0, places=4)

    def test_resolve_entry_price_skips_untradable_t1(self):
        # 1) 尚未有次日开盘数据 -> (0.0, [])
        entry0, after0 = algo.resolve_entry_price("close", "2026-11-01", 10.0, [("2026-11-01", 9.8, 10.0)], market="CN")
        self.assertEqual((entry0, after0), (0.0, []))

        # 2) T+1 停牌 (volume == 0) -> (0.0, [])
        bars_susp = [
            ("2026-11-01", 9.8, 10.0, 10.1, 9.7, 1000.0),
            ("2026-11-02", 10.0, 10.0, 10.0, 10.0, 0.0),
        ]
        entry_s, after_s = algo.resolve_entry_price("close", "2026-11-01", 10.0, bars_susp, market="US")
        self.assertEqual((entry_s, after_s), (0.0, []))

        # 3) A 股 T+1 一字涨停板 (+10%, open==high==low==close) -> (0.0, [])
        bars_limit = [
            ("2026-11-01", 9.8, 10.0, 10.1, 9.7, 1000.0),
            ("2026-11-02", 11.0, 11.0, 11.0, 11.0, 500.0),
        ]
        entry_l, after_l = algo.resolve_entry_price("close", "2026-11-01", 10.0, bars_limit, market="CN")
        self.assertEqual((entry_l, after_l), (0.0, []))

    def test_resolve_entry_price_intraday_with_and_without_adj_factor(self):
        bars = [
            ("2026-11-01", 24.0, 25.0),
            ("2026-11-02", 25.5, 28.0),
        ]
        # 有复权因子：11-01 后发生 1拆4（adj_factor 1.0 -> 4.0），盘中未复权价 96.0 -> 复权价 24.0
        adj = [("2026-11-01", 1.0), ("2026-11-02", 4.0)]
        entry, _ = algo.resolve_entry_price("intraday", "2026-11-01", 96.0, bars, adj_series=adj, market="US")
        self.assertAlmostEqual(entry, 24.0)

        # 无复权因子时不再使用 T 日收盘价，退回 T+1 开盘价 25.5
        entry_no_adj, _ = algo.resolve_entry_price("intraday", "2026-11-01", 96.0, bars, adj_series=None, market="US")
        self.assertAlmostEqual(entry_no_adj, 25.5)

    def test_compound_range_aligns_suspended_stock_dates(self):
        # 个股在 11-01 选出，11-02 正常交易，11-03~11-04 停牌，11-05 复牌（after[1] 为 11-05）
        bench = {
            "2026-11-01": 0.5,
            "2026-11-02": 1.0,
            "2026-11-03": 2.0,
            "2026-11-04": -1.0,
            "2026-11-05": 1.5,
        }
        bdates = sorted(bench)
        # 严格对齐区间 (2026-11-01, 2026-11-05] 应包含 4 天大盘复利，而不是前 2 天
        aligned = algo.compound_range(bdates, bench, "2026-11-01", "2026-11-05")
        expected = ((1.01 * 1.02 * 0.99 * 1.015) - 1.0) * 100.0
        self.assertAlmostEqual(aligned, expected, places=6)

        old_2d = algo.compound(bdates, bench, "2026-11-01", 2)
        self.assertNotAlmostEqual(aligned, old_2d, places=2)

    def test_parse_pick_version(self):
        self.assertEqual(algo.parse_pick_version("2026-10-25", None), "v1")
        self.assertEqual(algo.parse_pick_version("2026-10-29", None), "v2")
        self.assertEqual(algo.parse_pick_version("2026-10-29", "not-json"), "v2")
        self.assertEqual(
            algo.parse_pick_version("2026-11-03", json.dumps({"run": {"modelVersion": 3, "scoringRule": "item2"}})),
            "v2-m3",
        )
        self.assertEqual(
            algo.parse_pick_version("2026-11-03", json.dumps({"run": {"modelVersion": 0, "scoringRule": "legacy"}})),
            "v2-leg",
        )
        self.assertEqual(
            algo.parse_pick_version("2026-11-03", json.dumps({"run": {"modelVersion": 0, "scoringRule": "item2"}})),
            "v2-i2",
        )

    def test_summarize_backtest_group_metrics(self):
        samples = [(4.0, 3.0), (2.0, 1.0), (-1.0, -2.0), (5.0, 4.0)]
        n, hit, avg_ret, avg_ex, med, plr, r_std, ex_ir = algo.summarize_backtest_group(samples)
        self.assertEqual(n, 4)
        self.assertAlmostEqual(hit, 75.0)
        self.assertAlmostEqual(avg_ret, 2.5)
        self.assertAlmostEqual(avg_ex, 1.5)
        self.assertAlmostEqual(med, 3.0)
        # 盈利均值 (4+2+5)/3 = 3.6667，亏损均值 1.0 -> 盈亏比 3.667
        self.assertAlmostEqual(plr, 3.667, places=3)
        self.assertIsNotNone(r_std)
        self.assertIsNotNone(ex_ir)

        # 全赚无亏 & 单样本边界
        n1, hit1, _, _, med1, plr1, std1, ir1 = algo.summarize_backtest_group([(3.0, 2.0)])
        self.assertEqual(n1, 1)
        self.assertEqual(hit1, 100.0)
        self.assertEqual(med1, 3.0)
        self.assertIsNone(plr1)
        self.assertIsNone(std1)
        self.assertIsNone(ir1)

    def test_backtest_end_to_end_no_n_plus_1_and_atomic_tx(self):
        ctx_m2 = json.dumps({"run": {"modelVersion": 2, "scoringRule": "item2"}})
        pick_items = [
            # US 股票1（停牌跳日）
            (1, 101, "2026-11-02", "US", "close", "AAPL", "Apple Inc.", "US", "强烈推荐", 85.0, 400.0, ctx_m2),
            # US 股票2（同市场，应与股票1共用一次批量日线查询）
            (2, 101, "2026-11-02", "US", "close", "NVDA", "NVIDIA Corp.", "US", "强烈推荐", 90.0, 120.0, ctx_m2),
            # CN 股票3（旧版 v1）
            (3, 100, "2026-10-20", "ALL", "close", "600519.SH", "贵州茅台", "CN", "推荐", 80.0, 1500.0, None),
        ]
        daily_queries = []

        def handler(sql, args, many):
            s = sql.strip()
            if "FROM market_stock_pick_item" in s:
                return pick_items
            if "FROM market_heat_daily" in s:
                mkt = args[0]
                if mkt == "US":
                    return [("2026-11-02", 0.5), ("2026-11-03", 1.0), ("2026-11-04", 2.0), ("2026-11-05", 1.0)]
                return [("2026-10-20", 0.2), ("2026-10-21", 0.5)]
            if "FROM market_price_history_daily" in s:
                daily_queries.append((s, args))
                mkt = args[0]
                if mkt == "US":
                    return [
                        # AAPL 11-02 当日复权收盘 100（item.price=400 模拟拆股后未复权），11-03 停牌，11-04 复牌 110
                        ("AAPL", "2026-11-02", 99.0, 100.0),
                        ("AAPL", "2026-11-04", 105.0, 110.0),
                        # NVDA 正常连续
                        ("NVDA", "2026-11-02", 118.0, 120.0),
                        ("NVDA", "2026-11-03", 121.0, 126.0),
                    ]
                return [
                    ("600519.SH", "2026-10-20", 1490.0, 1500.0),
                    ("600519.SH", "2026-10-21", 1510.0, 1530.0),
                ]
            if "SHOW COLUMNS FROM `market_adj_factor`" in s:
                raise RuntimeError("Table 'market_adj_factor' doesn't exist")
            if "SHOW COLUMNS FROM `algo_pick_backtest_summary`" in s:
                return [
                    ("market",), ("recommendation",), ("horizon",), ("version",),
                    ("n",), ("hit_rate",), ("avg_ret",), ("avg_excess",),
                    ("median_ret",), ("profit_loss_ratio",), ("ret_std",), ("excess_ir",), ("update_time",),
                ]
            return []

        c = MockConn(handler)
        msg = algo.backtest(c)
        self.assertIn("items=3", msg)

        # 验证彻底去 N+1：3 条选股跨越 2 个市场，仅查了 2 次日线 SQL（每个市场 1 次）！
        self.assertEqual(len(daily_queries), 2)

        # Q-09: AAPL 11-03 停牌、11-04 开盘入场并收盘离场，基准严格对齐实际持有闭区间 [11-04, 11-04] = 2.0%
        bt_rows = [rows for sql, rows in c.executed_many if "algo_pick_backtest" in sql and "summary" not in sql][0]
        aapl_row = [r for r in bt_rows if r[5] == "AAPL"][0]
        self.assertAlmostEqual(aapl_row[9], 105.0)   # entry_price (T+1 open)
        expected_aapl_ret = round((110.0 / 105.0 - 1.0) * 100.0 - algo.BT_COST_PCT["US"], 4)
        self.assertAlmostEqual(aapl_row[10], expected_aapl_ret, places=4)   # ret_1d 扣成本后净收益
        self.assertAlmostEqual(aapl_row[13], 2.0, places=2)  # bench_1d 严格对齐到实际入场/出场日 11-04

        # 验证显式事务原子更新
        self.assertEqual(c.tx_events, ["begin", "commit"])
        # 验证 summary 写入了 v2-m2 与 v1，且含新指标列
        sum_rows = [rows for sql, rows in c.executed_many if "algo_pick_backtest_summary" in sql][0]
        versions = {r[3] for r in sum_rows}
        self.assertIn("v2-m2", versions)
        self.assertIn("v1", versions)
        self.assertEqual(len(sum_rows[0]), 13)

    def test_atomic_replace_rolls_back_on_error(self):
        def handler(sql, args, many):
            if many:
                raise RuntimeError("disk full")
            return []

        c = MockConn(handler)
        with self.assertRaises(RuntimeError):
            algo.atomic_replace(c, "DELETE FROM t", "INSERT INTO t VALUES (%s)", [(1,)])
        self.assertEqual(c.tx_events, ["begin", "rollback"])

    def test_backtest_legacy_9col_summary_fallback(self):
        def handler(sql, args, many):
            if "FROM market_stock_pick_item" in sql:
                return [(1, 10, "2026-10-29", "US", "close", "AAPL", "Apple", "US", "推荐", 80.0, 100.0, None)]
            if "FROM market_heat_daily" in sql:
                return [("2026-10-29", 0.0), ("2026-10-30", 1.0)]
            if "FROM market_price_history_daily" in sql:
                return [("AAPL", "2026-10-29", 99.0, 100.0), ("AAPL", "2026-10-30", 101.0, 105.0)]
            if "SHOW COLUMNS FROM `algo_pick_backtest_summary`" in sql:
                # 模拟未执行 ALTER TABLE 的老库（只有 9 列）
                return [("market",), ("recommendation",), ("horizon",), ("version",), ("n",), ("hit_rate",), ("avg_ret",), ("avg_excess",), ("update_time",)]
            if "SHOW COLUMNS" in sql:
                return []
            return []

        c = MockConn(handler)
        algo.backtest(c)
        sum_rows = [rows for sql, rows in c.executed_many if "algo_pick_backtest_summary" in sql][0]
        self.assertEqual(len(sum_rows[0]), 9)

    def test_backtest_intraday_uses_market_adj_factor_table_when_present(self):
        # 端到端验证：当 market_adj_factor 表存在时，盘中版选股价自动乘以复权比对齐前复权日线
        def handler(sql, args, many):
            if "FROM market_stock_pick_item" in sql:
                # 盘中入选时未复权价 96.0，之后发生 1拆4
                return [(10, 200, "2026-11-02", "US", "intraday", "NVDA", "NVIDIA", "US", "强烈推荐", 90.0, 96.0, None)]
            if "FROM market_heat_daily" in sql:
                return [("2026-11-02", 0.5), ("2026-11-03", 1.0)]
            if "FROM market_price_history_daily" in sql:
                # 拆股后前复权日线：当日收盘 25.0，次日收盘 26.4（相对复权盘中价 24.0 涨 +10%）
                return [("NVDA", "2026-11-02", 24.0, 25.0), ("NVDA", "2026-11-03", 25.0, 26.4)]
            if "SHOW COLUMNS FROM `market_adj_factor`" in sql:
                return [("symbol",), ("market",), ("trade_date",), ("adj_factor",)]
            if "FROM market_adj_factor" in sql:
                return [("NVDA", "2026-11-02", 1.0), ("NVDA", "2026-11-03", 4.0)]
            if "SHOW COLUMNS FROM `algo_pick_backtest_summary`" in sql:
                return [
                    ("market",), ("recommendation",), ("horizon",), ("version",),
                    ("n",), ("hit_rate",), ("avg_ret",), ("avg_excess",),
                    ("median_ret",), ("profit_loss_ratio",), ("ret_std",), ("excess_ir",), ("update_time",),
                ]
            return []

        c = MockConn(handler)
        algo.backtest(c)
        bt_rows = [rows for sql, rows in c.executed_many if "algo_pick_backtest" in sql and "summary" not in sql][0]
        self.assertAlmostEqual(bt_rows[0][9], 24.0)    # 96.0 * (1.0 / 4.0) = 24.0
        self.assertAlmostEqual(bt_rows[0][10], round(10.0 - algo.BT_COST_PCT["US"], 4))   # 扣除 US 双边成本 0.14%


# ==============================================================================
# 2. 个股舆情分 (symsent) 与事件突增 (event) 测试
# ==============================================================================
class TestSentimentAndEvent(unittest.TestCase):
    def _sample_matcher(self):
        def handler(sql, args, many):
            if "FROM market_heat_snapshot" in sql:
                return [
                    ("0700.HK", "腾讯控股", "HK"),
                    ("3690.HK", "美团-W", "HK"),
                    ("000002.SZ", "万科A", "CN"),
                    ("300059.SZ", "东方财富", "CN"),
                    ("300024.SZ", "机器人", "CN"),
                    ("AAPL", "Apple Inc.", "US"),
                    ("NVDA", "NVIDIA Corporation", "US"),
                    ("INTC", "Intel Corporation", "US"),
                    ("AI", "C3.ai Inc.", "US"),
                    ("ON", "ON Semiconductor Corp.", "US"),
                    ("NOW", "ServiceNow Inc.", "US"),
                    ("ALL", "Allstate Corp.", "US"),
                    ("LOW", "Lowe's Companies Inc.", "US"),
                    ("FAST", "Fastenal Company", "US"),
                    ("CASH", "Pathward Financial Inc.", "US"),
                ]
            if "SHOW COLUMNS FROM `market_instrument`" in sql:
                return [("symbol",), ("name",), ("market",), ("enabled",), ("category",)]
            if "FROM market_instrument" in sql:
                return [
                    ("MSFT", "Microsoft Corporation", "US"),
                    ("TSLA", "Tesla, Inc.", "US"),
                    ("600519.SH", "贵州茅台", "CN"),
                ]
            if "SHOW COLUMNS FROM `market_symbol_alias`" in sql:
                return [("symbol",), ("alias",), ("market",)]
            if "FROM market_symbol_alias" in sql:
                return [("600519.SH", "茅台", "CN")]
            return []

        return algo.build_entity_dict(MockConn(handler))

    def test_entity_matching_chinese_2char_and_stopwords(self):
        m = self._sample_matcher()
        # 2 字中文简称均可命中：腾讯、美团、万科、茅台、苹果（美股内置中文映射）
        hits = m.match_with_spans("腾讯与美团宣布合作，万科和茅台走强，苹果发布新芯片")
        self.assertTrue({"0700.HK", "3690.HK", "000002.SZ", "600519.SH", "AAPL"}.issubset(hits.keys()))

        # 停用词与泛词绝不误命中（如 中国/银行/证券/科技/东方财富/机器人）
        noise = m.match_with_spans("中国银行与证券科技板块走强，人形机器人概念大涨 - 东方财富")
        self.assertEqual(noise, {})

    def test_entity_matching_us_tickers_and_ambiguous_blocklist(self):
        m = self._sample_matcher()
        # 显式 Ticker 格式（无需上下文即可命中，包括歧义代码 $AI / (ON)）
        h1 = m.match_with_spans("Watch $AAPL and (NVDA) and （TSLA） and $AI today")
        self.assertTrue({"AAPL", "NVDA", "TSLA", "AI"}.issubset(h1.keys()))

        # 独立大写词边界 + 财经上下文命中非歧义美股
        h2 = m.match_with_spans("NVDA surges 8% after Q3 revenue beat, MSFT upgraded")
        self.assertIn("NVDA", h2)
        self.assertIn("MSFT", h2)

        # 常见英文歧义词 AI/ON/IT/ALL/NOW/ARE/SO/OR/BE/GO/LOW/FAST/CASH 即使在财经新闻里也不误触发
        h3 = m.match_with_spans(
            "AI rally is ON NOW as ALL stocks ARE moving FAST with LOW CASH and IT spend"
        )
        for bad in ("AI", "ON", "NOW", "ALL", "LOW", "FAST", "CASH"):
            self.assertNotIn(bad, h3)

        # 长英文公司名在财经语境下命中
        h4 = m.match_with_spans("Nvidia and Microsoft shares rally on strong earnings guidance")
        self.assertIn("NVDA", h4)
        self.assertIn("MSFT", h4)

        # 无财经上下文时不误触发裸大写或普通英文词
        h5 = m.match_with_spans("He visited Microsoft campus to see NVDA demo")
        self.assertEqual(h5, {})

        # $前缀带长英文词不会截断误命中（如 $APPLES 不应截成 APPL）
        h6 = m.match_with_spans("Buy $APPLES and $AAPLX today")
        self.assertNotIn("AAPL", h6)

    def test_hk_cn_explicit_codes_aliases_and_watchlist(self):
        def handler(sql, args, many):
            if "FROM market_heat_snapshot" in sql:
                return [("00700.HK", "腾讯控股", "HK"), ("600519.SH", "贵州茅台", "CN")]
            if "SHOW COLUMNS FROM `market_watchlist`" in sql:
                return [("symbol",), ("name",), ("market",), ("enabled",)]
            if "FROM market_watchlist" in sql:
                return [("300750.SZ", "宁德时代新能源科技股份有限公司", "CN")]
            return []

        m = algo.build_entity_dict(MockConn(handler))
        # 显式港股 / A 股数字代码均能命中（含 4/5 位港股兼容）
        h_codes = m.match_with_spans("机构看多 0700.HK 与 (600519.SH)，同时调研（300750）与 HK:00700")
        self.assertTrue({"00700.HK", "600519.SH", "300750.SZ"}.issubset(h_codes.keys()))

        # 裸数字不误触发（无括号/后缀/交易所前缀）
        h_bare = m.match_with_spans("公司全年研发投入600519万元，新增300750台设备")
        self.assertEqual(h_bare, {})

        # HK_CN_ALIASES 与 market_watchlist 中文别名挂载生效
        h_zh = m.match_with_spans("腾讯发布新游戏，茅台销量稳健，宁德时代出海加速")
        self.assertTrue({"00700.HK", "600519.SH", "300750.SZ"}.issubset(h_zh.keys()))

    def test_source_weight_hierarchy_and_word_boundary(self):
        self.assertGreater(algo.source_weight("sec"), algo.source_weight("reuters"))
        self.assertGreater(algo.source_weight("reuters"), algo.source_weight("eastmoney"))
        self.assertGreater(algo.source_weight("eastmoney"), algo.source_weight("x_monitor"))
        # 不应将含 'ir' 子串的普通来源误判为官方 IR 公告源
        self.assertLess(algo.source_weight("first_finance"), 1.0)
        self.assertLess(algo.source_weight("pr_wire"), 1.0)

    def test_polarity_chinese_and_english_with_negation_and_compounds(self):
        # 英文正向 & 负向
        self.assertGreater(algo.polarity("AAPL beats estimates and raises guidance, shares surge"), 0.5)
        self.assertLess(algo.polarity("Stock plunges after downgrade, lawsuit and mass layoffs"), -0.5)
        self.assertGreater(algo.polarity("Company announces $10B buyback and upgrade"), 0.5)
        self.assertLess(algo.polarity("Automaker faces major recall and misses quarterly revenue"), -0.5)

        # 中文否定词反转
        self.assertGreater(algo.polarity("公司正式否认裁员传闻"), 0.0)
        self.assertLess(algo.polarity("本季度业绩未能超预期"), 0.0)
        self.assertLess(algo.polarity("核心产品未见增长"), 0.0)
        self.assertGreater(algo.polarity("管理层称不会下调全年指引"), 0.0)

        # 英文否定词反转
        self.assertGreater(algo.polarity("Company denies layoff rumors"), 0.0)
        self.assertLess(algo.polarity("Chipmaker fails to beat estimates"), 0.0)
        self.assertLess(algo.polarity("Analyst says this is not an upgrade"), 0.0)

        # 非否定副词不误反转（“不断增长”、“不仅大涨”）
        self.assertGreater(algo.polarity("公司营收不断增长，利润不仅大涨而且超预期"), 0.5)

        # 复合短语与后置缓和词
        self.assertGreater(algo.polarity("季度亏损收窄，毛利率提升"), 0.5)
        self.assertGreater(algo.polarity("午后跌幅收窄"), 0.0)
        self.assertGreater(algo.polarity("一季度亏损大幅收窄"), 0.0)
        self.assertLess(algo.polarity("营收增速放缓，涨幅收窄"), -0.5)
        self.assertGreater(algo.polarity("Quarterly loss narrows sharply"), 0.0)

    def test_entity_local_window_prevents_cross_talk(self):
        m = self._sample_matcher()
        # 同一篇新闻同时提及两只股票，中间间隔 > 60 字符
        filler = "今天科技板块整体交易非常活跃，市场资金在半导体产业链内部出现显著分化，多家机构对行业未来几个季度的资本开支节奏进行了重新评估与跟踪观察。"
        text = f"英伟达财报大超预期暴涨创新高！{filler}反观英特尔业绩不及预期且遭遇下调评级暴跌。"
        matched = m.match_with_spans(text)
        self.assertIn("NVDA", matched)
        self.assertIn("INTC", matched)

        pol_nvda = algo.entity_polarity(text, matched["NVDA"]["spans"], total_entities=len(matched))
        pol_intc = algo.entity_polarity(text, matched["INTC"]["spans"], total_entities=len(matched))
        self.assertGreater(pol_nvda, 0.5)
        self.assertLess(pol_intc, -0.5)

    def test_symsent_source_weight_pub_time_dedup_bayes_and_210d_retention(self):
        fixed_now = dt.datetime(2026, 11, 19, 10, 0, 0)
        # 1) AAPL 只有 1 条刚刚发布的普通利好新闻 -> 贝叶斯收缩 K=1.5 防止打满 100 分（应为 100*1/(1+1.5)=40.0）
        # 2) AAPL 同一条新闻被 x_monitor 转载（标题加了来源后缀）-> 去重不叠加，且保留权重更高的 eastmoney
        # 3) NVDA 一条 48h 前发布的旧闻但刚入库（pub_time 是 48h 前，create_time 是 1 分钟前）-> 按 pub_time 衰减！
        t_now = fixed_now
        t_48h_ago = fixed_now - dt.timedelta(hours=48)
        news_sqls = []

        def handler(sql, args, many):
            if "FROM market_heat_snapshot" in sql:
                return [("AAPL", "Apple Inc.", "US"), ("NVDA", "NVIDIA Corporation", "US")]
            if "SHOW COLUMNS" in sql:
                return []
            if "FROM sentiment_news" in sql:
                news_sqls.append(sql)
                return [
                    # 同标题重复转载：eastmoney (w=1.0) vs x_monitor (w=0.55)
                    (1, "x_monitor", "$AAPL beats estimates and surges - 新浪财经", "", t_now, t_now),
                    (2, "eastmoney", "$AAPL beats estimates and surges - 东方财富", "", t_now, t_now),
                    # 延迟入库测试：COALESCE(pub_time, create_time) 传回的是 48h 前的 pub_time
                    (3, "reuters", "$NVDA beats estimates and surges", "", t_48h_ago, t_now),
                ]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            res = algo.symsent(c)

        self.assertIn("symbols=2", res)
        self.assertIn("mentions=2", res)  # 3 条新闻去重后只剩 2 条！

        saved = {r[0]: r for r in c.executed_many[0][1]}
        # Q-10: 直接使用原始有上界单调极性 pol（移除错误 1-2*|pol| 反演）并保留贝叶斯收缩
        raw_pol = algo.polarity("$AAPL beats estimates and surges")
        self.assertEqual(saved["AAPL"][5], 1)
        self.assertAlmostEqual(saved["AAPL"][4], round(100.0 * raw_pol * 1.0 / (1.0 + 1.5), 1), places=1)

        # NVDA: w=1.3 * exp(-48/24) = 1.3 * e^-2 ≈ 0.1759
        expected_w = 1.3 * math.exp(-2.0)
        expected_nvda = round(100.0 * raw_pol * expected_w / (expected_w + 1.5), 1)
        self.assertAlmostEqual(saved["NVDA"][4], expected_nvda, places=1)

        # 确认清理 SQL 使用 210 天保留窗口，且 match_news 过滤了 skip_analysis=0
        self.assertEqual(len(news_sqls), 1)
        self.assertIn("skip_analysis", news_sqls[0])
        del_sqls = [sql for sql, _ in c.executed if "DELETE FROM algo_symbol_sentiment" in sql]
        self.assertEqual(len(del_sqls), 1)
        self.assertIn("INTERVAL 210 DAY", del_sqls[0])

    def test_event_window_10d_and_dedup_prevents_false_spike(self):
        fixed_now = dt.datetime(2026, 11, 19, 6, 0, 0)  # 北京时间 2026-11-19 14:00
        news_window_args = []

        def handler(sql, args, many):
            if "FROM market_heat_snapshot" in sql:
                return [("AAPL", "Apple Inc.", "US"), ("NVDA", "NVIDIA Corporation", "US")]
            if "SHOW COLUMNS" in sql:
                return []
            if "FROM sentiment_news" in sql:
                news_window_args.append(args)
                return [
                    # AAPL: 一稿多发 4 篇同标题转载 -> 去重后仅 1 条，不应触发突增！
                    (1, "sina", "$AAPL 发布新款芯片引发热议 - 新浪财经", "", fixed_now, fixed_now),
                    (2, "eastmoney", "$AAPL 发布新款芯片引发热议 - 东方财富", "", fixed_now, fixed_now),
                    (3, "ths", "【快讯】$AAPL 发布新款芯片引发热议", "", fixed_now, fixed_now),
                    (4, "x_monitor", "$AAPL 发布新款芯片引发热议！", "", fixed_now, fixed_now),
                    # NVDA: 3 篇完全不同的独立事件 -> 触发突增（cnt=3 >= 3*max(0, 0.5)=1.5）
                    (5, "reuters", "$NVDA launches Blackwell Ultra chip", "", fixed_now, fixed_now),
                    (6, "bloomberg", "$NVDA beats Q3 earnings and raises outlook", "", fixed_now, fixed_now),
                    (7, "wallstreetcn", "$NVDA announces new $50B share buyback", "", fixed_now, fixed_now),
                ]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            algo.event(c)

        # 确认拉取窗口为 24 * 10 = 240 小时
        self.assertEqual(news_window_args[0], (240,))
        ev_rows = c.executed_many[0][1]
        syms = [r[0] for r in ev_rows]
        self.assertNotIn("AAPL", syms)
        self.assertIn("NVDA", syms)


# ==============================================================================
# 3. 舆情-价格相关性 (corr) 测试
# ==============================================================================
class TestCorr(unittest.TestCase):
    def test_us_dst_and_close_cutoff_zoneinfo(self):
        # 美东夏令时 (2026-07-15, EDT=UTC-4): UTC 20:30 = 当地 16:30 (>=16:00 盘后) -> 归入次日 2026-07-16
        self.assertEqual(
            algo.sentiment_trade_date(dt.datetime(2026, 7, 15, 20, 30), "US", ["2026-07-15", "2026-07-16"]),
            "2026-07-16",
        )
        # 美东冬令时 (2026-01-15, EST=UTC-5): 同一个 UTC 20:30 = 当地 15:30 (<16:00 盘中) -> 归入当日 2026-01-15
        self.assertEqual(
            algo.sentiment_trade_date(dt.datetime(2026, 1, 15, 20, 30), "US", ["2026-01-15", "2026-01-16"]),
            "2026-01-15",
        )
        # 美东冬令时 UTC 21:05 = 当地 16:05 (>=16:00 盘后) -> 归入次日 2026-01-16
        self.assertEqual(
            algo.sentiment_trade_date(dt.datetime(2026, 1, 15, 21, 5), "US", ["2026-01-15", "2026-01-16"]),
            "2026-01-16",
        )

    def test_cn_close_cutoff_prevents_lookahead(self):
        # A 股收盘 15:00 北京时间 = UTC 07:00
        cal = ["2026-11-16", "2026-11-17"]
        # 北京 14:50 (UTC 06:50) -> 盘中，归当日
        self.assertEqual(algo.sentiment_trade_date(dt.datetime(2026, 11, 16, 6, 50), "CN", cal), "2026-11-16")
        # 北京 15:05 (UTC 07:05) -> 盘后，归下一交易日 11-17
        self.assertEqual(algo.sentiment_trade_date(dt.datetime(2026, 11, 16, 7, 5), "CN", cal), "2026-11-17")

    def test_pearson_spearman_min_n_and_t_stat_filter(self):
        # 样本量 < 10 必须返回 None
        self.assertIsNone(algo.pearson(list(range(9)), list(range(9))))
        self.assertIsNone(algo.spearman(list(range(9)), list(range(9))))

        # 强单调非线性关系（n=12）：Spearman = 1.0，显著通过 t 检验
        x = list(range(1, 13))
        y = [v ** 3 for v in x]
        self.assertAlmostEqual(algo.spearman(x, y, sig_filter=True), 1.0)
        self.assertGreater(algo.pearson(x, y, sig_filter=True), 0.9)

        # 含平局的平均秩
        self.assertEqual(algo._average_ranks([10, 20, 20, 30]), [1.0, 2.5, 2.5, 4.0])

        # 弱相关噪声（n=12）：不满足显著性时 sig_filter=True 返回 None
        xn = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]
        yn = [3, -2, 1, -4, 5, -1, 2, -3, 4, -5, 1, -1]
        raw_r = algo.pearson(xn, yn, sig_filter=False)
        self.assertIsNotNone(raw_r)
        self.assertIsNone(algo.pearson(xn, yn, sig_filter=True))

    def test_corr_end_to_end_with_ext_cols(self):
        base_day = dt.date(2026, 10, 1)
        fixed_now = dt.datetime(2026, 11, 19, 10, 0, 0)
        # 构造 20 个交易日，CN 舆情（盘中 UTC 05:00）与当日指数高度正相关，次日为弱噪声
        cn_bench = []
        sent_rows = []
        for i in range(20):
            d = base_day + dt.timedelta(days=i * 2)
            val = float(i - 10)
            cn_bench.append((d.isoformat(), val * 0.2))
            # UTC 05:00 = 北京 13:00（收盘前），归属当日
            sent_rows.append((dt.datetime(d.year, d.month, d.day, 5, 0), None, None, val * 5.0))

        def handler(sql, args, many):
            if "FROM sentiment_analysis" in sql:
                return sent_rows
            if "FROM market_heat_daily" in sql:
                return cn_bench if args[0] == "CN" else []
            if "SHOW COLUMNS FROM `algo_sentiment_price_corr`" in sql:
                return [
                    ("market",), ("window_days",), ("n",), ("corr_same",), ("corr_next",),
                    ("hit_next",), ("spearman_same",), ("spearman_next",), ("t_stat_same",), ("t_stat_next",), ("update_time",),
                ]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            algo.corr(c)

        saved = {(r[0], r[1]): r for r in c.executed_many[0][1]}
        cn90 = saved[("CN", 90)]
        self.assertEqual(cn90[2], 20)            # n=20
        self.assertAlmostEqual(cn90[3], 1.0)     # corr_same = 1.0
        self.assertAlmostEqual(cn90[6], 1.0)     # spearman_same = 1.0
        self.assertIsNotNone(cn90[8])            # t_stat_same

    def test_corr_legacy_7col_fallback(self):
        def handler(sql, args, many):
            if "FROM sentiment_analysis" in sql:
                return []
            if "FROM market_heat_daily" in sql:
                return []
            if "SHOW COLUMNS FROM `algo_sentiment_price_corr`" in sql:
                return [("market",), ("window_days",), ("n",), ("corr_same",), ("corr_next",), ("hit_next",), ("update_time",)]
            return []

        c = MockConn(handler)
        algo.corr(c)
        rows = c.executed_many[0][1]
        self.assertEqual(len(rows), 6)
        self.assertEqual(len(rows[0]), 7)


# ==============================================================================
# 4. 热度异动 (anomaly) 测试
# ==============================================================================
class TestAnomaly(unittest.TestCase):
    def test_anomaly_self_rolling_zscore_and_turnover_approx(self):
        # 构造两只股票：
        # 1) BIG（大盘股）：过去 20 天每天稳定 100 亿左右，今天 102 亿（虽然全市场横截面很大，但相对自身 Z≈0.4，不该入榜！）
        # 2) SMALL（中小盘真异动）：过去 20 天每天 ~5000 万（其中日线 turnover=0，需靠 close*volume 近似），
        #    今天突然放量到 5 亿（量比 4.5，相对自身 Z >> 2），必须入榜！
        hist_rows = []
        base = dt.date(2026, 10, 15)
        for i in range(20):
            d = (base + dt.timedelta(days=i)).isoformat()
            # BIG 每天在 95~105 亿波动
            big_t = 1e10 * (0.95 + 0.005 * i)
            hist_rows.append(("BIG", d, 100.0, 1e8, big_t))
            # SMALL 日线 turnover=0，依赖 close * volume * 100（CN 单位为手=100股）近似（4500万~5500万）
            sm_vol = 5e4 * (0.9 + 0.01 * i)
            hist_rows.append(("SMALL", d, 10.0, sm_vol, 0.0))

        latest_sqls = []

        def handler(sql, args, many):
            if "JOIN (SELECT market, MAX(snap_time)" in sql:
                latest_sqls.append(sql)
                return [("CN", "2026-11-19", dt.datetime(2026, 11, 19, 7, 0))]
            if "FROM market_heat_snapshot WHERE market=" in sql:
                return [
                    ("BIG", "大盘蓝筹", 1.2, 3.0, 1.02e10),
                    ("SMALL", "中小盘异动", 8.5, 4.5, 5.0e8),
                ]
            if "FROM market_price_history_daily" in sql:
                return hist_rows
            return []

        c = MockConn(handler)
        algo.anomaly(c)
        # 确认使用了 JOIN 最新 snap_time 取同一行 trade_date 的 SQL
        self.assertEqual(len(latest_sqls), 1)
        out = c.executed_many[0][1]
        syms = [r[2] for r in out]
        self.assertIn("SMALL", syms)
        self.assertNotIn("BIG", syms)

    def test_anomaly_score_clipping_prevents_50x_monopoly(self):
        # 极端冷门复牌股：量比 50x，但 Z 刚过 2.1，涨幅仅 0.5%
        s_extreme_vr = algo.compute_anomaly_base_score(vr=50.0, z=2.1, chg=0.5)
        # 全面共振强势放量股：量比 6.5x，Z=4.8，涨幅 9.5%
        s_strong = algo.compute_anomaly_base_score(vr=6.5, z=4.8, chg=9.5)
        self.assertGreater(s_strong, s_extreme_vr)
        self.assertLessEqual(s_extreme_vr, 100.0)
        self.assertLessEqual(s_strong, 100.0)

        # 验证 >=5 候选时的分位数融合不溢出且保持排序合理
        cands = [
            ("EXTREME", "极端量比", 0.5, 50.0, 1e7, 2.1),
            ("STRONG", "全面共振", 9.5, 6.5, 5e8, 4.8),
            ("MID1", "中等1", 3.0, 3.0, 2e8, 2.5),
            ("MID2", "中等2", 4.0, 3.5, 2e8, 3.0),
            ("MID3", "中等3", 2.0, 2.8, 2e8, 2.2),
        ]
        scores = algo.score_anomaly_candidates(cands)
        self.assertEqual(len(scores), 5)
        self.assertGreater(scores[1], scores[0])  # STRONG > EXTREME

    def test_anomaly_cross_sectional_fallback_when_no_history(self):
        # 无历史日线（新股），但市场横截面样本 >= 30 时优雅回退到横截面 Z-score
        snap = [(f"S{i}", f"股{i}", 1.0, 1.0, 1e7) for i in range(35)]
        snap.append(("NEWIPO", "次新爆量", 10.0, 5.0, 1e10))

        def handler(sql, args, many):
            if "JOIN (SELECT market, MAX(snap_time)" in sql:
                return [("CN", "2026-11-19", dt.datetime(2026, 11, 19, 7, 0))]
            if "FROM market_heat_snapshot WHERE market=" in sql:
                return snap
            if "FROM market_price_history_daily" in sql:
                return []
            return []

        c = MockConn(handler)
        algo.anomaly(c)
        out = c.executed_many[0][1]
        self.assertEqual([r[2] for r in out], ["NEWIPO"])
        # 确认 60 天清理使用参数化 YYYY-MM-DD，且同事务内清理同日残留幽灵异动
        del_calls = [(sql, args) for sql, args in c.executed if "DELETE FROM algo_heat_anomaly" in sql]
        self.assertEqual(len(del_calls), 2)
        del_60d = [call for call in del_calls if "trade_date <" in call[0]]
        self.assertEqual(len(del_60d), 1)
        self.assertIsNotNone(del_60d[0][1])
        self.assertRegex(del_60d[0][1][0], r"^\d{4}-\d{2}-\d{2}$")


# ==============================================================================
# 5. 并发锁、评级变动回归与工程文件校验
# ==============================================================================
class TestOpsAndEngineering(unittest.TestCase):
    def test_run_lock_busy_skips_tasks_and_closes_conn(self):
        called = []

        def handler(sql, args, many):
            if "GET_LOCK" in sql:
                return [(0,)]  # 锁被占用
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "conn", return_value=c), \
             mock.patch.dict(algo.TASKS, {"dummy": lambda _c: called.append(1) or "ok"}):
            ok = algo.run(["dummy"], use_lock=True)

        self.assertFalse(ok)
        self.assertEqual(called, [])
        self.assertTrue(c.closed)
        # 未获得锁时不应误发 RELEASE_LOCK
        self.assertFalse(any("RELEASE_LOCK" in sql for sql, _ in c.executed))

    def test_run_lock_acquired_executes_and_releases(self):
        called = []

        def handler(sql, args, many):
            if "GET_LOCK" in sql:
                return [(1,)]
            if "RELEASE_LOCK" in sql:
                return [(1,)]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "conn", return_value=c), \
             mock.patch.dict(algo.TASKS, {"dummy": lambda _c: called.append(1) or "ok"}):
            ok = algo.run(["dummy"], use_lock=True)

        self.assertTrue(ok)
        self.assertEqual(called, [1])
        self.assertTrue(c.closed)
        self.assertTrue(any("RELEASE_LOCK" in sql for sql, _ in c.executed))

    def test_rating_regression(self):
        t1 = dt.datetime(2026, 11, 1, 0, 0)
        t2 = dt.datetime(2026, 11, 2, 0, 0)

        def handler(sql, args, many):
            if "FROM research_company_rating_version" in sql:
                return [
                    (1, "AAPL", 1, "持有", 65.0, "auto", t1),
                    (2, "AAPL", 2, "建议买入", 82.0, "earnings", t2),
                ]
            return []

        c = MockConn(handler)
        res = algo.rating(c)
        self.assertEqual(res, "rating changes=1")
        row = c.executed_many[0][1][0]
        self.assertEqual(row[3], "持有")
        self.assertEqual(row[4], "建议买入")
        self.assertEqual(row[7], "up")

    def test_schema_and_dockerfile_completeness(self):
        base = Path(__file__).resolve().parent
        schema_txt = (base / "schema.sql").read_text(encoding="utf-8")
        for needle in (
            "CREATE TABLE IF NOT EXISTS algo_model_versions",
            "CREATE TABLE IF NOT EXISTS algo_learner_runs",
            "median_ret",
            "profit_loss_ratio",
            "ret_std",
            "excess_ir",
            "spearman_same",
            "spearman_next",
            "t_stat_next",
        ):
            self.assertIn(needle, schema_txt)

        dockerfile_txt = (base / "Dockerfile").read_text(encoding="utf-8")
        req_txt = (base / "requirements.txt").read_text(encoding="utf-8")
        self.assertIn("tzdata", req_txt)
        self.assertIn("requirements.txt", dockerfile_txt)
        self.assertIn("HEALTHCHECK", dockerfile_txt)
        self.assertIn("/tmp/algo_heartbeat", dockerfile_txt)


class TestAuditHardening20261204(unittest.TestCase):
    def test_load_adj_factors_prefers_total_adj_factor(self):
        seen_sql = []

        def handler(sql, args, many):
            seen_sql.append(sql)
            if sql.startswith("SHOW COLUMNS FROM `market_adj_factor`"):
                return [("symbol",), ("trade_date",), ("market",), ("split_factor",), ("total_adj_factor",)]
            return [("AAPL", "2020-08-28", 0.25)]

        c = MockConn(handler)
        got = algo.load_adj_factors_batch(c, "US", ["AAPL"], "2020-01-01")
        self.assertEqual(got, {"AAPL": [("2020-08-28", 0.25)]})
        self.assertTrue(any("total_adj_factor" in s for s in seen_sql[1:]))

    def test_load_symbol_turnover_history_cn_multiplies_100(self):
        def handler(sql, args, many):
            if "FROM market_price_history_daily" in sql:
                # close=10, volume=500 (CN: 500 lots = 50000 shares -> 500000; US: 500 shares -> 5000)
                sym = args[3] if args and len(args) > 3 else "600519"
                return [(sym, "2026-12-03", 10.0, 500.0, 0.0)]
            return []

        c = MockConn(handler)
        cn_hist = algo._load_symbol_turnover_history(c, "CN", "2026-12-04", ["600519"])
        us_hist = algo._load_symbol_turnover_history(c, "US", "2026-12-04", ["AAPL"])
        self.assertAlmostEqual(cn_hist["600519"][0], math.log10(500000.0), places=6)
        self.assertAlmostEqual(us_hist["AAPL"][0], math.log10(5000.0), places=6)

    def test_ex_batches_500_rows(self):
        c = MockConn(lambda _s, _a, _m: [])
        rows = [(i,) for i in range(1205)]
        algo.ex(c, "INSERT INTO t VALUES (%s)", rows)
        self.assertEqual([len(b[1]) for b in c.executed_many], [500, 500, 205])

    def test_corr_does_not_fallback_to_failed_rows(self):
        queries = []

        def handler(sql, args, many):
            queries.append(sql)
            return []

        c = MockConn(handler)
        algo.corr(c)
        sent_queries = [s for s in queries if "FROM sentiment_analysis" in s]
        self.assertEqual(len(sent_queries), 1)
        self.assertIn("status IN", sent_queries[0])

    def test_anomaly_cleans_same_day_ghosts_in_tx_and_handles_nan(self):
        deleted_day = []

        def handler(sql, args, many):
            if "JOIN (SELECT market, MAX(snap_time)" in sql:
                return [("US", "2026-12-04", dt.datetime(2026, 12, 4, 15, 0))]
            if "FROM market_heat_snapshot WHERE market=%s" in sql:
                return [("BAD1", "bad", 1.0, float("nan"), 1e8), ("BAD2", "bad2", 1.0, 3.0, 1e8)]
            if sql.startswith("DELETE FROM algo_heat_anomaly WHERE market=%s AND trade_date=%s"):
                deleted_day.append(args)
            return []

        c = MockConn(handler)
        res = algo.anomaly(c)
        self.assertEqual(res, "anomaly rows=0")
        self.assertEqual(c.tx_events, ["begin", "commit"])
        self.assertEqual(deleted_day, [("US", "2026-12-04")])

    def test_rating_unmapped_uses_score_and_updates_direction(self):
        t1 = dt.datetime(2026, 11, 1, 0, 0)
        t2 = dt.datetime(2026, 11, 2, 0, 0)

        def handler(sql, args, many):
            if "FROM research_company_rating_version" in sql:
                return [
                    (1, "NVDA", 1, "强烈推荐", 90.0, "auto", t1),
                    (2, "NVDA", 2, "观望", 55.0, "earnings", t2),
                ]
            return []

        c = MockConn(handler)
        algo.rating(c)
        sql, rows = c.executed_many[0]
        self.assertEqual(rows[0][7], "down")
        self.assertIn("direction=VALUES(direction)", sql)

    def test_symsent_p4_half_life_graph_propagation_standardization_and_divergence(self):
        fixed_now = dt.datetime(2026, 12, 6, 8, 0, 0)

        def handler(sql, args, many):
            if sql == "SHOW COLUMNS FROM `sentiment_entity_impact`":
                return [("symbol",), ("market",), ("role",), ("event_type",), ("sentiment",), ("surprise",), ("novelty",), ("horizon_hours",), ("summary",), ("event_time",)]
            if sql == "SHOW COLUMNS FROM `symbol_entity_graph`":
                return [("src_symbol",), ("src_market",), ("dst_symbol",), ("dst_market",), ("weight",)]
            if sql == "SHOW COLUMNS FROM `market_symbol_industry`":
                return [("symbol",), ("market",), ("industry",)]
            if sql == "SHOW COLUMNS FROM `market_price_history_daily`":
                return [("symbol",), ("trade_date",), ("close_price",)]
            if sql == "SHOW COLUMNS FROM `algo_symbol_sentiment`":
                return [
                    ("symbol",), ("market",), ("as_of",), ("name",), ("score",), ("news_count",), ("last_title",), ("update_time",),
                    ("ts_zscore",), ("cs_rank",), ("divergence",), ("absa_score",), ("event_count",), ("dominant_event",), ("propagated_score",),
                ]
            if "FROM market_heat_snapshot" in sql:
                return [("NVDA", "英伟达", "US"), ("TSM", "台积电", "US"), ("AMD", "超威半导体", "US")]
            if "FROM sentiment_news" in sql:
                return []
            if "FROM sentiment_entity_impact" in sql:
                return [
                    # NVDA: 72h 前发的 earnings_beat（半衰期 360h，依然强烈有效）
                    ("NVDA", "US", "direct", "earnings_beat", 0.85, 1.5, 1.0, 360.0, "NVDA 业绩超预期", fixed_now - dt.timedelta(hours=72)),
                    # RUMORX: 48h 前发的 rumor（半衰期 6h，age=48 > 3*6=18h 已完全衰减过期！）
                    ("RUMORX", "US", "direct", "rumor", -0.90, -1.0, 0.4, 6.0, "过期传闻", fixed_now - dt.timedelta(hours=48)),
                ]
            if "FROM symbol_entity_graph" in sql:
                return [
                    ("NVDA", "US", "TSM", "US", 0.35),
                    ("NVDA", "US", "AMD", "US", -0.20),
                ]
            if "FROM algo_symbol_sentiment" in sql and "SELECT symbol, score" in sql:
                return [("NVDA", float(x)) for x in (10, 12, 11, 13, 9, 11)]
            if "FROM market_symbol_industry" in sql:
                return [("NVDA", "US", "Semis"), ("TSM", "US", "Semis"), ("AMD", "US", "Semis")]
            if "FROM market_price_history_daily" in sql:
                # NVDA 强利好舆情但股价大跌 -> 强正背离
                return [
                    ("NVDA", "2026-12-06", 94.0),
                    ("NVDA", "2026-12-05", 100.0),
                ]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            res = algo.symsent(c)

        self.assertIn("symbols=3", res)  # RUMORX 过期不进入；NVDA + TSM + AMD
        sql, rows = c.executed_many[0]
        self.assertIn("ts_zscore,cs_rank,divergence,absa_score,event_count,dominant_event,propagated_score", sql)
        saved = {r[0]: r for r in rows}

        self.assertNotIn("RUMORX", saved)
        self.assertGreater(saved["NVDA"][4], 50.0)        # score
        self.assertGreater(saved["NVDA"][8], 2.0)         # ts_zscore (>5)
        self.assertEqual(saved["NVDA"][9], 1.0)           # cs_rank highest among 3
        self.assertGreater(saved["NVDA"][10], 3.0)        # divergence (bullish sentiment vs -6% drop)
        self.assertEqual(saved["NVDA"][12], 1)            # event_count
        self.assertEqual(saved["NVDA"][13], "earnings_beat")
        # Graph propagation: TSM (+0.35), AMD (-0.20)
        self.assertGreater(saved["TSM"][14], 15.0)
        self.assertLess(saved["AMD"][14], -10.0)


class TestAdjustmentAnchorAndSources(unittest.TestCase):
    def test_anchor_merge_and_ratios_for_both_factor_schemas(self):
        for has_market in (True, False):
            with self.subTest(market_column=has_market):
                def handler(sql, args, many):
                    if "SHOW COLUMNS" in sql:
                        cols = ["symbol", "trade_date", "total_adj_factor", "adj_factor"] + (["market"] if has_market else [])
                        return [(col,) for col in cols]
                    expected_args = (["US"] if has_market else []) + ["2026-11-01", "AAA", "BBB"]
                    if "INNER JOIN" in sql:
                        if has_market:
                            expected_args.append("US")
                            self.assertIn("WHERE a.market=%s AND", sql)
                        self.assertIn("SELECT symbol, MAX(trade_date)", sql)
                        self.assertIn("trade_date<%s", sql)
                        self.assertIn("GROUP BY symbol", sql)
                        self.assertEqual(args, expected_args)
                        return [("BBB", "2026-10-20", 3.0), ("AAA", "2026-10-10", 2.0)]
                    self.assertIn("total_adj_factor", sql)
                    self.assertEqual(args, expected_args)
                    return [("AAA", "2026-11-03", 4.0), ("BBB", "2026-11-03", 6.0), ("AAA", "2026-11-03", 4.0)]

                c = MockConn(handler)
                got = algo.load_adj_factors_batch(c, "US", ["BBB", "AAA", "AAA"], "2026-11-01")
                self.assertEqual(got["AAA"], [("2026-10-10", 2.0), ("2026-11-03", 4.0)])
                self.assertEqual(got["BBB"], [("2026-10-20", 3.0), ("2026-11-03", 6.0)])
                self.assertEqual(algo.adj_ratios_to_latest(got["AAA"], ["2026-10-09", "2026-11-01", "2026-11-03"]), [None, 0.5, 1.0])
                self.assertEqual(len(c.executed), 3)
                # 窗口前端原价 100 与拆股后 50 应归一到连续的 50。
                bars = [("2026-11-01", 100.0, 100.0, 100.0, 100.0, 1000.0, "yahoo"),
                        ("2026-11-03", 50.0, 50.0, 50.0, 50.0, 2000.0, "yahoo")]
                adjusted = algo.adjusted_daily_bars(bars, got["AAA"])
                self.assertEqual([b[2] for b in adjusted], [50.0, 50.0])

    def test_loaded_qfq_and_raw_bars_are_adjusted_once(self):
        def handler(sql, args, many):
            if "SHOW COLUMNS" in sql:
                return [("source",)]
            self.assertIn("volume, source", sql)
            return [
                ("AAA", "2026-11-01", 50.0, 55.0, 45.0, 50.0, 1000.0, "yahoo|qfq"),
                ("AAA", "2026-11-02", 100.0, 110.0, 90.0, 100.0, 1000.0, "yahoo"),
                ("AAA", "2026-11-03", 50.0, 55.0, 45.0, 50.0, 1000.0, "stooq|QFQ"),
                ("AAA", "2026-11-04", 50.0, 55.0, 45.0, 50.0, 1000.0, None),
            ]

        bars = algo.load_daily_bars_batch(MockConn(handler), "US", ["AAA"], "2026-11-01")["AAA"]
        factors = [("2026-10-01", 2.0), ("2026-11-04", 4.0)]
        adjusted = algo.adjusted_daily_bars(bars, factors)
        self.assertEqual([b[1:6] for b in adjusted], [(50.0, 50.0, 55.0, 45.0, 1000.0)] * 4)
        self.assertEqual(algo.adjusted_daily_bars(adjusted, factors), adjusted)
        self.assertEqual(bars[1][2], 100.0)  # 纯函数不污染原始缓存。
        entry, after = algo.resolve_entry_price("close", "2026-11-01", 100.0, bars, factors, "US")
        self.assertEqual(entry, 50.0)
        self.assertEqual([b[2] for b in after], [50.0, 50.0, 50.0])
        # 选股盘中价来自独立原始报价，不能继承日线的 |qfq 标记而跳过复权。
        intraday, _ = algo.resolve_entry_price("intraday", "2026-11-01", 100.0, bars, factors, "US")
        self.assertEqual(intraday, 50.0)

    def test_missing_optional_schema_and_short_stubs_degrade(self):
        def handler(sql, args, many):
            if "SHOW COLUMNS FROM `market_adj_factor`" in sql:
                raise RuntimeError("table missing")
            if "SHOW COLUMNS" in sql:
                return [("symbol",), ("trade_date",)]
            self.assertNotIn("volume, source", sql)
            return [("AAA", "2026-11-01", 100.0, 110.0, 90.0, 100.0, 1000.0)]

        c = MockConn(handler)
        bars = algo.load_daily_bars_batch(c, "US", ["AAA"], "2026-11-01")["AAA"]
        self.assertEqual(algo.load_adj_factors_batch(c, "US", ["AAA"], "2026-11-01"), {})
        self.assertEqual(algo.adjusted_daily_bars(bars, None), bars)
        factors = [("2026-10-01", 2.0), ("2026-11-04", 4.0)]
        self.assertEqual(algo.adjusted_daily_bars(bars, factors)[0][2], 50.0)
        # 探测到 source 列，但旧测试仍返回 4 列时保持既有前复权约定。
        def short_handler(sql, args, many):
            if "SHOW COLUMNS" in sql:
                return [("source",)]
            return [("AAA", "2026-11-01", 25.0, 25.0)]
        short = algo.load_daily_bars_batch(MockConn(short_handler), "US", ["AAA"], "2026-11-01")["AAA"]
        self.assertEqual(len(short[0]), 6)
        self.assertEqual(algo.adjusted_daily_bars(short, factors), short)

    def test_ratio_unknown_history_and_qfq_without_factors(self):
        dates = ["2026-11-01", "2026-11-02", "2026-11-03"]
        self.assertEqual(algo.adj_ratios_to_latest(None, dates), [None] * 3)
        self.assertEqual(algo.adj_ratios_to_latest(None, dates, ["yahoo|qfq", None, "stooq|QFQ"]), [1.0, None, 1.0])
        self.assertIsNone(algo.adj_ratio_to_latest([("2026-11-03", 4.0)], "2026-11-02"))


if __name__ == "__main__":
    unittest.main()


class TestSentimentCompositeMarketKeys(unittest.TestCase):
    def test_market_symbol_canonicalization_is_market_scoped_and_rejects_ambiguous_market(self):
        matcher = algo.EntityMatcher(
            ticker_map={"XYZ": ("XYZ", "US", "US XYZ")},
            code_map={"XYZ": ("XYZ", "HK", "HK XYZ")},
        )
        self.assertIsNone(algo._canonicalize_market_symbol("XYZ", "", matcher))
        self.assertEqual(algo._canonicalize_market_symbol("XYZ", "US", matcher), ("US", "XYZ"))
        self.assertEqual(algo._canonicalize_market_symbol("00700", "HK"), ("HK", "00700.HK"))
        self.assertEqual(algo._canonicalize_market_symbol("600519", "CN"), ("CN", "600519.SH"))
        self.assertIsNone(algo._canonicalize_market_symbol("600519.SH", "HK"))

    def test_absa_uses_composite_keys_filters_revoked_and_requires_directory_match(self):
        now = dt.datetime(2026, 12, 6, 8)
        matcher = algo.EntityMatcher(
            ticker_map={"DUP": ("DUP", "US", "US duplicate")},
            code_map={"DUP": ("DUP", "HK", "HK duplicate"), "NVDA": ("NVDA", "US", "Nvidia")},
        )
        seen = []

        def handler(sql, args, many):
            if sql.startswith("SHOW COLUMNS FROM `sentiment_entity_impact`"):
                return [(c,) for c in ("symbol", "market", "role", "event_type", "sentiment", "revoked")]
            if "FROM sentiment_entity_impact" in sql:
                seen.append(sql)
                return [
                    ("DUP", "US", "direct", "earnings", 1.0, None, None, None, "US", now),
                    ("DUP", "HK", "direct", "earnings", -1.0, None, None, None, "HK", now),
                    ("DUP", "", "direct", "earnings", 1.0, None, None, None, "ambiguous", now),
                ]
            return []

        got = algo._load_absa_impacts(MockConn(handler), now, matcher, {"default": 1.0})
        self.assertIn("AND COALESCE(revoked, 0) = 0", seen[0])
        self.assertEqual(set(got), {("US", "DUP"), ("HK", "DUP")})

    def test_graph_propagation_canonicalizes_codes_without_cross_market_collision(self):
        edges = [
            ("00700", "HK", "00941.HK", "HK", 0.5),
            ("00700", "US", "00941.HK", "HK", 0.9),
            ("600519.SH", "CN", "000858", "CN", 0.25),
        ]

        def handler(sql, args, many):
            if sql.startswith("SHOW COLUMNS FROM `symbol_entity_graph`"):
                return [(c,) for c in ("src_symbol", "src_market", "dst_symbol", "dst_market", "weight")]
            if "FROM symbol_entity_graph" in sql:
                return edges
            return []

        got = algo._propagate_entity_graph(MockConn(handler), {
            ("HK", "00700.HK"): {"absa_score": 20.0},
            ("CN", "600519.SH"): {"absa_score": -40.0},
        })
        self.assertEqual(got, {("HK", "00941.HK"): {"market": "HK", "val": 10.0}, ("CN", "000858.SZ"): {"market": "CN", "val": -10.0}})

    def test_event_weight_config_scales_by_market_and_event(self):
        cfg = {"default": 0.7, "markets": {"HK": {"event_types": {"earnings": 0.25, "rumor": 0.0}}}}
        self.assertEqual(algo._sentiment_event_weight(cfg, "HK", "earnings"), 0.25)
        self.assertEqual(algo._sentiment_event_weight(cfg, "HK", "rumor"), 0.0)
        self.assertEqual(algo._sentiment_event_weight(cfg, "US", "earnings"), 0.7)

        def handler(sql, args, many):
            if sql.startswith("SHOW COLUMNS FROM `algo_feature_rollout_config`"):
                return [("module",), ("config_json",)]
            if "module='sentiment_weights'" in sql:
                return [(json.dumps(cfg),)]
            return []

        self.assertEqual(algo._load_sentiment_event_weights(MockConn(handler)), cfg)
