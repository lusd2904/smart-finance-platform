#!/usr/bin/env python3
"""sfp-algo：预计算算法任务（2026-11-01，2026-11-19 深度优化重构）。只读业务表，只写 algo_* 新表。
用法：python algo.py [all|backtest|ml_ranker|ai_ab|debate_ab|graph_mine|symsent|corr|event|anomaly|rating] ；--loop N 每 N 分钟跑一次。
数据库连接取环境变量 DB_HOST DB_PORT DB_USER DB_PASSWORD DB_NAME（或 MYSQL_CNF 指向 my.cnf）。
时间：库内 DATETIME 为 UTC；trade_date 为各市场当地交易日。"""
import bisect
import datetime as dt
import json
import math
import os
import re
import statistics
import subprocess
import sys
import time
import traceback
from zoneinfo import ZoneInfo

import pymysql

# ---------- 时区与基础连接工具 ----------
TZ_UTC = dt.timezone.utc
TZ_CN = ZoneInfo("Asia/Shanghai")
TZ_HK = ZoneInfo("Asia/Hong_Kong")
TZ_US = ZoneInfo("America/New_York")

MARKET_SESSION = {
    "US": (TZ_US, 16, 0),
    "HK": (TZ_HK, 16, 0),
    "CN": (TZ_CN, 15, 0),
}

NOW = lambda: dt.datetime.now(TZ_UTC).replace(tzinfo=None).replace(microsecond=0)


def conn():
    if os.getenv("MYSQL_CNF"):
        return pymysql.connect(
            read_default_file=os.getenv("MYSQL_CNF"),
            database=os.getenv("DB_NAME", "sentiment-ai"),
            charset="utf8mb4",
            autocommit=True,
            connect_timeout=10,
            read_timeout=120,
            write_timeout=120,
        )
    return pymysql.connect(
        host=os.getenv("DB_HOST", "127.0.0.1"),
        port=int(os.getenv("DB_PORT", "3306")),
        user=os.getenv("DB_USER"),
        password=os.getenv("DB_PASSWORD"),
        database=os.getenv("DB_NAME", "sentiment-ai"),
        charset="utf8mb4",
        autocommit=True,
        connect_timeout=10,
        read_timeout=120,
        write_timeout=120,
    )


def q(c, sql, args=None):
    with c.cursor() as cur:
        cur.execute(sql, args)
        return cur.fetchall()


def ex(c, sql, rows):
    if not rows:
        return 0
    total = 0
    with c.cursor() as cur:
        for batch in _chunks(list(rows), 500):
            total += cur.executemany(sql, batch) or 0
    return total


def table_columns(c, table_name):
    """安全探测表列集合；表不存在或查询异常时返回空集合，供平滑兼容新旧表与可选表。"""
    if not re.fullmatch(r"[A-Za-z0-9_]+", table_name):
        return set()
    try:
        rows = q(c, f"SHOW COLUMNS FROM `{table_name}`")
        return {str(r[0]).lower() for r in rows if r}
    except (pymysql.MySQLError, RuntimeError):
        return set()


def atomic_replace(c, delete_sql, insert_sql, rows, delete_args=None):
    """在显式事务中原子执行 DELETE + 批量 INSERT，消除 autocommit 下的前端读空表闪烁。"""
    c.begin()
    try:
        with c.cursor() as cur:
            cur.execute(delete_sql, delete_args)
            if rows:
                cur.executemany(insert_sql, rows)
        c.commit()
    except Exception:
        try:
            c.rollback()
        except (pymysql.MySQLError, RuntimeError):
            pass
        raise


def acquire_lock(c, lock_name, timeout=0):
    """使用 MySQL GET_LOCK 防止多容器重叠运行。返回 True 表示获得锁；False 表示锁被占用或加锁异常。

    FIX 2026-11-22 (E6a): 加锁异常 / 返回 NULL 时 Fail-Closed（视为未获得锁，跳过本轮），
    不再"异常即视为已获得锁"导致多容器重叠执行。需要关闭锁时显式设置 ALGO_USE_LOCK=0。
    """
    try:
        res = q(c, "SELECT GET_LOCK(%s, %s)", (lock_name, int(timeout)))
    except (pymysql.MySQLError, RuntimeError) as e:
        print(time.strftime("%F %T"), "LOCK_ERROR", repr(e)[:300], file=sys.stderr, flush=True)
        return False
    if not res or res[0][0] is None:
        print(time.strftime("%F %T"), "LOCK_ERROR", "GET_LOCK returned NULL", file=sys.stderr, flush=True)
        return False
    return int(res[0][0]) == 1


def release_lock(c, lock_name):
    try:
        q(c, "SELECT RELEASE_LOCK(%s)", (lock_name,))
    except (pymysql.MySQLError, RuntimeError):
        pass


def _chunks(seq, size=500):
    lst = list(seq)
    for i in range(0, len(lst), size):
        yield lst[i : i + size]


# ---------- 1. 选股回测 ----------
# 双边交易成本（百分点：%）：含双边佣金、滑点及港股/A股卖出印花税
BT_COST_PCT = {"US": 0.14, "HK": 0.24, "CN": 0.15}
BENCH_SYMBOLS = {
    "US": ("^GSPC", "SPY"),
    "HK": ("HSI.HK", "^HSI", "02800.HK"),
    "CN": ("000001.SH", "000300.SH"),
}


def _cn_limit_threshold(symbol="", name=""):
    """A 股分板块涨跌停判定阈值（Q-09）：ST 4.8%、创/科 19.5%、北交所 29.5%、主板 9.5%。"""
    if "ST" in str(name or "").upper():
        return 0.048
    code = str(symbol or "").strip().upper()
    code = re.sub(r"\.(?:SH|SZ|BJ)$", "", code)
    code = re.sub(r"^(?:SH|SZ|BJ)(?=\d)", "", code)
    if code.startswith(("300", "301", "688", "689")):
        return 0.195
    if code.startswith(("4", "8", "920")):
        return 0.295
    return 0.095


def _safe_adj_price(price, ratio, adj_series=None):
    """安全复权价计算（Q-05）：避免 ratio=None 触发 price*None 崩溃；早于首因子日向后锚定。"""
    px = float(price)
    if ratio is not None and math.isfinite(float(ratio)) and float(ratio) > 0:
        return px * float(ratio)
    if adj_series:
        f_first = float(adj_series[0][1])
        f_latest = float(adj_series[-1][1])
        if math.isfinite(f_first) and math.isfinite(f_latest) and f_first > 0 and f_latest > 0:
            return px * (f_first / f_latest)
    return px


def closes(c, symbol, start):
    """兼容旧接口：拉取单标的日线收盘价序列。"""
    return q(
        c,
        "SELECT trade_date, close_price FROM market_price_history_daily "
        "WHERE symbol=%s AND trade_date>=%s AND close_price>0 ORDER BY trade_date LIMIT 25",
        (symbol, start),
    )


def bench_series(c, market):
    rows = q(
        c,
        "SELECT trade_date, index_change_pct FROM market_heat_daily "
        "WHERE market=%s AND index_change_pct IS NOT NULL ORDER BY trade_date",
        (market,),
    )
    return {str(d): float(p) for d, p in rows}


def compound(series_dates, bench, start_excl, k):
    vals = [bench[d] for d in series_dates if d > start_excl][:k]
    if len(vals) < k:
        return None
    r = 1.0
    for v in vals:
        r *= 1 + v / 100.0
    return (r - 1.0) * 100.0


def compound_range(series_dates, bench, start_excl, end_incl):
    """按真实起止区间 (start_excl, end_incl] 严格对齐计算大盘复利基准收益(%)。"""
    if not end_incl or end_incl <= start_excl:
        return None
    lo = bisect.bisect_right(series_dates, start_excl)
    hi = bisect.bisect_right(series_dates, end_incl)
    if lo >= hi:
        return None
    r = 1.0
    for i in range(lo, hi):
        r *= 1.0 + bench[series_dates[i]] / 100.0
    return (r - 1.0) * 100.0


def compound_range_inclusive(series_dates, bench, start_incl, end_incl):
    """按闭区间 [start_incl, end_incl] 严格对齐计算大盘复利基准收益(%)。"""
    if not start_incl or not end_incl or end_incl < start_incl:
        return None
    lo = bisect.bisect_left(series_dates, start_incl)
    hi = bisect.bisect_right(series_dates, end_incl)
    if lo >= hi:
        return None
    r = 1.0
    for i in range(lo, hi):
        r *= 1.0 + bench[series_dates[i]] / 100.0
    return (r - 1.0) * 100.0


def load_daily_bars_batch(c, market, symbols, min_td):
    """按 (market, min_trade_date) 批量拉取相关股票日线到内存索引，彻底消除 N+1 SQL。
    返回 {symbol: [(trade_date_str, open_or_None, close, high_or_None, low_or_None, vol_or_None, source), ...]}（按 trade_date 升序）。
    旧 4 列 stub 保持原有 6 元组；缺 source 列的完整日线以空来源表示原始行情。
    """
    bars = {}
    if not symbols:
        return bars
    cols = table_columns(c, "market_price_history_daily")
    source_expr = ", source" if "source" in cols else ""
    turnover_expr = ", turnover" if "turnover" in cols else ""
    for batch in _chunks(sorted(set(symbols)), 500):
        ph = ",".join(["%s"] * len(batch))
        sql = (
            f"SELECT symbol, trade_date, open_price, high_price, low_price, close_price, volume{turnover_expr}{source_expr} "
            "FROM market_price_history_daily "
            f"WHERE market=%s AND trade_date>=%s AND symbol IN ({ph}) AND close_price>0 "
            "ORDER BY symbol, trade_date"
        )
        rows = q(c, sql, [market, min_td, *batch])
        for row in rows:
            if len(row) >= 7:
                sym, d, op, hi, lo, cl, vol = row[:7]
            else:
                # 兼容旧 4 列测试 stub: (symbol, trade_date, open_price, close_price)
                sym, d, op, cl = row[:4]
                hi, lo, vol = None, None, None
            op_f = float(op) if op is not None and float(op) > 0 else None
            hi_f = float(hi) if hi is not None and float(hi) > 0 else None
            lo_f = float(lo) if lo is not None and float(lo) > 0 else None
            vol_f = float(vol) if vol is not None else None
            turnover = None
            source = None
            if "turnover" in cols and len(row) > 7:
                turnover = float(row[7]) if row[7] is not None else None
                source = row[8] if len(row) > 8 else None
            elif "source" in cols and len(row) > 7:
                source = row[7]
            bar = (str(d), op_f, float(cl), hi_f, lo_f, vol_f)
            if len(row) >= 7:
                bar += (source, turnover)
            bars.setdefault(sym, []).append(bar)
    return bars


def load_adj_factors_batch(c, market, symbols, min_td):
    """若 market_adj_factor 表存在则批量加载复权因子，不存在时优雅降级返回空字典。"""
    if not symbols:
        return {}
    cols = table_columns(c, "market_adj_factor")
    factor_col = next((col for col in ("total_adj_factor", "adj_factor", "split_factor") if col in cols), None)
    if not {"symbol", "trade_date"}.issubset(cols) or not factor_col:
        return {}
    has_mkt = "market" in cols
    adj = {}
    for batch in _chunks(sorted(set(symbols)), 500):
        ph = ",".join(["%s"] * len(batch))
        if has_mkt:
            sql = (
                f"SELECT symbol, trade_date, {factor_col} FROM market_adj_factor "
                f"WHERE market=%s AND trade_date>=%s AND symbol IN ({ph}) AND {factor_col}>0 "
                "ORDER BY symbol, trade_date"
            )
            args = [market, min_td, *batch]
        else:
            sql = (
                f"SELECT symbol, trade_date, {factor_col} FROM market_adj_factor "
                f"WHERE trade_date>=%s AND symbol IN ({ph}) AND {factor_col}>0 "
                "ORDER BY symbol, trade_date"
            )
            args = [min_td, *batch]
        try:
            rows = q(c, sql, args)
            where_mkt = "market=%s AND " if has_mkt else ""
            outer_mkt = "a.market=%s AND " if has_mkt else ""
            anchors = q(
                c,
                f"SELECT a.symbol, a.trade_date, a.{factor_col} FROM market_adj_factor a "
                "INNER JOIN (SELECT symbol, MAX(trade_date) AS anchor_date FROM market_adj_factor "
                f"WHERE {where_mkt}trade_date<%s AND symbol IN ({ph}) AND {factor_col}>0 GROUP BY symbol) anchor "
                "ON a.symbol=anchor.symbol AND a.trade_date=anchor.anchor_date "
                f"WHERE {outer_mkt}a.{factor_col}>0 ORDER BY a.symbol, a.trade_date",
                [*args, market] if has_mkt else args,
            )
        except (pymysql.MySQLError, RuntimeError):
            return {}
        for sym, d, f in [*anchors, *rows]:
            adj.setdefault(sym, {})[str(d)] = float(f)
    return {sym: sorted(series.items()) for sym, series in adj.items()}


def adj_ratio_to_latest(adj_series, td):
    """计算 td 当日相对最新复权基准的复权比 f(td)/f(latest)。
    无论是前复权因子还是后复权因子，f(td)/f(latest) 恒等于 qfq(td)/raw(td)。
    """
    return adj_ratios_to_latest(adj_series, [td])[0]


def adj_ratios_to_latest(adj_series, trade_dates, sources=None):
    """纯函数：按升序因子计算比值序列，缺历史返回 None，已前复权行固定为 1。"""
    series = adj_series or []
    dates = [d for d, _ in series]
    f_latest = series[-1][1] if series else 0.0
    ratios = []
    for i, td in enumerate(trade_dates):
        source = sources[i] if sources is not None and i < len(sources) else None
        pos = bisect.bisect_right(dates, td) - 1
        if "|qfq" in str(source or "").lower():
            ratios.append(1.0)
        elif pos < 0 or f_latest <= 0 or series[pos][1] <= 0:
            ratios.append(None)
        else:
            ratios.append(series[pos][1] / f_latest)
    return ratios


def adjusted_daily_bars(bars, adj_series):
    """将完整日线 OHLC 对齐最新基准；保留已前复权行及旧短元组的历史约定；早于首因子日安全锚定。"""
    ratios = adj_ratios_to_latest(adj_series, [b[0] for b in bars], [b[6] if len(b) > 6 else None for b in bars])
    anchor_ratio = None
    if adj_series:
        f_first, f_latest = float(adj_series[0][1]), float(adj_series[-1][1])
        if math.isfinite(f_first) and math.isfinite(f_latest) and f_first > 0 and f_latest > 0:
            anchor_ratio = f_first / f_latest
    out = []
    for bar, ratio in zip(bars, ratios):
        if len(bar) <= 6:
            out.append(bar)
            continue
        eff_ratio = ratio if ratio is not None else anchor_ratio
        if eff_ratio is None or eff_ratio == 1.0:
            out.append(bar)
            continue
        adjusted = list(bar)
        for i in (1, 2, 3, 4):
            if adjusted[i] is not None:
                adjusted[i] *= eff_ratio
        adjusted[6] = str(bar[6] or "") + "|qfq"
        out.append(tuple(adjusted))
    return out


def _is_untradable_t1(bar, prev_close, market, symbol="", name=""):
    """判定 T+1 日线是否不可买入：停牌 (volume<=0) 或 A 股分板块一字涨停板（使用复权价判断）。"""
    if bar is None:
        return True
    op, cl = bar[1], bar[2]
    if op is None or op <= 0:
        return True
    vol = bar[5] if len(bar) >= 6 else None
    if vol is not None and vol <= 0:
        return True
    if str(market or "").strip().upper() == "CN" and len(bar) >= 5:
        hi, lo = bar[3], bar[4]
        if hi is not None and lo is not None and hi > 0 and lo > 0:
            one_line = abs(hi - lo) <= 1e-6 * op and abs(op - cl) <= 1e-6 * op
            if one_line and prev_close is not None and prev_close > 0:
                limit_pct = _cn_limit_threshold(symbol=symbol, name=name)
                if (op / prev_close - 1.0) >= limit_pct:
                    return True
    return False


def _resolve_entry_with_mode(sess, td, item_price, bars, adj_series=None, market="", symbol="", name=""):
    """确定同源可成交入场价及入场模式/入场日期，返回 (entry_price, after_bars, entry_mode, entry_date)。"""
    bars = adjusted_daily_bars(bars, adj_series) if bars else []
    prev_close = None
    after = []
    if bars:
        dates = [b[0] for b in bars]
        idx = bisect.bisect_left(dates, td)
        if idx < len(bars) and bars[idx][0] == td:
            prev_close = bars[idx][2]
            after = bars[idx + 1 :]
        else:
            if idx > 0:
                prev_close = bars[idx - 1][2]
            after = bars[idx:]

    t1_bar = after[0] if after else None
    t1_open = t1_bar[1] if t1_bar and t1_bar[1] is not None and t1_bar[1] > 0 else None
    t1_untradable = _is_untradable_t1(t1_bar, prev_close, market, symbol=symbol, name=name)
    ratio = adj_ratio_to_latest(adj_series, td)
    raw_price = float(item_price)
    is_intraday = (sess or "").strip().lower() == "intraday"

    if is_intraday:
        # 盘中版：若有复权因子，保留真实盘中价并乘以复权比对齐前复权日线；
        # 否则退回 T+1 可成交开盘价（禁止使用 T 日收盘价引发前视）。
        if ratio is not None:
            return raw_price * ratio, after, "intraday", td
        if t1_open is not None and not t1_untradable:
            return t1_open, after, "t1_open", t1_bar[0]
        return 0.0, [], "", None

    # 收盘版：强制采用 T+1 开盘价，过滤尚未开盘、停牌与 A 股一字涨停样本。
    if t1_open is not None and not t1_untradable:
        return t1_open, after, "t1_open", t1_bar[0]
    return 0.0, [], "", None


def resolve_entry_price(sess, td, item_price, bars, adj_series=None, market="", symbol="", name=""):
    """确定同源可成交入场价，消除前视偏差与除权混除失真。
    收盘版强制以 T+1 开盘价成交，不可成交（未开盘/停牌/A股一字涨停）返回 (0.0, [])；
    盘中版优先复权盘中价，否则退回 T+1 开盘价。
    返回 (entry_price, after_bars)，其中 after_bars 为 trade_date > td 的日线序列。
    """
    entry_price, after, _, _ = _resolve_entry_with_mode(
        sess, td, item_price, bars, adj_series=adj_series, market=market, symbol=symbol, name=name
    )
    return entry_price, after


def _is_untradable_exit(bar, prev_close, market, symbol="", name=""):
    """退出日停牌或 A 股分板块一字跌停时不能卖出（使用复权价判断）。"""
    if bar is None:
        return True
    volume = bar[5] if len(bar) > 5 else None
    if volume is not None and volume <= 0:
        return True
    if str(market or "").upper() == "CN" and len(bar) > 4:
        high, low, close = bar[3], bar[4], bar[2]
        if high is not None and low is not None and close > 0 and prev_close and prev_close > 0:
            limit_pct = _cn_limit_threshold(symbol=symbol, name=name)
            if abs(high - low) <= 1e-6 * close and close / prev_close - 1.0 <= -limit_pct:
                return True
    return False


def _find_exit_bar(after, k, market, entry_prev_close=None, symbol="", name=""):
    """从目标持有期退出日开始，最多顺延五个交易日寻找可卖收盘日。"""
    for idx in range(k - 1, min(len(after), k + 5)):
        prev_close = after[idx - 1][2] if idx > 0 else entry_prev_close
        if not _is_untradable_exit(after[idx], prev_close, market, symbol=symbol, name=name):
            return after[idx]
    return None


def _backtest_cost_pct(bars, trade_date, market):
    """仅使用选股日前最近 20 根日线成交额估计冲击成本，单位为百分点。"""
    amounts = []
    history = [bar for bar in bars if bar[0] < trade_date][-20:]
    for bar in history:
        amount = bar[7] if len(bar) > 7 else None
        if (amount is None or amount <= 0) and len(bar) > 5 and bar[5] is not None:
            amount = bar[2] * bar[5] * (100 if str(market).upper() == "CN" else 1)
        if amount is not None and math.isfinite(amount) and amount > 0:
            amounts.append(amount)
    cost = BT_COST_PCT.get(str(market or "").upper(), 0.15)
    if amounts:
        adv20 = statistics.mean(amounts)
        adv_ref = {"US": 1e7, "HK": 5e7, "CN": 2e7}.get(str(market or "").upper(), 1e7)
        cost += min(1.0, 0.03 * math.sqrt(adv_ref / max(adv20, 1e5)))
    return cost


def parse_pick_version(trade_date, context_json):
    """从 market_stock_pick.context_json 解析 run.modelVersion / run.scoringRule 生成版本标识。
    向后兼容：2026-10-28 前为 v1；旧版无模型版本为 v2；新版带模型版本为 v2-m{ver}。
    """
    td = str(trade_date or "")
    if td < "2026-10-28":
        return "v1"
    if not context_json:
        return "v2"
    try:
        raw = context_json.decode("utf-8") if isinstance(context_json, (bytes, bytearray)) else str(context_json)
        obj = json.loads(raw)
    except (json.JSONDecodeError, UnicodeDecodeError, TypeError, ValueError):
        return "v2"
    if not isinstance(obj, dict):
        return "v2"
    run_info = obj.get("run")
    if not isinstance(run_info, dict):
        return "v2"

    mv = run_info.get("modelVersion")
    try:
        ver_int = int(mv) if mv is not None and str(mv).strip() != "" else 0
    except (TypeError, ValueError):
        ver_int = 0
    if ver_int > 0:
        return f"v2-m{ver_int}"

    sr = str(run_info.get("scoringRule") or "").strip().lower()
    if sr == "legacy":
        return "v2-leg"
    if sr == "item2":
        return "v2-i2"
    if sr:
        return f"v2-{re.sub(r'[^a-z0-9]', '', sr)[:4]}"
    return "v2"


def summarize_backtest_group(samples):
    """计算单组回测汇总指标：n, hit_rate, avg_ret, avg_excess, median_ret, profit_loss_ratio, ret_std, excess_ir。"""
    rets = [x for x, _ in samples]
    exs = [e for _, e in samples if e is not None]
    n = len(rets)
    hit_rate = round(100.0 * sum(x > 0 for x in rets) / n, 1)
    avg_ret = round(statistics.mean(rets), 3)
    avg_excess = round(statistics.mean(exs), 3) if exs else None
    median_ret = round(statistics.median(rets), 3)

    wins = [x for x in rets if x > 0]
    losses = [-x for x in rets if x < 0]
    if wins and losses:
        avg_loss = statistics.mean(losses)
        profit_loss_ratio = round(statistics.mean(wins) / avg_loss, 3) if avg_loss > 1e-12 else None
    else:
        profit_loss_ratio = None

    ret_std = round(statistics.stdev(rets), 3) if n >= 2 else None
    if len(exs) >= 2:
        ex_std = statistics.stdev(exs)
        excess_ir = round(statistics.mean(exs) / ex_std, 3) if ex_std > 1e-12 else None
    else:
        excess_ir = None

    return n, hit_rate, avg_ret, avg_excess, median_ret, profit_loss_ratio, ret_std, excess_ir


