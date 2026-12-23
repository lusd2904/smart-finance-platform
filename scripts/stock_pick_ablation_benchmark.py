#!/usr/bin/env python3
"""评估选股规则、AI 覆写、辩论与高危事件过滤的分层收益。"""
from __future__ import annotations

import argparse
import json
import math
import os
import sqlite3
import statistics
import sys
from collections import defaultdict
from datetime import date, datetime, time, timedelta, timezone
from pathlib import Path
from typing import Any
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

MARKETS = ("US", "CN", "HK")
POSITIVE = {"买入", "关注"}
BASE_COST = {"US": 0.14, "CN": 0.15, "HK": 0.24}
MARKET_CLOSE_SPEC = {
    "CN": ("Asia/Shanghai", time(15, 0), timezone(timedelta(hours=8))),
    "HK": ("Asia/Hong_Kong", time(16, 0), timezone(timedelta(hours=8))),
    "US": ("America/New_York", time(16, 0), timezone(timedelta(hours=-5))),
}


def _market_close_cutoff_utc(trade_day: date, market: str) -> datetime:
    """缺少显式决策时间时，按市场当日收盘时刻转换为 naive UTC 截断，禁止回退 time.max。"""
    spec = MARKET_CLOSE_SPEC.get(str(market or "").upper())
    if spec is None:
        return datetime.combine(trade_day, time(7, 0))
    tz_name, close_local, fallback_tz = spec
    try:
        tz = ZoneInfo(tz_name)
    except ZoneInfoNotFoundError:
        tz = fallback_tz
    return datetime.combine(trade_day, close_local, tzinfo=tz).astimezone(timezone.utc).replace(tzinfo=None)


def _columns(conn: Any, table: str) -> set[str]:
    try:
        cur = conn.cursor()
        cur.execute(f"SELECT * FROM `{table}` LIMIT 0")
        return {str(c[0]).lower() for c in cur.description or ()}
    except Exception:
        return set()


def _rows(conn: Any, sql: str, params: tuple = ()) -> list[dict[str, Any]]:
    cur = conn.cursor()
    cur.execute(sql, params)
    names = [str(c[0]).lower() for c in cur.description or ()]
    fetched = cur.fetchall()
    if fetched and isinstance(fetched[0], dict):
        return [{str(k).lower(): v for k, v in row.items()} for row in fetched]
    return [dict(zip(names, row)) for row in fetched]


def _num(value: Any) -> float | None:
    try:
        n = float(value)
        return n if math.isfinite(n) else None
    except (TypeError, ValueError):
        return None


def _day(value: Any) -> date | None:
    try:
        return date.fromisoformat(str(value)[:10]) if value else None
    except ValueError:
        return None


def _dt(value: Any) -> datetime | None:
    if not value:
        return None
    try:
        return datetime.fromisoformat(str(value).replace("Z", "+00:00")).replace(tzinfo=None)
    except ValueError:
        return None


def _nw_t_stat(values: list[float], lags: int | None = None, horizon: int = 1) -> float | None:
    """按样本顺序计算 Newey-West HAC t 统计量；重叠 h 期收益强制 lags >= h - 1。"""
    n = len(values)
    if n < 2:
        return None
    mean = statistics.fmean(values)
    centered = [x - mean for x in values]
    min_lags = max(0, int(horizon) - 1)
    base_lags = int(4 * (n / 100) ** (2 / 9)) if lags is None else int(lags)
    lag_count = min(max(base_lags, min_lags), n - 1)
    variance = sum(x * x for x in centered) / n
    for lag in range(1, lag_count + 1):
        gamma = sum(centered[i] * centered[i - lag] for i in range(lag, n)) / n
        variance += 2 * (1 - lag / (lag_count + 1)) * gamma
    if variance <= 0:
        return math.copysign(1e12, mean) if mean else 0.0
    return mean / math.sqrt(variance / n)


