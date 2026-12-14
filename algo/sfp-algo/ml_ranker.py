#!/usr/bin/env python3
"""P6 轻量 ML 排序模型（时间衰减 Ridge + 轻量 LightGBM Ranker）、TreeSHAP/线性 SHAP 归因与 AI A/B 归因。

设计要点：
1. 所有特征严格采用无前视点时计算；特征分布 PSI 在中性化 Z-score 之前的原始截面指标上统计。
2. 训练与评估使用 Purged + Embargoed Walk-Forward CV、DSR 与 BH-FDR 多重检验校正、OOS Isotonic/Platt 校准。
3. 严格控制 LightGBM 单线程与浅树正则（max_depth=3, num_leaves=7, n_jobs=1），适配 512m 内存容器。
4. 缺表、无足够样本或依赖缺失时优雅降级/跳过，不阻塞既有 algo.py 任务主链路。
"""

from __future__ import annotations

import bisect
import datetime as dt
import json
import logging
import math
import re
import statistics
from typing import Any, Callable, Dict, List, Optional, Sequence, Tuple

try:
    import numpy as np
except ImportError:  # pragma: no cover
    np = None  # type: ignore[assignment]

try:
    from sklearn.linear_model import Ridge
except ImportError:  # pragma: no cover
    Ridge = None  # type: ignore[assignment,misc]

try:
    import lightgbm as lgb
except ImportError:  # pragma: no cover
    lgb = None  # type: ignore[assignment]

import ml_stats


MODEL_VERSION = "p11-v1"
COST_PCT_MAP = {"US": 0.14, "HK": 0.24, "CN": 0.15}
HORIZONS = (5, 10)
DEFAULT_PURGE_DAYS = 5
DEFAULT_EMBARGO_DAYS = 2
MIN_TRAIN_DAYS = 30
MIN_TEST_DAYS = 8
MIN_CROSS_SECTION = 12
POOL_CAP = 160
LOOKBACK_CAL_DAYS = 420
HALF_LIFE_DAYS = 60.0

FEATURE_NAMES: List[str] = [
    "ret_5d",
    "ret_20d",
    "ret_60d",
    "ma_gap_20",
    "vol_20d",
    "rsi_14",
    "vol_ratio_20",
    "log_turnover_20",
    "drawdown_20",
    "sent_score",
    "sent_ts_z",
    "fundamental_score",
    "rev_yoy",
    "gross_margin",
    "eps_surprise",
]

FEATURE_LABELS: Dict[str, str] = {
    "ret_5d": "5日动量",
    "ret_20d": "20日趋势",
    "ret_60d": "60日趋势",
    "ma_gap_20": "20日均线偏离",
    "vol_20d": "20日波动率",
    "rsi_14": "14日RSI",
    "vol_ratio_20": "20日量比",
    "log_turnover_20": "对数成交额",
    "drawdown_20": "20日回撤",
    "sent_score": "个股舆情分",
    "sent_ts_z": "舆情突增Z",
    "fundamental_score": "基本面评分",
    "rev_yoy": "营收同比%",
    "gross_margin": "毛利率%",
    "eps_surprise": "EPS预期差%",
}


def _now_utc_naive() -> dt.datetime:
    return dt.datetime.now(dt.timezone.utc).replace(tzinfo=None, microsecond=0)


def _q(c: Any, sql: str, args: Any = None) -> Sequence[Any]:
    with c.cursor() as cur:
        cur.execute(sql, args)
        return cur.fetchall()


def _table_columns(c: Any, table_name: str) -> set[str]:
    if not re.fullmatch(r"[A-Za-z0-9_]+", table_name):
        return set()
    try:
        rows = _q(c, f"SHOW COLUMNS FROM `{table_name}`")
        return {str(r[0]).lower() for r in rows if r}
    except Exception:
        return set()


def _atomic_upsert_eval(c: Any, rows: Sequence[Tuple[Any, ...]]) -> None:
    if not rows:
        return
    sql = """INSERT INTO algo_ml_model_eval (
        market, horizon, model_name, as_of, sample_days, sample_rows, n_folds, purge_days, embargo_days,
        rank_ic_mean, rank_ic_ir, sharpe, dsr, bh_fdr_p, raw_brier, calibrated_brier, calibration_method,
        psi_max, psi_status, psi_json, fold_metrics_json, gate_passed, gate_reason, update_time
    ) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)
    ON DUPLICATE KEY UPDATE
        sample_days=VALUES(sample_days), sample_rows=VALUES(sample_rows), n_folds=VALUES(n_folds),
        purge_days=VALUES(purge_days), embargo_days=VALUES(embargo_days),
        rank_ic_mean=VALUES(rank_ic_mean), rank_ic_ir=VALUES(rank_ic_ir),
        sharpe=VALUES(sharpe), dsr=VALUES(dsr), bh_fdr_p=VALUES(bh_fdr_p),
        raw_brier=VALUES(raw_brier), calibrated_brier=VALUES(calibrated_brier),
        calibration_method=VALUES(calibration_method),
        psi_max=VALUES(psi_max), psi_status=VALUES(psi_status), psi_json=VALUES(psi_json),
        fold_metrics_json=VALUES(fold_metrics_json),
        gate_passed=VALUES(gate_passed), gate_reason=VALUES(gate_reason),
        update_time=VALUES(update_time)"""
    with c.cursor() as cur:
        cur.executemany(sql, list(rows))


def _atomic_replace_predictions(
    c: Any,
    market: str,
    trade_date: str,
    horizon: int,
    rows: Sequence[Tuple[Any, ...]],
) -> None:
    tx_active = False
    try:
        if hasattr(c, "begin"):
            c.begin()
            tx_active = True
        with c.cursor() as cur:
            cur.execute(
                "DELETE FROM algo_ml_prediction WHERE market=%s AND horizon=%s AND trade_date=%s",
                (market, int(horizon), str(trade_date)),
            )
            if rows:
                sql = """INSERT INTO algo_ml_prediction (
                    market, trade_date, horizon, symbol, name, industry, model_version,
                    ridge_score, lgbm_score, ensemble_score, pred_excess_pct,
                    raw_prob, calibrated_prob, calibration_method, shap_base, shap_json,
                    psi_status, update_time
                ) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)"""
                cur.executemany(sql, list(rows))
        if tx_active and hasattr(c, "commit"):
            c.commit()
    except Exception:
        if tx_active and hasattr(c, "rollback"):
            c.rollback()
        raise