def backtest(c):
    items = q(
        c,
        """SELECT i.item_id,i.pick_id,p.trade_date,p.market,p.session_type,
                  i.symbol,i.name,i.market,i.recommendation,i.pick_score,i.price,p.context_json
           FROM market_stock_pick_item i JOIN market_stock_pick p USING(pick_id) WHERE i.price>0""",
    )
    if not items:
        return "backtest items=0 summary=0"

    # 按市场汇总涉及标的与最早 trade_date，批量预加载日线、基准及复权因子（消除 N+1 SQL）
    mkt_syms = {}
    mkt_min_td = {}
    for row in items:
        td = str(row[2])
        mkt = row[7] or row[3]
        sym = row[5]
        mkt_syms.setdefault(mkt, set()).add(sym)
        if mkt not in mkt_min_td or td < mkt_min_td[mkt]:
            mkt_min_td[mkt] = td

    benches = {}
    bench_dates = {}
    bench_ohlc = {}
    daily_bars = {}
    adj_factors = {}
    for mkt, syms in mkt_syms.items():
        b = bench_series(c, mkt)
        benches[mkt] = b
        bench_dates[mkt] = sorted(b)
        history_start = (dt.date.fromisoformat(mkt_min_td[mkt][:10]) - dt.timedelta(days=40)).isoformat()
        bench_candidates = BENCH_SYMBOLS.get(str(mkt or "").upper(), ())
        daily_bars[mkt] = load_daily_bars_batch(c, mkt, set(syms) | set(bench_candidates), history_start)
        adj_factors[mkt] = load_adj_factors_batch(c, mkt, syms, mkt_min_td[mkt])
        # 选取首个有日线数据的基准指数 OHLC，用于与个股入场 Open / 出场 Close 精确对齐（Q-09）
        mkt_bench_bars = {}
        for bsym in bench_candidates:
            bbars = daily_bars[mkt].get(bsym)
            if bbars:
                mkt_bench_bars = {bar[0]: (bar[1], bar[2]) for bar in bbars}
                break
        bench_ohlc[mkt] = mkt_bench_bars

    now = NOW()
    bt_cols = table_columns(c, "algo_pick_backtest")
    has_10d = {"ret_10d", "bench_10d"}.issubset(bt_cols)
    out = []
    out_meta = []
    for item_id, pick_id, td, pm, sess, sym, name, im, reco, ps, price, ctx_json in items:
        td_s = str(td)
        mkt = im or pm
        b = benches.get(mkt, {})
        bdates = bench_dates.get(mkt, [])
        b_ohlc = bench_ohlc.get(mkt, {})
        bars = daily_bars.get(mkt, {}).get(sym, [])
        sym_adj = adj_factors.get(mkt, {}).get(sym)

        entry_price, after, entry_mode, entry_date = _resolve_entry_with_mode(
            sess, td_s, price, bars, sym_adj, market=mkt, symbol=sym, name=name
        )
        cost_pct = _backtest_cost_pct(bars, td_s, mkt)
        adjusted = adjusted_daily_bars(bars, sym_adj)
        prior_cutoff = entry_date if (entry_mode == "t1_open" and entry_date) else td_s
        prior_closes = [bar[2] for bar in adjusted if (bar[0] < prior_cutoff if entry_mode == "t1_open" and entry_date else bar[0] <= td_s)]
        entry_prev_close = prior_closes[-1] if prior_closes else None

        def _aligned_bench_ret(end_d):
            if entry_mode == "t1_open" and entry_date:
                # 优先使用基准指数真实 entry_date Open -> end_d Close，彻底消除隔夜跳空与停牌顺延错配
                b_in = b_ohlc.get(entry_date)
                b_out = b_ohlc.get(end_d)
                if b_in and b_in[0] and b_in[0] > 0 and b_out and b_out[1] and b_out[1] > 0:
                    return (b_out[1] / b_in[0] - 1.0) * 100.0
                return compound_range_inclusive(bdates, b, entry_date, end_d)
            b_in = b_ohlc.get(td_s)
            b_out = b_ohlc.get(end_d)
            if b_in and b_in[1] and b_in[1] > 0 and b_out and b_out[1] and b_out[1] > 0:
                return (b_out[1] / b_in[1] - 1.0) * 100.0
            return compound_range(bdates, b, td_s, end_d)

        def ret_and_bench(k):
            if len(after) >= k and entry_price > 0:
                exit_k = k + 1 if mkt == "CN" and entry_mode != "intraday" and k == 1 else k
                if len(after) < exit_k:
                    exit_bar = None
                else:
                    exit_bar = _find_exit_bar(after, exit_k, mkt, entry_prev_close, symbol=sym, name=name)
                if exit_bar is None:
                    return None, None
                end_d = exit_bar[0]
                exit_close = exit_bar[2]
                raw_ret = (exit_close / entry_price - 1.0) * 100.0
                r_val = round(raw_ret - cost_pct, 4)
                b_val = _aligned_bench_ret(end_d)
                return r_val, (round(b_val, 4) if b_val is not None else None)
            return None, None

        r1, b1 = ret_and_bench(1)
        r5, b5 = ret_and_bench(5)
        r10, b10 = ret_and_bench(10) if has_10d else (None, None)
        r20, b20 = ret_and_bench(20)
        ver = parse_pick_version(td_s, ctx_json)

        if has_10d:
            rec = (item_id, pick_id, td_s, mkt, sess, sym, name, reco, ps, round(entry_price, 6),
                   r1, r5, r10, r20, b1, b5, b10, b20, now)
        else:
            rec = (item_id, pick_id, td_s, mkt, sess, sym, name, reco, ps, round(entry_price, 6),
                   r1, r5, r20, b1, b5, b20, now)
        out.append(rec)
        out_meta.append((rec, ver))

    if has_10d:
        bt_sql = """REPLACE INTO algo_pick_backtest
           (item_id,pick_id,trade_date,market,session_type,symbol,name,recommendation,pick_score,entry_price,
            ret_1d,ret_5d,ret_10d,ret_20d,bench_1d,bench_5d,bench_10d,bench_20d,update_time)
           VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)"""
    else:
        bt_sql = """REPLACE INTO algo_pick_backtest
           (item_id,pick_id,trade_date,market,session_type,symbol,name,recommendation,pick_score,entry_price,
            ret_1d,ret_5d,ret_20d,bench_1d,bench_5d,bench_20d,update_time)
           VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)"""
    ex(c, bt_sql, out)

    agg = {}
    for r, ver in out_meta:
        horizons = ((1, 10, 14), (5, 11, 15), (10, 12, 16), (20, 13, 17)) if has_10d else ((1, 10, 13), (5, 11, 14), (20, 12, 15))
        # Keep model-version cohorts visible while forward-return windows mature.
        for h, _ri, _bi in horizons:
            agg.setdefault((r[3], r[7], h, ver), [])
        for h, ri, bi in horizons:
            if r[ri] is None:
                continue
            ex_val = None if r[bi] is None else r[ri] - r[bi]
            for key in ((r[3], r[7]), (r[3], "全部"), ("全部", "全部")):
                agg.setdefault((key[0], key[1], h, ver), []).append((r[ri], ex_val))

    sum_cols = table_columns(c, "algo_pick_backtest_summary")
    has_ext_cols = {"median_ret", "profit_loss_ratio", "ret_std", "excess_ir"}.issubset(sum_cols)

    rows = []
    for (m, reco, h, ver), v in agg.items():
        if v:
            n, hit_rate, avg_ret, avg_excess, med_ret, plr, r_std, ex_ir = summarize_backtest_group(v)
        else:
            n, hit_rate, avg_ret, avg_excess, med_ret, plr, r_std, ex_ir = 0, None, None, None, None, None, None, None
        if has_ext_cols:
            rows.append((m, reco, h, ver, n, hit_rate, avg_ret, avg_excess, med_ret, plr, r_std, ex_ir, now))
        else:
            rows.append((m, reco, h, ver, n, hit_rate, avg_ret, avg_excess, now))

    if has_ext_cols:
        insert_sql = (
            "INSERT INTO algo_pick_backtest_summary "
            "(market,recommendation,horizon,version,n,hit_rate,avg_ret,avg_excess,"
            "median_ret,profit_loss_ratio,ret_std,excess_ir,update_time) "
            "VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)"
        )
    else:
        insert_sql = (
            "INSERT INTO algo_pick_backtest_summary "
            "(market,recommendation,horizon,version,n,hit_rate,avg_ret,avg_excess,update_time) "
            "VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s)"
        )
    atomic_replace(c, "DELETE FROM algo_pick_backtest_summary", insert_sql, rows)
    return f"backtest items={len(out)} summary={len(rows)}"


# ---------- 2. 个股舆情分 + 3. 事件检测 ----------
BAYES_PRIOR_K = 1.5
ENTITY_WINDOW_CHARS = 60
SENTIMENT_RETENTION_DAYS = 210

# 保留并扩展中英文金融情绪词典
POS = [
    "利好", "上涨", "大涨", "暴涨", "飙升", "拉升", "走强", "反弹", "涨停", "领涨",
    "增长", "高增", "激增", "翻倍", "大增", "超预期", "好于预期", "强于预期",
    "上调", "增持", "回购", "中标", "创新高", "历史新高", "获批", "盈利", "扭亏",
    "扭亏为盈", "突破", "签约", "战略合作", "大单", "分红", "派息", "预增", "预喜", "盈喜",
    "买入", "看好", "回暖", "复苏", "提价", "扩产", "量产", "份额提升", "景气",
]
NEG = [
    "利空", "下跌", "大跌", "暴跌", "重挫", "闪崩", "跳水", "走弱", "跌停", "领跌",
    "下滑", "下降", "骤降", "腰斩", "不及预期", "低于预期", "弱于预期",
    "下调", "减持", "抛售", "套现", "亏损", "首亏", "续亏", "预亏", "盈警",
    "调查", "立案", "问询", "警示函", "诉讼", "起诉", "处罚", "罚款", "违约",
    "暴雷", "爆雷", "退市", "裁员", "召回", "做空", "沽空", "卖出", "看空",
    "承压", "疲软", "萎缩", "放缓", "停产", "延期", "推迟", "取消", "终止",
    "断供", "制裁", "禁令", "破产", "减值", "变脸",
]

# 优先匹配的复合情绪短语（避免拆词后与否定/收窄词双重作用误判）
COMPOUND_POS_ZH = [
    "亏损收窄", "跌幅收窄", "降幅收窄", "下滑收窄", "跌势趋缓", "减亏",
    "止跌回升", "止跌企稳", "企稳回升", "止跌", "风险出清", "利空出尽",
    "担忧缓解", "压力缓解", "危机化解", "净利大增", "业绩大增", "业绩预增",
    "毛利率提升", "订单大增",
]
COMPOUND_NEG_ZH = [
    "涨幅收窄", "增幅收窄", "增速放缓", "增长放缓", "盈利收窄", "利润收窄",
    "冲高回落", "高开低走", "见顶回落", "利好兑现", "未能扭亏", "未能盈利",
    "未能突破", "未能获批", "取消分红", "暂停分红", "取消回购", "暂停回购",
    "毛利率下滑", "净利下滑", "业绩变脸", "重组失败", "商誉减值", "计提减值",
]

POS_EN = [
    "guidance raise", "raises guidance", "raised guidance", "boosts guidance", "raises forecast", "raises outlook",
    "top estimates", "tops estimates", "beats estimates", "beat estimates", "better than expected", "above consensus",
    "share repurchase", "dividend hike", "raises dividend", "record high", "all-time high", "fda approval",
    "strong buy", "strong demand", "robust growth", "wins contract", "contract win", "profit jumps",
    "beat", "beats", "beating", "surge", "surges", "surged", "surging", "soar", "soars", "soared",
    "rally", "rallies", "rallied", "jump", "jumps", "jumped", "spike", "spikes", "gain", "gains",
    "upgrade", "upgrades", "upgraded", "outperform", "overweight", "buyback", "buybacks",
    "breakthrough", "approval", "approved", "bullish", "accelerates", "turnaround", "partnership", "upside",
]
NEG_EN = [
    "cuts guidance", "lowers guidance", "slashes guidance", "cuts forecast", "lowers outlook", "weak guidance",
    "below estimates", "below consensus", "worse than expected", "sell rating", "profit warning",
    "short seller", "short report", "job cuts", "cuts jobs", "sec charges", "weak demand", "margin pressure",
    "miss", "misses", "missed", "missing", "disappoint", "disappoints", "disappointing",
    "plunge", "plunges", "plunged", "plunging", "slump", "slumps", "slumped", "tumble", "tumbles", "tumbled",
    "crash", "crashes", "crashed", "sink", "sinks", "sank", "drop", "drops", "dropped",
    "fall", "falls", "fell", "decline", "declines", "declined", "downgrade", "downgrades", "downgraded",
    "underperform", "underweight", "lawsuit", "lawsuits", "sued", "litigation", "probe", "investigation",
    "subpoena", "fine", "fined", "penalty", "antitrust", "layoff", "layoffs", "recall", "recalls", "recalled",
    "bearish", "default", "bankruptcy", "delisting", "fraud", "warning", "delay", "delays", "delayed",
    "halts", "suspended", "downside", "headwinds", "tariff", "tariffs", "sanctions",
]

COMPOUND_POS_EN = [
    "loss narrows", "narrower loss", "smaller loss", "eases concerns", "fears ease", "avoids bankruptcy",
]
COMPOUND_NEG_EN = [
    "growth slows", "slowing growth", "gains fade", "pared gains", "cuts dividend", "suspends dividend", "halts buyback",
]

NEGATORS_ZH = ("未能", "并未", "并非", "不再", "否认", "没有", "难以", "难言", "绝非", "不", "未", "无", "非", "没")
NEGATORS_EN = {
    "not", "no", "never", "without", "fail", "fails", "failed", "failing",
    "deny", "denies", "denied", "denying", "unlikely", "hardly", "barely",
    "neither", "nor", "isn't", "aren't", "wasn't", "weren't", "doesn't",
    "don't", "didn't", "won't", "can't", "cannot", "couldn't", "avoid", "avoids", "avoided",
}

# 停用词：泛词、行业通用词、地理词、媒体来源名，不当作中文个股命中
STOP_NAMES = {
    # 媒体/来源/平台名
    "东方财富", "同花顺", "新华网", "中国证券", "证券时报", "证券日报", "财联社", "华尔街见闻",
    "新浪财经", "网易财经", "腾讯财经", "第一财经", "每日经济", "界面新闻", "格隆汇", "智通财经",
    "富途", "雪球", "金十", "彭博", "路透", "澎湃", "人民网", "央视", "新华社", "中新网", "观察者",
    # 行业与高频泛词（含两字及多字）
    "机器人", "中国", "中华", "国家", "央行", "银行", "证券", "科技", "电子", "软件", "网络", "信息",
    "数据", "智能", "能源", "电力", "汽车", "医药", "医疗", "生物", "化工", "材料", "钢铁", "煤炭",
    "石油", "黄金", "有色", "金属", "地产", "房产", "建筑", "建材", "交通", "物流", "航空", "机场",
    "港口", "航运", "食品", "饮料", "消费", "零售", "贸易", "传媒", "文化", "旅游", "酒店", "教育",
    "农业", "环保", "通信", "通讯", "军工", "机械", "设备", "制造", "工业", "投资", "资本", "控股",
    "集团", "股份", "实业", "发展", "建设", "国际", "环球", "世界", "全球", "亚洲", "欧洲", "美国",
    "香港", "上海", "北京", "深圳", "广东", "浙江", "江苏", "山东", "四川", "湖北", "湖南", "福建",
    "安徽", "河南", "河北", "辽宁", "吉林", "陕西", "山西", "重庆", "天津", "南京", "杭州", "成都",
    "武汉", "苏州", "宁波", "厦门", "青岛", "大连", "海南", "西藏", "新疆", "青海", "宁夏", "甘肃",
    "云南", "贵州", "广西", "江西", "东北", "江南", "华东", "华南", "华北", "西南", "西北",
    "半导体", "新能源", "光伏", "锂电", "芯片", "算力", "人工智能", "大模型", "云计算", "大数据",
    "物联网", "区块链", "元宇宙", "消费电子", "创新药", "中药", "白酒", "啤酒", "乳业", "家电",
    "纺织", "服装", "家具", "造纸", "包装", "印刷", "塑料", "橡胶", "玻璃", "水泥", "保险", "信托",
    "期货", "基金", "租赁", "担保", "创投", "数字", "金融", "经济", "市场", "指数", "大盘", "个股",
    "股票", "股市", "龙头", "概念", "板块", "行业", "产业", "公司", "企业", "上市", "发行", "公告",
    "业绩", "财报", "研报", "快讯", "新闻", "热点", "焦点", "早盘", "午盘", "尾盘", "收盘", "开盘",
    "复盘", "涨停", "跌停", "主力", "资金", "北向", "南向", "外资", "机构", "游资", "散户", "新股",
    "次新", "题材", "高新", "创新", "未来", "时代", "联合", "东方", "南方", "北方", "西方", "中通",
    "联通", "移动", "电信", "健康", "生活", "服务", "管理", "咨询", "设计", "工程", "技术", "科学",
    "研究", "精密", "光学", "激光", "显示", "传感", "存储", "封装", "测试", "电池", "电机", "电控",
    "充电", "储能", "风电", "核电", "水电", "火电", "氢能", "燃气", "水务", "园林", "装饰", "物业",
    "商业", "百货", "超市", "电商", "游戏", "影视", "动漫", "广告", "出版", "院线", "体育", "免税",
    "白银", "铜业", "铝业", "稀土", "盐湖", "磷肥", "化肥", "农药", "染料", "涂料", "新材", "特钢",
    "重工", "机床", "仪器", "仪表", "自动化", "轨道", "铁路", "公路", "高速", "快递", "外卖", "出行",
    "租车", "养老", "体检", "眼科", "牙科", "医美", "疫苗", "器械", "诊断", "中心", "广场", "大厦",
    "财富", "平安", "招商", "中信", "民生", "华夏", "光大", "兴业", "工商", "邮储", "广发", "华泰",
    "国泰", "海通", "长城", "太平洋", "新华", "人寿", "太保", "人保", "阳光", "大众", "通用", "现代",
    "先锋", "远大", "宏大", "明星", "美丽", "幸福", "美好", "天地", "万物", "天山", "昆仑", "长江",
    "黄河", "泰山", "华山", "黄山", "桂林", "丽江", "三亚", "理想", "财富管理",
}

# 常见英文歧义词/缩写，禁止作为裸大写美股 Ticker 误触发（但 $AAPL / (AAPL) 等显式格式仍允许）
AMBIGUOUS_TICKERS = {
    "AI", "ON", "IT", "ALL", "NOW", "ARE", "SO", "OR", "BE", "GO", "LOW", "FAST", "CASH",
    "A", "I", "AM", "AN", "AS", "AT", "BY", "DO", "HE", "HI", "IF", "IN", "IS", "ME", "MY", "NO", "OF", "OK", "TO", "UP", "US", "WE",
    "ACT", "ADD", "AGE", "AGO", "AID", "AIM", "AIR", "AMP", "AND", "ANY", "APP", "ARC", "ART", "ASK", "ATE",
    "BAD", "BAG", "BAN", "BAR", "BAT", "BAY", "BED", "BET", "BIG", "BIT", "BOX", "BOY", "BUD", "BUG", "BUS", "BUY",
    "CAB", "CAN", "CAP", "CAR", "CAT", "CEO", "CFO", "COO", "CTO", "CIA", "CPI", "CPU", "CRY", "CUP", "CUT",
    "DAD", "DAY", "DEN", "DID", "DIE", "DIG", "DIM", "DIP", "DOC", "DOG", "DON", "DOT", "DOW", "DRY", "DUE",
    "EAR", "EAT", "ECO", "EEL", "EGG", "END", "ERA", "ERR", "ETF", "EUR", "EVE", "EYE",
    "FAN", "FAR", "FAT", "FAX", "FED", "FEE", "FEW", "FIG", "FIN", "FIR", "FIT", "FIX", "FLY", "FOE", "FOG", "FOR", "FOX", "FRY", "FUN",
    "GAP", "GAS", "GDP", "GEL", "GEM", "GEN", "GET", "GIG", "GMT", "GOD", "GOT", "GOV", "GPU", "GUM", "GUN", "GUT", "GUY", "GYM",
    "HAD", "HAM", "HAS", "HAT", "HAY", "HEN", "HER", "HEY", "HID", "HIM", "HIP", "HIS", "HIT", "HOP", "HOT", "HOW", "HUB", "HUG", "HUM", "HUT",
    "ICE", "ILL", "INC", "INK", "INN", "ION", "IPO", "IRA", "IRS", "ISO",
    "JAM", "JAR", "JAW", "JET", "JOB", "JOG", "JOY", "JUG",
    "KEY", "KID", "KIN", "KIT",
    "LAB", "LAD", "LAG", "LAP", "LAW", "LAX", "LAY", "LED", "LEG", "LET", "LID", "LIE", "LIP", "LIT", "LOG", "LOT",
    "MAD", "MAG", "MAN", "MAP", "MAR", "MAT", "MAX", "MAY", "MEN", "MET", "MID", "MIX", "MOB", "MOD", "MOM", "MOP", "MUD", "MUG",
    "NAB", "NAG", "NAP", "NET", "NEW", "NIL", "NIP", "NOD", "NOR", "NOT", "NUT", "NYC",
    "OAK", "OAR", "OAT", "ODD", "OFF", "OFT", "OHM", "OIL", "OLD", "ONE", "OPT", "ORB", "ORE", "OUR", "OUT", "OWE", "OWL", "OWN",
    "PAD", "PAL", "PAN", "PAR", "PAT", "PAW", "PAY", "PEA", "PEG", "PEN", "PEP", "PER", "PET", "PIE", "PIG", "PIN", "PIT", "POD", "POP", "POT", "POW", "PRO", "PRY", "PUB", "PUN", "PUP", "PUT",
    "RAD", "RAG", "RAM", "RAN", "RAP", "RAT", "RAW", "RAY", "RED", "REF", "REP", "REV", "RIB", "RID", "RIG", "RIM", "RIP", "ROB", "ROD", "ROE", "ROT", "ROW", "RUB", "RUG", "RUM", "RUN", "RUT",
    "SAD", "SAG", "SAP", "SAT", "SAW", "SAX", "SAY", "SEA", "SEC", "SEE", "SET", "SEW", "SHE", "SHY", "SIN", "SIP", "SIR", "SIT", "SIX", "SKI", "SKY", "SLY", "SOB", "SON", "SOP", "SOW", "SOY", "SPA", "SPY", "SUB", "SUE", "SUM", "SUN", "SUP",
    "TAB", "TAG", "TAN", "TAP", "TAR", "TAX", "TEA", "TEE", "TEN", "THE", "THY", "TIC", "TIE", "TIN", "TIP", "TOE", "TON", "TOO", "TOP", "TOW", "TOY", "TRY", "TUB", "TUG", "TWO",
    "UK", "UN", "EU", "CN", "HK", "JP", "USD", "USE",
    "VAN", "VAT", "VET", "VIA", "VOW",
    "WAG", "WAN", "WAR", "WAS", "WAX", "WAY", "WEB", "WED", "WEE", "WET", "WHO", "WHY", "WIG", "WIN", "WIT", "WOE", "WOK", "WON", "WOO", "WOW",
    "YAP", "YAW", "YEA", "YEN", "YES", "YET", "YOU", "YUM", "ZAP", "ZEN", "ZIG", "ZIP", "ZOO",
    "BEST", "BILL", "BLUE", "BOND", "BOOM", "BULL", "CALL", "CAMP", "CARD", "CARE", "CASE", "CENT", "CHIP", "CITY",
    "CLUB", "COAL", "CODE", "COLD", "COME", "COOL", "CORE", "CORN", "COST", "DATA", "DATE", "DEAD", "DEAL", "DEBT",
    "DEEP", "DOOR", "DOWN", "DROP", "DRUG", "EACH", "EARN", "EAST", "EASY", "EDGE", "EDIT", "ELSE", "EURO", "EVEN",
    "EVER", "EYES", "FACE", "FACT", "FAIR", "FALL", "FAME", "FARM", "FEAR", "FEED", "FEEL", "FILE", "FILL", "FILM",
    "FIND", "FINE", "FIRE", "FIRM", "FIVE", "FLAT", "FLOW", "FOOD", "FOOT", "FORM", "FOUR", "FREE", "FROM", "FUEL",
    "FULL", "FUND", "GAIN", "GAME", "GATE", "GAVE", "GEAR", "GIFT", "GIRL", "GIVE", "GLAD", "GOAL", "GOLD", "GONE",
    "GOOD", "GROW", "GULF", "HALF", "HALL", "HAND", "HARD", "HATE", "HAVE", "HEAD", "HEAR", "HEAT", "HELD", "HELP",
    "HERE", "HERO", "HIGH", "HILL", "HIRE", "HOLD", "HOLE", "HOME", "HOPE", "HOST", "HOUR", "HUGE", "HUNT", "HURT",
    "IDEA", "INFO", "INTO", "IRON", "ITEM", "JACK", "JOBS", "JOIN", "JUMP", "JUNE", "JULY", "JURY", "JUST", "KEEP",
    "KEPT", "KILL", "KIND", "KING", "KNEW", "KNOW", "LACK", "LADY", "LAID", "LAKE", "LAND", "LANE", "LAST", "LATE",
    "LEAD", "LEFT", "LESS", "LIFE", "LIFT", "LIKE", "LINE", "LINK", "LIST", "LIVE", "LOAD", "LOAN", "LOCK", "LONG",
    "LOOK", "LOSE", "LOSS", "LOST", "LOTS", "LOUD", "LOVE", "LUCK", "MADE", "MAIL", "MAIN", "MAKE", "MALE", "MALL",
    "MANY", "MARK", "MASS", "MATH", "MEAL", "MEAN", "MEAT", "MEET", "MENU", "MERE", "MILE", "MILK", "MILL", "MIND",
    "MINE", "MISS", "MODE", "MOOD", "MOON", "MORE", "MOST", "MOVE", "MUCH", "MUST", "NAME", "NAVY", "NEAR", "NECK",
    "NEED", "NEWS", "NEXT", "NICE", "NINE", "NONE", "NOON", "NORM", "NOSE", "NOTE", "OKAY", "ONCE", "ONLY", "ONTO",
    "OPEN", "ORAL", "OVER", "PACE", "PACK", "PAGE", "PAID", "PAIN", "PAIR", "PALE", "PALM", "PARK", "PART", "PASS",
    "PAST", "PATH", "PEAK", "PEAR", "PEER", "PICK", "PILE", "PINE", "PINK", "PIPE", "PLAN", "PLAY", "PLOT", "PLUG",
    "PLUS", "POEM", "POET", "POLL", "POND", "POOL", "POOR", "PORT", "POSE", "POST", "POUR", "PRAY", "PURE", "PUSH",
    "QUIT", "RACE", "RACK", "RAGE", "RAID", "RAIL", "RAIN", "RANK", "RARE", "RATE", "READ", "REAL", "REAR", "RELY",
    "RENT", "REST", "RICE", "RICH", "RIDE", "RING", "RISE", "RISK", "ROAD", "ROCK", "ROLE", "ROLL", "ROOF", "ROOM",
    "ROOT", "ROPE", "ROSE", "RULE", "RUSH", "SAFE", "SAID", "SAIL", "SAKE", "SALE", "SALT", "SAME", "SAND", "SAVE",
    "SCAN", "SEAL", "SEAT", "SEED", "SEEK", "SEEM", "SEEN", "SELF", "SELL", "SEND", "SENT", "SEPT", "SHIP", "SHOE",
    "SHOP", "SHOT", "SHOW", "SHUT", "SICK", "SIDE", "SIGN", "SILK", "SING", "SINK", "SITE", "SIZE", "SKIN", "SLIP",
    "SLOT", "SLOW", "SNAP", "SNOW", "SOAP", "SOAR", "SOFT", "SOIL", "SOLD", "SOLE", "SOME", "SONG", "SOON", "SORE",
    "SORT", "SOUL", "SOUP", "SOUR", "SPAN", "SPIN", "SPOT", "STAR", "STAY", "STEM", "STEP", "STOP", "SUCH", "SUIT",
    "SURE", "SWIM", "TAIL", "TAKE", "TALE", "TALK", "TALL", "TANK", "TAPE", "TASK", "TAXI", "TEAM", "TEAR", "TECH",
    "TEEN", "TELL", "TEND", "TENT", "TERM", "TEST", "TEXT", "THAN", "THAT", "THEM", "THEN", "THEY", "THIN", "THIS",
    "THUS", "TIDE", "TIED", "TIER", "TILE", "TILL", "TIME", "TINY", "TIRE", "TOLD", "TOLL", "TONE", "TOOK", "TOOL",
    "TOPS", "TORE", "TORN", "TOUR", "TOWN", "TRAP", "TRAY", "TREE", "TREK", "TRIM", "TRIO", "TRIP", "TRUE", "TUBE",
    "TUCK", "TUNE", "TURN", "TWIN", "TYPE", "UNIT", "UPON", "URGE", "USED", "USER", "VARY", "VAST", "VEIL", "VENT",
    "VERY", "VEST", "VETO", "VICE", "VIEW", "VINE", "VOID", "VOTE", "WAGE", "WAIT", "WAKE", "WALK", "WALL", "WANT",
    "WARD", "WARM", "WARN", "WASH", "WAVE", "WEAK", "WEAR", "WEEK", "WELL", "WENT", "WERE", "WEST", "WHAT", "WHEN",
    "WHOM", "WIDE", "WIFE", "WILD", "WILL", "WIND", "WINE", "WING", "WIRE", "WISE", "WISH", "WITH", "WOKE", "WOLF",
    "WOOD", "WOOL", "WORD", "WORE", "WORK", "WORM", "WORN", "WRAP", "YARD", "YEAH", "YEAR", "YELL", "YOUR", "ZERO",
    "ZINC", "ZONE", "ZOOM",
    "FIRST", "GREAT", "PRICE", "SHARE", "STOCK", "TRADE", "VALUE", "WORLD", "YIELD", "TODAY", "AFTER", "BEFORE",
    "UNDER", "ABOVE", "ABOUT", "OTHER", "THEIR", "THERE", "THESE", "THOSE", "WHICH", "WHILE", "WHERE", "COULD",
    "WOULD", "SHOULD", "MONEY", "POWER", "SMART", "CLOUD", "MEDIA", "GROUP", "TRUST", "PRIME", "ROYAL", "SUPER",
    "TOTAL", "ULTRA", "UNITY",
}

