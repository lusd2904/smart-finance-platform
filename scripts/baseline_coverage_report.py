#!/usr/bin/env python3
"""导出选股基线与行情/舆情数据覆盖巡检报告。仅依赖标准库，MySQL 可选 pymysql。"""
from __future__ import annotations

import argparse
import json
import sqlite3
import sys
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

MARKETS = ("US", "HK", "CN")


def _utc_now() -> datetime:
    return datetime.now(timezone.utc)


def _dict_rows(conn: Any, sql: str, params: tuple = ()) -> list[dict[str, Any]]:
    try:
        cur = conn.cursor()
        cur.execute(sql, params)
        rows = cur.fetchall()
        if not rows:
            return []
        if isinstance(rows[0], dict):
            return rows
        names = [d[0] for d in cur.description]
        return [dict(zip(names, row)) for row in rows]
    except Exception:
        return []


def _columns(conn: Any, table: str) -> set[str]:
    rows = _dict_rows(conn, f"SELECT * FROM {table} LIMIT 0")
    if rows:
        return set(rows[0])
    try:
        cur = conn.cursor()
        cur.execute(f"SELECT * FROM {table} LIMIT 0")
        return {d[0] for d in cur.description or []}
    except Exception:
        return set()


def _first(cols: set[str], *names: str) -> str | None:
    return next((n for n in names if n in cols), None)