def _mad_winsorize_and_neutralize(
    raw_matrix: List[Dict[str, Optional[float]]],
    industries: Sequence[str],
) -> List[List[float]]:
    """对单日截面矩阵先做 MAD 去极值，再按行业（样本>=3）去均值，最后截面 Z-score 标准化。"""
    n = len(raw_matrix)
    m = len(FEATURE_NAMES)
    out = [[0.0] * m for _ in range(n)]
    if n == 0:
        return out

    for j, feat in enumerate(FEATURE_NAMES):
        valid_pairs = [
            (i, float(raw_matrix[i][feat]))  # type: ignore[arg-type]
            for i in range(n)
            if raw_matrix[i].get(feat) is not None and math.isfinite(float(raw_matrix[i][feat]))  # type: ignore[arg-type]
        ]
        if len(valid_pairs) < 2:
            continue

        vals = sorted(v for _, v in valid_pairs)
        med = vals[len(vals) // 2] if len(vals) % 2 == 1 else 0.5 * (vals[len(vals) // 2 - 1] + vals[len(vals) // 2])
        abs_devs = sorted(abs(v - med) for v in vals)
        mad = abs_devs[len(abs_devs) // 2] if len(abs_devs) % 2 == 1 else 0.5 * (abs_devs[len(abs_devs) // 2 - 1] + abs_devs[len(abs_devs) // 2])
        scale = 1.4826 * mad
        if scale <= 1e-12:
            mean_all = sum(vals) / len(vals)
            std_all = math.sqrt(sum((v - mean_all) ** 2 for v in vals) / len(vals))
            scale = std_all if std_all > 1e-12 else 0.0

        winsor: Dict[int, float] = {}
        if scale > 1e-12:
            lo, hi = med - 3.5 * scale, med + 3.5 * scale
            for i, v in valid_pairs:
                winsor[i] = min(max(v, lo), hi)
        else:
            for i, v in valid_pairs:
                winsor[i] = v

        # 行业中性去均值
        ind_groups: Dict[str, List[float]] = {}
        for i, v in winsor.items():
            ind = industries[i] or ""
            if ind:
                ind_groups.setdefault(ind, []).append(v)

        mkt_mean = sum(winsor.values()) / len(winsor)
        neutral: Dict[int, float] = {}
        for i, v in winsor.items():
            ind = industries[i] or ""
            grp = ind_groups.get(ind)
            if grp and len(grp) >= 3:
                neutral[i] = v - sum(grp) / len(grp)
            else:
                neutral[i] = v - mkt_mean

        n_vals = list(neutral.values())
        n_mu = sum(n_vals) / len(n_vals)
        n_sd = math.sqrt(sum((v - n_mu) ** 2 for v in n_vals) / len(n_vals))
        if n_sd <= 1e-12:
            continue
        for i, v in neutral.items():
            z = (v - n_mu) / n_sd
            out[i][j] = round(min(max(z, -4.0), 4.0), 6)

    return out


def compute_bar_features(
    bars: Sequence[Tuple[str, Optional[float], float, Optional[float], Optional[float], Optional[float], float]],
    idx: int,
    adj_ratios: Optional[Sequence[float]],
    sent_score: Optional[float],
    sent_ts_z: Optional[float],
    fundamental_score: Optional[float],
    rev_yoy: Optional[float] = None,
    gross_margin: Optional[float] = None,
    eps_surprise: Optional[float] = None,
) -> Dict[str, Optional[float]]:
    """根据截止 idx 日的历史 K 线与点时因子计算 15 维无前视原始特征。

    bars[k] = (trade_date, open, close, high, low, volume, dollar_vol)
    adj_ratios[k]: f(k) / f(latest)，使历史复权价在同一基准下连续可比。
    """
    if idx < 20 or idx >= len(bars):
        return {}

    def _px(k: int) -> float:
        cl = float(bars[k][2])
        if adj_ratios and k < len(adj_ratios) and adj_ratios[k] > 0:
            return cl * adj_ratios[k]
        return cl

    c0 = _px(idx)
    if c0 <= 0:
        return {}

    c5 = _px(idx - 5) if idx >= 5 else 0.0
    c20 = _px(idx - 20) if idx >= 20 else 0.0
    c60 = _px(idx - 60) if idx >= 60 else 0.0

    ret_5d = (c0 / c5 - 1.0) * 100.0 if c5 > 0 else None
    ret_20d = (c0 / c20 - 1.0) * 100.0 if c20 > 0 else None
    ret_60d = (c0 / c60 - 1.0) * 100.0 if c60 > 0 else ret_20d

    closes_20 = [_px(k) for k in range(idx - 19, idx + 1)]
    ma20 = sum(closes_20) / len(closes_20)
    ma_gap_20 = (c0 / ma20 - 1.0) * 100.0 if ma20 > 0 else 0.0

    rets_20: List[float] = []
    for k in range(max(1, idx - 19), idx + 1):
        prev_p = _px(k - 1)
        cur_p = _px(k)
        if prev_p > 0 and cur_p > 0:
            rets_20.append(cur_p / prev_p - 1.0)
    vol_20d = statistics.pstdev(rets_20) * math.sqrt(252.0) * 100.0 if len(rets_20) >= 5 else 0.0

    # 14日 RSI（Wilder 近似）
    rsi_14 = 50.0
    if idx >= 14:
        gains, losses = 0.0, 0.0
        for k in range(idx - 13, idx + 1):
            p_prev, p_cur = _px(k - 1), _px(k)
            if p_prev > 0 and p_cur > 0:
                diff = p_cur - p_prev
                if diff >= 0:
                    gains += diff
                else:
                    losses -= diff
        if gains + losses > 1e-12:
            rsi_14 = 100.0 * gains / (gains + losses)

    dvols_20 = [float(bars[k][6]) for k in range(idx - 19, idx + 1) if float(bars[k][6]) > 0]
    avg_dv20 = sum(dvols_20) / len(dvols_20) if dvols_20 else 0.0
    cur_dv = float(bars[idx][6])
    vol_ratio_20 = (cur_dv / avg_dv20) if avg_dv20 > 1e-9 and cur_dv > 0 else 1.0
    log_turnover_20 = math.log10(avg_dv20) if avg_dv20 > 1.0 else None

    hi_20 = max(closes_20)
    drawdown_20 = (c0 / hi_20 - 1.0) * 100.0 if hi_20 > 0 else 0.0

    return {
        "ret_5d": ret_5d,
        "ret_20d": ret_20d,
        "ret_60d": ret_60d,
        "ma_gap_20": ma_gap_20,
        "vol_20d": vol_20d,
        "rsi_14": rsi_14,
        "vol_ratio_20": min(vol_ratio_20, 10.0),
        "log_turnover_20": log_turnover_20,
        "drawdown_20": drawdown_20,
        "sent_score": ml_stats.safe_float(sent_score, math.nan) if sent_score is not None else None,
        "sent_ts_z": ml_stats.safe_float(sent_ts_z, math.nan) if sent_ts_z is not None else None,
        "fundamental_score": ml_stats.safe_float(fundamental_score, math.nan) if fundamental_score is not None else None,
        "rev_yoy": ml_stats.safe_float(rev_yoy, math.nan) if rev_yoy is not None else None,
        "gross_margin": ml_stats.safe_float(gross_margin, math.nan) if gross_margin is not None else None,
        "eps_surprise": ml_stats.safe_float(eps_surprise, math.nan) if eps_surprise is not None else None,
    }


def _forward_holding_return_pct(
    bars: Sequence[Tuple[str, Optional[float], float, Optional[float], Optional[float], Optional[float], float]],
    adj_ratios: Optional[Sequence[float]],
    idx: int,
    horizon: int,
    market: str,
) -> Optional[float]:
    """T+1 开盘至 T+H 收盘复权收益率(%)，过滤 T+1 停牌或 CN 一字涨停板。"""
    if idx + horizon >= len(bars):
        return None
    t1 = bars[idx + 1]
    op1 = t1[1] if t1[1] is not None and t1[1] > 0 else t1[2]
    if op1 <= 0:
        return None
    vol1 = t1[5]
    if vol1 is not None and vol1 <= 0:
        return None
    if str(market).upper() == "CN" and t1[3] is not None and t1[4] is not None:
        if abs(t1[3] - t1[4]) <= 1e-6 * op1 and bars[idx][2] > 0:
            if (op1 / bars[idx][2] - 1.0) >= 0.095:
                return None

    r1 = adj_ratios[idx + 1] if adj_ratios and idx + 1 < len(adj_ratios) and adj_ratios[idx + 1] > 0 else 1.0
    rh = adj_ratios[idx + horizon] if adj_ratios and idx + horizon < len(adj_ratios) and adj_ratios[idx + horizon] > 0 else 1.0
    entry = op1 * r1
    exit_px = float(bars[idx + horizon][2]) * rh
    if entry <= 0 or exit_px <= 0:
        return None
    ret = (exit_px / entry - 1.0) * 100.0
    if not math.isfinite(ret) or ret > 150.0 or ret < -70.0:
        return None
    return ret


def _relevance_labels_5bins(targets: Sequence[float]) -> List[int]:
    """将单日横截面超额收益离散化为 [0, 4] 共 5 档相关性标签供 LGBMRanker 使用。"""
    n = len(targets)
    if n == 0:
        return []
    order = sorted(range(n), key=lambda i: targets[i])
    labels = [2] * n
    for rank, orig_idx in enumerate(order):
        q = int((rank * 5) / max(n, 1))
        labels[orig_idx] = min(max(q, 0), 4)
    return labels


def _cross_section_z(vals: Sequence[float]) -> Tuple[List[float], float, float]:
    if not vals:
        return [], 0.0, 1.0
    mu = sum(vals) / len(vals)
    sd = math.sqrt(sum((v - mu) ** 2 for v in vals) / len(vals))
    if sd <= 1e-12:
        return [0.0 for _ in vals], mu, 1.0
    return [(v - mu) / sd for v in vals], mu, sd


def _fit_ridge(X: Any, y: Any, weights: Any, alpha: float) -> Any:
    if Ridge is not None:
        model = Ridge(alpha=float(alpha), random_state=42)
        model.fit(X, y, sample_weight=weights)
        return model
    # 纯 numpy 解析解退路
    x_arr = np.asarray(X, dtype=float)
    y_arr = np.asarray(y, dtype=float)
    w_arr = np.asarray(weights, dtype=float)
    sw = np.sqrt(np.maximum(w_arr, 1e-8))[:, None]
    xw = x_arr * sw
    yw = y_arr * sw[:, 0]
    x_mean = np.average(x_arr, axis=0, weights=w_arr)
    y_mean = np.average(y_arr, weights=w_arr)
    xc = xw - x_mean * sw
    yc = yw - y_mean * sw[:, 0]
    dim = x_arr.shape[1]
    coef = np.linalg.solve(xc.T @ xc + float(alpha) * np.eye(dim), xc.T @ yc)
    intercept = float(y_mean - x_mean @ coef)

    class _FallbackRidge:
        def __init__(self, c_vec: Any, b: float) -> None:
            self.coef_ = c_vec
            self.intercept_ = b

        def predict(self, mat: Any) -> Any:
            return np.asarray(mat, dtype=float) @ self.coef_ + self.intercept_

    return _FallbackRidge(coef, intercept)


def _fit_lgbm_ranker(X_train: Any, y_train_labels: Sequence[int], groups: Sequence[int], sample_weight: Optional[Sequence[float]] = None) -> Any:
    if lgb is None or len(groups) == 0:
        return None
    ranker = lgb.LGBMRanker(
        objective="lambdarank",
        max_depth=3,
        num_leaves=7,
        n_estimators=60,
        learning_rate=0.05,
        min_child_samples=15,
        subsample=0.8,
        subsample_freq=1,
        colsample_bytree=0.8,
        reg_alpha=1.0,
        reg_lambda=10.0,
        n_jobs=1,
        verbose=-1,
        random_state=42,
    )
    kwargs: Dict[str, Any] = {"group": list(groups)}
    if sample_weight is not None and len(sample_weight) == len(y_train_labels):
        kwargs["sample_weight"] = np.asarray(sample_weight, dtype=float)
    ranker.fit(X_train, np.asarray(y_train_labels, dtype=int), **kwargs)
    return ranker


def _shap_payload(
    base_val: float,
    contribs: Sequence[float],
    feat_values: Sequence[float],
    model_tag: str,
) -> Tuple[float, str]:
    """生成前端瀑布图可直接渲染的 SHAP JSON 字符串，保持严格可加性 base + sum(shap) = pred。"""
    base_r = round(ml_stats.safe_float(base_val, 0.0), 4)
    items = []
    for idx, feat in enumerate(FEATURE_NAMES):
        s_val = round(ml_stats.safe_float(contribs[idx], 0.0), 4)
        f_val = round(ml_stats.safe_float(feat_values[idx], 0.0), 3)
        items.append(
            {
                "feature": feat,
                "label": FEATURE_LABELS.get(feat, feat),
                "value": f_val,
                "shap": s_val,
            }
        )
    items.sort(key=lambda it: abs(it["shap"]), reverse=True)
    pred_val = round(base_r + sum(it["shap"] for it in items), 4)
    payload = {
        "model": model_tag,
        "baseValue": base_r,
        "predictedValue": pred_val,
        "items": items,
    }
    return base_r, json.dumps(payload, ensure_ascii=False)


def train_and_evaluate_panel(
    market: str,
    horizon: int,
    day_panels: List[Dict[str, Any]],
    purge_days: Optional[int] = None,
    embargo_days: int = DEFAULT_EMBARGO_DAYS,
) -> Dict[str, Any]:
    """纯计算引擎：在按日期升序排列的截面面板 day_panels 上完成 CV 评估、校准、PSI 与最新日推理。

    day_panels 元素结构:
      {
        "trade_date": "YYYY-MM-DD",
        "rows": [{"symbol": str, "name": str, "industry": str, "raw_features": dict, "x": list[float], "target_excess": Optional[float]}]
      }
    """
    if purge_days is None:
        purge_days = max(DEFAULT_PURGE_DAYS, int(horizon))
    labeled_days = [d for d in day_panels if d.get("rows") and sum(1 for r in d["rows"] if r.get("target_excess") is not None) >= MIN_CROSS_SECTION]
    latest_panel = day_panels[-1] if day_panels else None
    as_of = str(latest_panel["trade_date"]) if latest_panel else _now_utc_naive().strftime("%Y-%m-%d")

    if np is None or len(labeled_days) < 35:
        return {
            "market": market,
            "horizon": horizon,
            "as_of": as_of,
            "evals": [],
            "predictions": [],
            "skipped_reason": f"有效横截面交易日不足 ({len(labeled_days)} < 35)",
        }

    # 为有标签日期预先整理数组与 5 档相关性标签
    n_days = len(labeled_days)
    prepared_days: List[Dict[str, Any]] = []
    for d in labeled_days:
        valid_rows = [r for r in d["rows"] if r.get("target_excess") is not None]
        ys = [ml_stats.safe_float(r["target_excess"], 0.0) for r in valid_rows]
        xs = np.asarray([r["x"] for r in valid_rows], dtype=float)
        labels = _relevance_labels_5bins(ys)
        prepared_days.append(
            {
                "trade_date": str(d["trade_date"]),
                "X": xs,
                "y": np.asarray(ys, dtype=float),
                "labels": labels,
                "raw_features": [r.get("raw_features") or {} for r in valid_rows],
            }
        )

    splits = ml_stats.purged_embargoed_walk_forward_splits(
        n_dates=n_days,
        n_splits=4,
        purge_days=purge_days,
        embargo_days=embargo_days,
        min_train_days=24 if n_days < 65 else MIN_TRAIN_DAYS,
        min_test_days=6 if n_days < 65 else MIN_TEST_DAYS,
    )
    if not splits:
        return {
            "market": market,
            "horizon": horizon,
            "as_of": as_of,
            "evals": [],
            "predictions": [],
            "skipped_reason": f"样本天数 {n_days} 无法划分 Purged+Embargo CV 折",
        }

    # 1. Ridge 正则候选网格筛选（记录试验次数 n_trials=3 计入 DSR）
    ridge_alphas = (3.0, 10.0, 30.0)
    ridge_trial_ics: Dict[float, List[float]] = {a: [] for a in ridge_alphas}

    model_oos: Dict[str, Dict[str, Any]] = {
        name: {"ics": [], "top_rets": [], "scores": [], "y_bin": [], "fold_metrics": []}
        for name in ("ridge", "lgbm_ranker", "ensemble")
    }

    # 第一遍筛选 Ridge alpha（用相同 splits）
    for sp in splits:
        tr_idx = sp["train_idx"]
        te_idx = sp["test_idx"]
        max_tr = tr_idx[-1]
        X_tr_list, y_tr_list, w_tr_list = [], [], []
        for idx_d in tr_idx:
            age = max(0, max_tr - idx_d)
            decay = math.exp(-math.log(2.0) * age / HALF_LIFE_DAYS)
            pd_day = prepared_days[idx_d]
            X_tr_list.append(pd_day["X"])
            y_tr_list.append(pd_day["y"])
            w_tr_list.extend([decay] * len(pd_day["y"]))
        X_tr = np.vstack(X_tr_list)
        y_tr = np.concatenate(y_tr_list)
        w_tr = np.asarray(w_tr_list, dtype=float)
        for alpha in ridge_alphas:
            r_mod = _fit_ridge(X_tr, y_tr, w_tr, alpha)
            for idx_d in te_idx:
                pd_day = prepared_days[idx_d]
                ic = ml_stats.cross_sectional_rank_ic(r_mod.predict(pd_day["X"]), pd_day["y"])
                if ic is not None:
                    ridge_trial_ics[alpha].append(ic)

    best_alpha = max(
        ridge_alphas,
        key=lambda a: (sum(ridge_trial_ics[a]) / len(ridge_trial_ics[a])) if ridge_trial_ics[a] else -1.0,
    )

    # 2. 按最优 alpha 完整评估 Ridge、LightGBM Ranker 与融合模型
    has_lgbm_any = False
    for sp in splits:
        tr_idx = sp["train_idx"]
        te_idx = sp["test_idx"]
        max_tr = tr_idx[-1]
        X_tr_list, y_tr_list, w_tr_list, lbl_tr_list, grp_tr_list = [], [], [], [], []
        for idx_d in tr_idx:
            age = max(0, max_tr - idx_d)
            decay = math.exp(-math.log(2.0) * age / HALF_LIFE_DAYS)
            pd_day = prepared_days[idx_d]
            X_tr_list.append(pd_day["X"])
            y_tr_list.append(pd_day["y"])
            cnt = len(pd_day["y"])
            w_tr_list.extend([decay] * cnt)
            lbl_tr_list.extend(pd_day["labels"])
            grp_tr_list.append(cnt)

        X_tr = np.vstack(X_tr_list)
        y_tr = np.concatenate(y_tr_list)
        w_tr = np.asarray(w_tr_list, dtype=float)

        r_mod = _fit_ridge(X_tr, y_tr, w_tr, best_alpha)
        l_mod = None
        if len(y_tr) >= 120:
            l_mod = _fit_lgbm_ranker(X_tr, lbl_tr_list, grp_tr_list, sample_weight=w_tr_list)
            if l_mod is not None:
                has_lgbm_any = True

        fold_ics: Dict[str, List[float]] = {"ridge": [], "lgbm_ranker": [], "ensemble": []}
        fold_rets: Dict[str, List[float]] = {"ridge": [], "lgbm_ranker": [], "ensemble": []}

        for idx_d in te_idx:
            pd_day = prepared_days[idx_d]
            X_te = pd_day["X"]
            y_te = pd_day["y"]
            pred_r = [ml_stats.safe_float(v, 0.0) for v in r_mod.predict(X_te)]
            zr, _, _ = _cross_section_z(pred_r)

            if l_mod is not None:
                pred_l = [ml_stats.safe_float(v, 0.0) for v in l_mod.predict(X_te)]
                zl, _, _ = _cross_section_z(pred_l)
                z_ens = [0.40 * a + 0.60 * b for a, b in zip(zr, zl)]
            else:
                pred_l = []
                z_ens = list(zr)

            def _record_day(mname: str, preds: Sequence[float], scores_for_cal: Sequence[float]) -> None:
                ic = ml_stats.cross_sectional_rank_ic(preds, y_te)
                if ic is not None:
                    model_oos[mname]["ics"].append(ic)
                    fold_ics[mname].append(ic)
                n_row = len(y_te)
                top_k = max(1, min(5, max(1, n_row // 5)))
                ranked = sorted(range(n_row), key=lambda i: preds[i], reverse=True)
                daily_ex = (sum(float(y_te[i]) for i in ranked[:top_k]) / top_k) / float(horizon) / 100.0
                model_oos[mname]["top_rets"].append(daily_ex)
                fold_rets[mname].append(daily_ex)
                for s_val, y_val in zip(scores_for_cal, y_te):
                    model_oos[mname]["scores"].append(float(s_val))
                    model_oos[mname]["y_bin"].append(1 if float(y_val) > 0.0 else 0)

            _record_day("ridge", pred_r, zr)
            if l_mod is not None:
                _record_day("lgbm_ranker", pred_l, zl)
            _record_day("ensemble", z_ens, z_ens)

        for mname in ("ridge", "lgbm_ranker", "ensemble"):
            if fold_ics[mname]:
                f_ic = sum(fold_ics[mname]) / len(fold_ics[mname])
                f_ex = sum(fold_rets[mname]) / max(len(fold_rets[mname]), 1) * 100.0
                model_oos[mname]["fold_metrics"].append(
                    {
                        "fold": sp["fold"] + 1,
                        "startDate": prepared_days[te_idx[0]]["trade_date"],
                        "endDate": prepared_days[te_idx[-1]]["trade_date"],
                        "days": len(te_idx),
                        "rankIc": round(f_ic, 4),
                        "dailyExcessPct": round(f_ex, 4),
                    }
                )

    # 3. 特征 PSI 计算（最近 20 交易日 vs 历史基线）
    psi_split = max(10, n_days - min(20, max(5, n_days // 4)))
    baseline_feats: Dict[str, List[float]] = {f: [] for f in FEATURE_NAMES}
    recent_feats: Dict[str, List[float]] = {f: [] for f in FEATURE_NAMES}
    for d_i, pd_day in enumerate(prepared_days):
        target_bucket = baseline_feats if d_i < psi_split else recent_feats
        for rf in pd_day["raw_features"]:
            for feat in FEATURE_NAMES:
                val = rf.get(feat)
                if val is not None and math.isfinite(float(val)):
                    target_bucket[feat].append(float(val))
    psi_res = ml_stats.compute_feature_psi(baseline_feats, recent_feats, bins=10)
    psi_max = float(psi_res["psi_max"])
    psi_status = str(psi_res["status"])
    psi_json = json.dumps(psi_res["features"], ensure_ascii=False)

    # 4. 汇总 DSR、BH-FDR、Brier 校准与晋升门控
    eval_names = ["ridge", "ensemble"] if not has_lgbm_any else ["ridge", "lgbm_ranker", "ensemble"]
    trials_map = {"ridge": len(ridge_alphas), "lgbm_ranker": 4, "ensemble": len(ridge_alphas) + (4 if has_lgbm_any else 0)}
    total_rows = sum(len(pd_day["y"]) for pd_day in prepared_days)

    raw_p_vals: List[float] = []
    temp_evals: List[Dict[str, Any]] = []
    ensemble_cal: Dict[str, Any] = {"calibrator": {"method": "none", "mean": 0.0, "std": 1.0}, "method": "none"}

    for mname in eval_names:
        mdata = model_oos[mname]
        ics = mdata["ics"]
        ic_mean = sum(ics) / len(ics) if ics else 0.0
        ic_sd = statistics.pstdev(ics) if len(ics) >= 2 else 0.0
        ic_ir = (ic_mean / ic_sd) if ic_sd > 1e-12 else 0.0
        dsr_res = ml_stats.deflated_sharpe_ratio(mdata["top_rets"], n_trials=trials_map[mname], annualization=252.0)
        p_val = ml_stats.one_sided_p_value_from_sharpe(dsr_res["sharpe"], len(mdata["top_rets"]))
        cal_res = ml_stats.evaluate_calibration_oos(mdata["scores"], mdata["y_bin"])
        if mname == "ensemble":
            ensemble_cal = cal_res
        raw_p_vals.append(p_val)
        temp_evals.append(
            {
                "model_name": mname,
                "ic_mean": round(ic_mean, 4),
                "ic_ir": round(ic_ir, 4),
                "sharpe": dsr_res["sharpe"],
                "dsr": dsr_res["dsr"],
                "raw_brier": cal_res["raw_brier"],
                "calibrated_brier": cal_res["calibrated_brier"],
                "calibration_method": cal_res["method"],
                "fold_metrics": mdata["fold_metrics"],
                "sample_days": len(ics),
            }
        )

    fdr_q_vals = ml_stats.benjamini_hochberg_fdr(raw_p_vals)
    now_dt = _now_utc_naive()
    eval_rows: List[Tuple[Any, ...]] = []
    for item, q_val in zip(temp_evals, fdr_q_vals):
        gate_passed = 1
        reasons: List[str] = []
        if item["sample_days"] < 20:
            gate_passed = 0
            reasons.append(f"OOS样本天数 {item['sample_days']}<20")
        if item["ic_mean"] <= 0.01:
            gate_passed = 0
            reasons.append(f"RankIC={item['ic_mean']:.4f}<=0.01")
        if item["dsr"] < 0.50:
            gate_passed = 0
            reasons.append(f"DSR={item['dsr']:.3f}<0.50")
        if psi_status == "drift":
            gate_passed = 0
            reasons.append(f"特征PSI漂移({psi_max:.3f}>=0.25)")
        gate_reason = "通过统计与稳定性门控" if gate_passed == 1 else "；".join(reasons)
        eval_rows.append(
            (
                market,
                int(horizon),
                item["model_name"],
                as_of,
                int(item["sample_days"]),
                int(total_rows),
                int(len(splits)),
                int(purge_days),
                int(embargo_days),
                item["ic_mean"],
                item["ic_ir"],
                item["sharpe"],
                item["dsr"],
                q_val,
                item["raw_brier"],
                item["calibrated_brier"],
                item["calibration_method"],
                psi_max,
                psi_status,
                psi_json,
                json.dumps(item["fold_metrics"], ensure_ascii=False),
                gate_passed,
                gate_reason,
                now_dt,
            )
        )

    # 5. 全量有标签样本拟合最终 Ridge + LightGBM Ranker，在 latest_panel 计算预测与 SHAP
    X_full_list, y_full_list, w_full_list, lbl_full_list, grp_full_list = [], [], [], [], []
    max_all = n_days - 1
    for idx_d, pd_day in enumerate(prepared_days):
        age = max(0, max_all - idx_d)
        decay = math.exp(-math.log(2.0) * age / HALF_LIFE_DAYS)
        X_full_list.append(pd_day["X"])
        y_full_list.append(pd_day["y"])
        cnt = len(pd_day["y"])
        w_full_list.extend([decay] * cnt)
        lbl_full_list.extend(pd_day["labels"])
        grp_full_list.append(cnt)

    X_full = np.vstack(X_full_list)
    y_full = np.concatenate(y_full_list)
    w_full = np.asarray(w_full_list, dtype=float)
    final_ridge = _fit_ridge(X_full, y_full, w_full, best_alpha)
    final_lgbm = _fit_lgbm_ranker(X_full, lbl_full_list, grp_full_list, sample_weight=w_full_list) if len(y_full) >= 120 else None

    pred_rows_db: List[Tuple[Any, ...]] = []
    if latest_panel and latest_panel.get("rows"):
        l_rows = latest_panel["rows"]
        X_pred = np.asarray([r["x"] for r in l_rows], dtype=float)
        raw_ridge_pred = [ml_stats.safe_float(v, 0.0) for v in final_ridge.predict(X_pred)]
        zr, r_mu, r_sd = _cross_section_z(raw_ridge_pred)

        ridge_coef = [ml_stats.safe_float(v, 0.0) for v in final_ridge.coef_]
        ridge_inter = ml_stats.safe_float(final_ridge.intercept_, 0.0)

        if final_lgbm is not None:
            raw_lgbm_pred = [ml_stats.safe_float(v, 0.0) for v in final_lgbm.predict(X_pred)]
            zl, l_mu, l_sd = _cross_section_z(raw_lgbm_pred)
            z_ens = [0.40 * a + 0.60 * b for a, b in zip(zr, zl)]
            try:
                lgbm_contrib = final_lgbm.booster_.predict(X_pred, pred_contrib=True)
            except Exception:
                lgbm_contrib = None
        else:
            raw_lgbm_pred = []
            zl, l_mu, l_sd = [], 0.0, 1.0
            z_ens = list(zr)
            lgbm_contrib = None

        raw_probs = ml_stats._default_sigmoid_probs(z_ens)
        cal_probs = ml_stats.apply_calibrator(ensemble_cal.get("calibrator") or {}, z_ens)
        cal_method = str(ensemble_cal.get("method") or "none")

        for i, row in enumerate(l_rows):
            ridge_sc = round(min(max(50.0 + 15.0 * zr[i], 1.0), 99.0), 2)
            lgbm_sc = round(min(max(50.0 + 15.0 * zl[i], 1.0), 99.0), 2) if final_lgbm is not None else None
            ens_sc = round(min(max(50.0 + 15.0 * z_ens[i], 1.0), 99.0), 2)
            pred_excess = round(raw_ridge_pred[i], 4)

            # 按截面权重合成精确可加的 SHAP（单位：截面综合评分 Z 分，0 为截面中性）
            x_vec = row["x"]
            r_scale = 1.0 / max(r_sd, 1e-6)
            r_base_z = (ridge_inter - r_mu) * r_scale
            r_phi_z = [ridge_coef[j] * x_vec[j] * r_scale for j in range(len(FEATURE_NAMES))]

            if final_lgbm is not None and lgbm_contrib is not None:
                l_scale = 1.0 / max(l_sd, 1e-6)
                l_raw_vec = lgbm_contrib[i]
                l_base_z = (ml_stats.safe_float(l_raw_vec[-1], 0.0) - l_mu) * l_scale
                l_phi_z = [ml_stats.safe_float(l_raw_vec[j], 0.0) * l_scale for j in range(len(FEATURE_NAMES))]
                ens_base = 0.40 * r_base_z + 0.60 * l_base_z
                ens_phi = [0.40 * r_phi_z[j] + 0.60 * l_phi_z[j] for j in range(len(FEATURE_NAMES))]
                model_tag = f"ensemble(0.4Ridge+0.6LGBM,{MODEL_VERSION})"
            else:
                ens_base = r_base_z
                ens_phi = r_phi_z
                model_tag = f"ridge({MODEL_VERSION})"

            shap_base_val, shap_json_str = _shap_payload(ens_base, ens_phi, x_vec, model_tag)
            pred_rows_db.append(
                (
                    market,
                    as_of,
                    int(horizon),
                    row["symbol"],
                    row.get("name") or row["symbol"],
                    row.get("industry") or "",
                    MODEL_VERSION,
                    ridge_sc,
                    lgbm_sc,
                    ens_sc,
                    pred_excess,
                    round(raw_probs[i], 4),
                    round(cal_probs[i], 4),
                    cal_method,
                    shap_base_val,
                    shap_json_str,
                    psi_status,
                    now_dt,
                )
            )

    return {
        "market": market,
        "horizon": horizon,
        "as_of": as_of,
        "evals": eval_rows,
        "predictions": pred_rows_db,
        "psi_status": psi_status,
        "psi_max": psi_max,
    }


def _adj_ratios_to_latest(
    series: Sequence[Tuple[str, float]],
    trade_dates: Sequence[str],
    sources: Optional[Sequence[Optional[str]]] = None,
) -> List[float]:
    """按升序因子计算 f(td)/f(latest)；已前复权或缺失历史因子的行情保持原价。"""
    dates = [d for d, _ in series]
    f_latest = series[-1][1] if series else 0.0
    ratios = []
    for i, td in enumerate(trade_dates):
        source = sources[i] if sources is not None and i < len(sources) else None
        pos = bisect.bisect_right(dates, td) - 1
        if "|qfq" in str(source or "").lower() or pos < 0 or f_latest <= 0 or series[pos][1] <= 0:
            ratios.append(1.0)
        else:
            ratios.append(series[pos][1] / f_latest)
    return ratios


def _lookup_pit_value(
    series: Sequence[Tuple[str, Any]], td: str, max_age_days: Optional[int] = None,
) -> Any:
    """在按生效日升序排列的序列中，仅取 td 当日已知且未过期的最新值。"""
    pos = bisect.bisect_right(series, td, key=lambda item: item[0]) - 1
    if pos < 0:
        return None
    as_of, value = series[pos]
    if max_age_days is not None:
        age = (dt.date.fromisoformat(td) - dt.date.fromisoformat(as_of)).days
        if age > max_age_days:
            return None
    return value


def _load_market_panels(c: Any, market: str, horizons: Sequence[int]) -> Tuple[List[Dict[str, Any]], int]:
    """按市场加载近 420 日行情与严格点时的评级、财报、舆情，构建横截面面板。"""
    cutoff = (_now_utc_naive().date() - dt.timedelta(days=LOOKBACK_CAL_DAYS)).isoformat()
    pool_rows = _q(
        c,
        """SELECT u.symbol, MAX(IFNULL(i.name, u.symbol)) AS name
           FROM (
             SELECT symbol, AVG(IF(turnover>0, turnover, close_price*volume)) AS avg_dv
             FROM market_price_history_daily
             WHERE market=%s AND trade_date >= %s
               AND symbol NOT LIKE '^%%' AND close_price > 0
             GROUP BY symbol
             HAVING COUNT(DISTINCT trade_date) >= 25
             ORDER BY avg_dv DESC, symbol
             LIMIT %s
           ) u
           LEFT JOIN market_instrument i ON i.symbol=u.symbol AND i.market=%s
           GROUP BY u.symbol""",
        (market, cutoff, POOL_CAP * 4, market),
    )
    if not pool_rows:
        return [], 0

    sym_names = {str(r[0]): str(r[1] or r[0]) for r in pool_rows}
    symbols = sorted(sym_names)
    if str(market).upper() == "CN":
        symbols = [s for s in symbols if "ST" not in sym_names[s].upper()]
    if len(symbols) < MIN_CROSS_SECTION:
        return [], 0

    ph = ",".join(["%s"] * len(symbols))
    source_expr = ", source" if "source" in _table_columns(c, "market_price_history_daily") else ""
    kline_rows = _q(
        c,
        f"""SELECT symbol, trade_date, open_price, close_price, high_price, low_price, volume, IFNULL(turnover,0){source_expr}
            FROM market_price_history_daily
            WHERE market=%s AND trade_date >= %s AND symbol IN ({ph}) AND close_price > 0
            ORDER BY symbol, trade_date""",
        [market, cutoff, *symbols],
    )
    bars_by_sym: Dict[str, List[Tuple[str, Optional[float], float, Optional[float], Optional[float], Optional[float], float]]] = {}
    sources_by_sym: Dict[str, List[Optional[str]]] = {}
    date_set: set[str] = set()
    for row in kline_rows:
        sym, td, op, cl, hi, lo, vol, turn = row[:8]
        source = row[8] if len(row) > 8 else None
        td_s = str(td)
        cl_f = float(cl)
        op_f = float(op) if op is not None and float(op) > 0 else None
        hi_f = float(hi) if hi is not None and float(hi) > 0 else None
        lo_f = float(lo) if lo is not None and float(lo) > 0 else None
        vol_f = float(vol) if vol is not None else None
        dv = float(turn) if turn is not None and float(turn) > 0 else (cl_f * vol_f if vol_f and vol_f > 0 else 0.0)
        bars_by_sym.setdefault(str(sym), []).append((td_s, op_f, cl_f, hi_f, lo_f, vol_f, dv))
        sources_by_sym.setdefault(str(sym), []).append(source)
        date_set.add(td_s)

    # 复权因子
    adj_ratios_by_sym: Dict[str, List[float]] = {}
    adj_cols = _table_columns(c, "market_adj_factor")
    f_col = next((col for col in ("total_adj_factor", "adj_factor", "split_factor") if col in adj_cols), None)
    if f_col and {"symbol", "trade_date"}.issubset(adj_cols):
        where_mkt = "market=%s AND " if "market" in adj_cols else ""
        args = [market, cutoff, *symbols] if "market" in adj_cols else [cutoff, *symbols]
        try:
            adj_rows = _q(
                c,
                f"SELECT symbol, trade_date, {f_col} FROM market_adj_factor WHERE {where_mkt}trade_date>=%s AND symbol IN ({ph}) AND {f_col}>0 ORDER BY symbol, trade_date",
                args,
            )
            # 每支标的补齐窗口前最后一个有效因子；内外均按市场过滤，兼容 ONLY_FULL_GROUP_BY。
            outer_mkt = "a.market=%s AND " if "market" in adj_cols else ""
            anchor_rows = _q(
                c,
                f"SELECT a.symbol, a.trade_date, a.{f_col} FROM market_adj_factor a "
                "INNER JOIN (SELECT symbol, MAX(trade_date) AS anchor_date FROM market_adj_factor "
                f"WHERE {where_mkt}trade_date<%s AND symbol IN ({ph}) AND {f_col}>0 GROUP BY symbol) anchor "
                "ON a.symbol=anchor.symbol AND a.trade_date=anchor.anchor_date "
                f"WHERE {outer_mkt}a.{f_col}>0 ORDER BY a.symbol, a.trade_date",
                [*args, market] if "market" in adj_cols else args,
            )
            raw_adj: Dict[str, Dict[str, float]] = {}
            for sym, td, fv in [*anchor_rows, *adj_rows]:
                raw_adj.setdefault(str(sym), {})[str(td)] = float(fv)
            for sym, bars in bars_by_sym.items():
                series = sorted(raw_adj.get(sym, {}).items())
                adj_ratios_by_sym[sym] = _adj_ratios_to_latest(series, [b[0] for b in bars], sources_by_sym[sym])
        except Exception as exc:
            logging.getLogger(__name__).warning("复权因子加载失败，降级为原始行情 market=%s: %s", market, exc)
            adj_ratios_by_sym = {}

    # 行业映射
    ind_map: Dict[str, str] = {}
    if _table_columns(c, "market_symbol_industry"):
        for sym, ind in _q(c, f"SELECT symbol, IFNULL(industry,'') FROM market_symbol_industry WHERE market=%s AND symbol IN ({ph})", [market, *symbols]):
            if ind:
                ind_map[str(sym)] = str(ind).strip()

    # 版本历史优先；当前表若事后重分析过，只能从重分析日开始使用覆盖后的分数。
    fund_values: Dict[str, Dict[str, float]] = {}
    for table in ("research_company_rating_version", "research_company_rating"):
        rating_cols = _table_columns(c, table)
        if not {"symbol", "total_score"}.issubset(rating_cols):
            continue
        if "create_time" in rating_cols:
            as_of_expr = "create_time"
            if table == "research_company_rating" and "analyzed_at" in rating_cols:
                as_of_expr = "CASE WHEN create_time IS NULL OR analyzed_at > create_time THEN analyzed_at ELSE create_time END"
        elif table == "research_company_rating" and "analyzed_at" in rating_cols:
            as_of_expr = "analyzed_at"
        else:
            # 没有任何可信时间的旧表不得回填历史。
            logging.getLogger(__name__).warning("评级缺少点时时间列，跳过 market=%s table=%s", market, table)
            continue
        rating_mkt = " AND market=%s" if "market" in rating_cols else ""
        id_order = ", id" if "id" in rating_cols else ""
        try:
            rating_rows = _q(
                c,
                f"SELECT symbol, DATE_FORMAT({as_of_expr},'%%Y-%%m-%%d'), total_score "
                f"FROM {table} WHERE symbol IN ({ph}){rating_mkt} AND total_score IS NOT NULL "
                f"ORDER BY symbol, {as_of_expr}{id_order}",
                [*symbols, market] if rating_mkt else symbols,
            )
            table_values: Dict[str, Dict[str, float]] = {}
            for sym, as_of, tot in rating_rows:
                if as_of is not None and tot is not None and math.isfinite(float(tot)):
                    table_values.setdefault(str(sym), {})[str(as_of)] = float(tot)
            for sym, values in table_values.items():
                for as_of, score in values.items():
                    fund_values.setdefault(sym, {}).setdefault(as_of, score)
        except Exception as exc:
            logging.getLogger(__name__).warning("点时评级加载失败，降级 market=%s table=%s: %s", market, table, exc)
    fund_by_sym: Dict[str, List[Tuple[str, float]]] = {
        sym: sorted(values.items()) for sym, values in fund_values.items()
    }

    # 优先使用最晚申报日，避免修订后的财报值倒灌；无申报日时保守滞后。
    financial_by_sym: Dict[str, List[Tuple[str, Tuple[Optional[float], ...]]]] = {}
    financial_cols = _table_columns(c, "research_company_financials")
    if {"symbol", "period_end"}.issubset(financial_cols):
        period_expr = "IFNULL(period_type,'quarterly')" if "period_type" in financial_cols else "'quarterly'"
        metric_exprs = [col if col in financial_cols else "NULL" for col in ("revenue_yoy", "gross_margin", "eps_surprise_pct")]
        filed_expr = "DATE_FORMAT(filed_date,'%%Y-%%m-%%d')" if "filed_date" in financial_cols else "NULL"
        financial_mkt = " AND market=%s" if "market" in financial_cols else ""
        try:
            financial_rows = _q(
                c,
                f"SELECT symbol, DATE_FORMAT(period_end,'%%Y-%%m-%%d'), {period_expr}, {', '.join(metric_exprs)}, {filed_expr} "
                f"FROM research_company_financials WHERE symbol IN ({ph}){financial_mkt} ORDER BY symbol, period_end",
                [*symbols, market] if financial_mkt else symbols,
            )
            financial_raw: Dict[str, List[Tuple[str, str, Tuple[Optional[float], ...]]]] = {}
            for sym, period_end, period_type, rev, margin, surprise, filed_date in financial_rows:
                if period_end is None:
                    continue
                kind = str(period_type or "quarterly").strip().lower()
                if kind not in ("quarterly", "h1", "annual"):
                    continue
                period_date = dt.date.fromisoformat(str(period_end))
                effective = period_date + dt.timedelta(days=90 if kind == "annual" else 45)
                if filed_date is not None:
                    try:
                        filed = dt.date.fromisoformat(str(filed_date))
                    except ValueError:
                        filed = None
                    if filed is not None and filed >= period_date:
                        effective = filed
                values = tuple(float(v) if v is not None and math.isfinite(float(v)) else None for v in (rev, margin, surprise))
                financial_raw.setdefault(str(sym), []).append((effective.isoformat(), str(period_end), values))
            for sym, series in financial_raw.items():
                sorted_series = sorted(series, key=lambda item: (item[0], item[1]))
                financial_by_sym[sym] = [(eff, vals) for eff, _, vals in sorted_series]
        except Exception as exc:
            logging.getLogger(__name__).warning("点时财报加载失败，降级 market=%s: %s", market, exc)
            financial_by_sym = {}
    else:
        logging.getLogger(__name__).warning("财报表缺失或缺少 symbol/period_end 列，降级 market=%s", market)

    # 个股历史舆情
    sent_by_sym: Dict[str, List[Tuple[str, float, Optional[float]]]] = {}
    sent_cols = _table_columns(c, "algo_symbol_sentiment")
    if {"symbol", "as_of", "score"}.issubset(sent_cols):
        ts_expr = "ts_zscore" if "ts_zscore" in sent_cols else "NULL"
        for sym, as_of_d, sc, tsz in _q(
            c,
            f"SELECT symbol, DATE_FORMAT(as_of,'%%Y-%%m-%%d'), score, {ts_expr} FROM algo_symbol_sentiment WHERE market=%s AND as_of>=%s AND symbol IN ({ph}) ORDER BY as_of",
            [market, cutoff, *symbols],
        ):
            sent_by_sym.setdefault(str(sym), []).append((str(as_of_d), float(sc), float(tsz) if tsz is not None else None))

    sent_dates_by_sym = {sym: [x[0] for x in arr] for sym, arr in sent_by_sym.items()}

    # 宽池仅限制加载内存；每日成员由截至当日的 60 个交易日均成交额决定。
    rolling_dv_by_sym: Dict[str, List[float]] = {}
    for sym, bars in bars_by_sym.items():
        rolling_dv: List[float] = []
        total_dv = 0.0
        for idx, bar in enumerate(bars):
            total_dv += bar[6]
            if idx >= 60:
                total_dv -= bars[idx - 60][6]
            rolling_dv.append(total_dv / min(idx + 1, 60) if idx >= 19 else 0.0)
        rolling_dv_by_sym[sym] = rolling_dv

    # 预建每支标的日期->下标索引
    sym_date_idx: Dict[str, Dict[str, int]] = {
        sym: {b[0]: idx for idx, b in enumerate(bars)}
        for sym, bars in bars_by_sym.items()
    }
    sorted_dates = sorted(date_set)
    strict_lt = str(market).upper() != "US"

    def _lookup_sent(sym: str, td: str) -> Tuple[Optional[float], Optional[float]]:
        arr = sent_by_sym.get(sym)
        if not arr:
            return None, None
        dates_only = sent_dates_by_sym[sym]
        pos = (bisect.bisect_left(dates_only, td) - 1) if strict_lt else (bisect.bisect_right(dates_only, td) - 1)
        if pos < 0:
            return None, None
        # 超过 5 天视为过期不强行绑定
        try:
            gap = (dt.date.fromisoformat(td) - dt.date.fromisoformat(arr[pos][0])).days
            if gap > 5:
                return None, None
        except ValueError:
            pass
        return arr[pos][1], arr[pos][2]

    panels: List[Dict[str, Any]] = []
    for td in sorted_dates:
        raw_list: List[Dict[str, Any]] = []
        for sym in symbols:
            bars = bars_by_sym.get(sym)
            if not bars:
                continue
            idx = sym_date_idx[sym].get(td)
            if idx is None or idx < 20:
                continue
            sc, tsz = _lookup_sent(sym, td)
            fundamental_score = _lookup_pit_value(fund_by_sym.get(sym, []), td)
            financial = _lookup_pit_value(financial_by_sym.get(sym, []), td, max_age_days=400)
            rev_yoy, gross_margin, eps_surprise = financial if financial is not None else (None, None, None)
            rf = compute_bar_features(
                bars, idx, adj_ratios_by_sym.get(sym), sc, tsz, fundamental_score,
                rev_yoy=rev_yoy, gross_margin=gross_margin, eps_surprise=eps_surprise,
            )
            if not rf:
                continue
            fwd: Dict[int, Optional[float]] = {
                h: _forward_holding_return_pct(bars, adj_ratios_by_sym.get(sym), idx, h, market)
                for h in horizons
            }
            ind = ind_map.get(sym, "")
            raw_list.append({"symbol": sym, "name": sym_names[sym], "industry": ind, "raw_features": rf, "fwd": fwd})

        if len(raw_list) > POOL_CAP:
            raw_list.sort(key=lambda rec: (-rolling_dv_by_sym[rec["symbol"]][sym_date_idx[rec["symbol"]][td]], rec["symbol"]))
            raw_list = raw_list[:POOL_CAP]

        if len(raw_list) < MIN_CROSS_SECTION:
            continue

        raw_feats = [rec["raw_features"] for rec in raw_list]
        inds = [rec["industry"] for rec in raw_list]
        x_mat = _mad_winsorize_and_neutralize(raw_feats, inds)
        # 计算各 horizon 行业中性超额收益
        ind_fwd_groups: Dict[Tuple[int, str], List[float]] = {}
        mkt_fwd_groups: Dict[int, List[float]] = {h: [] for h in horizons}
        for rec in raw_list:
            for h in horizons:
                fv = rec["fwd"][h]
                if fv is not None:
                    mkt_fwd_groups[h].append(fv)
                    if rec["industry"]:
                        ind_fwd_groups.setdefault((h, rec["industry"]), []).append(fv)

        for i, rec in enumerate(raw_list):
            rec["x"] = x_mat[i]
            targets: Dict[int, Optional[float]] = {}
            for h in horizons:
                fv = rec["fwd"][h]
                if fv is None:
                    targets[h] = None
                    continue
                grp = ind_fwd_groups.get((h, rec["industry"]))
                if grp and len(grp) >= 3:
                    base_ex = sum(grp) / len(grp)
                else:
                    base_ex = sum(mkt_fwd_groups[h]) / max(len(mkt_fwd_groups[h]), 1)
                targets[h] = round(fv - base_ex, 4)
            rec["targets"] = targets

        panels.append({"trade_date": td, "rows": raw_list})

    return panels, len(symbols)


def run_ml_ranker(c: Any) -> str:
    """sfp-algo 调度入口：对 US/HK/CN 分别训练/评估 5D & 10D 两级 ML 模型、校准与 SHAP 落库。"""
    eval_cols = _table_columns(c, "algo_ml_model_eval")
    pred_cols = _table_columns(c, "algo_ml_prediction")
    if not eval_cols or not pred_cols:
        return "ml_ranker skip (missing p6 tables)"

    total_evals = 0
    total_preds = 0
    per_mkt_info: List[str] = []

    for market in ("CN", "HK", "US"):
        panels, pool_n = _load_market_panels(c, market, HORIZONS)
        if not panels:
            per_mkt_info.append(f"{market}:0")
            continue
        for h in HORIZONS:
            h_panels = [
                {
                    "trade_date": p["trade_date"],
                    "rows": [
                        {
                            "symbol": r["symbol"],
                            "name": r["name"],
                            "industry": r["industry"],
                            "raw_features": r["raw_features"],
                            "x": r["x"],
                            "target_excess": r["targets"].get(h),
                        }
                        for r in p["rows"]
                    ],
                }
                for p in panels
            ]
            res = train_and_evaluate_panel(market, h, h_panels)
            evals = res.get("evals") or []
            preds = res.get("predictions") or []
            if evals:
                _atomic_upsert_eval(c, evals)
                total_evals += len(evals)
            if preds:
                _atomic_replace_predictions(c, market, res["as_of"], h, preds)
                total_preds += len(preds)
        per_mkt_info.append(f"{market}:{pool_n}")

    return f"ml_ranker evals={total_evals} preds={total_preds} pools=({','.join(per_mkt_info)})"


def _infer_rule_recommendation(signal: Optional[str], pick_score: Optional[float]) -> str:
    sig = str(signal or "").strip().upper()
    sc = ml_stats.safe_float(pick_score, 0.0)
    if sig == "BUY" or sc >= 65.0:
        return "买入"
    if sc >= 55.0:
        return "关注"
    if sc >= 45.0:
        return "观望"
    return "回避"


def evaluate_ai_ab_rows(
    market: str,
    rows: Sequence[Tuple[int, str, str, str, Optional[str], Optional[str], Optional[float], str, float]],
    window_days: int = 60,
    horizon: int = 5,
    as_of: Optional[str] = None,
) -> Tuple[Tuple[Any, ...], Dict[str, Any]]:
    """计算“AI 覆写 vs 纯规则 Top-N”增量 Alpha 归因与自动降级判定（pure function 便于单测）。

    rows 元素:
      (pick_id, trade_date, symbol, source, final_reco, rule_reco_or_none, pick_score, signal, excess_5d_pct)
    """
    now_dt = _now_utc_naive()
    as_of_s = as_of or (max(r[1] for r in rows) if rows else now_dt.strftime("%Y-%m-%d"))
    positive_recos = {"买入", "关注"}

    by_pick: Dict[int, List[Tuple[str, str, str, float, float]]] = {}
    override_count = 0
    upgrade_exs: List[float] = []
    downgrade_exs: List[float] = []

    for pick_id, _td, _sym, src, final_reco, rule_reco, ps, sig, ex5 in rows:
        if not math.isfinite(float(ex5)):
            continue
        f_reco = str(final_reco or "").strip()
        r_reco = str(rule_reco or "").strip() or _infer_rule_recommendation(sig, ps)
        src_s = str(src or "rule").strip().lower()
        score_f = ml_stats.safe_float(ps, 50.0)
        ex_f = float(ex5)
        by_pick.setdefault(int(pick_id), []).append((src_s, f_reco, r_reco, score_f, ex_f))

        if src_s == "ai" and f_reco and f_reco != r_reco:
            override_count += 1
            rank_order = {"回避": 0, "观望": 1, "关注": 2, "买入": 3}
            if rank_order.get(f_reco, 1) > rank_order.get(r_reco, 1):
                upgrade_exs.append(ex_f)
            else:
                downgrade_exs.append(ex_f)

    ai_all_exs: List[float] = []
    rule_all_exs: List[float] = []
    paired_diffs: List[float] = []
    ai_hits = 0
    rule_hits = 0
    sample_picks = len(by_pick)

    for _pid, items in by_pick.items():
        # AI 组：当期使用 AI 建议为 买入/关注（若无显式积极项则取 AI 评分最高前 3）
        ai_pos = [it[4] for it in items if it[0] == "ai" and it[1] in positive_recos]
        if not ai_pos:
            ai_items = [it for it in items if it[0] == "ai"]
            ai_items.sort(key=lambda it: it[3], reverse=True)
            ai_pos = [it[4] for it in ai_items[:3]]

        # 纯规则 Top-N 组：rule_reco IN (买入, 关注)，无积极项则取 rule pick_score 前 N（与 ai_pos 同规模）
        rule_pos = [it[4] for it in items if it[2] in positive_recos]
        if not rule_pos:
            sorted_rule = sorted(items, key=lambda it: it[3], reverse=True)
            k = max(len(ai_pos), min(3, len(sorted_rule)))
            rule_pos = [it[4] for it in sorted_rule[:k]]

        if ai_pos:
            ai_all_exs.extend(ai_pos)
            ai_hits += sum(1 for v in ai_pos if v > 0)
        if rule_pos:
            rule_all_exs.extend(rule_pos)
            rule_hits += sum(1 for v in rule_pos if v > 0)
        if ai_pos and rule_pos:
            paired_diffs.append((sum(ai_pos) / len(ai_pos)) - (sum(rule_pos) / len(rule_pos)))

    ai_avg = round(sum(ai_all_exs) / len(ai_all_exs), 4) if ai_all_exs else None
    rule_avg = round(sum(rule_all_exs) / len(rule_all_exs), 4) if rule_all_exs else None
    delta_alpha = round(ai_avg - rule_avg, 4) if (ai_avg is not None and rule_avg is not None) else None
    ai_hit_rate = round(100.0 * ai_hits / len(ai_all_exs), 2) if ai_all_exs else None
    rule_hit_rate = round(100.0 * rule_hits / len(rule_all_exs), 2) if rule_all_exs else None

    t_stat: Optional[float] = None
    p_value: Optional[float] = None
    if len(paired_diffs) >= 5:
        mu_d = sum(paired_diffs) / len(paired_diffs)
        var_d = sum((d - mu_d) ** 2 for d in paired_diffs) / max(len(paired_diffs) - 1, 1)
        se_d = math.sqrt(max(var_d, 0.0) / len(paired_diffs))
        if se_d > 1e-12:
            t_stat = round(mu_d / se_d, 4)
            p_value = round(2.0 * (1.0 - ml_stats.normal_cdf(abs(t_stat))), 6)
        elif abs(mu_d) > 1e-12:
            t_stat = 99.0 if mu_d > 0 else -99.0
            p_value = 0.0
        else:
            t_stat = 0.0
            p_value = 1.0

    # 自动降级判定：近窗样本 >= 20 期、覆写 >= 10 次且增量 Alpha <= -0.30% 且 t <= -1.65
    ai_degraded = 0
    degrade_reason = "样本不足或增量Alpha正常，维持AI研判"
    if (
        sample_picks >= 20
        and override_count >= 10
        and delta_alpha is not None
        and delta_alpha <= -0.30
        and t_stat is not None
        and t_stat <= -1.65
    ):
        ai_degraded = 1
        degrade_reason = (
            f"近{sample_picks}期AI覆写({override_count}次)增量Alpha={delta_alpha:+.2f}%显著为负(t={t_stat:.2f})，"
            "已自动降级为仅输出解释与风险提示"
        )
    elif delta_alpha is not None:
        degrade_reason = f"近{sample_picks}期AI覆写({override_count}次)增量Alpha={delta_alpha:+.2f}%，暂未触发降级"

    detail = {
        "upgradeCount": len(upgrade_exs),
        "upgradeAvgExcess": round(sum(upgrade_exs) / len(upgrade_exs), 4) if upgrade_exs else None,
        "downgradeCount": len(downgrade_exs),
        "downgradeAvgExcess": round(sum(downgrade_exs) / len(downgrade_exs), 4) if downgrade_exs else None,
        "pairedPickCount": len(paired_diffs),
        "aiSampleCount": len(ai_all_exs),
        "ruleSampleCount": len(rule_all_exs),
    }

    db_row = (
        market,
        int(horizon),
        as_of_s,
        int(window_days),
        int(sample_picks),
        int(override_count),
        ai_avg,
        rule_avg,
        delta_alpha,
        ai_hit_rate,
        rule_hit_rate,
        t_stat,
        p_value,
        ai_degraded,
        degrade_reason,
        json.dumps(detail, ensure_ascii=False),
        now_dt,
    )
    return db_row, detail


def run_ai_ab_attribution(c: Any, window_days: int = 60) -> str:
    """计算三市场“AI 覆写 vs 纯规则 Top-N”增量 Alpha 并落库 algo_ai_ab_attribution。"""
    ab_cols = _table_columns(c, "algo_ai_ab_attribution")
    if not ab_cols:
        return "ai_ab skip (missing algo_ai_ab_attribution)"
    item_cols = _table_columns(c, "market_stock_pick_item")
    has_rule_col = "rule_recommendation" in item_cols
    rule_sel = "i.rule_recommendation" if has_rule_col else "NULL"

    cutoff = (_now_utc_naive().date() - dt.timedelta(days=max(window_days * 2, 120))).isoformat()
    db_rows: List[Tuple[Any, ...]] = []

    for market in ("CN", "HK", "US"):
        rows = _q(
            c,
            f"""SELECT i.pick_id, p.trade_date, i.symbol, IFNULL(i.source,'rule'),
                       IFNULL(i.recommendation,''), {rule_sel}, i.pick_score, IFNULL(i.`signal`,'HOLD'),
                       (b.ret_5d - b.bench_5d) AS excess_5d
                FROM market_stock_pick_item i
                JOIN market_stock_pick p ON p.pick_id = i.pick_id
                JOIN algo_pick_backtest b ON b.item_id = i.item_id
                WHERE i.market=%s AND p.trade_date >= %s
                  AND b.ret_5d IS NOT NULL AND b.bench_5d IS NOT NULL
                ORDER BY p.trade_date ASC, i.rank_no ASC""",
            (market, cutoff),
        )
        # 取近 window_days 个选股交易日
        uniq_dates = sorted({str(r[1]) for r in rows})
        keep_dates = set(uniq_dates[-window_days:]) if len(uniq_dates) > window_days else set(uniq_dates)
        filtered = [
            (
                int(r[0]),
                str(r[1]),
                str(r[2]),
                str(r[3]),
                r[4],
                r[5],
                float(r[6]) if r[6] is not None else None,
                str(r[7]),
                float(r[8]),
            )
            for r in rows
            if str(r[1]) in keep_dates and r[8] is not None
        ]
        db_row, _ = evaluate_ai_ab_rows(market, filtered, window_days=window_days, horizon=5)
        db_rows.append(db_row)

    sql = """INSERT INTO algo_ai_ab_attribution (
        market, horizon, as_of, window_days, sample_picks, override_count,
        ai_avg_excess, rule_avg_excess, delta_alpha, ai_hit_rate, rule_hit_rate,
        t_stat, p_value, ai_degraded, degrade_reason, detail_json, update_time
    ) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)
    ON DUPLICATE KEY UPDATE
        window_days=VALUES(window_days), sample_picks=VALUES(sample_picks),
        override_count=VALUES(override_count),
        ai_avg_excess=VALUES(ai_avg_excess), rule_avg_excess=VALUES(rule_avg_excess),
        delta_alpha=VALUES(delta_alpha),
        ai_hit_rate=VALUES(ai_hit_rate), rule_hit_rate=VALUES(rule_hit_rate),
        t_stat=VALUES(t_stat), p_value=VALUES(p_value),
        ai_degraded=VALUES(ai_degraded), degrade_reason=VALUES(degrade_reason),
        detail_json=VALUES(detail_json), update_time=VALUES(update_time)"""
    with c.cursor() as cur:
        cur.executemany(sql, db_rows)
    degraded_n = sum(1 for r in db_rows if int(r[13]) == 1)
    return f"ai_ab markets={len(db_rows)} degraded={degraded_n}"
