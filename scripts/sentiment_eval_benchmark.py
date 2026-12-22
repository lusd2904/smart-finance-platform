#!/usr/bin/env python3
"""按发布时间切分舆情标注集并评估实体、事件、情绪与高风险门控。"""
from __future__ import annotations

import argparse
import json
import os
import re
import sqlite3
from collections import defaultdict
from datetime import datetime
from pathlib import Path
from typing import Any

EVENTS = ("earnings_beat", "earnings_miss", "guidance_up", "guidance_down", "regulatory_probe", "litigation", "delisting_risk", "shareholder_reduce", "buyback", "ma", "policy", "supply_chain", "rumor", "general")
SENTIMENTS = ("positive", "negative", "neutral")


def load_jsonl(path: str | Path) -> list[dict[str, Any]]:
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f if line.strip()]


def _time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def _tokens(title: str) -> set[str]:
    tokens: set[str] = set()
    for part in re.findall(r"[a-z0-9]+|[\u4e00-\u9fff]+", title.lower()):
        if re.fullmatch(r"[\u4e00-\u9fff]+", part):
            tokens.update(part[i:i + 2] for i in range(max(1, len(part) - 1)))
            if len(part) == 1:
                tokens.add(part)
        else:
            tokens.add(part)
    return tokens


def _similar(a: str, b: str) -> bool:
    x, y = _tokens(a), _tokens(b)
    return bool(x and y and len(x & y) / len(x | y) >= 0.72)


def time_split(samples: list[dict[str, Any]], train_ratio: float = 0.7, validation_ratio: float = 0.15) -> dict[str, list[dict[str, Any]]]:
    if not 0 < train_ratio < 1 or not 0 <= validation_ratio < 1 or train_ratio + validation_ratio >= 1:
        raise ValueError("切分比例无效")
    ordered = sorted(samples, key=lambda x: (_time(x["pub_time"]), x["id"]))
    # Explicit reprint ids and near-identical titles are one indivisible component.
    parent = list(range(len(ordered)))
    def root(i: int) -> int:
        while parent[i] != i:
            parent[i] = parent[parent[i]]; i = parent[i]
        return i
    def union(i: int, j: int) -> None:
        a, b = root(i), root(j)
        if a != b: parent[b] = a
    by_group: dict[str, int] = {}
    for i, sample in enumerate(ordered):
        group = sample.get("reprint_group")
        if group:
            if group in by_group: union(i, by_group[group])
            by_group[group] = i
    for i in range(len(ordered)):
        for j in range(i):
            if _similar(ordered[i].get("title", ""), ordered[j].get("title", "")): union(i, j)
    components: dict[int, list[int]] = defaultdict(list)
    for i in range(len(ordered)):
        components[root(i)].append(i)
    n = len(ordered)
    boundaries = [int(n * train_ratio), int(n * (train_ratio + validation_ratio))]
    # Move each boundary forward over any indivisible reprint component it cuts.
    changed = True
    while changed:
        changed = False
        for boundary_idx in range(2):
            boundary = boundaries[boundary_idx]
            for positions in components.values():
                first, last = min(positions), max(positions) + 1
                if first < boundary < last:
                    boundaries[boundary_idx] = last
                    changed = True
            if boundary_idx == 1 and boundaries[1] < boundaries[0]:
                boundaries[1] = boundaries[0]
                changed = True
    out = {"train": [], "validation": [], "test": []}
    a, b = boundaries
    for i, item in enumerate(ordered):
        split = "train" if i < a else ("validation" if i < b else "test")
        out[split].append(item)
    verify_no_leakage(out)
    return out


def verify_no_leakage(splits: dict[str, list[dict[str, Any]]]) -> None:
    seen_groups: dict[str, str] = {}; seen_titles: list[tuple[str, str]] = []
    for split, rows in splits.items():
        for row in rows:
            group = row.get("reprint_group")
            if group and group in seen_groups and seen_groups[group] != split:
                raise ValueError(f"reprint_group 泄漏: {group}")
            if group: seen_groups[group] = split
            for title, other_split in seen_titles:
                if split != other_split and _similar(row.get("title", ""), title): raise ValueError("近似标题跨切分泄漏")
            seen_titles.append((row.get("title", ""), split))


