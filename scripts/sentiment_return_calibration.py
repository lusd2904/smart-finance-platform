#!/usr/bin/env python3
"""Calibrate sentiment event weights from point-in-time, industry-neutral returns."""

from __future__ import annotations

import argparse
import json
import math
import sqlite3
import statistics
import sys
from collections import defaultdict
from datetime import date, datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Iterable

HALF_LIFE_BUCKETS = (6, 24, 72, 168, 360, 720)


def _dict_rows(cursor: Any) -> list[dict[str, Any]]:
    names = [column[0] for column in cursor.description or ()]
    return [dict(zip(names, row)) for row in cursor.fetchall()]


def _table_exists(conn: Any, table: str, sqlite_mode: bool) -> bool:
    cur = conn.cursor()
    if sqlite_mode:
        cur.execute("SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (table,))
    else:
        cur.execute("SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=%s", (table,))
    return cur.fetchone() is not None


def _read_table(conn: Any, table: str, sqlite_mode: bool, cutoff: date | None = None) -> list[dict[str, Any]]:
    if not _table_exists(conn, table, sqlite_mode):
        return []
    cur = conn.cursor()
    cur.execute(f"SELECT * FROM `{table}` LIMIT 0")
    columns = {str(column[0]).lower() for column in (cur.description or ())}
    where: list[str] = []
    params: list[Any] = []
    placeholder = "?" if sqlite_mode else "%s"
    if cutoff is not None and table == "sentiment_entity_impact":
        if "event_time" in columns:
            where.append(f"event_time >= {placeholder}")
            params.append(cutoff.isoformat())
        if "revoked" in columns:
            where.append("COALESCE(revoked,0)=0")
    if cutoff is not None and table == "market_price_history_daily" and "trade_date" in columns:
        where.append(f"trade_date >= {placeholder}")
        params.append(cutoff.isoformat())
    query = f"SELECT * FROM `{table}`" + (" WHERE " + " AND ".join(where) if where else "")
    cur.execute(query, params)
    rows = _dict_rows(cur)
    return rows


def _read_relevant_prices(
    conn: Any, sqlite_mode: bool, impacts: list[dict[str, Any]],
    industry_rows: list[dict[str, Any]], cutoff: date, as_of: date, batch_size: int = 400,
) -> list[dict[str, Any]]:
    """Fetch event symbols and their same-market industry peers in bounded batches."""
    if not _table_exists(conn, "market_price_history_daily", sqlite_mode):
        return []
    peers_by_industry: dict[tuple[str, str], set[str]] = defaultdict(set)
    industry_by_symbol: dict[tuple[str, str], str] = {}
    for row in industry_rows:
        market, symbol = str(row.get("market") or ""), str(row.get("symbol") or "")
        industry = str(row.get("industry") or row.get("sub_industry") or "").strip()
        if market and symbol and industry:
            industry_by_symbol[(market, symbol)] = industry
            peers_by_industry[(market, industry)].add(symbol)
    wanted: set[tuple[str, str]] = set()
    for row in impacts:
        market, symbol = str(row.get("market") or ""), str(row.get("symbol") or "")
        if not market or not symbol:
            continue
        wanted.add((market, symbol))
        industry = industry_by_symbol.get((market, symbol))
        if industry:
            wanted.update((market, peer) for peer in peers_by_industry[(market, industry)])
    if not wanted:
        return []
    placeholder = "?" if sqlite_mode else "%s"
    factor_available = _table_exists(conn, "market_adj_factor", sqlite_mode)
    all_rows: list[dict[str, Any]] = []
    cur = conn.cursor()
    for market in sorted({market for market, _ in wanted}):
        symbols = sorted(symbol for mkt, symbol in wanted if mkt == market)
        for start in range(0, len(symbols), batch_size):
            batch = symbols[start:start + batch_size]
            marks = ",".join([placeholder] * len(batch))
            query = (
                f"SELECT * FROM market_price_history_daily WHERE market={placeholder} "
                f"AND symbol IN ({marks}) AND trade_date >= {placeholder} AND trade_date <= {placeholder}"
            )
            cur.execute(query, (market, *batch, cutoff.isoformat(), as_of.isoformat()))
            all_rows.extend(_dict_rows(cur))
    if not factor_available:
        return all_rows
    raw_keys = {
        (str(row.get("market") or ""), str(row.get("symbol") or ""))
        for row in all_rows if "|" not in str(row.get("source") or "")
    }
    factors: dict[tuple[str, str, date], float] = {}
    cur = conn.cursor()
    for market in sorted({m for m, _ in raw_keys}):
        symbols = sorted(s for m, s in raw_keys if m == market)
        for start in range(0, len(symbols), batch_size):
            batch = symbols[start:start + batch_size]
            marks = ",".join([placeholder] * len(batch))
            cur.execute(
                f"SELECT market,symbol,trade_date,total_adj_factor FROM market_adj_factor "
                f"WHERE market={placeholder} AND symbol IN ({marks}) AND trade_date <= {placeholder}",
                (market, *batch, as_of.isoformat()),
            )
            for row in _dict_rows(cur):
                day = _normal_date(row.get("trade_date"))
                factor = _finite_number(row.get("total_adj_factor"))
                if day is not None and factor is not None and factor > 0:
                    factors[(str(row["market"]), str(row["symbol"]), day)] = factor
    latest: dict[tuple[str, str], tuple[date, float]] = {}
    for (market, symbol, day), factor in factors.items():
        key = (market, symbol)
        if key not in latest or day > latest[key][0]:
            latest[key] = (day, factor)
    for row in all_rows:
        if "|" in str(row.get("source") or ""):
            continue
        market, symbol = str(row.get("market") or ""), str(row.get("symbol") or "")
        day = _normal_date(row.get("trade_date"))
        factor = factors.get((market, symbol, day)) if day else None
        latest_factor = latest.get((market, symbol), (None, None))[1]
        if factor is None or latest_factor is None or latest_factor <= 0:
            continue
        multiplier = factor / latest_factor
        for column in ("open_price", "close_price"):
            value = _finite_number(row.get(column))
            if value is not None:
                row[column] = value * multiplier
    return all_rows


def _normal_date(value: Any) -> date | None:
    if value is None:
        return None
    text = str(value)[:10]
    try:
        return date.fromisoformat(text)
    except ValueError:
        return None


def _finite_number(value: Any) -> float | None:
    try:
        number = float(value)
    except (TypeError, ValueError):
        return None
    return number if math.isfinite(number) else None


def _mean(values: Iterable[float]) -> float | None:
    data = list(values)
    return statistics.fmean(data) if data else None


def _t_stat(values: list[float]) -> float | None:
    if len(values) < 2:
        return None
    stdev = statistics.stdev(values)
    if stdev == 0:
        mean = statistics.fmean(values)
        return math.inf if mean > 0 else (-math.inf if mean < 0 else 0.0)
    return statistics.fmean(values) / (stdev / math.sqrt(len(values)))


def _half_life_hours(avg_1d: float | None, avg_5d: float | None, avg_10d: float | None) -> int:
    """Estimate directional signal decay from disjoint marginal window returns (0->1d, 1->5d, 5->10d)."""
    if avg_1d is None or avg_5d is None or avg_10d is None:
        return 24
    # Disjoint directional marginal returns across W1=(0,24h], W2=(24h,120h], W3=(120h,240h].
    p1 = max(0.0, float(avg_1d))
    p2 = max(0.0, float(avg_5d) - float(avg_1d))
    p3 = max(0.0, float(avg_10d) - float(avg_5d))
    total = p1 + p2 + p3
    if total <= 1e-12:
        return 6

    m1 = p1 / 1.0
    m2 = p2 / 4.0
    m3 = p3 / 5.0

    if m3 > 1e-12:
        if m2 > 1e-12:
            ratio = m3 / m2
            # Midpoint distance between W2 (72h) and W3 (180h) is 108h.
            estimate = 720.0 if ratio >= 1.0 else 108.0 * math.log(0.5) / math.log(ratio)
        elif m1 > 1e-12:
            ratio = m3 / m1
            # Midpoint distance between W1 (12h) and W3 (180h) is 168h.
            estimate = 720.0 if ratio >= 1.0 else 168.0 * math.log(0.5) / math.log(ratio)
        else:
            estimate = 360.0
    elif m2 > 1e-12:
        half_target = 0.5 * (p1 + p2)
        if p1 >= half_target:
            ratio = m2 / m1
            # Midpoint distance between W1 (12h) and W2 (72h) is 60h.
            estimate = 60.0 * math.log(0.5) / math.log(ratio) if 0.0 < ratio < 1.0 else 24.0 * (half_target / p1)
        else:
            estimate = 24.0 + 96.0 * (half_target - p1) / p2
    else:
        # All directional excess occurs on day 1 with zero continuation in days 2..10.
        estimate = 6.0

    estimate = min(720.0, max(6.0, estimate))
    return min(HALF_LIFE_BUCKETS, key=lambda bucket: abs(math.log(max(estimate, 1e-9) / bucket)))


def _industry_returns(
    market: str, industry: str | None, symbol: str, entry_day: date, exit_day: date,
    prices: dict[tuple[str, str, date], dict[str, Any]],
    symbols_by_industry: dict[tuple[str, str], set[str]],
) -> float | None:
    if not industry:
        return None
    peers = symbols_by_industry.get((market, industry), set()) - {symbol}
    returns: list[float] = []
    for peer in peers:
        start = prices.get((market, peer, entry_day))
        end = prices.get((market, peer, exit_day))
        op = _finite_number(start.get("open_price")) if start else None
        close = _finite_number(end.get("close_price")) if end else None
        if op and close is not None and op > 0:
            returns.append(close / op - 1.0)
    return statistics.fmean(returns) if returns else None


def collect_event_returns(
    impacts: list[dict[str, Any]], prices_rows: list[dict[str, Any]],
    industry_rows: list[dict[str, Any]], as_of: date,
) -> list[dict[str, Any]]:
    prices: dict[tuple[str, str, date], dict[str, Any]] = {}
    dates_by_market: dict[str, set[date]] = defaultdict(set)
    for row in prices_rows:
        market, symbol, trade_day = str(row.get("market") or ""), str(row.get("symbol") or ""), _normal_date(row.get("trade_date"))
        if trade_day is None or trade_day > as_of or not market or not symbol:
            continue
        prices[(market, symbol, trade_day)] = row
        dates_by_market[market].add(trade_day)

    industries: dict[tuple[str, str], str] = {}
    symbols_by_industry: dict[tuple[str, str], set[str]] = defaultdict(set)
    for row in industry_rows:
        market, symbol = str(row.get("market") or ""), str(row.get("symbol") or "")
        industry = str(row.get("industry") or row.get("sub_industry") or "").strip()
        if market and symbol and industry:
            industries[(market, symbol)] = industry
            symbols_by_industry[(market, industry)].add(symbol)

    out: list[dict[str, Any]] = []
    for impact in impacts:
        market, symbol = str(impact.get("market") or ""), str(impact.get("symbol") or "")
        event_day = _normal_date(impact.get("event_time"))
        sentiment = _finite_number(impact.get("sentiment"))
        if not market or not symbol or event_day is None or sentiment is None or event_day >= as_of:
            continue
        sign = (sentiment > 0) - (sentiment < 0)
        if sign == 0:
            continue
        market_days = sorted(day for day in dates_by_market.get(market, ()) if day > event_day)
        if len(market_days) < 10:
            continue
        entry_day = market_days[0]
        entry = prices.get((market, symbol, entry_day))
        open_price = _finite_number(entry.get("open_price")) if entry else None
        if open_price is None or open_price <= 0:
            continue
        industry = industries.get((market, symbol))
        if not industry:
            continue
        horizons: dict[int, float] = {}
        for horizon in (1, 5, 10):
            exit_day = market_days[horizon - 1]
            closing = prices.get((market, symbol, exit_day))
            close_price = _finite_number(closing.get("close_price")) if closing else None
            if close_price is None:
                continue
            stock_return = close_price / open_price - 1.0
            sector_return = _industry_returns(market, industry, symbol, entry_day, exit_day, prices, symbols_by_industry)
            if sector_return is None:
                continue
            horizons[horizon] = sign * (stock_return - sector_return)
        if len(horizons) == 3:
            out.append({
                "market": market, "symbol": symbol,
                "event_type": str(impact.get("event_type") or "general"),
                "event_time": str(impact.get("event_time") or ""),
                "directional_excess": {str(h): value for h, value in horizons.items()},
                "industry": industry or None, "entry_date": entry_day.isoformat(),
                "exit_dates": {str(h): market_days[h - 1].isoformat() for h in (1, 5, 10)},
            })
    return out


def calibrate_groups(event_returns: list[dict[str, Any]], as_of: str, min_samples: int = 15) -> list[dict[str, Any]]:
    grouped: dict[tuple[str, str], list[dict[str, Any]]] = defaultdict(list)
    for row in event_returns:
        grouped[(row["market"], row["event_type"])].append(row)
    results: list[dict[str, Any]] = []
    for (market, event_type), rows in sorted(grouped.items()):
        returns = {h: [float(row["directional_excess"][str(h)]) for row in rows] for h in (1, 5, 10)}
        avg1, avg5, avg10 = (_mean(returns[h]) for h in (1, 5, 10))
        tstat = _t_stat(returns[5])
        if tstat is not None and not math.isfinite(tstat):
            tstat = math.copysign(1e12, tstat)
        enough = len(rows) >= min_samples
        evidence = avg5 is not None and avg5 > 0 and tstat is not None and tstat >= 1.0
        calibrated = enough and not (avg5 is not None and avg5 <= 0 and (tstat is None or tstat < 1.0))
        if not enough or not calibrated:
            weight = 0.0
        else:
            weight = min(1.0, max(0.25, min(2.0, tstat or 0.0) / 2.0)) if evidence else 0.25
        results.append({
            "market": market, "event_type": event_type, "as_of": as_of,
            "sample_count": len(rows), "avg_excess_1d": avg1, "avg_excess_5d": avg5,
            "avg_excess_10d": avg10, "t_stat_5d": tstat,
            "recommended_weight": weight,
            "recommended_half_life_hours": _half_life_hours(avg1, avg5, avg10),
            "calibrated": int(calibrated), "details": rows,
        })
    return results


def run_calibration(conn: Any, sqlite_mode: bool, as_of: date, lookback_days: int, min_samples: int = 15) -> list[dict[str, Any]]:
    cutoff = as_of - timedelta(days=lookback_days)
    impacts = _read_table(conn, "sentiment_entity_impact", sqlite_mode, cutoff)
    # If revoked exists it was filtered above. Schemas predating revocation contain no such state.
    industries = _read_table(conn, "market_symbol_industry", sqlite_mode)
    prices = _read_relevant_prices(conn, sqlite_mode, impacts, industries, cutoff, as_of)
    returns = collect_event_returns(impacts, prices, industries, as_of)
    return calibrate_groups(returns, as_of.isoformat(), min_samples=min_samples)


def write_results(conn: Any, sqlite_mode: bool, results: list[dict[str, Any]], now: datetime | None = None) -> None:
    timestamp = (now or datetime.now(timezone.utc).replace(tzinfo=None)).strftime("%Y-%m-%d %H:%M:%S")
    if sqlite_mode:
        sql = """INSERT INTO sentiment_event_calibration
          (market,event_type,as_of,sample_count,avg_excess_1d,avg_excess_5d,avg_excess_10d,t_stat_5d,recommended_weight,recommended_half_life_hours,calibrated,detail_json,update_time)
          VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(market,event_type,as_of) DO UPDATE SET
          sample_count=excluded.sample_count,avg_excess_1d=excluded.avg_excess_1d,avg_excess_5d=excluded.avg_excess_5d,avg_excess_10d=excluded.avg_excess_10d,
          t_stat_5d=excluded.t_stat_5d,recommended_weight=excluded.recommended_weight,recommended_half_life_hours=excluded.recommended_half_life_hours,
          calibrated=excluded.calibrated,detail_json=excluded.detail_json,update_time=excluded.update_time"""
    else:
        sql = """INSERT INTO sentiment_event_calibration
          (market,event_type,as_of,sample_count,avg_excess_1d,avg_excess_5d,avg_excess_10d,t_stat_5d,recommended_weight,recommended_half_life_hours,calibrated,detail_json,update_time)
          VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON DUPLICATE KEY UPDATE
          sample_count=VALUES(sample_count),avg_excess_1d=VALUES(avg_excess_1d),avg_excess_5d=VALUES(avg_excess_5d),avg_excess_10d=VALUES(avg_excess_10d),
          t_stat_5d=VALUES(t_stat_5d),recommended_weight=VALUES(recommended_weight),recommended_half_life_hours=VALUES(recommended_half_life_hours),
          calibrated=VALUES(calibrated),detail_json=VALUES(detail_json),update_time=VALUES(update_time)"""
    values = []
    for row in results:
        values.append((row["market"], row["event_type"], row["as_of"], row["sample_count"], row["avg_excess_1d"], row["avg_excess_5d"], row["avg_excess_10d"], row["t_stat_5d"], row["recommended_weight"], row["recommended_half_life_hours"], row["calibrated"], json.dumps(row["details"], ensure_ascii=False, allow_nan=False), timestamp))
    cur = conn.cursor()
    cur.executemany(sql, values)
    conn.commit()


def rollout_config(results: list[dict[str, Any]]) -> dict[str, Any]:
    markets: dict[str, dict[str, Any]] = {}
    config: dict[str, Any] = {}
    for row in results:
        market, event = str(row["market"]), str(row["event_type"])
        value = float(row["recommended_weight"])
        half_life = float(row["recommended_half_life_hours"])
        markets.setdefault(market, {"event_types": {}, "half_life_hours": {}})
        markets[market]["event_types"][event] = value
        markets[market]["half_life_hours"][event] = half_life
        config[f"{market}:{event}"] = {
            "weight": value, "half_life_hours": half_life,
            "calibrated": bool(row["calibrated"]), "sample_count": row["sample_count"],
        }
    return {"default": 0.7, "markets": markets, "config": config, "module": "sentiment_weights",
            "as_of": results[0]["as_of"] if results else None}


def markdown_report(results: list[dict[str, Any]]) -> str:
    lines = ["# 舆情事件收益校准报告", "", "基于事件后 T+1 开盘至 T+1/T+5/T+10 收盘的方向性行业中性超额收益。", "",
             "| 市场 | 事件类型 | 样本 | 1日超额 | 5日超额 | 10日超额 | 5日 t 值 | 推荐权重 | 半衰期(小时) | 已校准 |",
             "|---|---|---:|---:|---:|---:|---:|---:|---:|:---:|"]
    for row in results:
        def fmt(value: Any) -> str:
            return "—" if value is None else f"{float(value):.4%}"
        tstat = "—" if row["t_stat_5d"] is None else f"{row['t_stat_5d']:.3f}"
        lines.append(f"| {row['market']} | {row['event_type']} | {row['sample_count']} | {fmt(row['avg_excess_1d'])} | {fmt(row['avg_excess_5d'])} | {fmt(row['avg_excess_10d'])} | {tstat} | {row['recommended_weight']:.2f} | {row['recommended_half_life_hours']} | {'是' if row['calibrated'] else '否'} |")
    lines.append("")
    return "\n".join(lines)


def _mysql_connection(args: argparse.Namespace) -> Any:
    try:
        import pymysql
    except ImportError as exc:
        raise RuntimeError("MySQL 连接需要安装 pymysql，或使用 --sqlite-db") from exc
    return pymysql.connect(host=args.host, port=args.port, user=args.user, password=args.password, database=args.database, charset="utf8mb4", autocommit=False)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="基于真实行业中性超额收益校准舆情事件权重与半衰期")
    parser.add_argument("--sqlite-db", help="SQLite 数据库文件（测试/离线使用）")
    parser.add_argument("--host", help="MySQL 主机；未提供时使用 --sqlite-db")
    parser.add_argument("--port", type=int, default=3306)
    parser.add_argument("--user", default="root")
    parser.add_argument("--password", default="")
    parser.add_argument("--database", default="sentiment-ai")
    parser.add_argument("--write-db", action="store_true", help="将结果写入 sentiment_event_calibration")
    parser.add_argument("--output-json", help="输出 rollout sentiment_weights JSON 配置")
    parser.add_argument("--output-md", help="输出中文 Markdown 报告")
    parser.add_argument("--as-of", default=date.today().isoformat(), help="校准数据截止日期 YYYY-MM-DD")
    parser.add_argument("--lookback-days", type=int, default=365)
    parser.add_argument("--min-samples", type=int, default=15)
    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        as_of = date.fromisoformat(args.as_of)
    except ValueError:
        print("--as-of 必须是 YYYY-MM-DD", file=sys.stderr)
        return 2
    if args.lookback_days < 1 or args.min_samples < 1:
        print("--lookback-days 与 --min-samples 必须为正数", file=sys.stderr)
        return 2
    sqlite_mode = bool(args.sqlite_db)
    if not sqlite_mode and not args.host:
        print("需要提供 --sqlite-db 或 --host", file=sys.stderr)
        return 2
    conn = sqlite3.connect(args.sqlite_db) if sqlite_mode else _mysql_connection(args)
    try:
        results = run_calibration(conn, sqlite_mode, as_of, args.lookback_days, args.min_samples)
        if args.write_db:
            write_results(conn, sqlite_mode, results)
        payload = rollout_config(results)
        if args.output_json:
            Path(args.output_json).write_text(json.dumps(payload, ensure_ascii=False, indent=2, allow_nan=False) + "\n", encoding="utf-8")
        if args.output_md:
            Path(args.output_md).write_text(markdown_report(results), encoding="utf-8")
        print(json.dumps(payload, ensure_ascii=False, indent=2, allow_nan=False))
        return 0
    except (sqlite3.Error, OSError, RuntimeError, ValueError) as exc:
        print(f"校准失败: {exc}", file=sys.stderr)
        return 1
    finally:
        conn.close()


if __name__ == "__main__":
    raise SystemExit(main())