STOP_EN_NAMES = {
    "china", "global", "international", "financial", "capital", "energy", "digital", "american", "national",
    "united", "general", "standard", "first", "pacific", "atlantic", "western", "eastern", "northern", "southern",
    "holdings", "holding", "technologies", "technology", "systems", "solutions", "partners", "services", "ventures",
    "biotech", "pharma", "health", "medical", "motors", "power", "media", "music", "cloud", "smart", "alpha",
    "delta", "omega", "prime", "royal", "super", "total", "group", "trust", "market", "markets", "stock", "stocks",
    "shares", "equity", "world", "focus", "value", "growth", "future", "express", "direct", "select", "target",
    "block", "square", "united states", "federal", "reserve",
}

# 美股常见中英文别名映射（当该美股 symbol 在词典标的池中存在时自动挂载中文及常见英文简称）
US_CN_ALIASES = {
    "AAPL": ["苹果"],
    "NVDA": ["英伟达"],
    "MSFT": ["微软"],
    "TSLA": ["特斯拉"],
    "AMZN": ["亚马逊"],
    "GOOGL": ["谷歌", "Alphabet"],
    "GOOG": ["谷歌", "Alphabet"],
    "META": ["Meta", "脸书"],
    "AMD": ["超威半导体"],
    "INTC": ["英特尔"],
    "NFLX": ["奈飞"],
    "BABA": ["阿里巴巴", "阿里"],
    "PDD": ["拼多多"],
    "JD": ["京东"],
    "BIDU": ["百度"],
    "NIO": ["蔚来"],
    "XPEV": ["小鹏汽车", "小鹏"],
    "LI": ["理想汽车"],
    "TSM": ["台积电"],
    "ASML": ["阿斯麦"],
    "AVGO": ["博通"],
    "QCOM": ["高通"],
    "ORCL": ["甲骨文"],
    "CRM": ["赛富时"],
    "PLTR": ["Palantir"],
    "COIN": ["Coinbase"],
    "UBER": ["优步"],
    "DIS": ["迪士尼"],
    "COST": ["开市客", "好市多"],
    "WMT": ["沃尔玛"],
    "JPM": ["摩根大通"],
    "GS": ["高盛"],
    "BRK.B": ["伯克希尔"],
    "LLY": ["礼来"],
    "NVO": ["诺和诺德"],
    "MU": ["美光", "美光科技"],
    "SMCI": ["超微电脑"],
    "MSTR": ["微策略", "MicroStrategy"],
}

HK_CN_ALIASES = {
    "00700.HK": ["腾讯", "腾讯控股"],
    "03690.HK": ["美团"],
    "01810.HK": ["小米", "小米集团"],
    "09988.HK": ["阿里巴巴", "阿里"],
    "09618.HK": ["京东", "京东集团"],
    "09888.HK": ["百度", "百度集团"],
    "01211.HK": ["比亚迪", "比亚迪股份"],
    "00981.HK": ["中芯国际"],
    "09999.HK": ["网易"],
    "01024.HK": ["快手"],
    "02015.HK": ["理想汽车"],
    "09868.HK": ["小鹏汽车", "小鹏"],
    "600519.SH": ["贵州茅台", "茅台"],
    "300750.SZ": ["宁德时代"],
    "002594.SZ": ["比亚迪"],
}

FIN_CONTEXT_RE = re.compile(
    r"(?:"
    r"\b(?:stock|stocks|share|shares|earnings|revenue|eps|guidance|quarter|q[1-4]|rally|rallies|surge|surges|surged|"
    r"plunge|plunges|plunged|slump|tumble|drop|drops|jump|jumps|upgrade|upgrades|downgrade|downgrades|"
    r"target|analyst|analysts|buyback|repurchase|dividend|sec|ipo|nasdaq|nyse|nyse:|nasdaq:|market|markets|"
    r"wall\s+street|beat|beats|miss|misses|forecast|outlook|profit|profits|margin|rating|valuation|etf|fed|"
    r"bullish|bearish|investor|investors|trading|premarket|after-hours|lawsuit|layoff|layoffs|recall)\b"
    r"|股价|财报|营收|业绩|评级|目标价|上涨|大涨|暴涨|下跌|大跌|暴跌|美股|港股|A股|盘前|盘后|"
    r"涨超|跌超|回购|分红|季报|年报|指引|估值|市值|交易|收盘|开盘|利好|利空|增持|减持|做空|公告"
    r")",
    re.IGNORECASE,
)

EXPLICIT_TICKER_RE = re.compile(
    r"(?:\$([A-Z][A-Z0-9]{0,4}(?:\.[A-Z])?)(?![A-Za-z0-9])"
    r"|[\(（\[【](?:(?:NASDAQ|NYSE|AMEX|US)\s*[:：]\s*)?([A-Z]{1,5}(?:\.[A-Z])?)(?:\.(?:US|O|N))?[\)）\]】]"
    r"|(?:NASDAQ|NYSE|AMEX|US)\s*[:：]\s*([A-Z]{1,5}(?:\.[A-Z])?)(?![A-Za-z0-9]))"
)
EXPLICIT_CODE_RE = re.compile(
    r"(?<![A-Za-z0-9])("
    r"\d{4,5}\.HK"
    r"|\d{6}\.(?:SH|SZ)"
    r"|(?:HK|SH|SZ)\s*[:：]\s*\d{4,6}"
    r"|[\(（\[【]\s*\d{5,6}(?:\.(?:HK|SH|SZ))?\s*[\)）\]】]"
    r")(?![A-Za-z0-9])",
    re.IGNORECASE,
)
BARE_TICKER_RE = re.compile(r"(?<![A-Za-z0-9_.$])([A-Z]{2,5})(?![A-Za-z0-9_])")

_EN_SUFFIX_RE = re.compile(
    r"(?:,\s*|\s+)(?:inc\.?|incorporated|corp\.?|corporation|ltd\.?|limited|plc|co\.?|"
    r"company|holdings?|group|class\s+[a-z]|adr|ads|n\.v\.|s\.a\.|ag|se|l\.p\.|lp|llc)\b\.?",
    re.IGNORECASE,
)
_ZH_STRIP_SUFFIX_RE = re.compile(r"(?:股份有限公司|有限公司|控股|集团|汽车|科技|医药|股份|电子|国际|软件|能源|生物|实业|资本|重工|矿业|电器|通讯)$")
_TITLE_SOURCE_SUFFIX_RE = re.compile(
    r"(?:\s+[-－—|｜]\s*[^-－—|｜]{2,28}$|\s*[\(（\[【](?:财联社|东方财富|同花顺|新浪财经|华尔街见闻|证券时报|格隆汇|智通财经|路透|彭博|Reuters|Bloomberg|WSJ|CNBC)[\)）\]】]\s*$)"
)
_TITLE_PREFIX_TAG_RE = re.compile(r"^(?:【[^】]{1,12}】|\[[^\]]{1,12}\])+\s*")


def _has_cjk(s):
    return any("\u4e00" <= ch <= "\u9fff" for ch in s)


def clean_zh_aliases(raw_name):
    """提取中文全称及安全 >=2 字简称列表（兼容 A/B 股后缀如 万科A、京东方A）。"""
    if not raw_name:
        return []
    n = str(raw_name).strip()
    n = re.sub(r"[-－(（].*$", "", n).strip()
    n = re.sub(r"^\*?ST", "", n, flags=re.IGNORECASE).strip()
    n = re.sub(r"\s+", "", n)
    if not n or not _has_cjk(n):
        return []
    out = []
    if len(n) >= 2 and n not in STOP_NAMES:
        out.append(n)
    # 剥离 A 股尾部类别标识（如 万科A -> 万科，京东方A -> 京东方）
    no_ab = re.sub(r"[AB]$", "", n)
    if no_ab != n and len(no_ab) >= 2 and _has_cjk(no_ab) and no_ab not in STOP_NAMES and no_ab not in out:
        out.append(no_ab)
    short = _ZH_STRIP_SUFFIX_RE.sub("", no_ab).strip()
    if short and short != no_ab and len(short) >= 2 and _has_cjk(short) and short not in STOP_NAMES and short not in out:
        out.append(short)
    return out


def clean_en_company_name(raw_name):
    """提取长英文公司名（去除 Inc./Corp./Holdings 等法律后缀，要求 len >= 5 且非通用词）。"""
    if not raw_name:
        return None
    s = str(raw_name).strip()
    if not s or _has_cjk(s):
        return None
    s = re.sub(r"\.com\b", "", s, flags=re.IGNORECASE)
    # 迭代剥离尾部公司后缀（如 "Alphabet Inc. Class A"）
    prev = None
    while prev != s:
        prev = s
        s = _EN_SUFFIX_RE.sub("", s).strip(" ,.-&")
    s = re.sub(r"\s+", " ", s).strip()
    if len(s) < 5:
        return None
    low = s.lower()
    if low in STOP_EN_NAMES:
        return None
    # 纯字母/数字/空格/连字符构成，且至少含一个字母
    if not re.search(r"[A-Za-z]", s):
        return None
    return s


def _normalize_ticker(sym, mkt):
    """从 symbol 提取可用于文本匹配的标准美股 Ticker（如 AAPL / AAPL.US -> AAPL）。"""
    if not sym:
        return None
    s = str(sym).strip().upper()
    if s.endswith(".US"):
        s = s[:-3]
    if (mkt or "").upper() != "US":
        return None
    if re.fullmatch(r"[A-Z]{1,5}(?:\.[A-Z])?", s):
        return s
    return None


def _code_lookup_keys(raw_token):
    """把文本中的显式港/A股代码归一化为可匹配的 code_map 查找键列表。"""
    tok = re.sub(r"^[\(（\[【\s]+|[\)）\]】\s]+$", "", str(raw_token or "")).strip().upper()
    tok = re.sub(r"^(HK|SH|SZ)\s*[:：]\s*", lambda m: f"{m.group(1)}:", tok)
    keys = []
    if ":" in tok:
        exch, code = tok.split(":", 1)
        keys.append(f"{code}.{exch}")
        keys.append(code)
    else:
        keys.append(tok)
    if tok.endswith(".HK"):
        bare = tok[:-3]
        if len(bare) == 4:
            keys.append("0" + bare + ".HK")
        elif len(bare) == 5 and bare.startswith("0"):
            keys.append(bare[1:] + ".HK")
        keys.append(bare)
    elif "." in tok:
        keys.append(tok.split(".", 1)[0])
    elif len(tok) == 5:
        keys.append(tok + ".HK")
        if tok.startswith("0"):
            keys.append(tok[1:] + ".HK")
    elif len(tok) == 6:
        if tok.startswith(("5", "6", "9")):
            keys.append(tok + ".SH")
        else:
            keys.append(tok + ".SZ")
    return keys


class EntityMatcher:
    """三市场多模态实体词典与位置匹配器（支持 >=2 字中文、显式/独立英文 Ticker、港/A 显式代码、长英文公司名）。"""

    def __init__(self, zh_map=None, ticker_map=None, en_name_map=None, code_map=None):
        self.zh_map = zh_map or {}        # zh_alias -> (sym, mkt, display_name)
        self.ticker_map = ticker_map or {}  # UPPER_TICKER -> (sym, mkt, display_name)
        self.en_name_map = en_name_map or {}  # lower_en_name -> (sym, mkt, display_name)
        self.code_map = code_map or {}    # explicit HK/CN code -> (sym, mkt, display_name)
        self._zh_re = (
            re.compile("|".join(re.escape(k) for k in sorted(self.zh_map, key=len, reverse=True)))
            if self.zh_map
            else None
        )
        self._en_re = (
            re.compile(
                r"(?<![A-Za-z0-9])(?:" + "|".join(re.escape(k) for k in sorted(self.en_name_map, key=len, reverse=True)) + r")(?![A-Za-z0-9])",
                re.IGNORECASE,
            )
            if self.en_name_map
            else None
        )

    def __bool__(self):
        return bool(self.zh_map or self.ticker_map or self.en_name_map or self.code_map)

    def match_with_spans(self, text):
        """在文本中匹配所有实体，返回 {sym: {"info": (sym, mkt, name), "spans": [(start, end), ...]}}。"""
        hits = {}
        if not text:
            return hits

        def add_hit(info, span):
            sym = info[0]
            ent = hits.setdefault(sym, {"info": info, "spans": []})
            ent["spans"].append(span)

        # 1. 中文简称（>=2 字，已过滤 STOP_NAMES）
        if self._zh_re is not None:
            for m in self._zh_re.finditer(text):
                tok = m.group(0)
                if tok in STOP_NAMES:
                    continue
                info = self.zh_map.get(tok)
                if info:
                    add_hit(info, m.span())

        has_fin_ctx = bool(FIN_CONTEXT_RE.search(text))

        # 2. 显式美股 Ticker（$AAPL / (AAPL) / （AAPL） / NASDAQ:AAPL），高置信无需额外上下文词
        if self.ticker_map:
            for m in EXPLICIT_TICKER_RE.finditer(text):
                tok = m.group(1) or m.group(2) or m.group(3)
                if tok and tok in self.ticker_map:
                    add_hit(self.ticker_map[tok], m.span())

            # 3. 独立大写词边界美股 Ticker（需排除 AMBIGUOUS_TICKERS 且具备财经上下文）
            if has_fin_ctx:
                for m in BARE_TICKER_RE.finditer(text):
                    tok = m.group(1)
                    if tok in AMBIGUOUS_TICKERS:
                        continue
                    info = self.ticker_map.get(tok)
                    if info:
                        add_hit(info, m.span())

        # 2b. 显式港股/A股数字代码（00700.HK / HK:00700 / (600519.SH) / （300750））
        if self.code_map:
            for m in EXPLICIT_CODE_RE.finditer(text):
                for key in _code_lookup_keys(m.group(0)):
                    info = self.code_map.get(key)
                    if info:
                        add_hit(info, m.span())
                        break

        # 4. 长英文公司名（len >= 5 且非通用词，配合财经上下文词防日常英文误报）
        if self._en_re is not None and has_fin_ctx:
            for m in self._en_re.finditer(text):
                tok = m.group(0).lower()
                info = self.en_name_map.get(tok)
                if info:
                    add_hit(info, m.span())

        return hits


def build_entity_dict(c):
    """构建覆盖 US/HK/CN 三市场的实体词典。
    来源：market_heat_snapshot（最新快照）+ 可选 market_instrument + 可选 market_watchlist + 可选 market_symbol_alias + 美股/港A股内置中文映射。
    """
    zh_map = {}
    ticker_map = {}
    en_name_map = {}
    code_map = {}
    known_symbols = {}  # sym -> (sym, mkt, display_name)

    def register(sym, name, mkt):
        if not sym:
            return
        sym_s = str(sym).strip()
        mkt_s = str(mkt or "").strip().upper()
        name_s = (name or sym_s).strip()
        info = (sym_s, mkt_s, name_s)
        known_symbols.setdefault(sym_s, info)
        for alias in clean_zh_aliases(name_s):
            zh_map.setdefault(alias, info)
        tk = _normalize_ticker(sym_s, mkt_s)
        if tk:
            ticker_map.setdefault(tk, info)
        if mkt_s in ("HK", "CN") or sym_s.upper().endswith((".HK", ".SH", ".SZ")):
            for key in _code_lookup_keys(sym_s):
                code_map.setdefault(key, info)
        en = clean_en_company_name(name_s)
        if en:
            en_name_map.setdefault(en.lower(), info)

    # 1. 主来源：market_heat_snapshot 最新快照（按成交额降序使大盘活跃股在同名冲突时优先）
    snap_rows = q(
        c,
        """SELECT s.symbol, s.name, s.market FROM market_heat_snapshot s
           JOIN (SELECT market, MAX(snap_time) t FROM market_heat_snapshot GROUP BY market) m
             ON m.market=s.market AND m.t=s.snap_time
           ORDER BY s.turnover DESC""",
    )
    for sym, name, mkt in snap_rows:
        register(sym, name, mkt)

    # 2. 可选来源：market_instrument（若表存在则补充全市场标的）
    inst_cols = table_columns(c, "market_instrument")
    if {"symbol", "name", "market"}.issubset(inst_cols):
        where = ["1=1"]
        if "enabled" in inst_cols:
            where.append("enabled IN ('1', 1)")
        if "category" in inst_cols:
            where.append("(category IS NULL OR category NOT IN ('index', 'etf'))")
        try:
            inst_rows = q(c, f"SELECT symbol, name, market FROM market_instrument WHERE {' AND '.join(where)}")
            for sym, name, mkt in inst_rows:
                register(sym, name, mkt)
        except (pymysql.MySQLError, RuntimeError, ValueError):
            pass

    # 3. 可选来源：market_symbol_alias（若表存在则加载自定义别名）
    alias_cols = table_columns(c, "market_symbol_alias")
    if "symbol" in alias_cols and ("alias" in alias_cols or "alias_name" in alias_cols):
        a_col = "alias" if "alias" in alias_cols else "alias_name"
        has_mkt = "market" in alias_cols
        try:
            if has_mkt:
                a_rows = q(c, f"SELECT symbol, `{a_col}`, market FROM market_symbol_alias")
            else:
                a_rows = [(r[0], r[1], None) for r in q(c, f"SELECT symbol, `{a_col}` FROM market_symbol_alias")]
            for sym, alias, mkt in a_rows:
                sym_s = str(sym or "").strip()
                al_s = str(alias or "").strip()
                if not sym_s or not al_s:
                    continue
                info = known_symbols.get(sym_s) or (sym_s, str(mkt or "").upper(), al_s)
                if _has_cjk(al_s):
                    if len(al_s) >= 2 and al_s not in STOP_NAMES:
                        zh_map.setdefault(al_s, info)
                else:
                    en = clean_en_company_name(al_s)
                    if en:
                        en_name_map.setdefault(en.lower(), info)
        except (pymysql.MySQLError, RuntimeError, ValueError):
            pass

    # 4. 为已加载的美股补充内置常见中英文别名（如 AAPL -> 苹果，NVDA -> 英伟达）
    for tk, aliases in US_CN_ALIASES.items():
        info = ticker_map.get(tk) or known_symbols.get(tk)
        if not info:
            continue
        for al in aliases:
            if _has_cjk(al):
                if len(al) >= 2 and al not in STOP_NAMES:
                    zh_map.setdefault(al, info)
            elif len(al) >= 5 and al.lower() not in STOP_EN_NAMES:
                en_name_map.setdefault(al.lower(), info)

    # 5. 可选来源：market_watchlist（保障用户自选股始终进入实体词典）
    wl_cols = table_columns(c, "market_watchlist")
    if {"symbol", "market"}.issubset(wl_cols):
        name_expr = "COALESCE(name, '')" if "name" in wl_cols else "''"
        wl_where = ["enabled IN ('1', 1)"] if "enabled" in wl_cols else ["1=1"]
        try:
            for sym, name, mkt in q(c, f"SELECT symbol, {name_expr}, market FROM market_watchlist WHERE {' AND '.join(wl_where)}"):
                register(sym, name, mkt)
        except (pymysql.MySQLError, RuntimeError, ValueError):
            pass

    # 6. 为已加载的港股/A股核心标的补充常用中文简称（如 00700.HK -> 腾讯、600519.SH -> 茅台）
    for code, aliases in HK_CN_ALIASES.items():
        info = known_symbols.get(code)
        if not info:
            for key in _code_lookup_keys(code):
                info = code_map.get(key)
                if info:
                    break
        if not info:
            continue
        for al in aliases:
            if _has_cjk(al) and len(al) >= 2 and al not in STOP_NAMES:
                zh_map.setdefault(al, info)

    return EntityMatcher(zh_map=zh_map, ticker_map=ticker_map, en_name_map=en_name_map, code_map=code_map)