def _prf(tp: int, fp: int, fn: int) -> dict[str, float]:
    p = tp / (tp + fp) if tp + fp else 0.0; r = tp / (tp + fn) if tp + fn else 0.0
    return {"precision": p, "recall": r, "f1": 2*p*r/(p+r) if p+r else 0.0}


def _macro_f1(y_true: list[str], y_pred: list[str], labels: tuple[str, ...]) -> float:
    labels = tuple(sorted(set(y_true) | set(y_pred))) or labels
    scores=[]
    for label in labels:
        tp=sum(a==label and b==label for a,b in zip(y_true,y_pred)); fp=sum(a!=label and b==label for a,b in zip(y_true,y_pred)); fn=sum(a==label and b!=label for a,b in zip(y_true,y_pred))
        scores.append(_prf(tp,fp,fn)["f1"])
    return sum(scores)/len(scores) if scores else 0.0


def evaluate(samples: list[dict[str, Any]], predictions: dict[str, dict[str, Any]], thresholds: dict[str, float] | None = None) -> dict[str, Any]:
    thresholds = thresholds or {"entity_precision": .99, "high_risk_precision": .95, "high_risk_recall": .85}
    result: dict[str, Any] = {}; groups: dict[str, list[dict[str, Any]]] = defaultdict(list)
    for market in ("US", "HK", "CN"): groups[market]  # Empty market buckets fail closed.
    for sample in samples: groups[sample["market"]].append(sample)
    groups["ALL"] = samples
    for market, rows in groups.items():
        tp=fp=fn=0; et=[]; ep=[]; st=[]; sp=[]; hr_tp=hr_fp=hr_fn=0; covered=0
        for row in rows:
            pred=predictions.get(row["id"], {}); covered += bool(pred)
            gold={(e["market"],e["symbol"]) for e in row.get("gold_entities",[])}
            guess={(e.get("market"),e.get("symbol")) for e in pred.get("entities",[])}
            tp+=len(gold&guess); fp+=len(guess-gold); fn+=len(gold-guess)
            et.append(row.get("gold_event_type","general")); ep.append(pred.get("event_type","general"))
            st.append(row.get("gold_sentiment","neutral")); sp.append(pred.get("sentiment","neutral"))
            actual=bool(row.get("gold_high_risk")); predicted=bool(pred.get("high_risk",False))
            hr_tp+=actual and predicted; hr_fp+=(not actual) and predicted; hr_fn+=actual and (not predicted)
        ent=_prf(tp,fp,fn); hr=_prf(hr_tp,hr_fp,hr_fn)
        metrics={"sample_count":len(rows),"entity_precision":ent["precision"],"entity_recall":ent["recall"],"event_macro_f1":_macro_f1(et,ep,EVENTS),"sentiment_macro_f1":_macro_f1(st,sp,SENTIMENTS),"high_risk_precision":hr["precision"],"high_risk_recall":hr["recall"],"coverage":covered/len(rows) if rows else 0.0}
        metrics["gate_passed"] = bool(rows) and metrics["entity_precision"] >= thresholds["entity_precision"] and metrics["high_risk_precision"] >= thresholds["high_risk_precision"] and metrics["high_risk_recall"] >= thresholds["high_risk_recall"]
        result[market]=metrics
    return {"thresholds":thresholds,"markets":result}


def render_markdown(report: dict[str, Any]) -> str:
    lines=["# 舆情评测报告","","| 市场 | 样本 | 实体 P/R | 事件 Macro-F1 | 情绪 Macro-F1 | 高风险 P/R | 覆盖率 | 门控 |","|---|---:|---:|---:|---:|---:|---:|---|"]
    for m,x in report["markets"].items(): lines.append(f"| {m} | {x['sample_count']} | {x['entity_precision']:.3f}/{x['entity_recall']:.3f} | {x['event_macro_f1']:.3f} | {x['sentiment_macro_f1']:.3f} | {x['high_risk_precision']:.3f}/{x['high_risk_recall']:.3f} | {x['coverage']:.3f} | {'通过' if x['gate_passed'] else '拦阻'} |")
    return "\n".join(lines+["",f"门槛：`{json.dumps(report['thresholds'], ensure_ascii=False)}`",""])