def collect_report(conn: Any) -> dict[str, Any]:
    report: dict[str, Any] = {"generated_at": _utc_now().isoformat(timespec="seconds").replace("+00:00", "Z"), "markets": {}, "sentiment": {}, "promotion": {}}
    evcols = _columns(conn, "algo_ml_model_eval")
    picks = _columns(conn, "algo_ml_prediction")
    for market in MARKETS:
        market_data: dict[str, Any] = {"evals": {}, "selected_symbols": {}}
        for h in (5, 10):
            placeholder = "?" if isinstance(conn, sqlite3.Connection) else "%s"
            model_filter = " AND model_name='ensemble'" if "model_name" in evcols else ""
            eval_sql = f"SELECT * FROM algo_ml_model_eval WHERE market={placeholder} AND horizon={placeholder}{model_filter} ORDER BY as_of DESC LIMIT 1"
            eval_rows = _dict_rows(conn, eval_sql, (market, h))
            row = eval_rows[0] if eval_rows else {}
            metrics = {key: row.get(key) for key in ("rank_ic_mean", "dsr", "raw_brier", "calibrated_brier", "psi_max", "psi_status", "fold_metrics_json", "sample_days", "gate_passed", "as_of") if key in row}
            market_data["evals"][f"{h}D"] = metrics
            if picks and {"market", "horizon", "trade_date", "symbol"}.issubset(picks):
                as_of = row.get("as_of")
                if as_of:
                    sql = "SELECT * FROM algo_ml_prediction WHERE market=? AND horizon=? AND trade_date=? ORDER BY symbol" if isinstance(conn, sqlite3.Connection) else "SELECT * FROM algo_ml_prediction WHERE market=%s AND horizon=%s AND trade_date=%s ORDER BY symbol"
                    params = (market, h, as_of)
                else:
                    sql = "SELECT * FROM algo_ml_prediction WHERE market=? AND horizon=? AND trade_date=(SELECT MAX(trade_date) FROM algo_ml_prediction WHERE market=? AND horizon=?) ORDER BY symbol" if isinstance(conn, sqlite3.Connection) else "SELECT * FROM algo_ml_prediction WHERE market=%s AND horizon=%s AND trade_date=(SELECT MAX(trade_date) FROM algo_ml_prediction WHERE market=%s AND horizon=%s) ORDER BY symbol"
                    params = (market, h, market, h)
                market_data["selected_symbols"][f"{h}D"] = _dict_rows(conn, sql, params)
            else:
                market_data["selected_symbols"][f"{h}D"] = []
        report["markets"][market] = market_data

    price_cols = _columns(conn, "market_price_history_daily")
    if price_cols and {"market", "trade_date", "symbol"}.issubset(price_cols):
        for market in MARKETS:
            zero_col = _first(price_cols, "volume", "turnover")
            missing_col = _first(price_cols, "close_price", "close")
            zero_expr = f"SUM(CASE WHEN COALESCE({zero_col},0)=0 THEN 1 ELSE 0 END)" if zero_col else "0"
            missing_expr = f"SUM(CASE WHEN {missing_col} IS NULL THEN 1 ELSE 0 END)" if missing_col else "0"
            sql = f"SELECT trade_date, COUNT(DISTINCT symbol) AS symbols, {zero_expr} AS zero_volume, {missing_expr} AS missing_prices, COUNT(*) AS rows FROM market_price_history_daily WHERE market=? GROUP BY trade_date ORDER BY trade_date" if isinstance(conn, sqlite3.Connection) else f"SELECT trade_date, COUNT(DISTINCT symbol) AS symbols, {zero_expr} AS zero_volume, {missing_expr} AS missing_prices, COUNT(*) AS rows FROM market_price_history_daily WHERE market=%s GROUP BY trade_date ORDER BY trade_date"
            days = _dict_rows(conn, sql, (market,))
            total_rows = sum(int(d.get("rows") or 0) for d in days)
            miss_rows = sum(int(d.get("missing_prices") or 0) for d in days)
            symbol_dates = _dict_rows(conn, f"SELECT symbol, MIN(trade_date) AS first_date, MAX(trade_date) AS last_date FROM market_price_history_daily WHERE market='{{market}}' GROUP BY symbol".format(market=market))
            latest = days[-1]["trade_date"] if days else None
            earliest = days[0]["trade_date"] if days else None
            report["markets"][market]["price_history"] = {"start": earliest, "end": latest, "days": days, "zero_volume_ratio": sum(int(d.get("zero_volume") or 0) for d in days)/total_rows if total_rows else None, "missing_price_ratio": miss_rows/total_rows if total_rows else None, "suspected_ipo_first_appearance_count": sum(d.get("first_date") > earliest for d in symbol_dates) if earliest else 0, "left_censored_first_appearance_count": sum(d.get("first_date") == earliest for d in symbol_dates) if earliest else 0, "suspected_delisted_count": sum(d.get("last_date") != latest for d in symbol_dates) if latest else 0}
    universe_table = "algo_ml_universe_snapshot"
    universe_cols = _columns(conn, universe_table)
    use_algo_universe = bool(universe_cols)
    if not universe_cols:
        universe_table = "quant_universe_snapshot"
        universe_cols = _columns(conn, universe_table)
    if universe_cols and "market" in universe_cols:
        date_col = _first(universe_cols, "trade_date", "as_of_date", "as_of", "snapshot_date")
        if date_col:
            for m in MARKETS:
                table = universe_table
                eligible_clause = " AND eligible=1" if "eligible" in universe_cols else ""
                symbol_count = "COUNT(DISTINCT symbol)" if "symbol" in universe_cols else "COUNT(*)"
                sql = f"SELECT MIN({date_col}) AS start, MAX({date_col}) AS end, COUNT(DISTINCT {date_col}) AS covered_days, {symbol_count} AS rows FROM {table} WHERE market=?{eligible_clause}" if isinstance(conn, sqlite3.Connection) else f"SELECT MIN({date_col}) AS start, MAX({date_col}) AS end, COUNT(DISTINCT {date_col}) AS covered_days, {symbol_count} AS rows FROM {table} WHERE market=%s{eligible_clause}"
                summary = (_dict_rows(conn, sql, (m,)) or [{}])[0]
                day_sql = f"SELECT {date_col} AS trade_date, {symbol_count} AS rows FROM {table} WHERE market=?{eligible_clause} GROUP BY {date_col} ORDER BY {date_col}" if isinstance(conn, sqlite3.Connection) else f"SELECT {date_col} AS trade_date, {symbol_count} AS rows FROM {table} WHERE market=%s{eligible_clause} GROUP BY {date_col} ORDER BY {date_col}"
                summary["days"] = _dict_rows(conn, day_sql, (m,))
                counts = [int(day.get("rows") or 0) for day in summary["days"]]
                baseline = sorted(counts[-20:])
                median = baseline[len(baseline)//2] if baseline else 0
                latest = counts[-1] if counts else 0
                ratio = latest / median if median else 0.0
                summary["coverage_ratio_vs_20d_median"] = ratio
                if use_algo_universe:
                    summary["completeness_status"] = "covered" if ratio >= 0.8 and len(counts) >= 20 else "insufficient_coverage"
                    summary["automatic_promotion_allowed"] = ratio >= 0.8 and len(counts) >= 20
                else:
                    summary["completeness_status"] = "unknown_without_authoritative_point_in_time_membership"
                    summary["automatic_promotion_allowed"] = False
                report["markets"][m]["quant_universe_snapshot"] = summary
    promotion_markets = [report["markets"].get(m, {}).get("quant_universe_snapshot", {}).get("automatic_promotion_allowed", False) for m in MARKETS]
    report["promotion"] = {"automatic_promotion_allowed": bool(promotion_markets) and all(promotion_markets), "coverage_by_market": {m: report["markets"].get(m, {}).get("quant_universe_snapshot", {}).get("automatic_promotion_allowed", False) for m in MARKETS}, "reason": "覆盖不足的市场不可用于自动晋升；需所有市场点时股票池覆盖率达到近20日中位数的80%且至少覆盖20个交易日"}

    news = _columns(conn, "sentiment_news")
    n: dict[str, Any] = {}
    if news:
        pub = _first(news, "pub_time")
        created = _first(news, "create_time")
        analyzed = _first(news, "analyzed_time", "analysis_time", "update_time")
        if pub:
            n["empty_pub_time_ratio"] = (_dict_rows(conn, f"SELECT AVG(CASE WHEN {pub} IS NULL THEN 1.0 ELSE 0.0 END) AS ratio FROM sentiment_news") or [{}])[0].get("ratio")
        if created and analyzed:
            elapsed = f"(julianday({analyzed})-julianday({created}))*24" if isinstance(conn, sqlite3.Connection) else f"TIMESTAMPDIFF(MICROSECOND, {created}, {analyzed})/3600000000"
            n["ingest_to_analysis"] = (_dict_rows(conn, f"SELECT AVG({elapsed}) AS avg_hours, MAX({elapsed}) AS max_hours FROM sentiment_news WHERE {analyzed} IS NOT NULL AND {created} IS NOT NULL") or [{}])[0]
        elif created and "news_id" in news:
            analysis_cols = _columns(conn, "sentiment_analysis")
            if {"news_ids", "create_time"}.issubset(analysis_cols):
                if isinstance(conn, sqlite3.Connection):
                    join = "instr(',' || a.news_ids || ',', ',' || CAST(n.news_id AS TEXT) || ',') > 0"
                    elapsed = "(julianday(a.create_time)-julianday(n.create_time))*24"
                else:
                    join = "FIND_IN_SET(CAST(n.news_id AS CHAR), REPLACE(a.news_ids, ' ', '')) > 0"
                    elapsed = "TIMESTAMPDIFF(MICROSECOND, n.create_time, a.create_time)/3600000000"
                    time_limit = " AND n.create_time >= datetime('now','-14 days')" if isinstance(conn, sqlite3.Connection) else " AND n.create_time >= DATE_SUB(CURRENT_TIMESTAMP, INTERVAL 14 DAY)"
                    n["ingest_to_analysis"] = (_dict_rows(conn, f"SELECT AVG({elapsed}) AS avg_hours, MAX({elapsed}) AS max_hours FROM sentiment_news n JOIN sentiment_analysis a ON {join} WHERE n.create_time IS NOT NULL AND a.create_time IS NOT NULL{time_limit}") or [{}])[0]
    report["sentiment"]["news"] = n
    cluster_cols = _columns(conn, "sentiment_event_cluster")
    if cluster_cols and "absa_status" in cluster_cols:
        report["sentiment"]["absa_status_counts"] = _dict_rows(conn, "SELECT absa_status, COUNT(*) AS count FROM sentiment_event_cluster GROUP BY absa_status")
        if "create_time" in cluster_cols:
            age = "(julianday('now')-julianday(create_time))*24" if isinstance(conn, sqlite3.Connection) else "TIMESTAMPDIFF(SECOND, create_time, CURRENT_TIMESTAMP)/3600"
            report["sentiment"]["pending_oldest_hours"] = (_dict_rows(conn, f"SELECT MAX({age}) AS hours FROM sentiment_event_cluster WHERE absa_status='pending'") or [{}])[0].get("hours")
    impact_cols, inst_cols = _columns(conn, "sentiment_entity_impact"), _columns(conn, "market_instrument")
    if impact_cols and inst_cols and {"symbol", "market"}.issubset(impact_cols) and {"symbol", "market"}.issubset(inst_cols):
        unmapped = (_dict_rows(conn, "SELECT COUNT(*) AS total, SUM(CASE WHEN i.instrument_id IS NULL THEN 1 ELSE 0 END) AS unmapped FROM sentiment_entity_impact e LEFT JOIN market_instrument i ON i.market=e.market AND i.symbol=e.symbol") or [{}])[0]
        unmapped["ratio"] = (unmapped.get("unmapped") or 0) / unmapped["total"] if unmapped.get("total") else None
        report["sentiment"]["unmapped_impact"] = unmapped
    return report


def render_markdown(report: dict[str, Any]) -> str:
    lines = ["# 数据覆盖与基线报告", "", f"生成时间：{report.get('generated_at', '')}", "", "## 自动晋升", "", report.get("promotion", {}).get("reason", "未评估"), "", "## 市场基线", "", "| 市场 | 周期 | RankIC | DSR | Brier | PSI | 样本日 | 门控 |", "|---|---:|---:|---:|---:|---:|---:|---:|"]
    for m, data in report.get("markets", {}).items():
        for h, row in data.get("evals", {}).items():
            lines.append(f"| {m} | {h} | {row.get('rank_ic_mean','')} | {row.get('dsr','')} | {row.get('calibrated_brier',row.get('raw_brier',''))} | {row.get('psi_max','')} | {row.get('sample_days','')} | {row.get('gate_passed','')} |")
    lines += ["", "## 舆情覆盖", "", "```json", json.dumps(report.get("sentiment", {}), ensure_ascii=False, indent=2, default=str), "```", ""]
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--sqlite-db", help="SQLite 数据库路径")
    ap.add_argument("--host"); ap.add_argument("--port", type=int, default=3306); ap.add_argument("--user"); ap.add_argument("--password"); ap.add_argument("--database")
    ap.add_argument("--dry-run", action="store_true", help="仅输出空报告模板")
    ap.add_argument("--json-out", default="baseline-coverage.json"); ap.add_argument("--markdown-out", default="baseline-coverage.md")
    args = ap.parse_args(argv)
    conn = None
    try:
        if args.sqlite_db:
            conn = sqlite3.connect(args.sqlite_db)
        elif args.host:
            try:
                import pymysql
            except ImportError as exc:
                raise RuntimeError("MySQL 直连需要可选依赖 pymysql") from exc
            conn = pymysql.connect(host=args.host, port=args.port, user=args.user, password=args.password, database=args.database, charset="utf8mb4")
        elif not args.dry_run:
            ap.error("指定 --sqlite-db、--host 或 --dry-run")
        data = collect_report(conn) if conn else {"generated_at": _utc_now().isoformat().replace("+00:00", "Z"), "markets": {m: {"evals": {}, "selected_symbols": {}} for m in MARKETS}, "sentiment": {}, "promotion": {"automatic_promotion_allowed": False, "reason": "覆盖不足的市场不可用于自动晋升；无法证实点时股票池完整性"}}
        Path(args.json_out).write_text(json.dumps(data, ensure_ascii=False, indent=2, default=str)+"\n", encoding="utf-8")
        Path(args.markdown_out).write_text(render_markdown(data), encoding="utf-8")
        print(f"JSON: {args.json_out}\nMarkdown: {args.markdown_out}")
        return 0
    except Exception as exc:
        print(f"报告生成失败：{exc}", file=sys.stderr); return 1
    finally:
        if conn is not None: conn.close()

if __name__ == "__main__":
    raise SystemExit(main())