def name_dict(c):
    """向后兼容封装：返回中文别名映射字典（内部委托给 build_entity_dict）。"""
    return build_entity_dict(c).zh_map


# 编译情绪匹配正则（按词长降序，最长优先）
_COMP_POS_ZH_RE = re.compile("|".join(re.escape(w) for w in sorted(COMPOUND_POS_ZH, key=len, reverse=True)))
_COMP_NEG_ZH_RE = re.compile("|".join(re.escape(w) for w in sorted(COMPOUND_NEG_ZH, key=len, reverse=True)))
_POS_ZH_RE = re.compile("|".join(re.escape(w) for w in sorted(POS, key=len, reverse=True)))
_NEG_ZH_RE = re.compile("|".join(re.escape(w) for w in sorted(NEG, key=len, reverse=True)))

_COMP_POS_EN_RE = re.compile(
    r"\b(?:" + "|".join(re.escape(w) for w in sorted(COMPOUND_POS_EN, key=len, reverse=True)) + r")\b",
    re.IGNORECASE,
)
_COMP_NEG_EN_RE = re.compile(
    r"\b(?:" + "|".join(re.escape(w) for w in sorted(COMPOUND_NEG_EN, key=len, reverse=True)) + r")\b",
    re.IGNORECASE,
)
_POS_EN_RE = re.compile(
    r"\b(?:" + "|".join(re.escape(w) for w in sorted(POS_EN, key=len, reverse=True)) + r")\b",
    re.IGNORECASE,
)
_NEG_EN_RE = re.compile(
    r"\b(?:" + "|".join(re.escape(w) for w in sorted(NEG_EN, key=len, reverse=True)) + r")\b",
    re.IGNORECASE,
)
_ZH_CLAUSE_BREAK = re.compile(r"[，。；！？、,.;:!?\n]")
_EN_WORD_RE = re.compile(r"[A-Za-z']+")


_ZH_NON_NEG_ADVERBS = ("不断", "不仅", "不但", "不止", "不乏", "不俗", "不菲", "不减", "无疑", "无可挑剔", "不可阻挡")
_ZH_MITIGATORS_AFTER = ("收窄", "缓解", "趋缓", "改善", "企稳")


def _has_zh_negator_before(text, start, window=4):
    """检测中文情绪词前 1~4 字（不跨标点）是否存在否定词，排除“不断/不仅/不但”等非否定副词。"""
    prefix = text[max(0, start - window) : start]
    # 截断到最近标点之后，避免跨分句误反转
    parts = _ZH_CLAUSE_BREAK.split(prefix)
    clause = parts[-1] if parts else ""
    if not clause:
        return False
    for adv in _ZH_NON_NEG_ADVERBS:
        clause = clause.replace(adv, "")
    return any(neg in clause for neg in NEGATORS_ZH)


def _has_zh_mitigator_after(text, end, window=5):
    """检测中文负向情绪词后 1~5 字（不跨标点）是否跟有缓和词（如“亏损大幅收窄”、“跌幅有所收窄”）。"""
    suffix = text[end : min(len(text), end + window)]
    parts = _ZH_CLAUSE_BREAK.split(suffix)
    clause = parts[0] if parts else ""
    if not clause:
        return False
    return any(mit in clause for mit in _ZH_MITIGATORS_AFTER)


def _has_en_negator_before(text, start, max_words=4):
    """检测英文情绪词前 1~4 个词（不跨标点）是否存在否定词。"""
    prefix = text[max(0, start - 40) : start]
    parts = re.split(r"[,.;:!?\n]", prefix)
    clause = parts[-1] if parts else ""
    words = [w.lower() for w in _EN_WORD_RE.findall(clause)][-max_words:]
    return any(w in NEGATORS_EN for w in words)


def polarity(text):
    """计算中英文金融文本情感极性，范围 [-1.0, 1.0]。
    支持：复合情绪短语优先匹配 + 中英文情绪词典 + 前窗否定词极性反转。
    """
    if not text:
        return 0.0
    pos_score = 0.0
    neg_score = 0.0
    occupied = []

    def is_occupied(s, e):
        for os_, oe_ in occupied:
            if s < oe_ and e > os_:
                return True
        return False

    def mark(s, e):
        occupied.append((s, e))

    # 1. 中英文复合短语优先（如“亏损收窄”、“涨幅收窄”、“loss narrows”）
    for regex, sign in (
        (_COMP_POS_ZH_RE, 1.0),
        (_COMP_NEG_ZH_RE, -1.0),
        (_COMP_POS_EN_RE, 1.0),
        (_COMP_NEG_EN_RE, -1.0),
    ):
        for m in regex.finditer(text):
            s, e = m.span()
            if is_occupied(s, e):
                continue
            mark(s, e)
            if sign > 0:
                pos_score += 1.0
            else:
                neg_score += 1.0

    # 2. 中文单情绪词 + 前 1~4 字否定反转
    zh_matches = []
    for m in _POS_ZH_RE.finditer(text):
        zh_matches.append((m.start(), m.end(), 1.0))
    for m in _NEG_ZH_RE.finditer(text):
        zh_matches.append((m.start(), m.end(), -1.0))
    # 优先长词匹配（如“不及预期”优先于更短子词）
    zh_matches.sort(key=lambda x: (-(x[1] - x[0]), x[0]))
    for s, e, sign in zh_matches:
        if is_occupied(s, e):
            continue
        mark(s, e)
        if _has_zh_negator_before(text, s):
            sign = -sign
        elif sign < 0 and _has_zh_mitigator_after(text, e):
            sign = -sign
        if sign > 0:
            pos_score += 1.0
        else:
            neg_score += 1.0

    # 3. 英文情绪词 + 前 1~4 词否定反转
    en_matches = []
    for m in _POS_EN_RE.finditer(text):
        en_matches.append((m.start(), m.end(), 1.0))
    for m in _NEG_EN_RE.finditer(text):
        en_matches.append((m.start(), m.end(), -1.0))
    en_matches.sort(key=lambda x: (-(x[1] - x[0]), x[0]))
    for s, e, sign in en_matches:
        if is_occupied(s, e):
            continue
        mark(s, e)
        if _has_en_negator_before(text, s):
            sign = -sign
        if sign > 0:
            pos_score += 1.0
        else:
            neg_score += 1.0

    diff = pos_score - neg_score
    result = diff / (pos_score + neg_score + 1.5)
    clarification = re.search(
        r"澄清公告|传闻不属实|报道不属实|失实报道|否认|不构成重大影响|未收到[^。！？\n]*调查"
        r"|denies?\s+(?:a\s+|the\s+)?(?:rumou?r|report)|refutes|inaccurate\s+report|no\s+material\s+impact",
        text, re.I,
    )
    confirmed = re.search(r"行政处罚|立案告知书|罚款|被批捕|SEC\s+charges|indicted|guilty\s+plea", text, re.I)
    if confirmed and result < 0:
        return -min(1.0, abs(result) * 1.75)
    return result * 0.25 if result < 0 and clarification else result