def _metrics(rows: list[dict[str, Any]], cost: float | dict[str, float] = 0.0, horizon: int = 5) -> dict[str, Any]:
    if not rows:
        return {"n": 0, "hit_rate": None, "avg_gross_excess": None, "avg_excess": None, "t_stat": None, "annualized_ir": None}
    eff_horizon = max(1, int(horizon))
    gross = [float(r["excess"]) for r in rows]
    costs = [float(cost.get(str(r.get("market") or "").upper(), 0.15)) if isinstance(cost, dict) else float(cost) for r in rows]
    net = [x - c for x, c in zip(gross, costs)]
    grouped: dict[str, list[float]] = defaultdict(list)
    for row, value in zip(rows, net):
        grouped[str(row["trade_date"])].append(value)
    daily = [statistics.fmean(grouped[d]) for d in sorted(grouped)]
    stdev = statistics.stdev(daily) if len(daily) > 1 else 0.0
    ir = statistics.fmean(daily) / stdev * math.sqrt(252.0 / eff_horizon) if stdev > 0 else None
    return {"n": len(rows), "hit_rate": sum(x > 0 for x in gross) / len(gross),
            "avg_gross_excess": statistics.fmean(gross), "avg_excess": statistics.fmean(net),
            "t_stat": _nw_t_stat(daily, horizon=eff_horizon), "annualized_ir": ir}


def collect_rows(conn: Any, market: str = "ALL", window_days: int = 90) -> tuple[list[dict[str, Any]], dict[str, Any]]:
    pick_cols, item_cols, back_cols = (_columns(conn, t) for t in ("market_stock_pick", "market_stock_pick_item", "algo_pick_backtest"))
    required = ({"pick_id", "trade_date"} <= pick_cols and {"item_id", "pick_id", "symbol", "market", "recommendation"} <= item_cols and {"item_id"} <= back_cols)
    if not required:
        return [], {"missing_schema": True, "available_horizons": []}
    horizons = [h for h in (5, 10) if {f"ret_{h}d", f"bench_{h}d"} <= back_cols]
    select = ["p.pick_id AS pick_id", "i.item_id AS item_id", "p.trade_date AS trade_date",
              *(f"p.{c} AS pick_{c}" for c in ("run_time", "create_time") if c in pick_cols),
              *(f"i.{c} AS {c}" for c in ("symbol", "market", "recommendation", "source", "rule_recommendation", "pre_debate_recommendation", "debate_downgraded") if c in item_cols),
              *(f"b.{c} AS {c}" for c in ("ret_5d", "bench_5d", "ret_10d", "bench_10d") if c in back_cols)]
    placeholder = "?" if isinstance(conn, sqlite3.Connection) else "%s"
    params: list[Any] = []
    where = []
    if market != "ALL":
        where.append(f"i.market={placeholder}"); params.append(market)
    where.append(f"p.trade_date >= (SELECT MIN(trade_date) FROM (SELECT DISTINCT trade_date FROM market_stock_pick ORDER BY trade_date DESC LIMIT {int(window_days)}) recent)")
    sql = f"SELECT {', '.join(select)} FROM market_stock_pick p JOIN market_stock_pick_item i ON i.pick_id=p.pick_id LEFT JOIN algo_pick_backtest b ON b.item_id=i.item_id WHERE {' AND '.join(where)} ORDER BY p.trade_date,p.pick_id,i.item_id"
    rows = _rows(conn, sql, tuple(params))
    impact_cols = _columns(conn, "sentiment_entity_impact")
    impacts = []
    needed = {"symbol", "market", "event_time", "high_risk", "revoked"} <= impact_cols
    if needed:
        icols = [c for c in ("symbol", "market", "event_time", "high_risk", "revoked") if c in impact_cols]
        earliest = min((_day(row.get("trade_date")) for row in rows if _day(row.get("trade_date")) is not None), default=None)
        params = []
        where = ["high_risk=1", "revoked=0"]
        if earliest is not None:
            where.append(f"event_time >= {placeholder}"); params.append((earliest - timedelta(days=1)).isoformat())
        if market != "ALL":
            where.append(f"market={placeholder}"); params.append(market)
        impacts = _rows(conn, f"SELECT {', '.join(icols)} FROM sentiment_entity_impact WHERE {' AND '.join(where)}", tuple(params))
    flagged = set()
    by_key: dict[tuple[str, str], list[datetime]] = defaultdict(list)
    for event in impacts:
        evtime = _dt(event.get("event_time"))
        if evtime:
            by_key[(str(event.get("market") or "").upper(), str(event.get("symbol") or "").upper())].append(evtime)
    for r in rows:
        decision = _dt(r.get("pick_run_time") or r.get("pick_create_time"))
        if decision is None and (d := _day(r.get("trade_date"))):
            decision = _market_close_cutoff_utc(d, str(r.get("market") or ""))
        if decision:
            key = (str(r.get("market") or "").upper(), str(r.get("symbol") or "").upper())
            if any(decision - timedelta(hours=24) <= t <= decision for t in by_key.get(key, ())):
                flagged.add(r["item_id"])
    for r in rows:
        r["high_risk_24h"] = r.get("item_id") in flagged
        for h in horizons:
            ret, bench = _num(r.get(f"ret_{h}d")), _num(r.get(f"bench_{h}d"))
            r[f"excess_{h}d"] = ret - bench if ret is not None and bench is not None else None
    return rows, {"missing_schema": False, "available_horizons": horizons, "has_rule": "rule_recommendation" in item_cols,
                  "has_pre_debate": "pre_debate_recommendation" in item_cols, "has_debate": {"pre_debate_recommendation", "debate_downgraded"} <= item_cols,
                  "has_high_risk": needed, "high_risk_filter_available": needed}


