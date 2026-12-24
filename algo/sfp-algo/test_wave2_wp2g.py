#!/usr/bin/env python3
"""Wave 2 WP-2G 批判性评审整改专项回归测试（Q-03/04/05/07/09/10/13/14/18, ARCH-05/10）。"""
import datetime as dt
import json
import math
import os
import random
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import algo  # noqa: E402
import ml_ranker  # noqa: E402
import ml_stats  # noqa: E402
from test_algo import MockConn  # noqa: E402


class TestAlgoWave2WP2G(unittest.TestCase):
    # --- Q-03: 清除有毒 event_cal ---
    def test_event_cal_refuses_overwrite_on_insufficient_directional_samples(self):
        fixed_now = dt.datetime(2026, 12, 20, 12, 0, 0)
        cal_cols = [
            ("market",), ("event_type",), ("as_of",), ("sample_count",),
            ("avg_excess_1d",), ("avg_excess_5d",), ("avg_excess_10d",), ("t_stat_5d",),
            ("recommended_weight",), ("recommended_half_life_hours",), ("calibrated",), ("detail_json",), ("update_time",),
        ]
        impact_cols = [("market",), ("symbol",), ("event_type",), ("event_time",), ("sentiment",), ("role",), ("revoked",)]
        ind_cols = [("market",), ("symbol",), ("industry",)]
        price_cols = [("market",), ("symbol",), ("trade_date",), ("open_price",), ("close_price",), ("source",)]

        def handler(sql, args, many):
            if sql == "SHOW COLUMNS FROM `sentiment_event_calibration`":
                return cal_cols
            if sql == "SHOW COLUMNS FROM `sentiment_entity_impact`":
                return impact_cols
            if sql == "SHOW COLUMNS FROM `market_symbol_industry`":
                return ind_cols
            if sql == "SHOW COLUMNS FROM `market_price_history_daily`":
                return price_cols
            if "FROM sentiment_event_calibration" in sql:
                return []
            if "FROM sentiment_entity_impact" in sql:
                # 仅有 3 条方向性样本，远低于 min_samples=20，必须拒绝覆写！
                return [
                    ("US", "AAPL", "earnings", 0.8, dt.datetime(2026, 11, 1, 14, 0)),
                    ("US", "AAPL", "earnings", -0.7, dt.datetime(2026, 11, 5, 14, 0)),
                    ("US", "AAPL", "earnings", 0.6, dt.datetime(2026, 11, 10, 14, 0)),
                ]
            if "FROM market_symbol_industry" in sql:
                return [("AAPL", "US", "Tech"), ("MSFT", "US", "Tech")]
            if "FROM market_price_history_daily" in sql:
                start = dt.date(2026, 11, 1)
                rows = []
                for i in range(40):
                    d = (start + dt.timedelta(days=i)).isoformat()
                    rows.append(("AAPL", d, 100.0 + i, 102.0 + i, 99.0 + i, 101.0 + i, 1000.0, "yahoo"))
                    rows.append(("MSFT", d, 100.0, 101.0, 99.0, 100.0, 1000.0, "yahoo"))
                return rows
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            msg = algo.event_cal(c)
        self.assertIn("insufficient directional samples", msg)
        self.assertEqual(c.executed_many, [])

    def test_event_cal_directional_industry_neutral_t1_open_to_tk_close(self):
        fixed_now = dt.datetime(2026, 12, 20, 12, 0, 0)
        cal_cols = [
            ("market",), ("event_type",), ("as_of",), ("sample_count",),
            ("avg_excess_1d",), ("avg_excess_5d",), ("avg_excess_10d",), ("t_stat_5d",),
            ("recommended_weight",), ("recommended_half_life_hours",), ("calibrated",), ("detail_json",), ("update_time",),
        ]
        impact_cols = [("market",), ("symbol",), ("event_type",), ("event_time",), ("sentiment",), ("role",), ("revoked",)]
        ind_cols = [("market",), ("symbol",), ("industry",)]
        price_cols = [("market",), ("symbol",), ("trade_date",), ("open_price",), ("close_price",), ("source",)]

        start = dt.date(2026, 10, 1)
        dates = [(start + dt.timedelta(days=i)).isoformat() for i in range(60)]
        # 构造 22 个事件：正向情绪对应股票 T+1 Open -> T+5 Close 显著跑赢同业，负向情绪对应跑输同业
        impacts = []
        for i in range(22):
            ev_day = start + dt.timedelta(days=i * 2)
            sym = "GOOD" if i % 2 == 0 else "BAD"
            sent = 0.8 if sym == "GOOD" else -0.8
            impacts.append(("US", sym, "earnings", sent, dt.datetime(ev_day.year, ev_day.month, ev_day.day, 15, 0)))

        def handler(sql, args, many):
            if sql == "SHOW COLUMNS FROM `sentiment_event_calibration`":
                return cal_cols
            if sql == "SHOW COLUMNS FROM `sentiment_entity_impact`":
                return impact_cols
            if sql == "SHOW COLUMNS FROM `market_symbol_industry`":
                return ind_cols
            if sql == "SHOW COLUMNS FROM `market_price_history_daily`":
                return price_cols
            if "FROM sentiment_event_calibration" in sql:
                return []
            if "FROM sentiment_entity_impact" in sql:
                return impacts
            if "FROM market_symbol_industry" in sql:
                return [("GOOD", "US", "Tech"), ("BAD", "US", "Tech"), ("PEER", "US", "Tech")]
            if "FROM market_price_history_daily" in sql:
                rows = []
                for idx, d in enumerate(dates):
                    # GOOD 每天复利 +1%，BAD 每天复利 -1%，PEER 持平 100
                    g_px = 100.0 * (1.01 ** idx)
                    b_px = 100.0 * (0.99 ** idx)
                    rows.append(("GOOD", d, g_px, g_px * 1.01, g_px * 0.99, g_px * 1.005, 1000.0, "yahoo|qfq"))
                    rows.append(("BAD", d, b_px, b_px * 1.01, b_px * 0.99, b_px * 0.995, 1000.0, "yahoo|qfq"))
                    rows.append(("PEER", d, 100.0, 100.5, 99.5, 100.0, 1000.0, "yahoo|qfq"))
                return rows
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            msg = algo.event_cal(c)
        self.assertIn("event_cal rows=1", msg)
        saved_rows = c.executed_many[0][1]
        self.assertEqual(len(saved_rows), 1)
        row = saved_rows[0]
        # market, event_type, as_of, sample_count, avg1, avg5, avg10, t5, weight, half_life, calibrated
        self.assertEqual(row[0], "US")
        self.assertEqual(row[1], "earnings")
        self.assertEqual(row[3], 22)
        self.assertGreater(row[5], 0.03)     # 5D 方向性行业中性超额 > 3%
        self.assertGreater(row[7], 2.0)      # t_stat_5d 显著为正
        self.assertEqual(row[10], 1)         # calibrated=1
        self.assertGreaterEqual(row[8], 0.25)
        self.assertLessEqual(row[8], 1.0)

    # --- Q-05: _compute_divergences & _load_symbol_returns 复权防崩溃与防二次复权 ---
    def test_divergences_and_symbol_returns_respect_qfq_and_avoid_none_crash(self):
        # 复权因子仅覆盖 2026-12-10 起（2026-12-01..09 均早于首个因子日，adj_ratio_to_latest 返回 None）
        def handler(sql, args, many):
            if sql == "SHOW COLUMNS FROM `market_price_history_daily`":
                return [("symbol",), ("trade_date",), ("close_price",), ("market",), ("source",)]
            if sql == "SHOW COLUMNS FROM `market_adj_factor`":
                return [("symbol",), ("market",), ("trade_date",), ("total_adj_factor",)]
            if "FROM market_price_history_daily" in sql:
                # AAA: 已前复权 |qfq，恒定 50.0（若误二次复权则会虚构 -50% 暴跌）
                # BBB: 原始价，12-01..09 为 100.0（早于首因子日），12-10 拆股后 50.0（锚定后恒定 50.0）
                return [
                    ("AAA", "2026-12-11", 50.0, "US", "yahoo|qfq"),
                    ("AAA", "2026-12-10", 50.0, "US", "yahoo|qfq"),
                    ("AAA", "2026-12-09", 50.0, "US", "yahoo|qfq"),
                    ("AAA", "2026-12-08", 50.0, "US", "yahoo|qfq"),
                    ("BBB", "2026-12-11", 50.0, "US", "yahoo"),
                    ("BBB", "2026-12-10", 50.0, "US", "yahoo"),
                    ("BBB", "2026-12-09", 100.0, "US", "yahoo"),
                    ("BBB", "2026-12-08", 100.0, "US", "yahoo"),
                ]
            if "FROM market_adj_factor" in sql:
                if "INNER JOIN" in sql:
                    return []
                return [
                    ("AAA", "2026-12-09", 2.0), ("AAA", "2026-12-10", 4.0),
                    ("BBB", "2026-12-09", 2.0), ("BBB", "2026-12-10", 4.0),
                ]
            return []

        c = MockConn(handler)
        # _compute_divergences: 不崩溃、不对 |qfq 二次复权、对早于首因子日安全锚定（涨跌幅为 0）
        divs = algo._compute_divergences(c, "2026-12-11", {("US", "AAA"): 0.0, ("US", "BBB"): 0.0})
        self.assertEqual(divs[("US", "AAA")], 0.0)
        self.assertEqual(divs[("US", "BBB")], 0.0)

        # _load_symbol_returns 同样测试（查询列为 symbol, trade_date, close_price, source）
        def ret_handler(sql, args, many):
            if sql == "SHOW COLUMNS FROM `market_price_history_daily`":
                return [("symbol",), ("trade_date",), ("close_price",), ("source",)]
            if sql == "SHOW COLUMNS FROM `market_adj_factor`":
                return [("symbol",), ("market",), ("trade_date",), ("total_adj_factor",)]
            if "FROM market_price_history_daily" in sql:
                return [
                    ("AAA", "2026-12-11", 50.0, "yahoo|qfq"),
                    ("AAA", "2026-12-10", 50.0, "yahoo|qfq"),
                    ("AAA", "2026-12-08", 50.0, "yahoo|qfq"),
                    ("BBB", "2026-12-11", 50.0, "yahoo"),
                    ("BBB", "2026-12-10", 50.0, "yahoo"),
                    ("BBB", "2026-12-08", 100.0, "yahoo"),
                ]
            if "FROM market_adj_factor" in sql:
                if "INNER JOIN" in sql:
                    return []
                return [
                    ("AAA", "2026-12-09", 2.0), ("AAA", "2026-12-10", 4.0),
                    ("BBB", "2026-12-09", 2.0), ("BBB", "2026-12-10", 4.0),
                ]
            return []

        rets = algo._load_symbol_returns(MockConn(ret_handler), {("US", "AAA"), ("US", "BBB")}, lookback_days=30)
        for key in (("US", "AAA"), ("US", "BBB")):
            self.assertTrue(rets[key])
            for r in rets[key].values():
                self.assertAlmostEqual(r, 0.0, places=6)

    # --- Q-10: 极性去反演、经验 U 型 intraday_progress、anomaly 复用预计算表 ---
    def test_symsent_polarity_monotonic_without_saturation(self):
        fixed_now = dt.datetime(2026, 12, 20, 10, 0, 0)

        def handler(sql, args, many):
            if "FROM market_heat_snapshot" in sql:
                return [("AAPL", "Apple Inc.", "US"), ("NVDA", "NVIDIA Corporation", "US")]
            if "SHOW COLUMNS" in sql:
                return []
            if "FROM sentiment_news" in sql:
                return [
                    (1, "eastmoney", "$AAPL surges", "", fixed_now, fixed_now),
                    (2, "eastmoney", "$NVDA beats estimates, raises guidance, surges and upgraded", "", fixed_now, fixed_now),
                ]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            algo.symsent(c)
        saved = {r[0]: r[4] for r in c.executed_many[0][1]}
        # 移除 1 - 2*|pol| 后，4 词强利好 NVDA 分数必须严格高于 1 词弱利好 AAPL
        self.assertGreater(saved["NVDA"], saved["AAPL"])
        self.assertGreater(saved["AAPL"], 0.0)

    def test_intraday_progress_empirical_u_shape(self):
        # CN 交易时段（北京时间 = UTC+8）：09:30 开盘，10:00 开盘 30m，11:30 午盘，14:30 尾盘前 30m，15:00 收盘
        open30 = algo.intraday_progress("CN", dt.datetime(2026, 12, 21, 2, 0, tzinfo=dt.timezone.utc))   # 10:00 CST
        midday = algo.intraday_progress("CN", dt.datetime(2026, 12, 21, 3, 30, tzinfo=dt.timezone.utc))  # 11:30 CST
        lunch = algo.intraday_progress("CN", dt.datetime(2026, 12, 21, 4, 15, tzinfo=dt.timezone.utc))   # 12:15 CST
        pre_close = algo.intraday_progress("CN", dt.datetime(2026, 12, 21, 6, 30, tzinfo=dt.timezone.utc))  # 14:30 CST
        close = algo.intraday_progress("CN", dt.datetime(2026, 12, 21, 7, 0, tzinfo=dt.timezone.utc))    # 15:00 CST
        self.assertAlmostEqual(open30, 0.25, delta=0.02)
        self.assertAlmostEqual(midday, 0.55, delta=0.02)
        self.assertAlmostEqual(lunch, midday, places=4)
        self.assertAlmostEqual(close, 1.0, places=4)
        # 验证真正 U 型成交速率：开盘 30m 与尾盘 30m 单位分钟增量显著大于盘中
        rate_open = (open30 - 0.05) / 30.0
        rate_mid = (pre_close - midday) / 90.0
        rate_close = (close - pre_close) / 30.0
        self.assertGreater(rate_open, rate_mid * 1.8)
        self.assertGreater(rate_close, rate_mid * 1.8)

    def test_anomaly_news_resonance_uses_precomputed_tables_not_like_scan(self):
        executed_sqls = []
        hist_rows = [("AAPL", f"2026-11-{i + 1:02d}", 100.0, 1e5, 1e7) for i in range(15)]

        def handler(sql, args, many):
            executed_sqls.append(sql)
            if "JOIN (SELECT market, MAX(snap_time)" in sql:
                return [("US", "2026-12-20", dt.datetime(2026, 12, 20, 21, 0))]
            if "FROM market_heat_snapshot WHERE market=%s" in sql:
                return [("AAPL", "Apple", 6.0, 5.0, 5e9)]
            if "FROM market_price_history_daily" in sql and "trade_date<%s" in sql:
                return hist_rows
            if "FROM market_price_history_daily" in sql:
                return [("2026-12-20", 106.0, 100.0, 105.0, 1e6, 5e9)]
            if sql == "SHOW COLUMNS FROM `algo_heat_anomaly`":
                return [("anomaly_type",), ("clv",), ("atr_ratio",), ("chip_conc",), ("chip_z",), ("news_resonance",)]
            if sql == "SHOW COLUMNS FROM `sentiment_entity_impact`":
                return [("symbol",), ("market",), ("event_time",), ("revoked",)]
            if sql == "SHOW COLUMNS FROM `algo_symbol_sentiment`":
                return [("symbol",), ("market",), ("as_of",), ("news_count",)]
            if "FROM sentiment_entity_impact" in sql:
                return [("AAPL",)]
            return []

        c = MockConn(handler)
        algo.anomaly(c)
        self.assertFalse(any("sentiment_news" in s and "LIKE" in s for s in executed_sqls))
        self.assertTrue(any("FROM sentiment_entity_impact" in s for s in executed_sqls))
        self.assertTrue(any("FROM algo_symbol_sentiment" in s for s in executed_sqls))
        saved = c.executed_many[0][1][0]
        self.assertEqual(saved[-1], 1)  # news_resonance == 1

    # --- Q-09: 分板块涨跌停（复权价判断）与回测基准精确入场/出场对齐 ---
    def test_cn_board_specific_limits_and_adjusted_price_judgement(self):
        self.assertAlmostEqual(algo._cn_limit_threshold("600519.SH", "贵州茅台"), 0.095)
        self.assertAlmostEqual(algo._cn_limit_threshold("300750.SZ", "宁德时代"), 0.195)
        self.assertAlmostEqual(algo._cn_limit_threshold("301001.SZ", "创业次新"), 0.195)
        self.assertAlmostEqual(algo._cn_limit_threshold("688981.SH", "中芯国际"), 0.195)
        self.assertAlmostEqual(algo._cn_limit_threshold("689009.SH", "九号公司"), 0.195)
        self.assertAlmostEqual(algo._cn_limit_threshold("430047.BJ", "北交测试"), 0.295)
        self.assertAlmostEqual(algo._cn_limit_threshold("830799.BJ", "北交测试2"), 0.295)
        self.assertAlmostEqual(algo._cn_limit_threshold("920001.BJ", "北交新码"), 0.295)
        self.assertAlmostEqual(algo._cn_limit_threshold("600001.SH", "*ST风险"), 0.048)

        # 创业板 300750.SZ：一字 +12% 仍可买入；一字 +20% 不可买入
        bar_12 = ("2026-11-02", 11.2, 11.2, 11.2, 11.2, 100.0)
        bar_20 = ("2026-11-02", 12.0, 12.0, 12.0, 12.0, 100.0)
        self.assertFalse(algo._is_untradable_t1(bar_12, 10.0, "CN", symbol="300750.SZ", name="宁德时代"))
        self.assertTrue(algo._is_untradable_t1(bar_20, 10.0, "CN", symbol="300750.SZ", name="宁德时代"))
        # 主板 ST 股：一字 +5% 不可买入
        bar_5 = ("2026-11-02", 10.5, 10.5, 10.5, 10.5, 100.0)
        self.assertTrue(algo._is_untradable_t1(bar_5, 10.0, "CN", symbol="600001.SH", name="*ST样本"))
        # 复权价判断：1拆2 除权日原始价 10.0 -> 5.0（未复权看似 -50% 跌停），复权后实为平盘，绝不误判跌停！
        raw_bars = [
            ("2026-11-01", 10.0, 10.0, 10.0, 10.0, 1000.0, "tushare", 1e6),
            ("2026-11-02", 5.0, 5.0, 5.0, 5.0, 2000.0, "tushare", 1e6),
            ("2026-11-03", 5.0, 5.0, 5.0, 5.0, 2000.0, "tushare", 1e6),
        ]
        factors = [("2026-11-01", 1.0), ("2026-11-02", 2.0)]
        entry, after = algo.resolve_entry_price("close", "2026-11-01", 10.0, raw_bars, adj_series=factors, market="CN", symbol="600519.SH", name="贵州茅台")
        self.assertAlmostEqual(entry, 5.0)
        exit_bar = algo._find_exit_bar(after, 2, "CN", entry_prev_close=5.0, symbol="600519.SH", name="贵州茅台")
        self.assertIsNotNone(exit_bar)
        self.assertEqual(exit_bar[0], "2026-11-03")

    def test_backtest_benchmark_ohlc_exact_open_to_close_alignment(self):
        # 基准 ^GSPC 在 T+1 (11-03) 隔夜大幅高开（11-02 收 100 -> 11-03 开 105 -> 11-03 收 105）：
        # 个股与基准均按 T+1 Open -> T+1 Close 计量，基准收益应为 0.0%（不含隔夜 5% 跳空）！
        def handler(sql, args, many):
            if "FROM market_stock_pick_item" in sql:
                return [(1, 10, "2026-11-02", "US", "close", "AAPL", "Apple", "US", "买入", 85.0, 100.0, None)]
            if "FROM market_heat_daily" in sql:
                return [("2026-11-02", 0.0), ("2026-11-03", 5.0)]
            if "SHOW COLUMNS FROM `market_price_history_daily`" in sql:
                return [("symbol",), ("trade_date",), ("open_price",), ("high_price",), ("low_price",), ("close_price",), ("volume",), ("source",)]
            if "FROM market_price_history_daily" in sql:
                return [
                    ("AAPL", "2026-11-02", 99.0, 101.0, 98.0, 100.0, 1000.0, "yahoo|qfq"),
                    ("AAPL", "2026-11-03", 105.0, 106.0, 104.0, 105.0, 1000.0, "yahoo|qfq"),
                    ("^GSPC", "2026-11-02", 99.0, 101.0, 98.0, 100.0, 1e8, "yahoo|qfq"),
                    ("^GSPC", "2026-11-03", 105.0, 106.0, 104.0, 105.0, 1e8, "yahoo|qfq"),
                ]
            if "SHOW COLUMNS FROM `algo_pick_backtest_summary`" in sql:
                return [("market",), ("recommendation",), ("horizon",), ("version",), ("n",), ("hit_rate",), ("avg_ret",), ("avg_excess",), ("update_time",)]
            return []

        c = MockConn(handler)
        algo.backtest(c)
        bt_rows = [rows for sql, rows in c.executed_many if "algo_pick_backtest" in sql and "summary" not in sql][0]
        # bench_1d 严格按 ^GSPC 11-03 Open(105) -> Close(105) = 0.0%，不再错误计入隔夜 +5.0%
        self.assertAlmostEqual(bt_rows[0][13], 0.0, places=4)

    # --- ARCH-05 & ARCH-10: 子进程隔离、原子心跳与单一依赖清单 ---
    def test_loop_subprocess_isolation_and_atomic_heartbeat(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            hb_path = os.path.join(tmpdir, "algo_heartbeat")
            calls = []

            def fake_run(cmd, timeout=None):
                calls.append((cmd, timeout))
                if cmd[-1] == "corr":
                    raise subprocess.TimeoutExpired(cmd=cmd, timeout=timeout)
                return mock.Mock(returncode=0)

            with mock.patch.dict(algo.TASK_FAILURES, {}, clear=True), \
                 mock.patch.object(algo.subprocess, "run", side_effect=fake_run):
                failed = algo.run_tasks_isolated(
                    ["backtest", "corr", "rating"],
                    max_task_seconds=120,
                    heartbeat_path=hb_path,
                    script_path="/app/algo.py",
                )
            self.assertEqual(failed, ["corr"])
            self.assertEqual(len(calls), 3)
            self.assertEqual(calls[0], ([sys.executable, "/app/algo.py", "backtest"], 120))
            self.assertEqual(calls[2], ([sys.executable, "/app/algo.py", "rating"], 120))
            self.assertTrue(os.path.exists(hb_path))
            ts_val = int(Path(hb_path).read_text(encoding="utf-8").strip())
            self.assertGreater(ts_val, 1_700_000_000)
            # 确认无残留临时文件
            self.assertEqual(os.listdir(tmpdir), ["algo_heartbeat"])

    def test_requirements_and_dockerfile_contract(self):
        base = Path(__file__).resolve().parent
        req_lines = [
            line.strip()
            for line in (base / "requirements.txt").read_text(encoding="utf-8").splitlines()
            if line.strip() and not line.strip().startswith("#")
        ]
        for pkg in ("pymysql==1.1.1", "tzdata==2026.6", "numpy==2.1.3", "scipy==1.14.1", "scikit-learn==1.5.2", "lightgbm==4.5.0"):
            self.assertIn(pkg, req_lines)
        dockerfile_txt = (base / "Dockerfile").read_text(encoding="utf-8")
        self.assertIn("COPY requirements.txt", dockerfile_txt)
        self.assertIn("pip install --no-cache-dir -r /app/requirements.txt", dockerfile_txt)
        self.assertIn("HEALTHCHECK", dockerfile_txt)
        self.assertIn("/tmp/algo_heartbeat", dockerfile_txt)
        self.assertIn("5400", dockerfile_txt)


class TestMLWave2WP2G(unittest.TestCase):
    # --- Q-04: DSR 无双重惩罚、1/H 分批日度组合净值与年化尺度 ---
    def test_dsr_exact_sample_sharpe_no_double_penalty_and_staggered_portfolio(self):
        # 负自相关序列不应被 HAC 虚假抬高 Sharpe；Sharpe 必须等于精确样本 mu/sd * sqrt(252)
        rets = [0.001 + (0.01 if i % 2 == 0 else -0.01) for i in range(60)]
        mu = sum(rets) / len(rets)
        sd = math.sqrt(sum((r - mu) ** 2 for r in rets) / (len(rets) - 1))
        expected_sharpe = round((mu / sd) * math.sqrt(252.0), 4)
        res = ml_stats.deflated_sharpe_ratio(rets, n_trials=1, annualization=252.0)
        self.assertAlmostEqual(res["sharpe"], expected_sharpe, places=3)

        # overlap_horizon 仅做有效样本量单次调整，不篡改 Sharpe 数值
        res_h5 = ml_stats.deflated_sharpe_ratio(rets, n_trials=5, annualization=252.0 / 5.0, overlap_horizon=5)
        self.assertAlmostEqual(res_h5["sharpe"], round((mu / sd) * math.sqrt(252.0 / 5.0), 4), places=3)

        # 真实 1/H 分批日度组合净值序列构造
        cohorts = [
            {"2026-01-02": 0.01, "2026-01-03": 0.02, "2026-01-04": 0.01},
            {"2026-01-03": 0.01, "2026-01-04": 0.03, "2026-01-05": 0.02},
        ]
        staggered = dict(ml_stats.build_staggered_portfolio_returns(cohorts, horizon=5))
        self.assertAlmostEqual(staggered["2026-01-02"], 0.01 / 5.0)
        self.assertAlmostEqual(staggered["2026-01-03"], (0.02 + 0.01) / 5.0)
        self.assertAlmostEqual(staggered["2026-01-04"], (0.01 + 0.03) / 5.0)
        self.assertAlmostEqual(staggered["2026-01-05"], 0.02 / 5.0)

    # --- Q-04 / Q-13: evaluate_calibration_oos 传 dates/purge_days & Bootstrap H0 中心化 ---
    def test_evaluate_calibration_oos_passes_trade_dates_and_respects_purge_gap(self):
        scores, ys, dates = [], [], []
        for day in range(50):
            d = (dt.date(2026, 1, 1) + dt.timedelta(days=day)).isoformat()
            for k in range(12):
                s = -2.0 + 4.0 * (k / 11.0)
                scores.append(s)
                ys.append(1 if s > 0 else 0)
                dates.append(d)

        seen_calls = []
        real_fit = ml_stats.fit_calibrator

        def spy_fit(raw_scores, y_binary, method="auto", trade_dates=None):
            seen_calls.append((method, len(raw_scores), list(trade_dates) if trade_dates is not None else None))
            return real_fit(raw_scores, y_binary, method=method, trade_dates=trade_dates)

        with mock.patch.object(ml_stats, "fit_calibrator", side_effect=spy_fit):
            ml_stats.evaluate_calibration_oos(scores, ys, trade_dates=dates, purge_days=5)

        # 验证 train_dates_for_fit 不再是 None，且训练日期与验证日期之间至少隔离 5 天
        self.assertTrue(seen_calls)
        iso_call = next(call for call in seen_calls if call[0] == "isotonic")
        self.assertIsNotNone(iso_call[2])
        self.assertGreaterEqual(len(set(iso_call[2])), 25)
        self.assertLess(len(set(iso_call[2])), 50 - 5)

    def test_quantile_monotonicity_bootstrap_h0_centered(self):
        # 强单调信号：零假设中心化后 bootstrap_p 应显著 < 0.05（旧实现恒趋 ~0.50）
        preds, targets, dates = [], [], []
        for day in range(30):
            for k in range(10):
                preds.append(float(k))
                targets.append(float(k) * 0.5 + (0.05 if day % 2 else -0.05))
                dates.append(f"2026-01-{day + 1:02d}")
        res_sig = ml_stats.evaluate_quantile_monotonicity(preds, targets, dates, bootstrap_samples=200, seed=42)
        self.assertLess(res_sig["bootstrap_p"], 0.05)

        # 纯噪声：bootstrap_p 应不拒绝 H0（> 0.10）
        rng = random.Random(12345)
        noise_targets = [rng.gauss(0.0, 1.0) for _ in preds]
        res_noise = ml_stats.evaluate_quantile_monotonicity(preds, noise_targets, dates, bootstrap_samples=200, seed=42)
        self.assertGreater(res_noise["bootstrap_p"], 0.10)

        # groups=None 时也不应崩溃
        res_nogrp = ml_stats.evaluate_quantile_monotonicity(preds[:40], targets[:40], groups=None, bootstrap_samples=50, seed=7)
        self.assertLess(res_nogrp["bootstrap_p"], 0.05)

    # --- Q-14: AI A/B HAC 校正、feature_importance 归一化与 Conformal purge ---
    def test_evaluate_ai_ab_rows_applies_newey_west_hac(self):
        # 构造强正自相关重叠 5D/10D 收益差（模拟重叠持有期）
        rng = random.Random(2026)
        shocks = [rng.gauss(0.0, 1.0) for _ in range(45)]
        # MA(4) 强正自相关，均值约 -0.6%
        diffs = [-0.6 + sum(shocks[i : i + 5]) * 0.25 for i in range(40)]
        rows = []
        for idx, d_val in enumerate(diffs, start=1):
            td = (dt.date(2026, 1, 1) + dt.timedelta(days=idx)).isoformat()
            rows.append((idx, td, "A", "ai", "买入", "观望", 50.0, "HOLD", d_val))
            rows.append((idx, td, "B", "ai", "回避", "买入", 80.0, "BUY", 0.0))

        db_row, _ = ml_ranker.evaluate_ai_ab_rows("US", rows, horizon=5)
        hac_t = db_row[11]
        self.assertIsNotNone(hac_t)
        # 计算朴素 IID t 统计量；在强正自相关下，HAC |t| 必须严格小于朴素 IID |t|
        mu = sum(diffs) / len(diffs)
        se_iid = math.sqrt(sum((x - mu) ** 2 for x in diffs) / (len(diffs) - 1) / len(diffs))
        iid_t = mu / se_iid
        self.assertLess(abs(hac_t), abs(iid_t))

    @unittest.skipIf(ml_ranker.np is None, "numpy unavailable")
    def test_feature_importance_normalized_conformal_purge_and_coverage_gate(self):
        rng = random.Random(99)
        n_feats = len(ml_ranker.FEATURE_NAMES)
        zombie_idx = ml_ranker.FEATURE_NAMES.index("filing_text_change")
        panels = []
        for day in range(60):
            td = (dt.date(2026, 1, 1) + dt.timedelta(days=day)).isoformat()
            rows = []
            for s in range(14):
                x = [round(rng.gauss(0.0, 1.0), 4) for _ in range(n_feats)]
                raw_f = {name: x[j] for j, name in enumerate(ml_ranker.FEATURE_NAMES)}
                # Q-18: 令 filing_text_change 仅在 5% 行有效（< 15% 门控），即使有大幅噪音也必须被置零剔除
                if (day * 14 + s) % 20 != 0:
                    raw_f["filing_text_change"] = None
                    x[zombie_idx] = 0.0
                else:
                    raw_f["filing_text_change"] = 5.0 * (1 if s % 2 == 0 else -1)
                    x[zombie_idx] = raw_f["filing_text_change"]
                target = round(1.5 * x[0] + 0.8 * x[1] + rng.gauss(0.0, 0.3), 4) if day < 58 else None
                rows.append({
                    "symbol": f"S{s:02d}",
                    "name": f"标的{s:02d}",
                    "industry": "Tech" if s < 7 else "Fin",
                    "raw_features": raw_f,
                    "x": x,
                    "target_excess": target,
                    "execution": {
                        "filled": True,
                        "net_return_pct": target,
                        "signal_adv20": 1e7,
                        "daily_excess_returns": {
                            (dt.date(2026, 1, 1) + dt.timedelta(days=day + k)).isoformat(): (target or 0.0) / 500.0
                            for k in range(1, 6)
                        },
                    },
                })
            panels.append({"trade_date": td, "rows": rows})

        # Mock 轻量树模型，构造 500x 量级的 split 次数检验 L1 归一化融合（Q-14）
        class _FakeLGB:
            def __init__(self):
                self.feature_importances_ = [0.0] * n_feats
                self.feature_importances_[1] = 1000.0
                self.booster_ = None

            def predict(self, mat):
                return mat[:, 1]

        cal_calls = []
        real_eval_cal = ml_stats.evaluate_calibration_oos

        def spy_eval_cal(scores, y_bin, trade_dates=None, purge_days=0):
            cal_calls.append((trade_dates is not None and len(trade_dates) == len(scores), purge_days))
            return real_eval_cal(scores, y_bin, trade_dates=trade_dates, purge_days=purge_days)

        with mock.patch.object(ml_ranker, "_fit_lgbm_ranker", return_value=_FakeLGB()), \
             mock.patch.object(ml_ranker, "_fit_lgbm_regressor", return_value=None), \
             mock.patch.object(ml_stats, "evaluate_calibration_oos", side_effect=spy_eval_cal):
            res = ml_ranker.train_and_evaluate_panel("US", 5, panels, purge_days=5, embargo_days=2)

        # Q-04 / Q-13: train_and_evaluate_panel 必须向 evaluate_calibration_oos 传入 dates 与 purge_days
        self.assertTrue(cal_calls)
        self.assertTrue(all(has_dates and pd == 5 for has_dates, pd in cal_calls))

        # Q-18: 44 维 Schema 完整保留，且 <15% 覆盖的僵尸特征门控严格为 0.0
        self.assertEqual(len(res["final_feature_gates"]), 44)
        self.assertEqual(res["final_feature_gates"][zombie_idx], 0.0)
        self.assertLess(res["final_feature_coverage"][zombie_idx], 0.15)
        self.assertGreater(res["final_feature_gates"][0], 0.0)

        # Q-14: Conformal 校准切分记录并应用 purge_days 间隔
        self.assertEqual(res["conformal_interval"]["purge_days"], 5)

        # Q-14: feature_importance 各自归一化融合后，Huber 主导特征 ret_5d (idx 0) 不会被 1000 splits 的 ret_20d 淹没
        imp = res["feature_importance"]
        self.assertGreater(imp["ret_5d"], 0.15 * imp["ret_20d"])

    # --- Q-18: ml_stats.compute_fold_feature_gates 覆盖率门控单元测试 ---
    @unittest.skipIf(ml_stats.np is None, "numpy unavailable")
    def test_compute_fold_feature_gates_enforces_15pct_coverage(self):
        xs, ys, dates = [], [], []
        for day in range(10):
            for k in range(10):
                # col0: 100% 覆盖有效信号; col1: 10% 覆盖 (<15% 置零); col2: 20% 覆盖 (>=15% 保留)
                idx = day * 10 + k
                c0 = float(k)
                c1 = float(k) if idx < 10 else float("nan")
                c2 = float(k) if idx < 20 else float("nan")
                xs.append([c0, c1, c2])
                ys.append(float(k))
                dates.append(f"2026-01-{day + 1:02d}")
        gates = ml_stats.compute_fold_feature_gates(xs, ys, dates)
        self.assertEqual(gates[0], 1.0)
        self.assertEqual(gates[1], 0.0)
        self.assertGreater(gates[2], 0.0)

    # --- Q-09: ml_ranker.simulate_holding_execution 复权价分板块涨跌停 ---
    def test_ml_ranker_execution_uses_board_limits_and_adjusted_prices(self):
        # 创业板 300750.SZ T+1 一字 +12% 可成交；一字 +20% 顺延到 T+2
        bars_12 = [
            ("2026-01-01", 10.0, 10.0, 10.0, 10.0, 1000.0, 1e6),
            ("2026-01-02", 11.2, 11.2, 11.2, 11.2, 1000.0, 1e6),
            ("2026-01-03", 11.5, 11.5, 11.5, 11.5, 1000.0, 1e6),
            ("2026-01-04", 12.0, 12.0, 12.0, 12.0, 1000.0, 1e6),
        ]
        res12 = ml_ranker.simulate_holding_execution(bars_12, None, 0, 2, "CN", symbol="300750.SZ", name="宁德时代")
        self.assertTrue(res12["filled"])
        self.assertEqual(res12["entry_date"], "2026-01-02")

        bars_20 = [
            ("2026-01-01", 10.0, 10.0, 10.0, 10.0, 1000.0, 1e6),
            ("2026-01-02", 12.0, 12.0, 12.0, 12.0, 1000.0, 1e6),
            ("2026-01-03", 12.1, 12.2, 12.3, 12.0, 1000.0, 1e6),
            ("2026-01-04", 12.5, 12.5, 12.6, 12.4, 1000.0, 1e6),
        ]
        res20 = ml_ranker.simulate_holding_execution(bars_20, None, 0, 2, "CN", symbol="300750.SZ", name="宁德时代")
        self.assertTrue(res20["filled"])
        self.assertEqual(res20["entry_date"], "2026-01-03")

        # 拆股日 10 -> 5（adj_ratios 0.5 -> 1.0）不应被误判为跌停顺延
        bars_split = [
            ("2026-01-01", 10.0, 10.0, 10.0, 10.0, 1000.0, 1e6),
            ("2026-01-02", 10.0, 10.0, 10.0, 10.0, 1000.0, 1e6),
            ("2026-01-03", 5.0, 5.0, 5.0, 5.0, 2000.0, 1e6),
            ("2026-01-04", 5.2, 5.2, 5.2, 5.2, 2000.0, 1e6),
        ]
        res_split = ml_ranker.simulate_holding_execution(
            bars_split, [0.5, 0.5, 1.0, 1.0], 0, 2, "CN", symbol="600519.SH", name="贵州茅台",
        )
        self.assertTrue(res_split["filled"])
        self.assertEqual(res_split["exit_date"], "2026-01-03")
        self.assertAlmostEqual(res_split["gross_return_pct"], 0.0, places=6)

    def test_corr_column_order_aligned_with_ext_and_lag_cols(self):
        fixed_now = dt.datetime(2026, 12, 24, 10, 0, 0)

        def handler(sql, args, many):
            if "FROM sentiment_analysis" in sql:
                return []
            if "FROM market_heat_daily" in sql:
                return []
            if "SHOW COLUMNS FROM `algo_sentiment_price_corr`" in sql:
                return [
                    ("market",), ("window_days",), ("n",), ("corr_same",), ("corr_next",),
                    ("hit_next",), ("spearman_same",), ("spearman_next",), ("t_stat_same",), ("t_stat_next",),
                    ("lead_lag_json",), ("lead_asymmetry",), ("granger_f",), ("update_time",),
                ]
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            algo.corr(c)

        self.assertEqual(len(c.executed_many), 1)
        sql, rows = c.executed_many[0]
        self.assertIn("spearman_same,spearman_next,t_stat_same,t_stat_next,lead_lag_json,lead_asymmetry,granger_f,update_time", sql)
        self.assertEqual(len(rows), 6)
        # update_time must be in the final slot (index 13) matching SQL column order, not before lag_cols
        self.assertEqual(len(rows[0]), 14)
        self.assertEqual(rows[0][13], fixed_now)
        self.assertIsInstance(rows[0][10], str)

    def test_event_cal_purges_stale_equal_1d_5d_rows_when_samples_insufficient(self):
        fixed_now = dt.datetime(2026, 12, 25, 1, 0, 0)
        cal_cols = [
            ("market",), ("event_type",), ("as_of",), ("sample_count",),
            ("avg_excess_1d",), ("avg_excess_5d",), ("avg_excess_10d",), ("t_stat_5d",),
            ("recommended_weight",), ("recommended_half_life_hours",), ("calibrated",), ("detail_json",), ("update_time",),
        ]
        impact_cols = [("market",), ("symbol",), ("event_type",), ("event_time",), ("sentiment",), ("role",), ("revoked",)]
        ind_cols = [("market",), ("symbol",), ("industry",)]
        price_cols = [("market",), ("symbol",), ("trade_date",), ("open_price",), ("close_price",), ("source",)]

        def handler(sql, args, many):
            if sql == "SHOW COLUMNS FROM `sentiment_event_calibration`":
                return cal_cols
            if sql == "SHOW COLUMNS FROM `sentiment_entity_impact`":
                return impact_cols
            if sql == "SHOW COLUMNS FROM `market_symbol_industry`":
                return ind_cols
            if sql == "SHOW COLUMNS FROM `market_price_history_daily`":
                return price_cols
            return []

        c = MockConn(handler)
        with mock.patch.object(algo, "NOW", return_value=fixed_now):
            msg = algo.event_cal(c)
        self.assertIn("refused overwrite", msg)
        self.assertEqual(c.executed_many, [])
        delete_sqls = [sql for sql, _ in c.executed if sql.startswith("DELETE FROM sentiment_event_calibration")]
        self.assertEqual(len(delete_sqls), 1)
        self.assertIn("avg_excess_1d", delete_sqls[0])
        self.assertIn("event_cal_directional_pit", delete_sqls[0])


if __name__ == "__main__":
    unittest.main()