def extract_entity_context(text, spans, window=ENTITY_WINDOW_CHARS):
    """提取实体在文本中出现位置附近 ±window 字局部窗口并合并重叠切片（英文不截断单词）。"""
    if not text or not spans:
        return ""
    n = len(text)
    intervals = []
    all_spans = sorted(spans)
    for s, e in spans:
        lo = max(0, s - window)
        hi = min(n, e + window)
        # Keep attribution inside the entity's sentence and away from neighboring tickers.
        for boundary in "。！？!?;；\n":
            left=text.rfind(boundary,0,s); right=text.find(boundary,e)
            if left>=0: lo=max(lo,left+1)
            if right>=0: hi=min(hi,right)
        before=[x[1] for x in all_spans if x[1] <= s]
        after=[x[0] for x in all_spans if x[0] >= e]
        if before: lo=max(lo,(max(before)+s)//2)
        if after: hi=min(hi,(e+min(after))//2)
        # 避免截断边界上的英文单词
        while lo > 0 and text[lo - 1].isascii() and text[lo - 1].isalnum():
            lo -= 1
        while hi < n and text[hi].isascii() and text[hi].isalnum():
            hi += 1
        intervals.append((lo, hi))
    intervals.sort()
    merged = [intervals[0]]
    for lo, hi in intervals[1:]:
        if lo <= merged[-1][1]:
            merged[-1] = (merged[-1][0], max(merged[-1][1], hi))
        else:
            merged.append((lo, hi))
    return " 。 ".join(text[lo:hi] for lo, hi in merged)


def entity_polarity(text, spans, total_entities=1, window=ENTITY_WINDOW_CHARS):
    """多标的防串台归因极性：优先使用实体 ±60 字局部窗口极性；
    若局部窗口中性且全文仅提及单一标的，才以衰减系数回退全文极性，多标的绝不串台。
    """
    local_ctx = extract_entity_context(text, spans, window=window)
    pol_local = polarity(local_ctx)
    if pol_local != 0.0:
        return pol_local
    if total_entities <= 1:
        return round(polarity(text) * 0.7, 4)
    return 0.0


_SRC_OFFICIAL_RE = re.compile(r"(?:^|[^a-z])(?:sec|hkex|cninfo|sse|szse|filing|announcement|official|earnings|ir)(?:$|[^a-z])")
_SRC_AUTH_RE = re.compile(r"(?:^|[^a-z])(?:reuters|bloomberg|wsj|ft|dowjones|wallstreetcn|caixin|cnbc|cls|longbridge)(?:$|[^a-z])|路透|彭博|华尔街见闻|财新|财联社")
_SRC_SOCIAL_RE = re.compile(r"(?:^|[^a-z])(?:x_monitor|twitter|x|weibo|xueqiu|reddit|stocktwits|forum|guba|social)(?:$|[^a-z])|微博|股吧|社区")
_SRC_WIRE_RE = re.compile(
    r"(?:^|[^a-z])(?:eastmoney|sina|ths|gelonghui|zhitong|futu|google_news|yahoo|marketwatch|seekingalpha|barrons|rss|jin10)(?:$|[^a-z])"
    r"|东方财富|新浪|同花顺|财联社|格隆汇|智通财经"
)


def source_weight(source, title=""):
    """来源可信度权重：官方公告/财报 > 权威通讯社/头部财经 > 普通快讯 > 社交转发。"""
    src = (source or "").strip().lower()
    ttl = title or ""
    # 官方公告/财报/监管披露
    if _SRC_OFFICIAL_RE.search(src):
        return 1.0
    if any(k in ttl for k in ("公告：", "业绩预告", "业绩快报", "年度报告", "季度报告", "SEC文件", "8-K", "10-K", "10-Q")):
        return 1.0
    # 权威国际/国内头部财经媒体
    if _SRC_AUTH_RE.search(src):
        return 0.80
    # 社交转发/社区讨论
    if _SRC_SOCIAL_RE.search(src):
        return 0.35
    # 常规专业财经快讯
    if _SRC_WIRE_RE.search(src):
        return 0.65
    return 0.65


def clean_title(title):
    """去掉来源后缀（如 ' - 东方财富'）和快讯前缀标签。"""
    t = (title or "").strip()
    t = _TITLE_SOURCE_SUFFIX_RE.sub("", t).strip()
    t = _TITLE_PREFIX_TAG_RE.sub("", t).strip()
    return t


def title_dedup_key(title):
    """标题标准化去重键：去除来源后缀、标点与空白后转小写，中文取前 28 字、英文取前 56 字符防一稿多发。"""
    t = clean_title(title).lower()
    norm = re.sub(r"[\W_]+", "", t, flags=re.UNICODE)
    if not norm:
        return ""
    limit = 28 if _has_cjk(norm) else 56
    return norm[:limit]


def _to_utc_naive(ts):
    if ts is None:
        return None
    if isinstance(ts, dt.datetime):
        if ts.tzinfo is not None:
            return ts.astimezone(TZ_UTC).replace(tzinfo=None)
        return ts
    try:
        parsed = dt.datetime.fromisoformat(str(ts))
        if parsed.tzinfo is not None:
            return parsed.astimezone(TZ_UTC).replace(tzinfo=None)
        return parsed
    except (ValueError, TypeError):
        return None


def match_news(c, hours, history_hours=0):
    """拉取近 hours 小时新闻，完成批内标题去重、三市场实体识别与局部窗口情感归因。
    返回 (matcher, hits)，每条 hit 为 ((sym, mkt, name), title, pol, event_time, src_w, dedup_key)。
    """
    matcher = build_entity_dict(c)
    if not matcher:
        return matcher, []

    news_cols = table_columns(c, "sentiment_news")
    schema_known = bool(news_cols)
    if not news_cols:
        # Preserve the pre-migration schema when SHOW COLUMNS is unavailable.
        news_cols = {"news_id", "source", "title", "content", "pub_time", "create_time", "skip_analysis"}
    time_cols = [col for col in ("effective_time", "pub_time", "create_time") if col in news_cols]
    time_expr = "COALESCE(" + ",".join(time_cols) + ")" if len(time_cols) > 1 else (time_cols[0] if time_cols else "NULL")
    filters = []
    if "skip_analysis" in news_cols: filters.append("COALESCE(skip_analysis,0)=0")
    if "quarantine_reason" in news_cols: filters.append("quarantine_reason IS NULL")
    # Optional history extends the reference set without changing the caller's
    # primary retrieval horizon or issuing another full entity-matching pass.
    history_hours = max(0, int(history_hours))
    filters.append(f"{time_expr} >= DATE_SUB(DATE_SUB(UTC_TIMESTAMP(), INTERVAL %s HOUR), INTERVAL {history_hours} HOUR)")
    news = q(c,
        "SELECT news_id, COALESCE(source,''), title, COALESCE(LEFT(content,600),''), "
        f"{time_expr} AS eff_time, create_time FROM sentiment_news WHERE {' AND '.join(filters)}", (hours,))

    # 批内标题标准化去重：同一新闻多源转载时保留来源权重最高（其次时间最早）的一条
    parsed_news = []
    for row in news:
        if len(row) >= 5:
            nid, src, title, content, eff_t = row[0], row[1], row[2], row[3], row[4]
        else:
            # 兼容旧 4 列测试 stub
            nid, title, content, eff_t = row[0], row[1], row[2], row[3]
            src = ""
        ts = _to_utc_naive(eff_t)
        if ts is None:
            continue
        sw = source_weight(src, title or "")
        if not schema_known:
            # Legacy fallback keeps old installations with inaccessible metadata stable.
            if _SRC_OFFICIAL_RE.search(src): sw = 1.4
            elif _SRC_AUTH_RE.search(src): sw = 1.3
            elif _SRC_SOCIAL_RE.search(src): sw = 0.55
            elif _SRC_WIRE_RE.search(src): sw = 1.0
            else: sw = 0.9
        dk = title_dedup_key(title or "") or f"id:{nid}"
        parsed_news.append((sw, ts, nid, src, title or "", content or "", dk))

    # 18h 窗内标题精确键与 64-bit Char-3gram SimHash 双重去重。
    parsed_news.sort(key=lambda x: (-x[0], x[1], x[2]))
    seen_keys = {}
    seen_hashes = []
    hits = []
    for sw, ts, nid, src, title, content, dk in parsed_news:
        text = f"{title} {content}"
        sig = char3gram_simhash(text)
        if dk in seen_keys and abs((ts - seen_keys[dk][0]).total_seconds()) <= 18 * 3600:
            continue
        if any(abs((ts - old_ts).total_seconds()) <= 18 * 3600 and hamming64(sig, old_sig) <= 3 for old_ts, old_sig in seen_hashes):
            continue
        seen_keys[dk] = (ts, dk)
        seen_hashes.append((ts, sig))

        ctitle = clean_title(title)
        full_text = f"{ctitle}\n{content}" if content else ctitle
        matched = matcher.match_with_spans(full_text)
        if not matched:
            continue
        total_ent = len(matched)
        for sym, ent in matched.items():
            pol = entity_polarity(full_text, ent["spans"], total_entities=total_ent)
            hits.append((ent["info"], title, pol, ts, sw, dk))
    return matcher, hits


def char3gram_simhash(text):
    """64-bit character trigram SimHash, stable for Chinese and English text."""
    value = re.sub(r"\s+", " ", str(text or "").lower()).strip()
    grams = [value[i:i+3] for i in range(max(1, len(value)-2))] if value else []
    if not grams: return 0
    votes = [0] * 64
    for gram in grams:
        digest = int.from_bytes(__import__("hashlib").blake2b(gram.encode("utf-8"), digest_size=8).digest(), "big")
        for bit in range(64): votes[bit] += 1 if digest & (1 << bit) else -1
    return sum((1 << bit) for bit, vote in enumerate(votes) if vote >= 0)


def hamming64(left, right):
    return (int(left) ^ int(right)).bit_count()


def _normalize_market(mkt):
    value = str(mkt or "").strip().upper()
    return {"NASDAQ": "US", "NYSE": "US", "AMEX": "US", "SH": "CN", "SZ": "CN", "SSE": "CN", "SZSE": "CN"}.get(value, value)


def _symbol_market_hint(sym):
    value = str(sym or "").strip().upper()
    if value.endswith(".HK"):
        return "HK"
    if value.endswith((".SH", ".SZ")):
        return "CN"
    if value.endswith(".US"):
        return "US"
    return ""


def _canonicalize_market_symbol(sym, mkt, matcher=None):
    """返回同市场规范证券键；市场缺失时只接受目录中唯一命中。"""
    raw = str(sym or "").strip().upper()
    market = _normalize_market(mkt)
    hint = _symbol_market_hint(raw)
    if not market:
        market = hint
    if not market and matcher:
        matches = {}
        raw_keys = {raw, raw.split(".", 1)[0]} | set(_code_lookup_keys(raw))
        for mapping in (getattr(matcher, "ticker_map", {}), getattr(matcher, "code_map", {})):
            for value in mapping.values():
                if not value: continue
                candidate = str(value[0]).strip().upper()
                equivalent = _canonicalize_market_symbol(raw, value[1]) == _canonicalize_market_symbol(candidate, value[1])
                if equivalent or raw in _code_lookup_keys(candidate) or candidate in raw_keys:
                    key = (_normalize_market(value[1]), candidate)
                    if key[0]: matches[key] = value
        if len(matches) == 1:
            return next(iter(matches))
        return None
    elif hint and hint != market:
        return None
    if not market:
        return None
    candidates = {}
    if matcher:
        maps = (getattr(matcher, "ticker_map", {}), getattr(matcher, "code_map", {}))
        keys = {raw, raw.split(".", 1)[0]}
        keys.update(_code_lookup_keys(raw))
        for mapping in maps:
            for key in keys:
                info = mapping.get(key)
                if info and _normalize_market(info[1]) == market:
                    candidates[(market, str(info[0]).strip().upper())] = info
        # Also allow a canonical directory code to match its equivalent spelling.
        for mapping in maps:
            for info in mapping.values():
                if not info or _normalize_market(info[1]) != market:
                    continue
                candidate = str(info[0]).strip().upper()
                if raw in _code_lookup_keys(candidate) or candidate in _code_lookup_keys(raw):
                    candidates[(market, candidate)] = info
        if len(candidates) > 1:
            return None
        if candidates:
            return next(iter(candidates))
    if market == "HK":
        bare = raw[:-3] if raw.endswith(".HK") else raw
        if bare.isdigit():
            return market, f"{int(bare):05d}.HK"
    if market == "CN":
        bare = raw
        if bare.endswith((".SH", ".SZ")):
            return market, bare
        if bare.isdigit() and len(bare) == 6:
            return market, bare + (".SH" if bare.startswith(("5", "6", "9")) else ".SZ")
    if market == "US" and raw.endswith(".US"):
        raw = raw[:-3]
    return market, raw


def _load_sentiment_event_weights(c):
    """读取按市场和事件类型配置的 ABSA 缩放；无配置时保守使用 0.70。"""
    default = {"default": 0.70, "markets": {}, "_implicit_default": True}
    try:
        cols = table_columns(c, "algo_feature_rollout_config")
        if not {"module", "config_json"}.issubset(cols):
            return default
        rows = q(c, "SELECT config_json FROM algo_feature_rollout_config WHERE module='sentiment_weights' LIMIT 1")
        if not rows or not rows[0][0]:
            return default
        cfg = json.loads(rows[0][0]) if isinstance(rows[0][0], str) else rows[0][0]
        if not isinstance(cfg, dict):
            return default
        return cfg
    except (pymysql.MySQLError, RuntimeError, ValueError, TypeError, KeyError):
        return default


def _sentiment_event_weight(config, market, event_type):
    config = config if isinstance(config, dict) else {}
    if isinstance(config.get("config"), dict):
        config = config["config"]
    mkt = _normalize_market(market)
    ev = str(event_type or "general").strip().lower()
    markets = config.get("markets", {})
    mcfg = markets.get(mkt, {}) if isinstance(markets, dict) else {}
    events = mcfg.get("event_types", mcfg) if isinstance(mcfg, dict) else {}
    value = events.get(ev, events.get("default", config.get("default", 0.70))) if isinstance(events, dict) else config.get("default", 0.70)
    try:
        return max(0.0, float(value))
    except (TypeError, ValueError):
        return 0.0


def _load_calibrated_event_params(c):
    """加载每个市场/事件类型最新的已校准权重与半衰期；旧库安全返回空映射。"""
    cols = table_columns(c, "sentiment_event_calibration")
    required = {"market", "event_type", "as_of", "calibrated", "recommended_weight", "recommended_half_life_hours"}
    if not required.issubset(cols):
        return {}
    try:
        rows = q(c, "SELECT market, event_type, recommended_weight, recommended_half_life_hours, as_of "
                   "FROM sentiment_event_calibration WHERE calibrated=1 ORDER BY as_of DESC")
    except (pymysql.MySQLError, RuntimeError):
        return {}
    out = {}
    for market, event_type, weight, half_life, _as_of in rows:
        key = (_normalize_market(market), str(event_type or "general").strip().lower())
        if key not in out:
            try:
                out[key] = (max(0.0, float(weight)), max(1.0, float(half_life)))
            except (TypeError, ValueError):
                continue
    return out


def _load_absa_impacts(c, now, matcher=None, event_weights=None):
    """按复合键聚合已撤销过滤、经证券目录核验的结构化 ABSA 情绪。"""
    cols = table_columns(c, "sentiment_entity_impact")
    if not cols:
        return {}
    revoked_filter = " AND COALESCE(revoked, 0) = 0" if "revoked" in cols else ""
    risk_expr = "COALESCE(i.high_risk,0)" if "high_risk" in cols else "0"
    cluster_cols = table_columns(c, "sentiment_event_cluster")
    status_expr = "COALESCE(ec.absa_status,'')" if "cluster_id" in cols and {"cluster_id", "absa_status"}.issubset(cluster_cols) else "''"
    source_count_expr = "COALESCE(ec.source_count,1)" if "cluster_id" in cols and {"cluster_id","source_count"}.issubset(cluster_cols) else "1"
    join = " LEFT JOIN sentiment_event_cluster ec ON ec.cluster_id=i.cluster_id" if status_expr != "''" or source_count_expr != "1" else ""
    cluster_id_expr = "i.cluster_id" if "cluster_id" in cols else "NULL"
    rows = q(c,
        "SELECT i.symbol, COALESCE(i.market,''), i.role, i.event_type, i.sentiment, "
        "COALESCE(i.surprise,0), COALESCE(i.novelty,0.7), COALESCE(i.horizon_hours,24), "
        f"COALESCE(i.summary,''), i.event_time, {status_expr}, {risk_expr}, {cluster_id_expr}, {source_count_expr} "
        "FROM sentiment_entity_impact i" + join +
        " WHERE i.event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 90 DAY)" + revoked_filter + " ORDER BY i.event_time DESC")
    if event_weights is None:
        event_weights = _load_sentiment_event_weights(c)
    calibrated = _load_calibrated_event_params(c)
    directory_keys = _canonicalize_directory_keys(matcher) if matcher else None
    acc = {}
    for row in rows:
        sym, mkt, role, ev_type, sent, surp, nov, h_hours, summary, ev_time = row[:10]
        if str(role or "").lower() != "direct":
            continue
        absa_status = row[10] if len(row) > 10 else ""
        high_risk = row[11] if len(row) > 11 else 0
        source_count = row[13] if len(row) > 13 else 1
        key = _canonicalize_market_symbol(sym, mkt, matcher)
        if not key or not key[1] or (directory_keys is not None and key not in directory_keys):
            continue
        ts = _to_utc_naive(ev_time)
        if ts is None:
            continue
        event_key = (_normalize_market(key[0]), str(ev_type or "general").strip().lower())
        params = calibrated.get(event_key)
        hh = params[1] if params else max(1.0, float(h_hours or 24.0))
        age = _effective_decay_hours(ts, now, key[0])
        if age > 3.0 * hh:
            continue
        # rollout 配置是人工控制，优先于自动校准；未显式配置时使用校准值。
        manual = _sentiment_event_weight(event_weights, key[0], ev_type)
        mkt_cfg = event_weights.get("markets", {}).get(key[0], {}) if isinstance(event_weights, dict) else {}
        events_cfg = mkt_cfg.get("event_types", mkt_cfg) if isinstance(mkt_cfg, dict) else {}
        root_cfg = event_weights.get("config", event_weights) if isinstance(event_weights, dict) else {}
        root_markets = root_cfg.get("markets", {}) if isinstance(root_cfg, dict) else {}
        root_mkt = root_markets.get(key[0], {}) if isinstance(root_markets, dict) else {}
        root_events = root_mkt.get("event_types", root_mkt) if isinstance(root_mkt, dict) else {}
        manual_present = isinstance(root_events, dict) and str(ev_type or "general").lower() in root_events
        manual_present = manual_present or (isinstance(root_events, dict) and "default" in root_events)
        manual_present = manual_present or (isinstance(root_cfg, dict) and "default" in root_cfg and not root_cfg.get("_implicit_default"))
        calibration = manual if manual_present else (params[0] if params else manual)
        if calibration <= 0:
            continue
        nov_val = 0.7 if nov is None else float(nov)
        corroboration = 1.0 + min(0.30, 0.10 * max(0, int(source_count or 1) - 1))
        w = (0.5 ** (age / hh)) * (0.5 + 0.5 * max(0.0, min(1.0, nov_val))) * (1.0 + 0.25 * abs(float(surp or 0.0))) * calibration * corroboration
        if w <= 0:
            continue
        is_done = str(absa_status or "").lower() == "done"
        a = acc.setdefault(key, {"s": 0.0, "w": 0.0, "c": 0, "done": 0, "surprise": 0.0, "novelty": 0.0, "feature_w": 0.0, "high_risk": 0, "dom_w": -1.0, "dom_ev": str(ev_type or "general"), "latest_t": ts, "latest_title": str(summary or ""), "latest_absa_score": 100.0 * float(sent or 0.0), "latest_novelty": nov_val, "latest_done": is_done})
        a["s"] += float(sent or 0.0) * w; a["w"] += w; a["c"] += 1
        if is_done: a["done"] += 1
        a["surprise"] += float(surp or 0.0) * w; a["novelty"] += nov_val * w; a["feature_w"] += w
        if high_risk and age <= 24.0: a["high_risk"] += 1
        if w > a["dom_w"]: a["dom_w"], a["dom_ev"] = w, str(ev_type or "general")
        if ts > a["latest_t"]:
            a["latest_t"], a["latest_title"] = ts, str(summary or a["latest_title"])
            a["latest_absa_score"], a["latest_novelty"] = 100.0 * float(sent or 0.0), nov_val
            a["latest_done"] = is_done
    return {key: {"market": key[0], "absa_score": round(max(-100.0, min(100.0, 100.0 * a["s"] / (a["w"] + 0.35))), 1), "latest_absa_score": a["latest_absa_score"], "latest_novelty": a["latest_novelty"], "latest_done": a["latest_done"], "event_count": a["c"], "recent_event": 0 <= (now-a["latest_t"]).total_seconds() <= 86400, "done_count": a["done"], "avg_surprise": a["surprise"] / a["feature_w"] if a["feature_w"] else 0.0, "avg_novelty": a["novelty"] / a["feature_w"] if a["feature_w"] else 0.0, "high_risk_count": a["high_risk"], "dominant_event": a["dom_ev"], "latest_title": a["latest_title"]} for key, a in acc.items() if a["w"] > 0}


def _canonicalize_directory_keys(matcher):
    keys = set()
    for mapping in (getattr(matcher, "ticker_map", {}), getattr(matcher, "code_map", {})):
        for info in mapping.values():
            if info:
                key = _canonicalize_market_symbol(info[0], info[1])
                if key: keys.add(key)
    return keys


def _resolve_score_key(sym, market, score_keys):
    key = _canonicalize_market_symbol(sym, market)
    if key in score_keys:
        return key
    if not _normalize_market(market):
        raw = str(sym or "").strip().upper()
        matches = [candidate for candidate in score_keys if raw in _code_lookup_keys(candidate[1]) or candidate[1] in _code_lookup_keys(raw)]
        if len(matches) == 1:
            return matches[0]
    return key


def _residual_return_corr(left, right, market, min_n=20):
    """OLS intercept/Beta removed on identical dates; at most 60 daily returns."""
    dates = sorted(set(left) & set(right) & set(market))[-60:]
    dates = [d for d in dates if all(math.isfinite(float(series[d]))
             for series in (left, right, market))]
    if len(dates) < min_n:
        return None
    m = [float(market[d]) for d in dates]
    mm = statistics.mean(m)
    centered = [v-mm for v in m]
    variance = sum(v*v for v in centered)
    if variance <= 1e-16:
        return None
    residuals = []
    for series in (left, right):
        values = [float(series[d]) for d in dates]
        mean = statistics.mean(values)
        beta = sum((v-mean)*x for v, x in zip(values, centered))/variance
        residuals.append([v-mean-beta*x for v, x in zip(values, centered)])
    x, y = residuals
    denominator = math.sqrt(sum(v*v for v in x)*sum(v*v for v in y))
    if denominator <= 1e-16:
        return None
    return max(-1.0, min(1.0, sum(a*b for a, b in zip(x, y))/denominator))


def _peer_resonance_edges(c, direct_scores):
    """Industry cap leader -> peers, conditional on novel recent ABSA.

    Use observable latest market caps to identify leaders and an actual market
    benchmark rather than an industry mean (which would remove peer signal).
    Missing schema/prices, stale caps or fewer than 20 paired days fail closed.
    """
    eligible = {k: v for k, v in direct_scores.items()
                if abs(float(v.get("latest_absa_score", 0))) >= 40
                and float(v.get("latest_novelty", 0)) >= 0.6
                and v.get("latest_done", False) and v.get("recent_event", False)}
    if not eligible:
        return []
    try:
        if not table_columns(c, "market_symbol_industry") or not {
                "market", "symbol", "trade_date", "market_cap"}.issubset(
                    table_columns(c, "market_heat_snapshot")):
            return []
        industries = {}
        for symbol, market, industry in q(c, "SELECT symbol,market,industry FROM market_symbol_industry"):
            key = _canonicalize_market_symbol(symbol, market)
            if key and str(industry or "").strip():
                industries[key] = (key[0], str(industry).strip())
        caps = {}
        rows = q(c, "SELECT h.symbol,h.market,h.market_cap FROM market_heat_snapshot h "
                 "JOIN (SELECT market,MAX(trade_date) day FROM market_heat_snapshot "
                 "WHERE trade_date >= DATE_SUB(CURDATE(), INTERVAL 7 DAY) GROUP BY market) latest "
                 "ON h.market=latest.market AND h.trade_date=latest.day WHERE h.market_cap>0")
        for symbol, market, cap in rows:
            key = _canonicalize_market_symbol(symbol, market)
            if key and cap and math.isfinite(float(cap)):
                caps[key] = float(cap)
        groups = {}
        for key, industry in industries.items():
            groups.setdefault(industry, set()).add(key)
        benchmarks = {"US": ("US", "SPY"), "HK": ("HK", "02800.HK"),
                      "CN": ("CN", "000300.SH")}
        sources = {}
        for key in eligible:
            peers = groups.get(industries.get(key), set())
            ranked = [p for p in peers if p in caps]
            if len(ranked) < 2 or key not in caps or key[0] not in benchmarks:
                continue
            if caps[key] == max(caps[p] for p in ranked):
                sources[key] = peers
        if not sources:
            return []
        keys = set(sources)
        for source, peers in sources.items():
            keys.update(peers)
            keys.add(benchmarks[source[0]])
        returns = _load_symbol_returns(c, keys, lookback_days=100)
        edges = []
        for source, peers in sources.items():
            for peer in sorted(peers):
                if peer == source:
                    continue
                corr = _residual_return_corr(returns.get(source, {}), returns.get(peer, {}),
                                             returns.get(benchmarks[source[0]], {}))
                if corr is not None and corr >= 0.45:
                    edges.append((source, peer, 0.25*corr))
        return edges
    except (pymysql.MySQLError, RuntimeError, ValueError, TypeError):
        return []


def _propagate_entity_graph(c, direct_scores):
    """基于轻量产业链/竞品知识图谱执行一跳到二跳情绪传导。"""
    if not direct_scores:
        return {}
    edges = q(
        c,
        "SELECT src_symbol, COALESCE(src_market,''), dst_symbol, COALESCE(dst_market,''), COALESCE(weight,0.35), COALESCE(relation_type,'supply_chain') "
        "FROM symbol_entity_graph WHERE enabled = '1'",
    ) if table_columns(c, "symbol_entity_graph") else []
    normalized = {}
    legacy_sources = {}
    for row in edges:
        src, sm, _dst, _dm, _weight = row[:5]
        key = _canonicalize_market_symbol(src, sm)
        if key:
            legacy_sources.setdefault(key[1], set()).add(key)
    for raw_key, info in direct_scores.items():
        if isinstance(raw_key, tuple) and len(raw_key) == 2:
            key = _canonicalize_market_symbol(raw_key[1], raw_key[0])
        else:
            key = _canonicalize_market_symbol(raw_key, info.get("market", ""))
            if not _normalize_market(info.get("market", "")):
                matches = legacy_sources.get(str(raw_key).strip().upper(), set())
                key = next(iter(matches)) if len(matches) == 1 else None
        if key:
            normalized[key] = info
    resonance = _peer_resonance_edges(c, normalized)
    prop = {}
    adjacency = {}
    indegree = {}
    for row in edges:
        src, sm, dst, dm, weight = row[:5]
        relation = str(row[5] if len(row) > 5 else "supply_chain").lower()
        src_key = _canonicalize_market_symbol(src, sm)
        dst_key = _canonicalize_market_symbol(dst, dm)
        if not src_key or not dst_key or src_key == dst_key:
            continue
        adjacency.setdefault(src_key, []).append((dst_key, float(weight or 0.0), relation))
        if src_key in normalized:
            indegree[dst_key] = indegree.get(dst_key, 0) + 1
    # Dynamic peers are one-hop only; existing paths and direct signals win.
    for src_key, dst_key, weight in set(resonance):
        reachable = {edge[0] for edge in adjacency.get(src_key, [])}
        reachable.update(edge[0] for mid, _, _ in adjacency.get(src_key, [])
                         for edge in adjacency.get(mid, []))
        if dst_key in normalized or dst_key in reachable or dst_key == src_key:
            continue
        entry = prop.setdefault(dst_key, {"market": dst_key[0], "val": 0.0})
        entry["val"] += float(normalized[src_key]["absa_score"]) * weight
    for src_key, info in normalized.items():
      for dst_key, weight, _relation in adjacency.get(src_key, []):
        contrib = float(info["absa_score"]) * weight / math.sqrt(max(1, indegree.get(dst_key, 1)))
        entry = prop.setdefault(dst_key, {"market": dst_key[0], "val": 0.0})
        entry["val"] += contrib
      # Bounded two-hop paths; prevent cycles and compound edge semantics.
      for mid_key, w1, rel1 in adjacency.get(src_key, []):
        for dst_key, w2, rel2 in adjacency.get(mid_key, []):
          if dst_key == src_key or dst_key == mid_key:
            continue
          pair = {rel1, rel2}
          if "dual_listing" in pair: factor = 1.0
          elif rel1 == rel2 == "supply_chain": factor = 1.0
          elif pair == {"supply_chain", "competitor"}: factor = -0.8
          elif rel1 == rel2 == "peer": factor = 0.6
          elif rel1 == rel2 == "competitor": factor = 0.0
          else: factor = 0.35
          if factor == 0.0: continue
          contribution = float(info["absa_score"]) * w1 * w2 * factor * 0.5 / math.sqrt(max(1, indegree.get(dst_key, 1)))
          entry = prop.setdefault(dst_key, {"market": dst_key[0], "val": 0.0})
          entry["val"] += contribution
    for _dst, entry in prop.items():
        entry["val"] = round(max(-40.0, min(40.0, entry["val"])), 1)
    return prop


def _compute_ts_zscores(c, today, current_scores):
    """计算标的相对自身近 90 日常态的时序 Z-Score。"""
    out = {}
    if not current_scores:
        return out
    try:
        rows = q(
            c,
            "SELECT symbol, score, COALESCE(market,'') FROM algo_symbol_sentiment "
            "WHERE as_of >= DATE_SUB(%s, INTERVAL 90 DAY) AND as_of < %s AND score IS NOT NULL "
            "ORDER BY symbol, as_of",
            (today, today),
        )
    except (pymysql.MySQLError, RuntimeError):
        # 老版单测/部署 stub 可能没有 market 列。
        try:
            rows = q(c, "SELECT symbol, score FROM algo_symbol_sentiment WHERE as_of >= DATE_SUB(%s, INTERVAL 90 DAY) AND as_of < %s AND score IS NOT NULL ORDER BY symbol, as_of", (today, today))
            rows = [tuple(row[:2]) for row in rows]
        except (pymysql.MySQLError, RuntimeError):
            return out
    hist = {}
    for row in rows:
        if len(row) >= 3: sym, sc, mkt = row[0], row[1], row[2]
        else: mkt, sym, sc = "", row[0], row[1]
        key = _resolve_score_key(sym, mkt, current_scores)
        if not key or sc is None: continue
        if key in current_scores: hist.setdefault(key, []).append(float(sc))
    for key, cur in current_scores.items():
        vals = hist.get(key, [])
        if len(vals) < 5:
            continue
        mu = statistics.mean(vals)
        sd = statistics.stdev(vals)
        if sd <= 1e-6:
            continue
        z = max(-5.0, min(5.0, (cur - mu) / sd))
        out[key] = round(z, 2)
    return out


def _compute_cs_ranks(c, sym_markets, current_scores):
    """按行业（样本不足 5 只时按市场）做横截面百分位标准化 [-1, 1]。"""
    out = {}
    if not current_scores:
        return out
    ind_map = {}
    if table_columns(c, "market_symbol_industry"):
        try:
            for sym, mkt, ind in q(c, "SELECT symbol, COALESCE(market,''), COALESCE(industry,'') FROM market_symbol_industry"):
                key = _canonicalize_market_symbol(sym, mkt)
                iu = str(ind or "").strip()
                if key and iu: ind_map[key] = iu
        except (pymysql.MySQLError, RuntimeError):
            pass
    by_ind = {}
    for key in current_scores:
        mkt, sym_u = key
        ind = ind_map.get(key, "")
        if ind:
            by_ind.setdefault((mkt, ind), []).append(key)
    groups = {}
    for key in current_scores:
        mkt, _sym = key
        ind = ind_map.get(key, "")
        if ind and len(by_ind.get((mkt, ind), [])) >= 5:
            groups.setdefault((mkt, ind), []).append(key)
        else:
            groups.setdefault((mkt, ""), []).append(key)
    for syms in groups.values():
        if len(syms) < 2:
            for sym_u in syms:
                out[sym_u] = 0.0
            continue
        ranks = _average_ranks([current_scores[s] for s in syms])
        n = len(syms)
        for sym_u, rk in zip(syms, ranks):
            out[sym_u] = round(2.0 * (rk - 1.0) / (n - 1.0) - 1.0, 3)
    return out


def _compute_sentiment_momentum(c, as_of, current_scores):
    """近 20 个交易日情绪分数的 EMA3-EMA10 与动量变化。"""
    if not current_scores: return {}
    history = {}
    try:
        rows = q(c, "SELECT symbol,score,COALESCE(market,'') FROM algo_symbol_sentiment WHERE as_of >= DATE_SUB(%s, INTERVAL 35 DAY) AND as_of < %s AND score IS NOT NULL ORDER BY as_of", (as_of, as_of))
    except (pymysql.MySQLError, RuntimeError):
        rows = []
    for sym, score, market in rows:
        key = _resolve_score_key(sym, market, current_scores)
        if key in current_scores: history.setdefault(key, []).append(float(score))
    out = {}
    def ema(values, span):
        alpha = 2.0 / (span + 1.0)
        result = values[0]
        for value in values[1:]: result = alpha * value + (1-alpha) * result
        return result
    for key, score in current_scores.items():
        vals = (history.get(key, []) + [float(score)])[-20:]
        if len(vals) < 3: continue
        mom = ema(vals, 3) - ema(vals, min(10, len(vals)))
        prev = vals[:-1]
        prev_mom = ema(prev, 3) - ema(prev, min(10, len(prev))) if len(prev) >= 3 else 0.0
        out[key] = (round(mom, 3), round(mom-prev_mom, 3))
    return out


def _compute_divergences(c, today, current_scores):
    """计算舆情方向与最近交易日涨跌幅的背离度：正值=强利好但放量滞涨/下跌（谨防利好兑现），负值=利空但企稳。"""
    out = {}
    syms = [key[1] if isinstance(key, tuple) else key for key in current_scores]
    price_cols = table_columns(c, "market_price_history_daily")
    if not syms or not price_cols:
        return out
    market_expr = "COALESCE(market,'')" if "market" in price_cols else "''"
    has_source = "source" in price_cols
    source_expr = ", source" if has_source else ""
    closes_map = {}
    for batch in _chunks(syms, 200):
        ph = ",".join(["%s"] * len(batch))
        try:
            rows = q(
                c,
                f"SELECT symbol, trade_date, close_price, {market_expr}{source_expr} FROM market_price_history_daily "
                f"WHERE trade_date >= DATE_SUB(%s, INTERVAL 10 DAY) AND trade_date <= %s "
                f"AND close_price > 0 AND symbol IN ({ph}) ORDER BY symbol, trade_date DESC",
                [str(today), str(today), *batch],
            )
        except (pymysql.MySQLError, RuntimeError):
            break
        for row in rows:
            if has_source and len(row) >= 5:
                sym, _td, cl, mkt, src = row[0], row[1], row[2], row[3], row[4]
            elif len(row) >= 4:
                sym, _td, cl, mkt, src = row[0], row[1], row[2], row[3], None
            else:
                mkt, sym, _td, cl, src = "", row[0], row[1], row[2], None
            key = _resolve_score_key(sym, mkt, current_scores)
            if not key:
                continue
            closes_map.setdefault(key, []).append((str(_td), float(cl), src))
    try:
        adj_min_td = (dt.date.fromisoformat(str(today)[:10]) - dt.timedelta(days=12)).isoformat()
    except ValueError:
        adj_min_td = str(today)
    adj = {}
    for market in {key[0] for key in current_scores}:
        keys = [key[1] for key in current_scores if key[0] == market]
        try:
            adj.update({(market, sym): vals for sym, vals in load_adj_factors_batch(c, market, keys, adj_min_td).items()})
        except (pymysql.MySQLError, RuntimeError):
            pass
    for key, cur_score in current_scores.items():
        daily = closes_map.get(key, [])
        if len(daily) < 2:
            continue
        daily.sort(key=lambda item: item[0])
        factors = adj.get(key)
        if factors:
            ratios = adj_ratios_to_latest(factors, [d for d, _, _ in daily], [s for _, _, s in daily])
            closes = [_safe_adj_price(price, ratio, factors) for (_day, price, _src), ratio in zip(daily, ratios)]
        else:
            closes = [price for _day, price, _src in daily]
        closes = [price for price in closes if math.isfinite(price) and price > 0]
        if len(closes) < 2:
            continue
        horizon = 3 if len(closes) >= 4 else 1
        chg_pct = 100.0 * (closes[-1] / closes[-1 - horizon] - 1.0)
        returns = [closes[i] / closes[i - 1] - 1.0 for i in range(1, len(closes)) if closes[i - 1] > 0]
        vol = statistics.pstdev(returns) if len(returns) >= 3 else 0.01
        vol = max(vol, 0.005)
        sent_z = max(-3.0, min(3.0, cur_score / 33.3))
        ret_z = max(-3.0, min(3.0, (chg_pct / 100.0) / vol))
        out[key] = round(sent_z - ret_z, 2)
    return out


def mine_entity_graph_candidates(c, lookback_days=90, min_cooccurrence=2):
    """从 ABSA 同簇实体关系挖掘待审核图谱边。"""
    impact_cols = table_columns(c, "sentiment_entity_impact")
    candidate_cols = table_columns(c, "symbol_entity_graph_candidate")
    required = {"cluster_id", "symbol", "market", "role", "event_time"}
    if not required.issubset(impact_cols) or not candidate_cols:
        return 0
    revoked_filter = " AND COALESCE(revoked,0)=0" if "revoked" in impact_cols else ""
    records = q(c, "SELECT cluster_id, COALESCE(market,''), symbol, role FROM sentiment_entity_impact "
                  f"WHERE event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL {max(1, int(lookback_days))} DAY){revoked_filter}")
    pairs = {}
    grouped = {}
    for cluster, market, symbol, role in records:
        grouped.setdefault(cluster, []).append((_normalize_market(market), str(symbol or "").strip().upper(), str(role or "").lower()))
    for entities in grouped.values():
        direct = [(m, s) for m, s, r in entities if r == "direct" and s]
        related = [(m, s, r) for m, s, r in entities if r in ("upstream", "downstream", "competitor") and s]
        for src_m, src_s in set(direct):
            for dst_m, dst_s, role in set(related):
                if (src_m, src_s) == (dst_m, dst_s): continue
                relation = "competitor" if role == "competitor" else "supply_chain"
                key = (src_m, src_s, dst_m, dst_s, relation)
                pairs[key] = pairs.get(key, 0) + 1
    pairs = {k: n for k, n in pairs.items() if n >= max(1, int(min_cooccurrence))}
    if not pairs: return 0
    returns = _load_symbol_returns(c, {x for k in pairs for x in ((k[0], k[1]), (k[2], k[3]))})
    saved = []
    for key, count in pairs.items():
        left=returns.get((key[0], key[1]), {})
        right=returns.get((key[2], key[3]), {})
        if key[0] != key[2]:
            if key[0] == "US": left={align_market_date(d,key[0],key[2]):v for d,v in left.items()}
            elif key[2] == "US": right={align_market_date(d,key[2],key[0]):v for d,v in right.items()}
        corr = _paired_return_corr(left, right)
        n=len(set(left)&set(right))
        tval=corr_t_stat(corr,n) if corr is not None else None
        significant=bool(n>=20 and tval is not None and abs(tval)>=t_critical_95(n-2))
        weight = (0.30 if significant and corr > 0.3 else 0.25) if key[4] == "supply_chain" else (-0.20 if significant and corr < -0.3 else -0.18)
        evidence = json.dumps({"lookback_days": int(lookback_days), "return_corr": corr, "paired_n":n,"two_tailed_significant":significant}, separators=(",", ":"))
        saved.append((*key, count, corr, weight, evidence))
    required_candidate = {"src_market", "src_symbol", "dst_market", "dst_symbol", "relation_type", "status"}
    if not required_candidate.issubset(candidate_cols): return 0
    insert_cols = ["src_market", "src_symbol", "dst_market", "dst_symbol", "relation_type"]
    values_cols = ["cooccurrence_count", "return_corr", "suggested_weight", "evidence_json", "status"]
    payload = []
    for row in saved:
        data = list(row[:5])
        for col, val in zip(values_cols[:4], row[5:]):
            if col in candidate_cols: data.append(val)
        if "status" in candidate_cols: data.append("pending")
        payload.append(tuple(data))
    insert_cols += [col for col in values_cols if col in candidate_cols]
    placeholders = ",".join(["%s"] * len(insert_cols))
    updates = [f"{col}=IF(status='pending',VALUES({col}),{col})" for col in insert_cols[5:] if col != "status"]
    updates.append("status=IF(status='pending','pending',status)")
    sql = f"INSERT INTO symbol_entity_graph_candidate ({','.join(insert_cols)}) VALUES ({placeholders}) ON DUPLICATE KEY UPDATE {','.join(updates)}"
    ex(c, sql, payload)
    return len(payload)


def _load_symbol_returns(c, keys, lookback_days=61):
    cols = table_columns(c, "market_price_history_daily")
    if not {"symbol", "trade_date", "close_price"}.issubset(cols): return {}
    has_source = "source" in cols
    source_expr = ",source" if has_source else ""
    out = {}
    by_market = {}
    for market, symbol in keys: by_market.setdefault(market, set()).add(symbol)
    for market, symbols in by_market.items():
        for batch in _chunks(sorted(symbols), 300):
            try:
                ph=','.join(['%s']*len(batch))
                rows=q(c,f"SELECT symbol,trade_date,close_price{source_expr} FROM market_price_history_daily WHERE COALESCE(market,'')=%s AND symbol IN ({ph}) AND trade_date >= DATE_SUB(CURDATE(), INTERVAL {int(lookback_days)} DAY) AND close_price>0 ORDER BY symbol,trade_date DESC",[market,*batch])
            except (pymysql.MySQLError, RuntimeError):
                rows=[]
            if rows and len(rows[0]) == 2:
                # legacy cursor stubs sometimes expose the old per-symbol row shape
                expanded = []
                for symbol in batch:
                    try: legacy=q(c,"SELECT trade_date,close_price FROM market_price_history_daily WHERE symbol=%s AND COALESCE(market,'')=%s AND close_price>0 ORDER BY trade_date DESC LIMIT 61",(symbol,market))
                    except (pymysql.MySQLError,RuntimeError): legacy=[]
                    expanded.extend((symbol,*r) for r in legacy)
                rows = expanded
            grouped={s:[] for s in batch}
            for row in rows:
                if len(row)>=3 and str(row[0]).upper() in grouped:
                    day,price=row[1],row[2]
                    src = row[3] if (has_source and len(row) >= 4) else None
                    if price and float(price)>0:
                        grouped[str(row[0]).upper()].append((str(day),float(price),src))
            adj=load_adj_factors_batch(c,market,batch,(NOW().date()-dt.timedelta(days=lookback_days+2)).isoformat())
            for symbol,closes in grouped.items():
                closes.sort(key=lambda item: item[0])
                factors=adj.get(symbol)
                if factors:
                    ratios=adj_ratios_to_latest(factors,[d for d,_,_ in closes],[s for _,_,s in closes])
                    adj_closes=[(day,_safe_adj_price(price,ratio,factors)) for (day,price,_src),ratio in zip(closes,ratios)]
                else:
                    adj_closes=[(day,price) for day,price,_src in closes]
                out[(market,symbol)]={
                    adj_closes[i][0]: adj_closes[i][1] / adj_closes[i-1][1] - 1.0
                    for i in range(1, len(adj_closes))
                    if adj_closes[i-1][1] > 0 and adj_closes[i][1] > 0
                }
    return out


def _paired_return_corr(left, right):
    dates = sorted(set(left) & set(right))
    if len(dates) < 3: return None
    xs, ys = [left[d] for d in dates], [right[d] for d in dates]
    mx, my = statistics.mean(xs), statistics.mean(ys)
    dx, dy = [x-mx for x in xs], [y-my for y in ys]
    denom = math.sqrt(sum(x*x for x in dx) * sum(y*y for y in dy))
    return round(sum(x*y for x, y in zip(dx, dy)) / denom, 4) if denom else None


def sync_approved_graph_candidates(c):
    """只将人工批准边幂等同步至正式图谱。"""
    cols = table_columns(c, "symbol_entity_graph_candidate")
    graph_cols = table_columns(c, "symbol_entity_graph")
    required = {"src_market", "src_symbol", "dst_market", "dst_symbol", "relation_type", "status"}
    if not required.issubset(cols) or not required - {"status"} <= graph_cols: return 0
    weight_col = "suggested_weight" if "suggested_weight" in cols else None
    weight_expr = f"COALESCE({weight_col},0.25)" if weight_col else "0.25"
    rows = q(c, f"SELECT src_symbol,src_market,dst_symbol,dst_market,relation_type,{weight_expr} FROM symbol_entity_graph_candidate WHERE status='approved'")
    if not rows: return 0
    graph_required = ["src_symbol", "src_market", "dst_symbol", "dst_market", "relation_type", "weight"]
    names = graph_required[:]
    vals = ["%s"] * 6
    args = []
    for row in rows: args.append(tuple(row))
    if "source" in graph_cols: names.append("source"); vals.append("'mined_approved'")
    if "note" in graph_cols: names.append("note"); vals.append("'approved mined candidate'")
    updates = ["weight=VALUES(weight)", "enabled='1'"]
    if "source" in graph_cols: updates.append("source='mined_approved'")
    ex(c, f"INSERT INTO symbol_entity_graph ({','.join(names)}) VALUES ({','.join(vals)}) ON DUPLICATE KEY UPDATE {','.join(updates)}", args)
    return len(args)


def _effective_decay_hours(eff_t, now, market=None):
    """按市场当地日期积分，周末每小时仅按 0.25 小时衰减。输入无时区时视为 UTC。"""
    start, end = _to_utc_naive(eff_t), _to_utc_naive(now)
    if start is None or end is None or end <= start:
        return 0.0
    zone = MARKET_SESSION.get(str(market or "").upper(), (TZ_UTC, 0, 0))[0]
    cursor = start.replace(tzinfo=TZ_UTC)
    end = end.replace(tzinfo=TZ_UTC)
    hours = 0.0
    while cursor < end:
        local = cursor.astimezone(zone)
        next_midnight = dt.datetime.combine(local.date() + dt.timedelta(days=1), dt.time(), zone).astimezone(TZ_UTC)
        stop = min(end, cursor + dt.timedelta(hours=1), next_midnight)
        hours += (stop - cursor).total_seconds() / 3600.0 * (0.25 if local.weekday() >= 5 else 1.0)
        cursor = stop
    return hours


def symsent(c):
    matcher, hits = match_news(c, 72)
    now = NOW()
    directory_keys = _canonicalize_directory_keys(matcher)
    acc = {}
    for (sym, mkt, name), title, pol, eff_t, sw, _ in hits:
        key = _canonicalize_market_symbol(sym, mkt, matcher)
        if not key or key not in directory_keys or not key[0]:
            continue
        age = _effective_decay_hours(eff_t, now, key[0])
        w = math.exp(-age / 24.0) * sw
        a = acc.setdefault(key, {"m": key[0], "n": name, "s": 0.0, "w": 0.0, "c": 0, "mentions": 0, "pols": [], "t": (eff_t, title)})
        # Q-10: 直接使用有上界的原始单调极性 pol，消除 1 - 2*|pol| 伪反演导致的过饱和失真
        signal = max(-1.0, min(1.0, float(pol))) if pol else 0.0
        a["s"] += signal * w
        a["w"] += w * (0.35 if abs(pol) < 1e-12 else 1.0)
        a["mentions"] += 1
        if abs(pol) >= 1e-12:
            a["c"] += 1
            a["pols"].append((signal, w))
        if eff_t > a["t"][0]:
            a["t"] = (eff_t, title)

    lex_scores = {}
    for s, a in acc.items():
        # 贝叶斯收缩：防止单条标题党新闻直接打满 ±100 分
        raw_score = 100.0 * a["s"] / (a["w"] + BAYES_PRIOR_K) if a["w"] > 0 else 0.0
        lex_scores[s] = round(max(-100.0, min(100.0, raw_score)), 1)

    absa_map = _load_absa_impacts(c, now, matcher=matcher, event_weights=_load_sentiment_event_weights(c))
    prop_map = {key: value for key, value in _propagate_entity_graph(c, absa_map).items() if key in directory_keys}

    all_syms = sorted(set(acc.keys()) | set(absa_map.keys()) | set(prop_map.keys()))
    sym_meta = {}
    for s in all_syms:
        if s in acc:
            sym_meta[s] = (acc[s]["m"], acc[s]["n"], acc[s]["c"], acc[s]["t"][1])
            continue
        info = None
        if matcher:
            for mapping in (matcher.ticker_map, matcher.code_map):
                info = next((v for v in mapping.values() if v and _canonicalize_market_symbol(v[0], v[1]) == s), None)
                if info: break
        mkt = s[0]
        name = (info[2] if info else "") or s[1]
        ttl = (absa_map[s]["latest_title"] if s in absa_map else "") or f"图谱二跳传导关联情绪 ({s})"
        cnt = absa_map[s]["event_count"] if s in absa_map else 0
        sym_meta[s] = (mkt, name, cnt, ttl)

    final_scores = {}
    sym_markets = {}
    news_events = {}
    news_cols = table_columns(c, "algo_news_event")
    news_time_col = "update_time" if "update_time" in news_cols else ("day" if "day" in news_cols else None)
    if {"symbol", "market"}.issubset(news_cols) and news_time_col and ("burst_z" in news_cols or "direction" in news_cols or "disagreement" in news_cols):
        try:
            fields = ["symbol", "market", news_time_col] + [x for x in ("burst_z", "direction", "disagreement") if x in news_cols]
            window = f"{news_time_col} >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)" if news_time_col == "update_time" else f"{news_time_col} >= UTC_DATE()"
            for row in q(c, f"SELECT {','.join(fields)} FROM algo_news_event WHERE {window}"):
                item = dict(zip(fields, row))
                key = _canonicalize_market_symbol(item["symbol"], item["market"])
                if key:
                    news_events.setdefault(key, []).append(item)
        except (pymysql.MySQLError, RuntimeError):
            news_events = {}
    for s in all_syms:
        lex_sc = lex_scores.get(s)
        absa_info = absa_map.get(s)
        absa_sc = absa_info["absa_score"] if absa_info else None
        prop_sc = prop_map[s]["val"] if s in prop_map else 0.0
        if absa_sc is not None and lex_sc is not None:
            if absa_info.get("high_risk_count", 0) > 0:
                base = absa_sc
            elif absa_info.get("done_count", 0) > 0 and abs(absa_info.get("avg_surprise", 0.0)) >= 1.0:
                base = 0.95 * absa_sc + 0.05 * lex_sc
            elif absa_info.get("done_count", 0) > 0:
                base = 0.88 * absa_sc + 0.12 * lex_sc
            else:
                base = 0.70 * absa_sc + 0.30 * lex_sc
        elif absa_sc is not None:
            base = absa_sc
        elif lex_sc is not None:
            base = lex_sc
        else:
            base = 0.0
        signals = news_events.get(s, [])
        final_scores[s], news_disagreement = adjust_sentiment_for_news(base + prop_sc, signals)
        if signals:
            sym_meta[s] = (sym_meta[s][0], sym_meta[s][1], sym_meta[s][2], sym_meta[s][3], news_disagreement)
        else:
            sym_meta[s] = (*sym_meta[s], 0.0)
        sym_markets[s] = s[0]

    today_by_market = {m: now.replace(tzinfo=TZ_UTC).astimezone(MARKET_SESSION[m][0]).date() for m in MARKET_SESSION}
    ass_cols = table_columns(c, "algo_symbol_sentiment")
    has_ext = {"ts_zscore", "cs_rank", "divergence", "absa_score", "event_count", "dominant_event", "propagated_score"}.issubset(ass_cols)
    has_absa_features = {"absa_surprise", "absa_novelty", "absa_done_count", "high_risk_count"}.issubset(ass_cols)

    ts_zscores = _compute_ts_zscores(c, min(today_by_market.values()), final_scores) if has_ext else {}
    cs_ranks = _compute_cs_ranks(c, sym_markets, final_scores) if has_ext else {}
    divergences = _compute_divergences(c, min(today_by_market.values()), final_scores) if has_ext else {}
    momentum = _compute_sentiment_momentum(c, min(today_by_market.values()), final_scores)

    rows = []
    for s in all_syms:
        mkt, name, cnt, ttl = sym_meta[s][:4]
        as_of = today_by_market.get(mkt, today_by_market["CN"])
        sc = final_scores[s]
        if has_ext:
            absa_info = absa_map.get(s)
            absa_sc = absa_info["absa_score"] if absa_info else None
            ev_cnt = absa_info["event_count"] if absa_info else 0
            dom_ev = absa_info["dominant_event"][:32] if absa_info else None
            prop_sc = prop_map[s]["val"] if s in prop_map else 0.0
            rows.append((
                s[1], mkt, as_of, name, sc, cnt, (ttl or "")[:500], now,
                ts_zscores.get(s), cs_ranks.get(s), divergences.get(s),
                absa_sc, ev_cnt, dom_ev, prop_sc,
            ))
            if has_absa_features:
                absa_info = absa_info or {}
                rows[-1] += (absa_info.get("avg_surprise", 0.0), absa_info.get("avg_novelty", 0.0), absa_info.get("done_count", 0), absa_info.get("high_risk_count", 0))
        else:
            rows.append((s[1], mkt, as_of, name, sc, cnt, (ttl or "")[:500], now))

    feature_cols = {"sent_mom", "sent_acc", "disagreement", "total_mentions"}
    present_features = feature_cols & ass_cols
    if present_features:
        # optional extension writer: add only columns present in this database schema
        names = ["symbol", "market", "as_of", "name", "score", "news_count", "last_title", "update_time"]
        ext_names = ["ts_zscore", "cs_rank", "divergence", "absa_score", "event_count", "dominant_event", "propagated_score"] if has_ext else []
        absa_names = ["absa_surprise", "absa_novelty", "absa_done_count", "high_risk_count"] if has_absa_features else []
        names.extend(ext_names + absa_names)
        for col in sorted(present_features): names.append(col)
        payload = []
        for row, s in zip(rows, all_syms):
            vals = list(row[:8])
            vals.extend(row[8:15] if has_ext else [])
            vals.extend(row[15:19] if has_absa_features else [])
            a = acc.get(s, {})
            pols = a.get("pols", [])
            weighted = [(p, w) for p, w in pols if w > 0]
            mean = sum(p*w for p,w in weighted) / sum(w for _,w in weighted) if weighted else 0.0
            variance = sum(w*(p-mean)**2 for p,w in weighted) / sum(w for _,w in weighted) if weighted else 0.0
            mom, accn = momentum.get(s, (None, None))
            feats = {"sent_mom": mom, "sent_acc": accn, "disagreement": max(math.sqrt(max(0.0, variance)), sym_meta[s][4] if len(sym_meta[s]) > 4 else 0.0), "total_mentions": a.get("mentions", 0)}
            vals.extend(feats[col] for col in sorted(present_features))
            payload.append(tuple(vals))
        ex(c, f"REPLACE INTO algo_symbol_sentiment ({','.join(names)}) VALUES ({','.join(['%s']*len(names))})", payload)
    elif has_ext:
        if has_absa_features:
            ex(
                c,
                "REPLACE INTO algo_symbol_sentiment "
                "(symbol,market,as_of,name,score,news_count,last_title,update_time,"
                "ts_zscore,cs_rank,divergence,absa_score,event_count,dominant_event,propagated_score,"
                "absa_surprise,absa_novelty,absa_done_count,high_risk_count) "
                "VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)",
                rows,
            )
        else:
            ex(
                c,
                "REPLACE INTO algo_symbol_sentiment "
                "(symbol,market,as_of,name,score,news_count,last_title,update_time,"
                "ts_zscore,cs_rank,divergence,absa_score,event_count,dominant_event,propagated_score) "
                "VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)",
                rows,
            )
    else:
        ex(
            c,
            "REPLACE INTO algo_symbol_sentiment (symbol,market,as_of,name,score,news_count,last_title,update_time) "
            "VALUES (%s,%s,%s,%s,%s,%s,%s,%s)",
            rows,
        )
    # 保留 210 天，覆盖 learner.go 120 交易日（≈180 自然日）
    # E6c: 保留天数强制转为整数后再拼接（常量，不接受外部输入）
    q(c, f"DELETE FROM algo_symbol_sentiment WHERE as_of < DATE_SUB(CURDATE(), INTERVAL {int(SENTIMENT_RETENTION_DAYS)} DAY)")
    return f"symsent symbols={len(rows)} mentions={len(hits)}"


def poisson_burst(count, baseline):
    """Poisson/NB-style dispersion-aware burst Z and qualitative direction."""
    k, mu = max(0.0, float(count)), max(0.0, float(baseline))
    variance = mu + 0.75 * mu * mu  # over-dispersed negative-binomial approximation
    z = (k - mu) / math.sqrt(max(variance, 0.25))
    return z


def classify_event_burst(count, baseline, net_polarity=0.0, disagreement=0.0):
    z = poisson_burst(count, baseline)
    direction = ("多空激辩" if disagreement >= 0.45 else
                 "利好爆发" if net_polarity > 0.15 else
                 "黑天鹅" if net_polarity < -0.15 else "多空激辩")
    return {"burst_z": round(z, 3), "direction": direction, "disagreement": max(0.0, min(1.0, float(disagreement)))}


def align_market_date(day, source_market, target_market):
    """Align daily observations by physical market time across US and Asia sessions."""
    d=dt.date.fromisoformat(str(day)[:10])
    src,dst=_normalize_market(source_market),_normalize_market(target_market)
    if src=="US" and dst in ("CN","HK"):
        d += dt.timedelta(days=1)
        while d.weekday()>=5: d += dt.timedelta(days=1)
    return d.isoformat()


def _sliding_event_stats(records, now, market):
    """24h current interval; 14 preceding full windows of the same local day type.

    Two pooled pseudo-windows and a half-event Gamma prior shrink sparse means.
    Current bounds are inclusive; history excludes the shared current boundary.
    """
    now = _to_utc_naive(now)
    zone = MARKET_SESSION.get(market, (TZ_UTC, 0, 0))[0]
    weekend = now.replace(tzinfo=TZ_UTC).astimezone(zone).weekday() >= 5
    current, history = [], [[] for _ in range(14)]
    clean = [(_to_utc_naive(r[0]), *r[1:]) for r in records]
    seen = set()
    for stamp, title, pol, key in sorted(
            (r for r in clean if r[0] is not None), key=lambda r: r[0], reverse=True):
        if stamp > now or stamp < now-dt.timedelta(days=15) or key in seen:
            continue
        seen.add(key)
        age = (now-stamp).total_seconds()/86400.0
        if age <= 1:
            current.append((stamp, title, pol))
        else:
            index = math.ceil(age)-2
            if 0 <= index < 14:
                history[index].append(pol)
    counts = [len(x) for x in history]
    matched = [counts[i] for i in range(14)
               if ((now-dt.timedelta(days=i+1)).replace(tzinfo=TZ_UTC)
                   .astimezone(zone).weekday() >= 5) == weekend]
    baseline = (sum(matched)+2.0*statistics.mean(counts)+0.5)/(len(matched)+2.0)
    ps = [r[2] for r in current]
    burst = classify_event_burst(len(current), baseline,
                                statistics.mean(ps) if ps else 0.0,
                                statistics.pstdev(ps) if len(ps)>1 else 0.0)
    return dict(burst, count=len(current), baseline=baseline,
                sample_title=current[0][1] if current else '', baseline_counts=matched)


def event(c):
    matcher, hits = match_news(c, 24*10, history_hours=24*5)
    now = _to_utc_naive(NOW())
    directory_keys = _canonicalize_directory_keys(matcher)
    grouped, names = {}, {}
    for (sym, mkt, name), title, pol, eff_t, sw, dk in hits:
        key = _canonicalize_market_symbol(sym, mkt, matcher)
        stamp = _to_utc_naive(eff_t)
        if not key or key not in directory_keys or stamp is None:
            continue
        grouped.setdefault(key, []).append((stamp, title, float(pol or 0), dk))
        names[key] = name
    extended = {"burst_z", "direction", "disagreement"}.issubset(table_columns(c, "algo_news_event"))
    rows = []
    for key, records in grouped.items():
        stats = _sliding_event_stats(records, now, key[0])
        if stats['count'] < 3 or stats['burst_z'] < 2.0:
            continue
        zone = MARKET_SESSION.get(key[0], (TZ_UTC, 0, 0))[0]
        day = now.replace(tzinfo=TZ_UTC).astimezone(zone).date()
        row = (key[1], day, key[0], names[key], stats['count'], round(stats['baseline'], 2),
               round(stats['count']/max(stats['baseline'], 0.5), 1), stats['sample_title'][:500], now)
        if extended:
            row += (stats['burst_z'], stats['direction'], stats['disagreement'])
        rows.append(row)
    columns = 'symbol,day,market,name,news_count,baseline,ratio,sample_title,update_time'
    if extended:
        columns += ',burst_z,direction,disagreement'
    ex(c, f"REPLACE INTO algo_news_event ({columns}) VALUES ({','.join(['%s']*(12 if extended else 9))})", rows)
    return f"event rows={len(rows)}"


# ---------- 4. 舆情-价格相关性 ----------
MIN_CORR_N = 10


def corr_t_stat(r, n):
    """计算相关系数 r 在样本量 n 下的 t 统计量：t = r * sqrt((n-2)/(1-r^2))。"""
    if r is None or n < 3:
        return None
    if abs(r) >= 1.0 - 1e-12:
        return 99.99 if r > 0 else -99.99
    return round(r * math.sqrt((n - 2) / (1.0 - r * r)), 3)


def t_critical_95(df):
    """双尾显著性 α=0.05 的精确 t 临界值；缺少 scipy 时取保守表值。"""
    try:
        from scipy.stats import t as student_t
        return float(student_t.ppf(0.975, max(1, int(df))))
    except (ImportError, AttributeError, ValueError, TypeError):
        pass
    if df <= 8:
        return 2.306
    if df <= 10:
        return 2.228
    if df <= 15:
        return 2.131
    if df <= 20:
        return 2.086
    if df <= 30:
        return 2.042
    if df <= 60:
        return 2.000
    return 1.960


def pearson(x, y, min_n=MIN_CORR_N, sig_filter=False):
    """计算 Pearson 相关系数；支持 min_n 保护与可选 t-stat 显著性过滤。"""
    n = len(x)
    if n < min_n or n != len(y):
        return None
    mx, my = statistics.mean(x), statistics.mean(y)
    sx = math.sqrt(sum((a - mx) ** 2 for a in x))
    sy = math.sqrt(sum((b - my) ** 2 for b in y))
    if sx == 0 or sy == 0:
        return None
    r = sum((a - mx) * (b - my) for a, b in zip(x, y)) / (sx * sy)
    r = max(-1.0, min(1.0, r))
    if sig_filter:
        t_val = corr_t_stat(r, n)
        if t_val is None or abs(t_val) < t_critical_95(n - 2):
            return None
    return round(r, 3)


def _average_ranks(vals):
    """计算含平局平均秩的秩序列（1-based）。"""
    indexed = sorted(enumerate(vals), key=lambda kv: kv[1])
    ranks = [0.0] * len(vals)
    i = 0
    n = len(indexed)
    while i < n:
        j = i
        while j + 1 < n and indexed[j + 1][1] == indexed[i][1]:
            j += 1
        avg_r = (i + j) / 2.0 + 1.0
        for k in range(i, j + 1):
            ranks[indexed[k][0]] = avg_r
        i = j + 1
    return ranks


def spearman(x, y, min_n=MIN_CORR_N, sig_filter=False):
    """计算 Spearman 秩相关系数；支持 min_n 保护与可选 t-stat 显著性过滤。"""
    if len(x) < min_n or len(x) != len(y):
        return None
    return pearson(_average_ranks(x), _average_ranks(y), min_n=min_n, sig_filter=sig_filter)


def lead_lag_spectrum(sentiment, returns, lags=range(-3, 6), min_n=20):
    """Correlate sentiment[t] with return[t+lag], plus directional asymmetry."""
    days = sorted(set(sentiment) & set(returns))
    out = {}
    for lag in lags:
        pairs = [(sentiment[d], returns[days[i+lag]]) for i, d in enumerate(days)
                 if 0 <= i + lag < len(days) and d in sentiment and days[i+lag] in returns]
        out[lag] = pearson([p[0] for p in pairs], [p[1] for p in pairs], min_n=min_n, sig_filter=True)
    lead = sum(abs(v or 0) for k, v in out.items() if k > 0)
    lagged = sum(abs(v or 0) for k, v in out.items() if k < 0)
    asymmetry = (lead-lagged)/(lead+lagged) if lead+lagged else 0.0
    return out, round(asymmetry, 4)


def granger_ar2(sentiment, returns, min_n=20):
    """Nested OLS F test for two sentiment lags in an AR(2) return model."""
    n = min(len(sentiment), len(returns))
    if n < min_n + 2: return None
    y = [float(v) for v in returns[-n:]][2:]
    restricted = [[1.0, returns[i-1], returns[i-2]] for i in range(2,n)]
    full = [row + [sentiment[i-1], sentiment[i-2]] for i,row in zip(range(2,n), restricted)]
    def rss(matrix):
        # Stable pure-Python normal-equation solve with pivoting.
        p=len(matrix[0]); a=[[sum(row[i]*row[j] for row in matrix) for j in range(p)] + [sum(row[i]*v for row,v in zip(matrix,y))] for i in range(p)]
        for i in range(p):
            pivot=max(range(i,p), key=lambda r:abs(a[r][i])); a[i],a[pivot]=a[pivot],a[i]
            if abs(a[i][i])<1e-12: return None
            div=a[i][i]; a[i]=[v/div for v in a[i]]
            for r in range(p):
                if r==i: continue
                f=a[r][i]; a[r]=[x-f*z for x,z in zip(a[r],a[i])]
        beta=[a[i][-1] for i in range(p)]
        return sum((v-sum(x*b for x,b in zip(row,beta)))**2 for row,v in zip(matrix,y))
    rr, ur = rss(restricted), rss(full)
    if rr is None or ur is None or ur <= 1e-12: return None
    f=((rr-ur)/2)/(ur/(len(y)-5))
    return round(max(0.0,f),4)


def _next_weekday(d):
    nxt = d + dt.timedelta(days=1)
    while nxt.weekday() >= 5:
        nxt += dt.timedelta(days=1)
    return nxt


def sentiment_trade_date(utc_dt, market, trading_dates=None):
    """按市场当地时区（自动处理夏/冬令时）及收盘时刻切分舆情归属交易日。
    收盘后（>= close_time）或非交易日产生的舆情归入下一个交易日，消除反向因果前视偏差。
    """
    tz, close_h, close_m = MARKET_SESSION[market]
    ts = _to_utc_naive(utc_dt)
    if ts is None:
        return None
    local_dt = ts.replace(tzinfo=TZ_UTC).astimezone(tz)
    local_d = local_dt.date()
    after_close = (local_dt.hour, local_dt.minute) >= (close_h, close_m)
    local_s = local_d.isoformat()

    if trading_dates:
        if after_close:
            idx = bisect.bisect_right(trading_dates, local_s)
        else:
            idx = bisect.bisect_left(trading_dates, local_s)
        if idx < len(trading_dates):
            return trading_dates[idx]

    if after_close or local_d.weekday() >= 5:
        return _next_weekday(local_d).isoformat()
    return local_s


def corr(c):
    # 拉取近 150 天舆情分析明细（覆盖 90 天窗口 + 节假日余量），在 Python 中用 ZoneInfo 精确转换与按收盘切分
    raw_sent = q(
        c,
        "SELECT create_time, us_score, hk_score, a_score FROM sentiment_analysis "
        "WHERE status IN ('0','success','ok') AND create_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 150 DAY)",
    )

    corr_cols = table_columns(c, "algo_sentiment_price_corr")
    ext_cols = [x for x in ("spearman_same", "spearman_next", "t_stat_same", "t_stat_next") if x in corr_cols]
    lag_cols = [x for x in ("lead_lag_json", "lead_asymmetry", "granger_f") if x in corr_cols]

    now = NOW()
    names = ["market", "window_days", "n", "corr_same", "corr_next", "hit_next"] + ext_cols + lag_cols + ["update_time"]
    rows = []
    summaries = []
    for mkt, col_idx in (("US", 1), ("HK", 2), ("CN", 3)):
        b = bench_series(c, mkt)
        bd = sorted(b)
        day_buckets = {}
        for rec in raw_sent:
            ct, val = rec[0], rec[col_idx]
            if val is None or ct is None:
                continue
            td = sentiment_trade_date(ct, mkt, bd)
            if td:
                day_buckets.setdefault(td, []).append(float(val))
        s = {d: statistics.mean(vs) for d, vs in day_buckets.items() if vs}

        for win in (30, 90):
            cutoff = str((now - dt.timedelta(days=win)).date())
            xs, ys, xn, yn = [], [], [], []
            for i, d in enumerate(bd):
                if d < cutoff or d not in s:
                    continue
                xs.append(s[d])
                ys.append(b[d])
                if i + 1 < len(bd):
                    xn.append(s[d])
                    yn.append(b[bd[i + 1]])

            raw_p_same = pearson(xs, ys, min_n=MIN_CORR_N, sig_filter=False)
            raw_p_next = pearson(xn, yn, min_n=MIN_CORR_N, sig_filter=False)
            t_same = corr_t_stat(raw_p_same, len(xs))
            t_next = corr_t_stat(raw_p_next, len(xn))

            p_same = pearson(xs, ys, min_n=MIN_CORR_N, sig_filter=True)
            p_next = pearson(xn, yn, min_n=MIN_CORR_N, sig_filter=True)
            sp_same = spearman(xs, ys, min_n=MIN_CORR_N, sig_filter=True)
            sp_next = spearman(xn, yn, min_n=MIN_CORR_N, sig_filter=True)
            directional = [(a, y) for a, y in zip(xn, yn) if abs(a) >= 1e-6 and y != 0]
            hit = (round(100.0 * sum((a > 0) == (y > 0) for a, y in directional) / len(directional), 1)
                   if len(directional) >= MIN_CORR_N else None)

            ext_values = {
                "spearman_same": sp_same,
                "spearman_next": sp_next,
                "t_stat_same": t_same,
                "t_stat_next": t_next,
            }
            row_vals = [mkt, win, len(xs), p_same, p_next, hit]
            row_vals.extend(ext_values[col] for col in ext_cols)
            if lag_cols:
                lag_sent = {d: s[d] for d in bd if d in s and d in b and d >= cutoff}
                lag_ret = {d: b[d] for d in bd if d in b and d >= cutoff}
                spectrum, asym = lead_lag_spectrum(lag_sent, lag_ret, min_n=20)
                aligned = sorted(set(lag_sent) & set(lag_ret))
                gr = granger_ar2([lag_sent[d] for d in aligned], [lag_ret[d] for d in aligned], min_n=20)
                extras = {"lead_lag_json": json.dumps(spectrum, separators=(",", ":")), "lead_asymmetry": asym, "granger_f": gr}
                row_vals.extend(extras[x] for x in lag_cols)
            row_vals.append(now)
            rows.append(tuple(row_vals))
            summaries.append(f"{mkt}{win}d n={len(xs)} same={p_same} next={p_next} sp_next={sp_next} t={t_next} hit={hit}")

    placeholders = ",".join(["%s"] * len(names))
    ex(
        c,
        f"REPLACE INTO algo_sentiment_price_corr ({','.join(names)}) VALUES ({placeholders})",
        rows,
    )
    return "corr " + "; ".join(summaries)


# ---------- 5. 热度异动 ----------
ANOMALY_HIST_DAYS = 20
ANOMALY_MIN_HIST_DAYS = 10
ANOMALY_STD_FLOOR = 0.05


def _load_symbol_turnover_history(c, market, trade_date, symbols):
    """批量拉取每只标的近 20 个交易日（严格 < trade_date）的对数成交额历史。
    若日线 turnover=0/NULL，则用 close_price * volume 近似。
    """
    hist = {}
    if not symbols:
        return hist
    try:
        start_d = (dt.date.fromisoformat(str(trade_date)) - dt.timedelta(days=60)).isoformat()
    except ValueError:
        start_d = "1970-01-01"

    for batch in _chunks(sorted(set(symbols)), 500):
        ph = ",".join(["%s"] * len(batch))
        sql = (
            "SELECT symbol, trade_date, close_price, volume, turnover "
            "FROM market_price_history_daily "
            f"WHERE market=%s AND trade_date<%s AND trade_date>=%s AND symbol IN ({ph}) "
            "ORDER BY symbol, trade_date DESC"
        )
        rows = q(c, sql, [market, str(trade_date), start_d, *batch])
        for sym, d, cl, vol, turn in rows:
            arr = hist.setdefault(sym, [])
            if len(arr) >= ANOMALY_HIST_DAYS:
                continue
            amt = float(turn) if turn is not None and math.isfinite(float(turn)) and float(turn) > 0 else 0.0
            if amt <= 0 and cl is not None and vol is not None:
                cl_f, vol_f = float(cl), float(vol)
                if math.isfinite(cl_f) and math.isfinite(vol_f) and cl_f > 0 and vol_f > 0:
                    amt = cl_f * vol_f * (100.0 if str(market).upper() == "CN" else 1.0)
            if math.isfinite(amt) and amt > 0:
                arr.append(math.log10(amt))
    return hist

def intraday_progress(market, snap_time):
    """盘中经验 U 型累计成交进度（Q-10）：开盘 30m ~0.25、午盘 ~0.55、尾盘 30m 加速至 1.0。"""
    mkt = str(market or "").upper()
    zone, close_h, close_m = MARKET_SESSION.get(mkt, (TZ_UTC, 16, 0))
    ts = _to_utc_naive(snap_time)
    if ts is None:
        return 1.0
    local = ts.replace(tzinfo=TZ_UTC).astimezone(zone)
    minute = local.hour * 60 + local.minute
    close = close_h * 60 + close_m
    if local.weekday() >= 5 or minute >= close:
        return 1.0
    if minute < 570:
        return 0.05
    if mkt == "CN":
        total_mins, midday_mins = 240.0, 120.0
        if minute <= 690:
            elapsed = float(minute - 570)
        elif minute < 780:
            elapsed = 120.0
        else:
            elapsed = 120.0 + min(120.0, float(minute - 780))
    elif mkt == "HK":
        total_mins, midday_mins = 330.0, 150.0
        if minute <= 720:
            elapsed = float(minute - 570)
        elif minute < 780:
            elapsed = 150.0
        else:
            elapsed = 150.0 + min(180.0, float(minute - 780))
    else:
        total_mins = float(max(60, close - 570))
        midday_mins = total_mins * 0.5
        elapsed = min(total_mins, max(0.0, float(minute - 570)))
    # 经验 U 型累计曲线分段锚点：t=0 -> 0.05, t=30m -> 0.25, t=midday -> 0.55, t=close-30m -> 0.78, t=close -> 1.00
    knots = (
        (0.0, 0.05),
        (30.0, 0.25),
        (midday_mins, 0.55),
        (max(midday_mins + 1.0, total_mins - 30.0), 0.78),
        (total_mins, 1.00),
    )
    for (t0, y0), (t1, y1) in zip(knots, knots[1:]):
        if elapsed <= t1:
            span = max(t1 - t0, 1e-9)
            frac = max(0.0, min(1.0, (elapsed - t0) / span))
            return round(y0 + (y1 - y0) * frac, 4)
    return 1.0

def robust_mad_z(value, history):
    if not history: return None
    med = statistics.median(history)
    mad = statistics.median([abs(x - med) for x in history])
    scale = 1.4826 * mad
    if scale <= 1e-9:
        scale = max(ANOMALY_STD_FLOOR, statistics.pstdev(history) if len(history) > 1 else 0.0)
    return (value - med) / scale


def compute_anomaly_base_score(vr, z, chg):
    """异动截断归一化基础分（0~100）：防止单一极端量比（如 50x）垄断榜单。"""
    vr_clip = min(max(float(vr), 1.0), 10.0)
    vr_norm = math.log10(vr_clip) / math.log10(10.0)  # 1x->0, 2.5x->0.40, 10x+->1.0
    z_norm = min(max(float(z), 0.0), 6.0) / 6.0       # 0->0, 2->0.33, 6+->1.0
    chg_norm = min(abs(float(chg or 0.0)), 15.0) / 15.0  # 0%->0, 15%+->1.0
    return 100.0 * (0.40 * vr_norm + 0.40 * z_norm + 0.20 * chg_norm)


def score_anomaly_candidates(cands):
    """结合截断归一化与候选集经验分位数（当同市场候选 >= 5 时融合 30% 分位分）生成最终异动分。
    cands: [(sym, name, chg, vr, turn, z), ...]
    """
    if not cands:
        return []
    base_scores = [compute_anomaly_base_score(vr, z, chg) for _, _, chg, vr, _, z in cands]
    n = len(cands)
    if n < 5:
        return [round(s, 1) for s in base_scores]

    # 对三个维度分别求经验分位数 [0, 1]，降低离群极值垄断
    vr_ranks = _average_ranks([float(x[3]) for x in cands])
    z_ranks = _average_ranks([float(x[5]) for x in cands])
    chg_ranks = _average_ranks([abs(float(x[2] or 0.0)) for x in cands])
    out = []
    for i in range(n):
        pct_score = 100.0 * (
            0.40 * (vr_ranks[i] / n) + 0.40 * (z_ranks[i] / n) + 0.20 * (chg_ranks[i] / n)
        )
        out.append(round(0.70 * base_scores[i] + 0.30 * pct_score, 1))
    return out


def classify_anomaly_features(change_pct, clv, atr_ratio, chip_conc, chip_z, news_resonance):
    if change_pct < -5 and clv is not None and clv > 0.25:
        kind = "panic_absorption"
    elif change_pct < -5:
        kind = "panic_selloff"
    elif chip_conc is not None and chip_conc > 0.65 and (chip_z or 0) > 1.5:
        kind = "stalling_distribution"
    else:
        kind = "breakout_up" if change_pct > 0 else "stalling_distribution"
    return {"anomaly_type": kind, "clv": clv, "atr_ratio": atr_ratio,
            "chip_conc": chip_conc, "chip_z": chip_z, "news_resonance": int(bool(news_resonance))}


def anomaly_features(bars, change_pct=0, news_resonance=False):
    """Features from ascending (day, high, low, close, volume, turnover) bars."""
    clean = [b for b in bars if b[3] is not None and float(b[3]) > 0]
    if not clean: return classify_anomaly_features(change_pct, None, None, None, None, news_resonance)
    day, high, low, close, volume, turnover = clean[-1]
    high, low, close = float(high or close), float(low or close), float(close)
    clv = (2*close-high-low)/(high-low) if high > low else 0.0
    ranges=[]
    for i,b in enumerate(clean):
        h,l,c0=float(b[1] or b[3]),float(b[2] or b[3]),float(b[3])
        prev=float(clean[i-1][3]) if i else c0
        ranges.append(max(h-l,abs(h-prev),abs(l-prev)))
    atr_ref=statistics.mean(ranges[-21:-1]) if len(ranges)>=21 else (statistics.mean(ranges[:-1]) if len(ranges)>1 else 0)
    atr_ratio=ranges[-1]/atr_ref if atr_ref>0 else None
    weighted=[(float(b[3]),float(b[5] or (float(b[3])*float(b[4] or 0)))) for b in clean[-60:]]
    total=sum(w for _,w in weighted)
    chip_conc=sum(w for p,w in weighted if abs(p-close)/close<=0.05)/total if total>0 else None
    closes=[float(b[3]) for b in clean[-60:]]
    chip_z=robust_mad_z(close,closes[:-1]) if len(closes)>5 else None
    return classify_anomaly_features(change_pct,round(clv,4),round(atr_ratio,4) if atr_ratio is not None else None,
                                     round(chip_conc,4) if chip_conc is not None else None,
                                     round(chip_z,4) if chip_z is not None else None,news_resonance)


def micro_features(bars):
    """Compute four daily microstructure factors from ascending minute bars."""
    clean = []
    for bar in bars:
        try:
            stamp, op, hi, lo, close, volume = bar[:6]
            op, hi, lo, close, volume = map(float, (op, hi, lo, close, volume or 0))
            if min(op, close) > 0 and all(math.isfinite(x) for x in (op, hi, lo, close, volume)):
                clean.append((stamp, op, hi, lo, close, max(0.0, volume)))
        except (TypeError, ValueError):
            continue
    empty = {"open30_ret": 0.0, "close30_ret": 0.0, "open_close_div": 0.0, "vwap_dev_pct": 0.0, "vwap_support_ratio": 0.0, "realized_jump_vol": 0.0, "vol_concentration_hhi": 0.0, "micro_score": 0.0}
    if not clean:
        return empty
    n = len(clean); first = clean[:min(30, n)]; last = clean[max(0, n-30):]
    op_ret = 100.0 * (first[-1][4] / first[0][1] - 1)
    close_ret = 100.0 * (last[-1][4] / last[0][1] - 1)
    div = close_ret - op_ret
    total_vol = sum(b[5] for b in clean)
    vwap = sum(((b[2]+b[3]+b[4])/3)*b[5] for b in clean)/total_vol if total_vol else statistics.mean(b[4] for b in clean)
    dev = 100.0*(clean[-1][4]/vwap-1) if vwap else 0.0
    support = sum(b[5] for b in clean if b[4] >= vwap)/total_vol if total_vol else 0.0
    rets = [math.log(clean[i][4]/clean[i-1][4]) for i in range(1,n) if clean[i-1][4]>0]
    rv = sum(r*r for r in rets); bv = (math.pi/2)*sum(abs(rets[i])*abs(rets[i-1]) for i in range(1,len(rets)))
    jump = math.sqrt(max(0.0, rv-bv))
    hhi = sum((b[5]/total_vol)**2 for b in clean) if total_vol else 0.0
    score = max(-50.0,min(50.0, div*2.0 + dev*3.0 + (support-.5)*40.0 - jump*100.0 - hhi*10.0))
    return {"open30_ret": round(op_ret,6), "close30_ret": round(close_ret,6), "open_close_div": round(div,6), "vwap_dev_pct": round(dev,6), "vwap_support_ratio": round(support,6), "realized_jump_vol": round(jump,6), "vol_concentration_hhi": round(hhi,6), "micro_score": round(score,4)}


def adjust_sentiment_for_news(score, events):
    disagreement = max((float(x.get("disagreement") or 0) for x in events), default=0.0)
    debate = any(x.get("direction") == "多空激辩" for x in events)
    burst_disagreement = any(abs(float(x.get("burst_z") or 0)) >= 2.0 and float(x.get("disagreement") or 0) >= 0.30 for x in events)
    if disagreement >= 0.45 or debate or burst_disagreement:
        strength = max(disagreement, 0.45 if (debate or burst_disagreement) else 0.0)
        score *= 1.0 - min(0.75, max(0.0, strength))
    return round(max(-100.0, min(100.0, score)), 1), disagreement


def apply_micro_anomaly_type(kind, open_close_div, vwap_dev_pct):
    if kind in ("panic_absorption", "panic_selloff"):
        return kind
    if open_close_div is None or vwap_dev_pct is None:
        return kind
    if open_close_div > 0.5 and vwap_dev_pct > 0:
        return "breakout_up"
    if open_close_div < 0 and vwap_dev_pct < 0:
        return "stalling_distribution"
    return kind


def micro(c):
    """Q-07: 停用与 market-worker 冲突的 market_microstructure_daily 写库任务，保留 CLI 别名安全跳过。"""
    return "micro skipped: delegated to market-worker (single source of truth)"


def _load_news_resonance_keys(c, rows):
    """Q-10: 批量复用 sentiment_entity_impact 与 algo_symbol_sentiment 判断新闻共振，彻底消除全表 LIKE '%sym%'。"""
    resonant = set()
    if not rows:
        return resonant
    by_mkt = {}
    mkt_dates = {}
    for row in rows:
        mkt, td_s, sym = str(row[0] or "").upper(), str(row[1]), str(row[2] or "").strip().upper()
        if not mkt or not sym:
            continue
        by_mkt.setdefault(mkt, set()).add(sym)
        if mkt not in mkt_dates or td_s > mkt_dates[mkt]:
            mkt_dates[mkt] = td_s

    def _mark(mkt, sym):
        sym_u = str(sym or "").strip().upper()
        if not sym_u:
            return
        resonant.add((mkt, sym_u))
        canon = _canonicalize_market_symbol(sym_u, mkt)
        if canon:
            resonant.add(canon)

    impact_cols = table_columns(c, "sentiment_entity_impact")
    if {"symbol", "market", "event_time"}.issubset(impact_cols):
        revoked_filter = " AND COALESCE(revoked,0)=0" if "revoked" in impact_cols else ""
        for mkt, syms in by_mkt.items():
            for batch in _chunks(sorted(syms), 300):
                ph = ",".join(["%s"] * len(batch))
                try:
                    found = q(
                        c,
                        f"SELECT DISTINCT symbol FROM sentiment_entity_impact "
                        f"WHERE market=%s AND symbol IN ({ph}) "
                        f"AND event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 24 HOUR){revoked_filter}",
                        [mkt, *batch],
                    )
                except (pymysql.MySQLError, RuntimeError):
                    break
                for (sym,) in found:
                    _mark(mkt, sym)

    sent_cols = table_columns(c, "algo_symbol_sentiment")
    if {"symbol", "market", "as_of"}.issubset(sent_cols):
        activity_conds = []
        if "news_count" in sent_cols:
            activity_conds.append("COALESCE(news_count,0)>0")
        if "event_count" in sent_cols:
            activity_conds.append("COALESCE(event_count,0)>0")
        activity_sql = f"({' OR '.join(activity_conds)})" if activity_conds else "score IS NOT NULL"
        for mkt, syms in by_mkt.items():
            td_s = mkt_dates.get(mkt)
            if not td_s:
                continue
            for batch in _chunks(sorted(syms), 300):
                ph = ",".join(["%s"] * len(batch))
                try:
                    found = q(
                        c,
                        f"SELECT DISTINCT symbol FROM algo_symbol_sentiment "
                        f"WHERE market=%s AND symbol IN ({ph}) "
                        f"AND as_of>=DATE_SUB(%s,INTERVAL 1 DAY) AND as_of<=%s AND {activity_sql}",
                        [mkt, *batch, td_s, td_s],
                    )
                except (pymysql.MySQLError, RuntimeError):
                    break
                for (sym,) in found:
                    _mark(mkt, sym)
    return resonant


def anomaly(c):
    now = NOW()
    rows = []
    touched_days = []
    # 修复：取每个市场最新 snap_time 对应的同一行 trade_date
    latest_snaps = q(
        c,
        """SELECT s.market, MAX(s.trade_date) AS trade_date, s.snap_time
           FROM market_heat_snapshot s
           JOIN (SELECT market, MAX(snap_time) AS snap_time FROM market_heat_snapshot GROUP BY market) m
             ON m.market = s.market AND m.snap_time = s.snap_time
           GROUP BY s.market, s.snap_time""",
    )
    for mkt, td, t in latest_snaps:
        td_s = str(td)
        touched_days.append((mkt, td_s))
        snap = q(
            c,
            "SELECT symbol, name, change_pct, volume_ratio, turnover "
            "FROM market_heat_snapshot WHERE market=%s AND snap_time=%s AND turnover>0",
            (mkt, t),
        )
        if not snap:
            continue

        # 横截面统计仅作无足够历史标的的回退
        tv = []
        for r in snap:
            try:
                tf = float(r[4])
            except (TypeError, ValueError):
                continue
            if math.isfinite(tf) and tf > 0:
                tv.append(math.log10(tf))
        has_cs = len(tv) >= 30
        cs_mu = statistics.mean(tv) if has_cs else None
        cs_sd = (statistics.pstdev(tv) or 1.0) if has_cs else None

        hist_map = _load_symbol_turnover_history(c, mkt, td_s, [r[0] for r in snap])

        cands = []
        for sym, name, chg, vr, turn in snap:
            try:
                vr_f = float(vr)
                turn_f = float(turn)
            except (TypeError, ValueError):
                continue
            if not (math.isfinite(vr_f) and math.isfinite(turn_f)) or vr_f < 2.5 or turn_f <= 0:
                continue
            chg_f = 0.0
            if chg is not None:
                try:
                    tmp_chg = float(chg)
                    if math.isfinite(tmp_chg):
                        chg_f = tmp_chg
                except (TypeError, ValueError):
                    chg_f = 0.0
            log_turn = math.log10(turn_f)
            h_logs = hist_map.get(sym, [])
            if len(h_logs) >= ANOMALY_MIN_HIST_DAYS:
                progress = intraday_progress(mkt, t)
                projected_log_turn = math.log10(turn_f / progress)
                z = robust_mad_z(projected_log_turn, h_logs)
            elif has_cs:
                z = (log_turn - cs_mu) / cs_sd
            else:
                continue

            if math.isfinite(z) and z >= 2.0:
                cands.append((sym, name, chg_f, vr_f, turn_f, z))

        scores = score_anomaly_candidates(cands)
        for (sym, name, chg_f, vr_f, turn_f, z), sc in zip(cands, scores):
            rows.append((mkt, td_s, sym, name, chg_f, vr_f, turn_f, round(z, 2), sc, now))

    anomaly_cols = table_columns(c, "algo_heat_anomaly")
    feature_names = [x for x in ("anomaly_type","clv","atr_ratio","chip_conc","chip_z","news_resonance") if x in anomaly_cols]
    if feature_names and rows:
        resonant_keys = _load_news_resonance_keys(c, rows) if "news_resonance" in feature_names else set()
        mcols = table_columns(c, "market_microstructure_daily")
        has_micro_cols = {"open_close_div", "vwap_dev_pct"}.issubset(mcols)
        for idx,row in enumerate(rows):
            mkt, td_s, sym = row[:3]
            mkt_u, sym_u = str(mkt or "").upper(), str(sym or "").strip().upper()
            canon = _canonicalize_market_symbol(sym_u, mkt_u)
            has_resonance = (mkt_u, sym_u) in resonant_keys or (canon in resonant_keys if canon else False)
            try:
                bars=q(c,"SELECT trade_date,high_price,low_price,close_price,volume,turnover FROM market_price_history_daily WHERE market=%s AND symbol=%s AND trade_date<=%s ORDER BY trade_date DESC LIMIT 61",(mkt,sym,td_s))
                bars=list(reversed(bars))
                feat=anomaly_features(bars,row[4],has_resonance)
                if has_micro_cols:
                    micro_rows=q(c,"SELECT open_close_div,vwap_dev_pct FROM market_microstructure_daily WHERE market=%s AND symbol=%s AND trade_date=%s LIMIT 1",(mkt,sym,td_s))
                    if micro_rows:
                        div,dev=(float(x or 0) for x in micro_rows[0])
                        feat["anomaly_type"] = apply_micro_anomaly_type(feat["anomaly_type"],div,dev)
            except (pymysql.MySQLError, RuntimeError, ValueError, TypeError, IndexError):
                feat=classify_anomaly_features(row[4],None,None,None,None,has_resonance)
            rows[idx]=row+tuple(feat[k] for k in feature_names)
    cutoff_60d = (now.replace(tzinfo=TZ_UTC).astimezone(TZ_CN).date() - dt.timedelta(days=60)).isoformat()
    tx_active = False
    try:
        if hasattr(c, "begin"):
            c.begin()
            tx_active = True
        q(c, "DELETE FROM algo_heat_anomaly WHERE trade_date < %s", (cutoff_60d,))
        for mkt, td_s in touched_days:
            q(c, "DELETE FROM algo_heat_anomaly WHERE market=%s AND trade_date=%s", (mkt, td_s))
        names=["market","trade_date","symbol","name","change_pct","volume_ratio","turnover","turnover_z","score","update_time"]+feature_names
        ex(c, f"REPLACE INTO algo_heat_anomaly ({','.join(names)}) VALUES ({','.join(['%s']*len(names))})", rows)
        if tx_active and hasattr(c, "commit"):
            c.commit()
    except Exception:
        if tx_active and hasattr(c, "rollback"):
            c.rollback()
        raise
    return f"anomaly rows={len(rows)}"


# ---------- 6. 研究评级变动 ----------
def rating(c):
    version_cols = table_columns(c, "research_company_rating_version")
    has_market = "market" in version_cols
    market_expr = "market" if has_market else "'' AS market"
    vs = q(c, f"SELECT id,symbol,version_no,rating,total_score,trigger_type,create_time,{market_expr} FROM research_company_rating_version ORDER BY market, symbol, version_no")
    change_cols = table_columns(c, "algo_rating_change")
    change_market = "market" in change_cols
    prev, rows = {}, []
    order = {"建议买入": 4, "买入": 4, "逢低关注": 3, "关注": 3, "持有": 2, "持有观望": 2, "观望": 2, "不建议买入": 1, "回避": 0}
    for row in vs:
        vid, sym, vno, r, sc, trig, ct = row[:7]
        market = row[7] if len(row) > 7 and has_market else ""
        key = (market, sym)
        p = prev.get(key)
        if p and (p[0] != r):
            o, n = order.get(p[0]), order.get(r)
            if o is not None and n is not None and o != n:
                dirn = "up" if n > o else "down"
            else:
                dirn = "up" if (sc or 0) > (p[1] or 0) else "down"
            record = (vid, sym, vno, p[0], r, p[1], sc, dirn, trig, ct)
            rows.append(record + ((market,) if change_market else ()) + (NOW(),))
        prev[key] = (r, sc)
    market_sql_col = ",market" if change_market else ""
    market_sql_val = ",%s" if change_market else ""
    market_update = ", market=VALUES(market)" if change_market else ""
    ex(
        c,
        f"""INSERT INTO algo_rating_change (id,symbol,version_no,old_rating,new_rating,old_score,new_score,direction,trigger_type,change_time{market_sql_col},update_time)
           VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s{market_sql_val},%s)
           ON DUPLICATE KEY UPDATE
             old_rating=VALUES(old_rating), new_rating=VALUES(new_rating),
             old_score=VALUES(old_score), new_score=VALUES(new_score),
             direction=VALUES(direction), update_time=VALUES(update_time){market_update}""",
        rows,
    )
    return f"rating changes={len(rows)}"


def _ml_ranker_task(c):
    import ml_ranker

    return ml_ranker.run_ml_ranker(c)


def _ai_ab_task(c):
    import ml_ranker

    return ml_ranker.run_ai_ab_attribution(c)


def _debate_ab_task(c):
    import ml_ranker

    return ml_ranker.run_debate_ab_attribution(c)


def _graph_mine_task(c):
    mined = mine_entity_graph_candidates(c)
    synced = sync_approved_graph_candidates(c)
    return f"graph_mine candidates={mined} synced={synced}"


_EVENT_CAL_HALF_LIFE_BUCKETS = (6.0, 24.0, 72.0, 168.0, 360.0, 720.0)
MIN_EVENT_CAL_SAMPLES = 20


def _estimate_event_half_life_hours(avg_1d, avg_5d, avg_10d):
    """按互不重叠边际窗口超额收益 (0->1d, 1->5d, 5->10d) 估计方向性衰减半衰期。"""
    if avg_1d is None or avg_5d is None or avg_10d is None:
        return 24.0
    p1 = max(0.0, float(avg_1d))
    p2 = max(0.0, float(avg_5d) - float(avg_1d))
    p3 = max(0.0, float(avg_10d) - float(avg_5d))
    if p1 + p2 + p3 <= 1e-12:
        return 6.0
    m1, m2, m3 = p1 / 1.0, p2 / 4.0, p3 / 5.0
    if m3 > 1e-12:
        if m2 > 1e-12:
            ratio = m3 / m2
            est = 720.0 if ratio >= 1.0 else 108.0 * math.log(0.5) / math.log(ratio)
        elif m1 > 1e-12:
            ratio = m3 / m1
            est = 720.0 if ratio >= 1.0 else 168.0 * math.log(0.5) / math.log(ratio)
        else:
            est = 360.0
    elif m2 > 1e-12:
        half_target = 0.5 * (p1 + p2)
        if p1 >= half_target:
            ratio = m2 / m1 if m1 > 1e-12 else 0.5
            est = 60.0 * math.log(0.5) / math.log(ratio) if 0.0 < ratio < 1.0 else 24.0 * (half_target / max(p1, 1e-12))
        else:
            est = 24.0 + 96.0 * (half_target - p1) / max(p2, 1e-12)
    else:
        est = 6.0
    est = min(720.0, max(6.0, est))
    return min(_EVENT_CAL_HALF_LIFE_BUCKETS, key=lambda b: abs(math.log(max(est, 1e-9) / b)))


def event_cal(c, min_samples=MIN_EVENT_CAL_SAMPLES):
    """Q-03: 严格按 event_time 方向性行业中性 T+1 Open -> T+1/T+5/T+10 Close 计算校准；
    禁止用无方向近期涨幅毒化 sentiment_event_calibration，样本不足或缺少必要结构时拒绝覆写。
    """
    cols = table_columns(c, "sentiment_event_calibration")
    required = {
        "market", "event_type", "as_of", "sample_count",
        "recommended_weight", "recommended_half_life_hours", "calibrated", "update_time",
    }
    if not required.issubset(cols):
        return "event_cal skipped: legacy schema"
    today = NOW().date().isoformat()
    if q(c, "SELECT 1 FROM sentiment_event_calibration WHERE as_of=%s LIMIT 1", (today,)):
        return "event_cal skipped: already calibrated today"

    impact_cols = table_columns(c, "sentiment_entity_impact")
    if not {"market", "symbol", "event_type", "event_time", "sentiment"}.issubset(impact_cols):
        return "event_cal skipped: no directional impact schema"
    ind_cols = table_columns(c, "market_symbol_industry")
    if not {"market", "symbol", "industry"}.issubset(ind_cols):
        return "event_cal skipped: no industry schema (refused overwrite)"
    price_cols = table_columns(c, "market_price_history_daily")
    if not {"market", "symbol", "trade_date", "open_price", "close_price"}.issubset(price_cols):
        return "event_cal skipped: no ohlc price schema (refused overwrite)"

    revoked_filter = " AND COALESCE(revoked,0)=0" if "revoked" in impact_cols else ""
    role_filter = "role='direct' AND " if "role" in impact_cols else ""
    impacts = q(
        c,
        "SELECT COALESCE(market,''), symbol, COALESCE(event_type,'general'), sentiment, event_time "
        f"FROM sentiment_entity_impact WHERE {role_filter}sentiment IS NOT NULL AND sentiment<>0 "
        f"AND event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 180 DAY){revoked_filter} ORDER BY event_time ASC",
    )
    if not impacts:
        _purge_stale_legacy_event_calibration(c, cols, today)
        return "event_cal skipped: no directional impacts (refused overwrite)"

    ind_by_sym = {}
    peers_by_ind = {}
    for sym, mkt, ind in q(c, "SELECT symbol, COALESCE(market,''), COALESCE(industry,'') FROM market_symbol_industry"):
        mkt_n = _normalize_market(mkt)
        sym_u = str(sym or "").strip().upper()
        ind_s = str(ind or "").strip()
        if mkt_n and sym_u and ind_s:
            ind_by_sym[(mkt_n, sym_u)] = ind_s
            peers_by_ind.setdefault((mkt_n, ind_s), set()).add(sym_u)

    parsed_impacts = []
    mkt_syms = {}
    mkt_min_td = {}
    for mkt, sym, ev_type, sent, ev_time in impacts:
        mkt_n = _normalize_market(mkt)
        sym_u = str(sym or "").strip().upper()
        ts = _to_utc_naive(ev_time)
        try:
            sent_f = float(sent)
        except (TypeError, ValueError):
            continue
        if not mkt_n or not sym_u or ts is None or not math.isfinite(sent_f) or sent_f == 0.0:
            continue
        ind_s = ind_by_sym.get((mkt_n, sym_u))
        if not ind_s:
            continue
        zone = MARKET_SESSION.get(mkt_n, (TZ_UTC, 16, 0))[0]
        ev_local_date = ts.replace(tzinfo=TZ_UTC).astimezone(zone).date().isoformat()
        if ev_local_date >= today:
            continue
        parsed_impacts.append((mkt_n, sym_u, str(ev_type or "general").strip().lower(), 1.0 if sent_f > 0 else -1.0, ev_local_date, ind_s))
        sym_set = mkt_syms.setdefault(mkt_n, set())
        sym_set.add(sym_u)
        sym_set.update(peers_by_ind.get((mkt_n, ind_s), set()))
        if mkt_n not in mkt_min_td or ev_local_date < mkt_min_td[mkt_n]:
            mkt_min_td[mkt_n] = ev_local_date

    if not parsed_impacts:
        _purge_stale_legacy_event_calibration(c, cols, today)
        return "event_cal skipped: insufficient directional samples (refused overwrite)"

    bar_map = {}
    market_dates = {}
    for mkt_n, syms in mkt_syms.items():
        raw_bars = load_daily_bars_batch(c, mkt_n, syms, mkt_min_td[mkt_n])
        adj_map = load_adj_factors_batch(c, mkt_n, syms, mkt_min_td[mkt_n])
        m_dates = set()
        for sym_raw, bars in raw_bars.items():
            sym_u = str(sym_raw or "").strip().upper()
            adj_bars = adjusted_daily_bars(bars, adj_map.get(sym_raw) or adj_map.get(sym_u))
            sym_lookup = {}
            for bar in adj_bars:
                td_s, op, cl = bar[0], bar[1], bar[2]
                if td_s <= today:
                    sym_lookup[td_s] = (op, cl)
                    m_dates.add(td_s)
            bar_map[(mkt_n, sym_u)] = sym_lookup
        market_dates[mkt_n] = sorted(m_dates)

    grouped = {}
    for mkt_n, sym_u, ev_type, sign, ev_date, ind_s in parsed_impacts:
        mdates = market_dates.get(mkt_n, [])
        pos = bisect.bisect_right(mdates, ev_date)
        after_days = mdates[pos:]
        if len(after_days) < 10:
            continue
        entry_day = after_days[0]
        sym_bars = bar_map.get((mkt_n, sym_u), {})
        entry_bar = sym_bars.get(entry_day)
        if not entry_bar or entry_bar[0] is None or entry_bar[0] <= 0:
            continue
        entry_open = float(entry_bar[0])
        peers = peers_by_ind.get((mkt_n, ind_s), set()) - {sym_u}
        if not peers:
            continue
        horizons = {}
        for h in (1, 5, 10):
            exit_day = after_days[h - 1]
            exit_bar = sym_bars.get(exit_day)
            if not exit_bar or exit_bar[1] is None or exit_bar[1] <= 0:
                break
            stock_ret = float(exit_bar[1]) / entry_open - 1.0
            peer_rets = []
            for peer in peers:
                pb = bar_map.get((mkt_n, peer), {})
                p_in = pb.get(entry_day)
                p_out = pb.get(exit_day)
                if p_in and p_in[0] and p_in[0] > 0 and p_out and p_out[1] and p_out[1] > 0:
                    peer_rets.append(float(p_out[1]) / float(p_in[0]) - 1.0)
            if not peer_rets:
                break
            horizons[h] = sign * (stock_ret - statistics.fmean(peer_rets))
        if len(horizons) == 3 and all(math.isfinite(v) for v in horizons.values()):
            grouped.setdefault((mkt_n, ev_type), []).append((horizons[1], horizons[5], horizons[10]))

    min_n = max(2, int(min_samples))
    refused_groups = 0
    rows = []
    now_dt = NOW()
    for (mkt_n, ev_type), samples in sorted(grouped.items()):
        n_samp = len(samples)
        if n_samp < min_n:
            refused_groups += 1
            continue
        r1 = [s[0] for s in samples]
        r5 = [s[1] for s in samples]
        r10 = [s[2] for s in samples]
        avg1 = statistics.fmean(r1)
        avg5 = statistics.fmean(r5)
        avg10 = statistics.fmean(r10)
        sd5 = statistics.stdev(r5) if n_samp > 1 else 0.0
        tstat5 = avg5 / (sd5 / math.sqrt(n_samp)) if sd5 > 1e-12 else (99.0 if avg5 > 0 else (-99.0 if avg5 < 0 else 0.0))
        calibrated = int(avg5 > 0.0 and tstat5 >= 1.0)
        weight = round(min(1.0, max(0.25, min(2.0, tstat5) / 2.0)), 4) if calibrated else 0.0
        half_life = _estimate_event_half_life_hours(avg1, avg5, avg10)
        detail = json.dumps(
            {
                "source": "event_cal_directional_pit",
                "n": n_samp,
                "min_samples": min_n,
                "avg_excess_1d": round(avg1, 6),
                "avg_excess_5d": round(avg5, 6),
                "avg_excess_10d": round(avg10, 6),
            },
            separators=(",", ":"),
        )
        rows.append(
            (mkt_n, ev_type, today, n_samp, round(avg1, 6), round(avg5, 6), round(avg10, 6),
             round(tstat5, 4), weight, half_life, calibrated, detail, now_dt)
        )

    if not rows:
        _purge_stale_legacy_event_calibration(c, cols, today)
        print(
            time.strftime("%F %T"),
            "event_cal",
            f"WARN refused overwrite: no group reached min_samples={min_n} (refused_groups={refused_groups})",
            file=sys.stderr,
            flush=True,
        )
        return f"event_cal skipped: insufficient directional samples (refused_groups={refused_groups})"

    _purge_stale_legacy_event_calibration(c, cols, today)

    all_cols = (
        "market", "event_type", "as_of", "sample_count",
        "avg_excess_1d", "avg_excess_5d", "avg_excess_10d", "t_stat_5d",
        "recommended_weight", "recommended_half_life_hours", "calibrated", "detail_json", "update_time",
    )
    names = [n for n in all_cols if n in cols]
    indexes = [all_cols.index(n) for n in names]
    payload = [tuple(row[i] for i in indexes) for row in rows]
    update_cols = [
        n for n in names
        if n not in {"market", "event_type", "as_of"}
    ]
    ex(
        c,
        f"INSERT INTO sentiment_event_calibration ({','.join(names)}) VALUES ({','.join(['%s'] * len(names))}) "
        f"ON DUPLICATE KEY UPDATE {','.join(f'{col}=VALUES({col})' for col in update_cols)}",
        payload,
    )
    return f"event_cal rows={len(payload)} refused_groups={refused_groups}"


def _purge_stale_legacy_event_calibration(c, cols, today):
    """清除历史陈旧且非 directional PIT 产出的 1D==5D 脏校准行，避免样本不足时永久留存。"""
    if not {"as_of", "avg_excess_1d", "avg_excess_5d"}.issubset(cols):
        return 0
    where = "as_of < %s AND ABS(COALESCE(avg_excess_1d, 0) - COALESCE(avg_excess_5d, 0)) < 1e-9"
    if "detail_json" in cols:
        where += " AND (detail_json IS NULL OR detail_json NOT LIKE '%%event_cal_directional_pit%%')"
    try:
        with c.cursor() as cur:
            return int(cur.execute(f"DELETE FROM sentiment_event_calibration WHERE {where}", (today,)) or 0)
    except Exception:
        return 0


# E6b: 进程内累计的任务失败次数（task -> count）
TASK_FAILURES = {}
HEARTBEAT_PATH = os.getenv("ALGO_HEARTBEAT_PATH", "/tmp/algo_heartbeat")
DEFAULT_MAX_TASK_SECONDS = int(os.getenv("ALGO_MAX_TASK_SECONDS", "1200"))

TASKS = {
    "backtest": backtest,
    "ml_ranker": _ml_ranker_task,
    "ai_ab": _ai_ab_task,
    "debate_ab": _debate_ab_task,
    "graph_mine": _graph_mine_task,
    "symsent": symsent,
    "micro": micro,
    "corr": corr,
    "event": event,
    "event_cal": event_cal,
    "anomaly": anomaly,
    "rating": rating,
}


def write_heartbeat(path=None, ts=None):
    """ARCH-05: 原子更新心跳时间戳文件，供 Docker HEALTHCHECK 校验。"""
    target = path or os.getenv("ALGO_HEARTBEAT_PATH", HEARTBEAT_PATH)
    now_ts = time.time() if ts is None else float(ts)
    parent = os.path.dirname(target) or "."
    os.makedirs(parent, exist_ok=True)
    tmp_path = f"{target}.{os.getpid()}.{int(now_ts * 1000)}.tmp"
    with open(tmp_path, "w", encoding="utf-8") as fh:
        fh.write(f"{int(now_ts)}\n")
        fh.flush()
        os.fsync(fh.fileno())
    os.replace(tmp_path, target)
    return target


def run_tasks_isolated(names, max_task_seconds=None, heartbeat_path=None, script_path=None):
    """ARCH-05: 以独立子进程逐个执行任务，退出即归还内存给 OS，每轮结束原子写心跳。"""
    timeout_sec = (
        int(max_task_seconds)
        if max_task_seconds is not None
        else int(os.getenv("ALGO_MAX_TASK_SECONDS", str(DEFAULT_MAX_TASK_SECONDS)))
    )
    entry_script = script_path or __file__
    failed = []
    for task in names:
        if task not in TASKS:
            print(time.strftime("%F %T"), task, "SKIP unknown task", file=sys.stderr, flush=True)
            continue
        t0 = time.time()
        try:
            proc = subprocess.run([sys.executable, entry_script, task], timeout=timeout_sec)
            if proc.returncode != 0:
                failed.append(task)
                TASK_FAILURES[task] = TASK_FAILURES.get(task, 0) + 1
                print(
                    time.strftime("%F %T"),
                    task,
                    f"SUBPROCESS_ERROR rc={proc.returncode} {time.time() - t0:.1f}s",
                    file=sys.stderr,
                    flush=True,
                )
        except subprocess.TimeoutExpired:
            failed.append(task)
            TASK_FAILURES[task] = TASK_FAILURES.get(task, 0) + 1
            print(
                time.strftime("%F %T"),
                task,
                f"TIMEOUT after {timeout_sec}s",
                file=sys.stderr,
                flush=True,
            )
        except Exception as exc:
            failed.append(task)
            TASK_FAILURES[task] = TASK_FAILURES.get(task, 0) + 1
            print(time.strftime("%F %T"), task, "SUBPROCESS_EXC", repr(exc)[:300], file=sys.stderr, flush=True)
    if failed:
        print(time.strftime("%F %T"), "TASK_FAILURES", json.dumps(TASK_FAILURES, ensure_ascii=False), file=sys.stderr, flush=True)
    write_heartbeat(path=heartbeat_path)
    return failed


def run(names, use_lock=None):
    if use_lock is None:
        use_lock = os.getenv("ALGO_USE_LOCK", "1").strip().lower() not in ("0", "false", "no")
    lock_name = os.getenv("ALGO_LOCK_NAME", "sfp_algo_run")
    lock_timeout = int(os.getenv("ALGO_LOCK_TIMEOUT", "0"))

    c = conn()
    locked = False
    try:
        if hasattr(c, "ping"):
            c.ping(reconnect=True)
        if use_lock:
            locked = acquire_lock(c, lock_name, timeout=lock_timeout)
            if not locked:
                print(time.strftime("%F %T"), "SKIP", f"lock={lock_name} busy", flush=True)
                return False
        failed = []
        for n in names:
            t = time.time()
            try:
                print(time.strftime("%F %T"), n, TASKS[n](c), f"{time.time()-t:.1f}s", flush=True)
            except Exception as e:
                # E6b: 任务失败输出到 stderr（含异常类型）并累计计数，便于日志告警采集
                failed.append(n)
                TASK_FAILURES[n] = TASK_FAILURES.get(n, 0) + 1
                print(time.strftime("%F %T"), n, "ERROR", repr(e)[:300], file=sys.stderr, flush=True)
        if failed:
            print(time.strftime("%F %T"), "TASK_FAILURES", json.dumps(TASK_FAILURES, ensure_ascii=False), file=sys.stderr, flush=True)
        return True
    finally:
        if locked:
            try:
                release_lock(c, lock_name)
            except Exception as exc:
                print(time.strftime("%F %T"), "RELEASE_LOCK_ERR", repr(exc)[:200], file=sys.stderr, flush=True)
        try:
            c.close()
        except Exception as exc:
            print(time.strftime("%F %T"), "CLOSE_CONN_ERR", repr(exc)[:200], file=sys.stderr, flush=True)


if __name__ == "__main__":
    args = [a for a in sys.argv[1:] if not a.startswith("--") and not a.isdigit()]
    names = list(TASKS) if not args or args == ["all"] else args
    if "--loop" in sys.argv:
        loop_idx = sys.argv.index("--loop")
        every = int(sys.argv[loop_idx + 1]) if len(sys.argv) > loop_idx + 1 and sys.argv[loop_idx + 1].isdigit() else 30
        max_task_sec = None
        if "--max-task-seconds" in sys.argv:
            ts_idx = sys.argv.index("--max-task-seconds")
            if len(sys.argv) > ts_idx + 1 and sys.argv[ts_idx + 1].isdigit():
                max_task_sec = int(sys.argv[ts_idx + 1])
        names = [n for n in names if not n.isdigit()]
        while True:
            try:
                run_tasks_isolated(names, max_task_seconds=max_task_sec)
            except Exception:
                traceback.print_exc(file=sys.stderr)
            time.sleep(every * 60)
    run(names)