def evaluate(conn: Any, market: str = "ALL", window_days: int = 90, horizon: int = 5) -> dict[str, Any]:
    rows, schema = collect_rows(conn, market, window_days)
    if horizon not in schema.get("available_horizons", []):
        return {"market": market, "horizon": horizon, "schema": schema, "layers": {}, "cost_sensitivity": {}}
    usable = [r for r in rows if r.get(f"excess_{horizon}d") is not None]
    for r in usable:
        r["excess"] = r[f"excess_{horizon}d"]
    rule = [r for r in usable if str(r.get("rule_recommendation") or "") in POSITIVE] if schema.get("has_rule") else []
    ai_col = "pre_debate_recommendation" if schema.get("has_pre_debate") else "recommendation"
    ai = [r for r in usable if str(r.get(ai_col) or "") in POSITIVE]
    final = [r for r in usable if str(r.get("recommendation") or "") in POSITIVE]
    clean = [r for r in final if not r["high_risk_24h"]] if schema.get("high_risk_filter_available") else []
    market_set = {str(r.get("market") or "").upper() for r in final}
    base_cost = BASE_COST.get(market, 0.15) if market != "ALL" else (statistics.fmean(BASE_COST.get(m, 0.15) for m in market_set) if market_set else 0.15)
    layers = {"rule_baseline": _metrics(rule, BASE_COST, horizon=horizon), "ai_override": _metrics(ai, BASE_COST, horizon=horizon),
              "debate_final": _metrics(final, BASE_COST, horizon=horizon),
              "debate_downgraded": _metrics([r for r in usable if bool(_num(r.get("debate_downgraded")) or 0)], 0.0, horizon=horizon) if schema.get("has_debate") else None,
              "high_risk_filtered": _metrics(clean, BASE_COST, horizon=horizon)}
    cost = {f"{mult:.2f}x": {"multiplier": mult, "base_cost_pct": base_cost,
             **_metrics(final, {m: c * mult for m, c in BASE_COST.items()}, horizon=horizon)} for mult in (1.0, 1.25, 1.5)}
    return {"market": market, "horizon": horizon, "window_days": window_days, "schema": schema,
            "layers": layers, "cost_sensitivity": cost}


def build_report(conn: Any, market: str = "ALL", window_days: int = 90, horizon: int = 5) -> dict[str, Any]:
    _, schema = collect_rows(conn, market, window_days)
    horizons = [horizon] + ([10] if horizon != 10 and 10 in schema.get("available_horizons", []) else [])
    return {"market": market, "window_days": window_days, "reports": [evaluate(conn, market, window_days, h) for h in horizons]}