def write_report(conn: Any, sqlite_mode: bool, report: dict[str, Any]) -> None:
    """Replace summary rows for this dataset/model/prompt key idempotently."""
    dataset, model, prompt = str(report["dataset_version"]), str(report["model_name"]), str(report["prompt_version"])
    placeholder = "?" if sqlite_mode else "%s"
    cur = conn.cursor()
    cur.execute(
        f"DELETE FROM sentiment_eval_run WHERE dataset_version={placeholder} AND model_name={placeholder} AND prompt_version={placeholder}",
        (dataset, model, prompt),
    )
    sql = """INSERT INTO sentiment_eval_run
      (dataset_version,model_name,prompt_version,market,sample_count,entity_precision,entity_recall,
       event_macro_f1,sentiment_macro_f1,high_risk_precision,high_risk_recall,gate_passed,metrics_json)
      VALUES (""" + ",".join([placeholder] * 13) + ")"
    for market, metrics in report["markets"].items():
        cur.execute(sql, (dataset, model, prompt, market, metrics["sample_count"], metrics["entity_precision"], metrics["entity_recall"], metrics["event_macro_f1"], metrics["sentiment_macro_f1"], metrics["high_risk_precision"], metrics["high_risk_recall"], int(metrics["gate_passed"]), json.dumps(metrics, ensure_ascii=False, allow_nan=False)))
    conn.commit()


def main(argv: list[str] | None = None) -> int:
    ap=argparse.ArgumentParser(description=__doc__); ap.add_argument("dataset"); ap.add_argument("predictions"); ap.add_argument("--dataset-version",default=None); ap.add_argument("--model-name",default="unknown"); ap.add_argument("--prompt-version",default="unknown"); ap.add_argument("--train-ratio",type=float,default=.7); ap.add_argument("--validation-ratio",type=float,default=.15); ap.add_argument("--json-out",default="sentiment-eval.json"); ap.add_argument("--markdown-out",default="sentiment-eval.md"); ap.add_argument("--entity-precision",type=float,default=.99); ap.add_argument("--high-risk-precision",type=float,default=.95); ap.add_argument("--high-risk-recall",type=float,default=.85); ap.add_argument("--write-db",action="store_true"); ap.add_argument("--sqlite-db"); ap.add_argument("--host",default=os.getenv("DB_HOST")); ap.add_argument("--port",type=int,default=int(os.getenv("DB_PORT","3306"))); ap.add_argument("--user",default=os.getenv("DB_USER")); ap.add_argument("--password",default=os.getenv("DB_PASSWORD")); ap.add_argument("--database",default=os.getenv("DB_NAME")); args=ap.parse_args(argv)
    samples=load_jsonl(args.dataset); preds={x["id"]:x for x in load_jsonl(args.predictions)}; splits=time_split(samples,args.train_ratio,args.validation_ratio); report=evaluate(splits["test"],preds,{"entity_precision":args.entity_precision,"high_risk_precision":args.high_risk_precision,"high_risk_recall":args.high_risk_recall}); report["split_counts"]={k:len(v) for k,v in splits.items()}; report["dataset_version"]=args.dataset_version or Path(args.dataset).stem; report["model_name"]=args.model_name; report["prompt_version"]=args.prompt_version
    conn = None
    try:
        if args.write_db:
            if args.sqlite_db:
                conn = sqlite3.connect(args.sqlite_db)
            elif args.host and args.database:
                import pymysql
                conn = pymysql.connect(host=args.host,port=args.port,user=args.user,password=args.password,database=args.database,charset="utf8mb4")
            else:
                ap.error("--write-db 需要 --sqlite-db 或 DB_HOST/DB_NAME")
            write_report(conn, isinstance(conn, sqlite3.Connection), report)
        Path(args.json_out).write_text(json.dumps(report,ensure_ascii=False,indent=2)+"\n",encoding="utf-8"); Path(args.markdown_out).write_text(render_markdown(report),encoding="utf-8"); print(f"评测完成: {args.json_out}, {args.markdown_out}"); return 0

    finally:
        if conn is not None: conn.close()

if __name__ == "__main__": raise SystemExit(main())