def render_markdown(report: dict[str, Any]) -> str:
    lines = ["# 选股五层消融与成本压力测试", "", f"市场：{report['market']}；窗口：{report['window_days']} 个选股日"]
    labels = [("rule_baseline", "规则基线"), ("ai_override", "AI 覆写"), ("debate_final", "辩论终判"), ("debate_downgraded", "辩论降级标的"), ("high_risk_filtered", "24h 高危过滤")]
    for result in report["reports"]:
        lines += ["", f"## {result['horizon']}D", "", "| 层级 | n | 命中率 | 平均毛超额(%) | 平均净超额(%) | NW t | 年化 IR |", "|---|---:|---:|---:|---:|---:|---:|"]
        for key, label in labels:
            m = result.get("layers", {}).get(key)
            if m is None: continue
            vals = ["—" if m.get(k) is None else f"{m[k]:.4f}" for k in ("hit_rate", "avg_gross_excess", "avg_excess", "t_stat", "annualized_ir")]
            lines.append(f"| {label} | {m['n']} | {vals[0]} | {vals[1]} | {vals[2]} | {vals[3]} | {vals[4]} |")
        lines += ["", "成本压力矩阵（辩论终判组合）", "", "| 成本倍数 | 基准成本(%) | n | 平均净超额(%) |", "|---:|---:|---:|---:|"]
        for name, m in result.get("cost_sensitivity", {}).items():
            lines.append(f"| {name} | {m['base_cost_pct']:.3f} | {m['n']} | {m['avg_excess'] if m['avg_excess'] is not None else '—'} |")
    return "\n".join(lines) + "\n"


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--sqlite", help="SQLite 数据库文件")
    ap.add_argument("--market", choices=("ALL", *MARKETS), default="ALL")
    ap.add_argument("--window-days", type=int, default=90)
    ap.add_argument("--horizon", type=int, choices=(5, 10), default=5)
    ap.add_argument("--json-out")
    ap.add_argument("--md-out")
    ap.add_argument("--host", default=os.getenv("DB_HOST")); ap.add_argument("--port", type=int, default=int(os.getenv("DB_PORT", "3306")))
    ap.add_argument("--user", default=os.getenv("DB_USER")); ap.add_argument("--password", default=os.getenv("DB_PASSWORD")); ap.add_argument("--database", default=os.getenv("DB_NAME"))
    args = ap.parse_args(argv)
    if args.window_days < 1: ap.error("--window-days 必须大于 0")
    conn = None
    try:
        sqlite_mode = bool(args.sqlite)
        if sqlite_mode:
            conn = sqlite3.connect(f"file:{Path(args.sqlite).resolve()}?mode=ro", uri=True)
        elif args.host and args.database:
            try: import pymysql
            except ImportError as exc: raise RuntimeError("MySQL 只读连接需要可选依赖 pymysql") from exc
            conn = pymysql.connect(host=args.host, port=args.port, user=args.user, password=args.password, database=args.database, charset="utf8mb4", read_timeout=30, cursorclass=pymysql.cursors.DictCursor)
            with conn.cursor() as cur:
                cur.execute("SET SESSION TRANSACTION READ ONLY")
            conn.begin()
        else:
            ap.error("指定 --sqlite 或通过 DB_HOST/DB_USER/DB_PASSWORD/DB_NAME 配置 MySQL")
        report = build_report(conn, args.market, args.window_days, args.horizon)
        rendered = json.dumps(report, ensure_ascii=False, indent=2, allow_nan=False, default=str)
        if args.json_out: Path(args.json_out).write_text(rendered + "\n", encoding="utf-8")
        if args.md_out: Path(args.md_out).write_text(render_markdown(report), encoding="utf-8")
        print(render_markdown(report), end="")
        return 0
    except Exception as exc:
        print(f"报告生成失败：{exc}", file=sys.stderr); return 1
    finally:
        if conn is not None: conn.close()


if __name__ == "__main__":
    raise SystemExit(main())
