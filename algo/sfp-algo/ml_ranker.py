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


MODEL_VERSION = "p16-v1"
UNIVERSE_VERSION = "pit-v1"
COST_MODEL_VERSION = "cost-v1"
MARKET_TIMEZONE_MAP = {"US": "America/New_York", "HK": "Asia/Hong_Kong", "CN": "Asia/Shanghai"}
# Fees and slippage are expressed in basis points per side. Baseline round-trip totals
# preserve the legacy COST_PCT_MAP values (percentage points).
COST_MODEL_CONFIG = {
    "US": {"buy_commission_bps": 1.0, "sell_commission_bps": 1.0, "tax_exchange_bps": 2.0, "slippage_bps": 4.0, "impact_coeff": 0.08, "adv_ref": 10_000_000.0},
    "HK": {"buy_commission_bps": 5.0, "sell_commission_bps": 5.0, "tax_exchange_bps": 6.0, "slippage_bps": 1.0, "impact_coeff": 0.10, "adv_ref": 50_000_000.0},
    "CN": {"buy_commission_bps": 2.0, "sell_commission_bps": 2.0, "tax_exchange_bps": 3.0, "slippage_bps": 2.5, "impact_coeff": 0.08, "adv_ref": 20_000_000.0},
}
COST_PCT_MAP = {m: round((c["buy_commission_bps"] + c["sell_commission_bps"] + 2 * c["tax_exchange_bps"] + 2 * c["slippage_bps"]) / 100.0, 4) for m, c in COST_MODEL_CONFIG.items()}
HORIZONS = (5, 10)
DEFAULT_PURGE_DAYS = 8
DEFAULT_EMBARGO_DAYS = 2
MIN_TRAIN_DAYS = 30
MIN_TEST_DAYS = 8
MIN_CROSS_SECTION = 12
POOL_CAP = 160
MIN_VALID_DAYS = 20
LOOKBACK_CAL_DAYS = 420
HALF_LIFE_DAYS = 60.0
MIN_FEATURE_COVERAGE = ml_stats.MIN_FEATURE_COVERAGE


def _cn_limit_threshold(symbol: str = "", name: str = "") -> float:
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


def _training_feature_coverage(
    days: Sequence[Dict[str, Any]],
    indices: Sequence[int],
    n_feats: int,
) -> Optional[List[float]]:
    """Q-18: 仅在指定训练日索引内统计每维原始特征有效覆盖率；若完全无 raw_features 返回 None。"""
    total = 0
    has_any_raw = False
    valid_counts = [0] * n_feats
    feat_names = FEATURE_NAMES[:n_feats]
    for idx_d in indices:
        day = days[idx_d]
        n_day = len(day["y"])
        raw_list = day.get("raw_features") or []
        total += n_day
        for rf in raw_list[:n_day]:
            if isinstance(rf, dict) and rf:
                has_any_raw = True
                for j, fname in enumerate(feat_names):
                    val = rf.get(fname)
                    if val is not None:
                        try:
                            if math.isfinite(float(val)):
                                valid_counts[j] += 1
                        except (TypeError, ValueError):
                            pass
    if total <= 0 or not has_any_raw:
        return None
    return [valid_counts[j] / float(total) for j in range(n_feats)]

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
    "rel_ret_20d",
    "ind_rel_ret_20d",
    "vol_compression",
    "pead_signal",
    "absa_surprise",
    "absa_novelty",
    "propagated_score",
    "sent_divergence",
    "parkinson_vol_20d",
    "downside_semivol_20d",
    "amihud_20d",
    "volume_price_corr_20d",
    "idio_momentum_60d",
    "sent_mom", "sent_acc", "disagreement",
    "clv", "atr_ratio", "chip_z", "news_resonance", "stalling_flag",
    "open_close_div", "vwap_dev_pct", "realized_jump_vol", "vol_concentration_hhi",
    "smart_money_score", "piotroski_fscore", "accruals", "filing_text_change",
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
    "rel_ret_20d": "相对市场20日超额",
    "ind_rel_ret_20d": "相对行业20日超额",
    "vol_compression": "波动率压缩比",
    "pead_signal": "财报后漂移",
    "absa_surprise": "ABSA惊喜度",
    "absa_novelty": "ABSA新颖度",
    "propagated_score": "产业链传导情绪",
    "sent_divergence": "舆情价格背离",
    "parkinson_vol_20d": "Parkinson高低价波动率",
    "downside_semivol_20d": "下行半波动率",
    "amihud_20d": "Amihud非流动性",
    "volume_price_corr_20d": "20日量价相关",
    "idio_momentum_60d": "60日特质动量",
    "sent_mom": "舆情动量", "sent_acc": "舆情加速度", "disagreement": "舆情分歧",
    "clv": "收盘位置", "atr_ratio": "ATR比率", "chip_z": "筹码Z分",
    "news_resonance": "新闻共振", "stalling_flag": "滞涨派发标记",
    "open_close_div": "开收盘分歧", "vwap_dev_pct": "VWAP偏离",
    "realized_jump_vol": "实现跳跃波动", "vol_concentration_hhi": "成交量集中度",
    "smart_money_score": "聪明资金评分", "piotroski_fscore": "Piotroski F分",
    "accruals": "应计项目", "filing_text_change": "申报文本变化",
}


def _now_utc_naive() -> dt.datetime:
    return dt.datetime.now(dt.timezone.utc).replace(tzinfo=None, microsecond=0)


def _trimmed_mean(values: Sequence[float], trim: float = 0.1) -> Optional[float]:
    clean = sorted(float(v) for v in values if math.isfinite(float(v)))
    if not clean:
        return None
    cut = min((len(clean)-1)//2, int(math.ceil(len(clean) * max(0.0, min(trim, 0.45)))) if len(clean) >= 4 else 0)
    kept = clean[cut:len(clean)-cut] if cut else clean
    return sum(kept) / len(kept)


def _winsorize_training_targets(values: Any) -> Any:
    arr = np.asarray(values, dtype=float)
    if arr.size < 10:
        return arr
    lo, hi = np.quantile(arr, [0.01, 0.99])
    return np.clip(arr, lo, hi)


def _daily_normalize_targets(values: Any) -> Tuple[Any, float]:
    """截面日均归一化；返回 z 分数与稳健波动尺度。"""
    arr = np.asarray(values, dtype=float)
    if arr.size == 0:
        return arr, 1.0
    finite = arr[np.isfinite(arr)]
    if finite.size == 0:
        return np.zeros_like(arr), 1.0
    center = float(np.mean(finite))
    scale = float(np.std(finite, ddof=1)) if finite.size > 1 else 0.0
    if not math.isfinite(scale) or scale < 1e-8:
        scale = 1.0
    return np.where(np.isfinite(arr), (arr - center) / scale, 0.0), scale


def _volatility_adaptive_weight(age_days: int, volatility: float, reference_volatility: float,
                                half_life_days: float = HALF_LIFE_DAYS) -> float:
    """按截面波动自适应半衰期，波动高时衰减更快。"""
    vol = max(ml_stats.safe_float(volatility, reference_volatility), 1e-6)
    ref = max(ml_stats.safe_float(reference_volatility, vol), 1e-6)
    ratio = min(max(ref / vol, 0.5), 2.0)
    half_life = max(5.0, float(half_life_days) * ratio)
    return math.exp(-math.log(2.0) * max(0, int(age_days)) / half_life)


def _training_reference_volatility(days: Sequence[Dict[str, Any]], train_indices: Sequence[int]) -> float:
    """用明确给定的训练日计算权重基准，避免测试折参与统计。"""
    values = [max(float(days[i]["y_scale"]), 1e-6) for i in train_indices]
    return statistics.median(values) if values else 1.0


def _monotone_constraints(n_features: Optional[int] = None) -> List[int]:
    """经济学弱单调约束：正向因子 +1，背离因子 -1。"""
    positive = {"pead_signal", "eps_surprise", "fundamental_score", "absa_surprise",
                "piotroski_fscore", "smart_money_score"}
    negative = {"sent_divergence", "accruals", "stalling_flag"}
    constraints = [1 if name in positive else -1 if name in negative else 0 for name in FEATURE_NAMES]
    return constraints if n_features is None else constraints[:max(0, int(n_features))]


def _fit_isotonic_mapping(x_values: Sequence[float], y_values: Sequence[float]) -> Dict[str, List[float]]:
    """纯 Python 保序回归（PAV），供预测头与 ensemble 分数对齐。"""
    pairs = sorted((ml_stats.safe_float(x, math.nan), ml_stats.safe_float(y, math.nan))
                   for x, y in zip(x_values, y_values)
                   if math.isfinite(ml_stats.safe_float(x, math.nan)) and math.isfinite(ml_stats.safe_float(y, math.nan)))
    if not pairs:
        return {"x": [], "y": []}
    blocks: List[List[float]] = []
    for x, y in pairs:
        blocks.append([x, x, y, 1.0])
        while len(blocks) >= 2 and blocks[-2][2] > blocks[-1][2]:
            left, right = blocks[-2], blocks[-1]
            weight = left[3] + right[3]
            blocks[-2:] = [[left[0], right[1], (left[2] * left[3] + right[2] * right[3]) / weight, weight]]
    return {"x": [b[0] for b in blocks] + [blocks[-1][1]],
            "y": [b[2] for b in blocks] + [blocks[-1][2]]}


def _apply_isotonic_mapping(mapping: Dict[str, Sequence[float]], values: Sequence[float]) -> List[float]:
    xs, ys = list(mapping.get("x") or []), list(mapping.get("y") or [])
    if len(xs) < 2 or len(xs) != len(ys):
        return [ml_stats.safe_float(v, 0.0) for v in values]
    out: List[float] = []
    for value in values:
        x = ml_stats.safe_float(value, xs[0])
        pos = bisect.bisect_right(xs, x) - 1
        pos = min(max(pos, 0), len(xs) - 2)
        span = xs[pos + 1] - xs[pos]
        frac = (x - xs[pos]) / span if span > 1e-12 else 0.0
        out.append(ys[pos] * (1.0 - frac) + ys[pos + 1] * frac)
    return out


def _pead_signal(filed_date: Optional[str], eps_surprise: Optional[float], td: str) -> Optional[float]:
    """Point-in-time PEAD signal, expiring after 45 calendar days."""
    if filed_date is None or eps_surprise is None:
        return None
    try:
        days = (dt.date.fromisoformat(td[:10]) - dt.date.fromisoformat(str(filed_date)[:10])).days
    except (TypeError, ValueError):
        return None
    if days < 0:
        return None
    return float(eps_surprise) * math.exp(-days / 20.0) if days <= 45 else 0.0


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
    base_cols = ["market", "horizon", "model_name", "as_of", "sample_days", "sample_rows", "n_folds", "purge_days", "embargo_days", "rank_ic_mean", "rank_ic_ir", "sharpe", "dsr", "bh_fdr_p", "raw_brier", "calibrated_brier", "calibration_method", "psi_max", "psi_status", "psi_json", "fold_metrics_json", "gate_passed", "gate_reason", "update_time"]
    extra_cols = ["coverage_ratio", "pit_verified", "pit_gate_reason", "net_top5_excess", "fill_rate",
                  "net_top10_excess", "win_rate", "max_drawdown", "turnover_rate", "capacity_est",
                  "sensitivity_json", "regime_metrics_json", "financial_filed_coverage",
                  "model_version", "universe_version", "cost_model_version",
                  "mono_spearman", "top_bottom_spread", "concept_drift", "weighted_psi"]
    available = _table_columns(c, "algo_ml_model_eval")
    cols = base_cols + [name for name in extra_cols if name in available]
    sql = (f"INSERT INTO algo_ml_model_eval ({','.join(cols)}) VALUES ({','.join(['%s'] * len(cols))}) "
           + "ON DUPLICATE KEY UPDATE "
           + ",".join(f"{name}=VALUES({name})" for name in cols if name not in {"market", "horizon", "model_name", "as_of"}))
    mapped_rows = []
    for row in rows:
        values = dict(zip(extra_cols, row[24:]))
        mapped_rows.append(tuple(row[:24]) + tuple(values.get(name) for name in cols[24:]))
    with c.cursor() as cur:
        cur.executemany(sql, mapped_rows)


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
                pred_cols = ["market", "trade_date", "horizon", "symbol", "name", "industry", "model_version", "ridge_score", "lgbm_score", "ensemble_score", "pred_excess_pct", "raw_prob", "calibrated_prob", "calibration_method", "shap_base", "shap_json", "psi_status", "update_time"]
                available = _table_columns(c, "algo_ml_prediction")
                extras = ["pred_uncertainty", "pred_ci_low", "pred_ci_high", "universe_version", "cost_model_version"]
                cols = pred_cols + [name for name in extras if name in available]
                sql = f"INSERT INTO algo_ml_prediction ({','.join(cols)}) VALUES ({','.join(['%s'] * len(cols))})"
                mapped_rows = []
                for row in rows:
                    values = {"pred_uncertainty": row[18] if len(row) > 18 else None,
                              "pred_ci_low": row[19] if len(row) > 19 else None,
                              "pred_ci_high": row[20] if len(row) > 20 else None,
                              "universe_version": UNIVERSE_VERSION, "cost_model_version": COST_MODEL_VERSION}
                    mapped_rows.append(tuple(row[:18]) + tuple(values[name] for name in cols[18:]))
                cur.executemany(sql, mapped_rows)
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
    rel_ret_20d: Optional[float] = None,
    ind_rel_ret_20d: Optional[float] = None,
    pead_signal: Optional[float] = None,
    absa_surprise: Optional[float] = None,
    absa_novelty: Optional[float] = None,
    propagated_score: Optional[float] = None,
    sent_divergence: Optional[float] = None,
    extra_feature_values: Optional[Dict[str, Optional[float]]] = None,
) -> Dict[str, Optional[float]]:
    """根据截止 idx 日的历史 K 线与点时因子计算 15 维无前视原始特征。

    bars[k] = (trade_date, open, close, high, low, volume, dollar_vol)
    adj_ratios[k]: f(k) / f(latest)，使历史复权价在同一基准下连续可比。
    """
    if idx < MIN_VALID_DAYS - 1 or idx >= len(bars):
        return {}

    def _px(k: int) -> float:
        cl = float(bars[k][2])
        if adj_ratios is not None and k < len(adj_ratios) and adj_ratios[k] > 0:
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
    ret_60d = (c0 / c60 - 1.0) * 100.0 if c60 > 0 else None

    closes_20 = [_px(k) for k in range(idx - 19, idx + 1)]
    ma20 = sum(closes_20) / len(closes_20)
    ma_gap_20 = (c0 / ma20 - 1.0) * 100.0 if ma20 > 0 else 0.0

    rets_20: List[float] = []
    for k in range(max(1, idx - 19), idx + 1):
        prev_p = _px(k - 1)
        cur_p = _px(k)
        if prev_p > 0 and cur_p > 0:
            rets_20.append(cur_p / prev_p - 1.0)
    vol_20d = statistics.stdev(rets_20) * math.sqrt(252.0) * 100.0 if len(rets_20) >= 5 else 0.0
    rets_5 = []
    for k in range(max(1, idx - 4), idx + 1):
        prev_p, cur_p = _px(k - 1), _px(k)
        if prev_p > 0 and cur_p > 0:
            rets_5.append(cur_p / prev_p - 1.0)
    vol_5 = statistics.stdev(rets_5) * math.sqrt(252.0) * 100.0 if len(rets_5) >= 3 else None
    vol_compression = (vol_5 / vol_20d) if vol_5 is not None and vol_20d > 1e-12 else None
    downside = [min(r, 0.0) for r in rets_20]
    downside_semivol = statistics.stdev(downside) * math.sqrt(252.0) * 100.0 if len(downside) >= 5 else None
    parkinson_terms = []
    for k in range(max(0, idx-19), idx+1):
        hi, lo = bars[k][3], bars[k][4]
        if hi and lo and hi > lo > 0:
            parkinson_terms.append(math.log(float(hi)/float(lo))**2 / (4.0*math.log(2.0)))
    parkinson_vol = math.sqrt(252.0 * sum(parkinson_terms)/len(parkinson_terms))*100.0 if len(parkinson_terms) >= 5 else None
    dollar_vols = [max(float(bars[k][6] or 0.0), 0.0) for k in range(max(0, idx-19), idx+1)]
    amihud_terms = [abs(rets_20[k]) / dollar_vols[k+1] for k in range(min(len(rets_20), max(0, len(dollar_vols)-1))) if dollar_vols[k+1] > 0]
    amihud = sum(amihud_terms)/len(amihud_terms) if amihud_terms else None
    volumes = [math.log1p(max(float(bars[k][5] or 0.0), 0.0)) for k in range(max(0, idx-19), idx+1)]
    aligned_returns = rets_20[-len(volumes):]
    volume_price_corr = ml_stats._pearson(aligned_returns, volumes[-len(aligned_returns):]) if len(aligned_returns) >= 5 else None
    # Filled from the daily cross-section after all symbols are available.
    idio_momentum = None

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

    result = {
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
        "rel_ret_20d": ml_stats.safe_float(rel_ret_20d, math.nan) if rel_ret_20d is not None else None,
        "ind_rel_ret_20d": ml_stats.safe_float(ind_rel_ret_20d, math.nan) if ind_rel_ret_20d is not None else None,
        "vol_compression": vol_compression,
        "pead_signal": ml_stats.safe_float(pead_signal, math.nan) if pead_signal is not None else None,
        "absa_surprise": ml_stats.safe_float(absa_surprise, math.nan) if absa_surprise is not None else None,
        "absa_novelty": ml_stats.safe_float(absa_novelty, math.nan) if absa_novelty is not None else None,
        "propagated_score": ml_stats.safe_float(propagated_score, math.nan) if propagated_score is not None else None,
        "sent_divergence": ml_stats.safe_float(sent_divergence, math.nan) if sent_divergence is not None else None,
        "parkinson_vol_20d": parkinson_vol,
        "downside_semivol_20d": downside_semivol,
        "amihud_20d": amihud,
        "volume_price_corr_20d": volume_price_corr,
        "idio_momentum_60d": idio_momentum,
    }
    for name in FEATURE_NAMES[28:]:
        value = (extra_feature_values or {}).get(name)
        result[name] = ml_stats.safe_float(value, math.nan) if value is not None else None
    return result


def simulate_holding_execution(
    bars: Sequence[Tuple[str, Optional[float], float, Optional[float], Optional[float], Optional[float], float]],
    adj_ratios: Optional[Sequence[float]],
    idx: int,
    horizon: int,
    market: str,
    cost_scale: float = 1.0,
    signal_adv20: Optional[float] = None,
    symbol: str = "",
    name: str = "",
) -> Dict[str, Any]:
    """Simulate executable T+1 entry and delayed close exit; all returns/costs are percent."""
    mkt = str(market).upper()
    limit_pct = _cn_limit_threshold(symbol=symbol, name=name) if mkt == "CN" else 0.095
    empty = {"filled": False, "unfilled_reason": "unfilled_entry", "gross_return_pct": None,
             "net_return_pct": None, "cost_pct": None, "slippage_pct": None, "impact_pct": None,
             "actual_holding_days": 0, "entry_date": None, "exit_date": None}
    if idx < 0 or idx >= len(bars):
        empty["unfilled_reason"] = "invalid_signal_index"
        return empty

    def ratio(k: int) -> float:
        return float(adj_ratios[k]) if adj_ratios is not None and k < len(adj_ratios) and adj_ratios[k] and adj_ratios[k] > 0 else 1.0

    def positive_finite(value: Any) -> bool:
        return value is not None and math.isfinite(float(value)) and float(value) > 0

    entry_i = None
    for k in range(idx + 1, min(len(bars), idx + 4)):
        b = bars[k]
        op = b[1]
        if not all(positive_finite(value) for value in (op, b[2], b[5], b[6])):
            continue
        prev_close = bars[k - 1][2] if k > 0 else 0.0
        if mkt == "CN" and b[3] is not None and b[4] is not None and prev_close > 0:
            adj_op = float(op) * ratio(k)
            adj_prev_close = float(prev_close) * ratio(k - 1)
            if abs(float(b[3]) - float(b[4])) <= 1e-6 * float(op) and adj_prev_close > 0 and adj_op / adj_prev_close - 1.0 >= limit_pct:
                continue
        entry_i = k
        break
    if entry_i is None:
        return empty

    target_i = idx + int(horizon)
    exit_i = None
    for k in range(max(target_i, entry_i + (1 if mkt == "CN" else 0)), min(len(bars), target_i + 4)):
        b = bars[k]
        close = b[2]
        if not all(positive_finite(value) for value in (close, b[5], b[6])):
            continue
        prev_close = bars[k - 1][2] if k > 0 else 0.0
        if mkt == "CN" and b[3] is not None and b[4] is not None and prev_close > 0:
            adj_close = float(close) * ratio(k)
            adj_prev_close = float(prev_close) * ratio(k - 1)
            if abs(float(b[3]) - float(b[4])) <= 1e-6 * float(close) and adj_prev_close > 0 and adj_close / adj_prev_close - 1.0 <= -limit_pct:
                continue
        exit_i = k
        break
    if exit_i is None:
        empty["unfilled_reason"] = "unfilled_exit"
        empty["entry_date"] = bars[entry_i][0]
        return empty

    entry_px = float(bars[entry_i][1]) * ratio(entry_i)
    exit_px = float(bars[exit_i][2]) * ratio(exit_i)
    gross = (exit_px / entry_px - 1.0) * 100.0 if entry_px > 0 else math.nan
    if not math.isfinite(gross):
        empty["unfilled_reason"] = "invalid_price"
        return empty
    cfg = COST_MODEL_CONFIG.get(mkt, COST_MODEL_CONFIG["US"])
    explicit_bps = cfg["buy_commission_bps"] + cfg["sell_commission_bps"] + 2 * cfg["tax_exchange_bps"]
    slip_bps = 2 * cfg["slippage_bps"]
    adv = max(0.0, float(signal_adv20 or bars[idx][6] or 0.0))
    impact_bps = cfg["impact_coeff"] * math.sqrt(cfg["adv_ref"] / max(adv, 1.0)) * 2.0
    cost_pct = (explicit_bps + slip_bps + impact_bps) * max(0.0, float(cost_scale)) / 100.0
    slippage_pct = slip_bps * max(0.0, float(cost_scale)) / 100.0
    impact_pct = impact_bps * max(0.0, float(cost_scale)) / 100.0
    # 构造真实逐日盯市净收益率路径，供 1/H 分批日度组合净值序列（Q-04）使用
    daily_net_returns: Dict[str, float] = {}
    cost_dec = cost_pct / 100.0
    for k in range(entry_i, exit_i + 1):
        bar_date = str(bars[k][0])
        if k == entry_i:
            p0 = float(bars[k][1]) * ratio(k)
            p1 = float(bars[k][2]) * ratio(k)
            day_ret = (p1 / p0 - 1.0) if p0 > 0 else 0.0
            day_cost = cost_dec if entry_i == exit_i else (0.5 * cost_dec)
        else:
            p0 = float(bars[k - 1][2]) * ratio(k - 1)
            p1 = float(bars[k][2]) * ratio(k)
            day_ret = (p1 / p0 - 1.0) if p0 > 0 else 0.0
            day_cost = (0.5 * cost_dec) if k == exit_i else 0.0
        if math.isfinite(day_ret):
            daily_net_returns[bar_date] = day_ret - day_cost
    return {"filled": True, "unfilled_reason": None, "gross_return_pct": gross,
            "net_return_pct": gross - cost_pct, "cost_pct": cost_pct, "slippage_pct": slippage_pct,
            "impact_pct": impact_pct, "actual_holding_days": exit_i - entry_i + 1,
            "entry_date": bars[entry_i][0], "exit_date": bars[exit_i][0],
            "daily_net_returns": daily_net_returns}


def _forward_holding_return_pct(bars, adj_ratios, idx, horizon, market) -> Optional[float]:
    """Compatibility wrapper returning executable gross return."""
    result = simulate_holding_execution(bars, adj_ratios, idx, horizon, market)
    return result["gross_return_pct"] if result["filled"] else None


def _relevance_labels_5bins(targets: Sequence[float]) -> List[int]:
    """Average-rank bucket labels, using ten grades on broad cross sections."""
    n = len(targets)
    if n == 0:
        return []
    ranks = ml_stats._avg_ranks([float(v) for v in targets])
    bins = 10 if n >= 30 else 5
    labels = [2] * n
    for i, rank in enumerate(ranks):
        q = int(((rank - 1.0) * bins) / max(n, 1))
        labels[i] = min(max(q, 0), bins - 1)
    return labels


def _cross_section_z(vals: Sequence[float]) -> Tuple[List[float], float, float]:
    seq = [float(v) for v in vals] if vals is not None else []
    if not seq:
        return [], 0.0, 1.0
    mu = sum(seq) / len(seq)
    sd = math.sqrt(sum((v - mu) ** 2 for v in seq) / len(seq))
    if sd <= 1e-12:
        return [0.0 for _ in seq], mu, 1.0
    return [(v - mu) / sd for v in seq], mu, sd


def _fit_fold_feature_scaler(X: Any) -> Tuple[Any, Any]:
    """Fit per-column Z-score parameters on training rows only."""
    arr = np.asarray(X, dtype=float)
    means = np.nanmean(np.where(np.isfinite(arr), arr, np.nan), axis=0)
    means = np.where(np.isfinite(means), means, 0.0)
    filled = np.where(np.isfinite(arr), arr, means)
    scales = np.std(filled, axis=0, ddof=1) if len(filled) > 1 else np.ones(arr.shape[1])
    scales = np.where(np.isfinite(scales) & (scales > 1e-12), scales, 1.0)
    return means, scales


def _apply_fold_feature_scaler(X: Any, means: Any, scales: Any, gates: Any) -> Any:
    arr = np.asarray(X, dtype=float)
    arr = np.where(np.isfinite(arr), arr, means)
    return ((arr - means) / scales) * gates


def _fit_ridge(X: Any, y: Any, weights: Any, alpha: float) -> Any:
    class _CompatibleRidge:
        def __init__(self, base: Any) -> None:
            self.base = base
            self.coef_ = base.coef_
            self.intercept_ = base.intercept_

        def predict(self, mat: Any) -> Any:
            arr = np.asarray(mat, dtype=float)
            if arr.ndim == 2 and arr.shape[1] > len(self.coef_):
                arr = arr[:, :len(self.coef_)]
            return self.base.predict(arr)

    if Ridge is not None:
        model = Ridge(alpha=float(alpha), random_state=42)
        model.fit(X, y, sample_weight=weights)
        return _CompatibleRidge(model)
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
            arr = np.asarray(mat, dtype=float)
            if arr.ndim == 2 and arr.shape[1] > len(self.coef_):
                arr = arr[:, :len(self.coef_)]
            return arr @ self.coef_ + self.intercept_

    return _FallbackRidge(coef, intercept)


def _fit_huber(X: Any, y: Any, weights: Any, alpha: float, gamma: float = 1.6) -> Any:
    """Pure NumPy IRLS Huber head with additional negative-tail sample weight."""
    if np is None:
        return None
    target = np.asarray(y, dtype=float)
    base = np.asarray(weights, dtype=float)
    if target.size != base.size or not target.size:
        return _fit_ridge(X, y, weights, alpha)
    tail_cut = float(np.quantile(target, 0.20))
    robust_weights = base * np.where(target <= tail_cut, max(1.0, gamma), 1.0)
    model = _fit_ridge(X, target, robust_weights, alpha)
    for _ in range(4):
        residual = target - np.asarray(model.predict(X), dtype=float)
        abs_resid = np.abs(residual)
        scale = float(np.median(abs_resid)) * 1.4826 + 1e-8
        cutoff = 1.345 * scale
        huber_weights = np.minimum(1.0, cutoff / np.maximum(abs_resid, 1e-12))
        model = _fit_ridge(X, target, robust_weights * huber_weights, alpha)
    return model


def _fit_lgbm_ranker(X_train: Any, y_train_labels: Sequence[int], groups: Sequence[int], sample_weight: Optional[Sequence[float]] = None) -> Any:
    if lgb is None or len(groups) == 0:
        return None
    ranker = lgb.LGBMRanker(
        objective="lambdarank",
        lambdarank_truncation_level=15,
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


def _fit_lgbm_regressor(X_train: Any, y_train: Any, sample_weight: Optional[Sequence[float]] = None) -> Any:
    """LightGBM Huber 回归头，约束经济学上明确的弱单调方向。"""
    if lgb is None or np is None:
        return None
    params: Dict[str, Any] = {
        "objective": "huber", "alpha": 0.9, "max_depth": 3, "num_leaves": 7,
        "n_estimators": 60, "learning_rate": 0.05, "min_child_samples": 15,
        "subsample": 0.8, "subsample_freq": 1, "colsample_bytree": 0.8,
        "reg_alpha": 1.0, "reg_lambda": 10.0, "n_jobs": 1, "verbose": -1,
        "random_state": 42, "monotone_constraints": _monotone_constraints(getattr(X_train, "shape", (0, 0))[1]),
    }
    try:
        model = lgb.LGBMRegressor(**params)
    except TypeError:
        params.pop("monotone_constraints", None)
        model = lgb.LGBMRegressor(**params)
    kwargs: Dict[str, Any] = {}
    if sample_weight is not None and len(sample_weight) == len(y_train):
        kwargs["sample_weight"] = np.asarray(sample_weight, dtype=float)
    try:
        model.fit(X_train, np.asarray(y_train, dtype=float), **kwargs)
        return model
    except Exception:
        return None


def _shap_payload(
    base_val: float,
    contribs: Sequence[float],
    feat_values: Sequence[float],
    model_tag: str,
) -> Tuple[float, str]:
    """生成前端瀑布图可直接渲染的 SHAP JSON 字符串，保持严格可加性 base + sum(shap) = pred。"""
    base_r = round(ml_stats.safe_float(base_val, 0.0), 4)
    items = []
    n_feats = min(len(FEATURE_NAMES), len(contribs), len(feat_values))
    for idx, feat in enumerate(FEATURE_NAMES[:n_feats]):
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
    pit_meta: Optional[Dict[str, Any]] = None,
) -> Dict[str, Any]:
    """纯计算引擎：在按日期升序排列的截面面板 day_panels 上完成 CV 评估、校准、PSI 与最新日推理。

    day_panels 元素结构:
      {
        "trade_date": "YYYY-MM-DD",
        "rows": [{"symbol": str, "name": str, "industry": str, "raw_features": dict, "x": list[float], "target_excess": Optional[float]}]
      }
    """
    if purge_days is None:
        purge_days = max(5, int(horizon)) + 3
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
        n_feats = min(len(FEATURE_NAMES), min((len(r.get("x") or []) for r in valid_rows), default=len(FEATURE_NAMES)))
        xs = np.asarray([r["x"][:n_feats] for r in valid_rows], dtype=float)
        y_norm, y_scale = _daily_normalize_targets(ys)
        labels = _relevance_labels_5bins(ys)
        prepared_days.append(
            {
                "trade_date": str(d["trade_date"]),
                "X": xs,
                "y": np.asarray(ys, dtype=float),
                "y_norm": np.asarray(y_norm, dtype=float),
                "y_scale": y_scale,
                "labels": labels,
                "raw_features": [r.get("raw_features") or {} for r in valid_rows],
                "executions": [r.get("execution") or {} for r in valid_rows],
                "all_executions": [r.get("execution") or {} for r in d["rows"]],
                "symbols": [r.get("symbol") for r in valid_rows],
            }
        )
    def _day_weight(idx_d: int, max_idx: int, reference_volatility: float) -> float:
        day = prepared_days[idx_d]
        return _volatility_adaptive_weight(max_idx - idx_d, day["y_scale"], reference_volatility)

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

    model_oos: Dict[str, Dict[str, Any]] = {
        name: {"ics": [], "top_rets": [], "scores": [], "y_bin": [], "preds": [], "actuals": [], "dates": [], "fold_metrics": [],
               "top10": [], "wins": [], "fills": [], "daily": [], "selected": [], "capacity": [],
               "sensitivity": {"0.75x": [], "1.00x": [], "1.25x": []}, "regimes": {}, "fold_daily": [],
               "cohorts": [], "fold_cohorts": {}}
        for name in ("ridge", "lgbm_ranker", "lgbm_regressor", "ensemble")
    }

    def _select_alpha(tr_idx: Sequence[int]) -> float:
        # Tail validation is carved only from this fold's training indices.
        usable = sorted(tr_idx)
        val_size = max(4, min(8, len(usable) // 5))
        inner_gap = int(purge_days) + int(embargo_days)
        split_at = len(usable) - val_size - inner_gap
        if split_at < 12:
            return 10.0
        inner_train, inner_val = usable[:split_at], usable[split_at + inner_gap:]
        max_tr = inner_train[-1]
        reference_volatility = _training_reference_volatility(prepared_days, inner_train)
        X_tr_list, y_tr_list, w_tr_list = [], [], []
        for idx_d in inner_train:
            decay = _day_weight(idx_d, max_tr, reference_volatility)
            pd_day = prepared_days[idx_d]
            X_tr_list.append(pd_day["X"])
            y_tr_list.append(pd_day["y_norm"])
            w_tr_list.extend([decay] * len(pd_day["y"]))
        X_tr_raw_in = np.vstack(X_tr_list)
        y_tr = _winsorize_training_targets(np.concatenate(y_tr_list))
        w_tr = np.asarray(w_tr_list, dtype=float)
        in_means, in_scales = _fit_fold_feature_scaler(X_tr_raw_in)
        in_cov = _training_feature_coverage(prepared_days, inner_train, X_tr_raw_in.shape[1])
        in_dates = [prepared_days[idx_d]["trade_date"] for idx_d in inner_train for _ in range(len(prepared_days[idx_d]["y"]))]
        in_gates = np.asarray(ml_stats.compute_fold_feature_gates(
            _apply_fold_feature_scaler(X_tr_raw_in, in_means, in_scales, np.ones(X_tr_raw_in.shape[1])),
            y_tr, in_dates, min_coverage=MIN_FEATURE_COVERAGE, feature_coverage=in_cov,
        ), dtype=float)
        if in_gates.size != X_tr_raw_in.shape[1] or not np.all(np.isfinite(in_gates)):
            in_gates = np.ones(X_tr_raw_in.shape[1], dtype=float)
        X_tr = _apply_fold_feature_scaler(X_tr_raw_in, in_means, in_scales, in_gates)
        scores: Dict[float, List[float]] = {a: [] for a in ridge_alphas}
        for alpha in ridge_alphas:
            r_mod = _fit_huber(X_tr, y_tr, w_tr, alpha)
            for idx_d in inner_val:
                pd_day = prepared_days[idx_d]
                X_val = _apply_fold_feature_scaler(pd_day["X"], in_means, in_scales, in_gates)
                ic = ml_stats.cross_sectional_rank_ic(r_mod.predict(X_val), pd_day["y"])
                if ic is not None:
                    scores[alpha].append(ic)
        return max(ridge_alphas, key=lambda a: sum(scores[a]) / len(scores[a]) if scores[a] else -1.0)

    def _select_ensemble_weight(tr_idx: Sequence[int], alpha: float) -> float:
        """Select Ridge share on a purged validation tail wholly inside this fold's training data."""
        usable = sorted(tr_idx)
        val_size = max(4, min(8, len(usable) // 5))
        gap = int(purge_days) + int(embargo_days)
        split_at = len(usable) - val_size - gap
        if split_at < 12 or lgb is None:
            return 0.40 if lgb is not None else 1.0
        inner_train, inner_val = usable[:split_at], usable[split_at + gap:]
        if len(inner_val) < 4:
            return 0.40
        max_idx = inner_train[-1]
        reference_volatility = _training_reference_volatility(prepared_days, inner_train)
        xs, ys, weights, labels, groups = [], [], [], [], []
        for idx_d in inner_train:
            day = prepared_days[idx_d]
            decay = _day_weight(idx_d, max_idx, reference_volatility)
            xs.append(day["X"])
            ys.append(day["y_norm"])
            weights.extend([decay] * len(day["y"]))
            labels.extend(day["labels"])
            groups.append(len(day["y"]))
        if sum(map(len, ys)) < 120:
            return 0.40
        X_in_raw = np.vstack(xs)
        y_in = _winsorize_training_targets(np.concatenate(ys))
        in_means, in_scales = _fit_fold_feature_scaler(X_in_raw)
        in_cov = _training_feature_coverage(prepared_days, inner_train, X_in_raw.shape[1])
        in_dates = [prepared_days[idx_d]["trade_date"] for idx_d in inner_train for _ in range(len(prepared_days[idx_d]["y"]))]
        in_gates = np.asarray(ml_stats.compute_fold_feature_gates(
            _apply_fold_feature_scaler(X_in_raw, in_means, in_scales, np.ones(X_in_raw.shape[1])),
            y_in, in_dates, min_coverage=MIN_FEATURE_COVERAGE, feature_coverage=in_cov,
        ), dtype=float)
        if in_gates.size != X_in_raw.shape[1] or not np.all(np.isfinite(in_gates)):
            in_gates = np.ones(X_in_raw.shape[1], dtype=float)
        X_in = _apply_fold_feature_scaler(X_in_raw, in_means, in_scales, in_gates)
        ridge_model = _fit_huber(X_in, y_in, np.asarray(weights), alpha)
        lgb_model = _fit_lgbm_ranker(X_in, labels, groups, sample_weight=weights)
        if lgb_model is None:
            return 1.0
        candidates = (0.2, 0.4, 0.6, 0.8)
        ic_by_weight: Dict[float, List[float]] = {w: [] for w in candidates}
        for idx_d in inner_val:
            day = prepared_days[idx_d]
            X_val = _apply_fold_feature_scaler(day["X"], in_means, in_scales, in_gates)
            zr, _, _ = _cross_section_z(ridge_model.predict(X_val))
            zl, _, _ = _cross_section_z(lgb_model.predict(X_val))
            for w in candidates:
                ic = ml_stats.cross_sectional_rank_ic([w * a + (1.0 - w) * b for a, b in zip(zr, zl)], day["y"])
                if ic is not None:
                    ic_by_weight[w].append(ic)
        valid = [(sum(vals) / len(vals), w) for w, vals in ic_by_weight.items() if vals]
        return max(valid)[1] if valid else 0.40

    # 2. 按最优 alpha 完整评估 Ridge、LightGBM Ranker 与融合模型
    has_lgbm_any = False
    fold_alpha: Dict[int, float] = {}
    fold_ensemble_weight: Dict[int, float] = {}
    feature_importance = {name: 0.0 for name in FEATURE_NAMES}
    for sp in splits:
        tr_idx = sp["train_idx"]
        te_idx = sp["test_idx"]
        max_tr = tr_idx[-1]
        reference_volatility = _training_reference_volatility(prepared_days, tr_idx)
        X_tr_list, y_tr_list, w_tr_list, lbl_tr_list, grp_tr_list = [], [], [], [], []
        for idx_d in tr_idx:
            decay = _day_weight(idx_d, max_tr, reference_volatility)
            pd_day = prepared_days[idx_d]
            X_tr_list.append(pd_day["X"])
            y_tr_list.append(pd_day["y_norm"])
            cnt = len(pd_day["y"])
            w_tr_list.extend([decay] * cnt)
            lbl_tr_list.extend(pd_day["labels"])
            grp_tr_list.append(cnt)

        X_tr_raw = np.vstack(X_tr_list)
        y_tr = _winsorize_training_targets(np.concatenate(y_tr_list))
        w_tr = np.asarray(w_tr_list, dtype=float)
        dates_tr = [prepared_days[idx_d]["trade_date"] for idx_d in tr_idx for _ in range(len(prepared_days[idx_d]["y"]))]
        fold_means, fold_scales = _fit_fold_feature_scaler(X_tr_raw)
        fold_coverage = _training_feature_coverage(prepared_days, tr_idx, X_tr_raw.shape[1])
        fold_gates = np.asarray(ml_stats.compute_fold_feature_gates(
            _apply_fold_feature_scaler(X_tr_raw, fold_means, fold_scales, np.ones(X_tr_raw.shape[1])),
            y_tr, dates_tr, min_coverage=MIN_FEATURE_COVERAGE, feature_coverage=fold_coverage,
        ), dtype=float)
        if fold_gates.size != X_tr_raw.shape[1] or not np.all(np.isfinite(fold_gates)):
            fold_gates = np.ones(X_tr_raw.shape[1], dtype=float)
        X_tr = _apply_fold_feature_scaler(X_tr_raw, fold_means, fold_scales, fold_gates)
        low_cov_count = sum(1 for c_val in (fold_coverage or []) if c_val < MIN_FEATURE_COVERAGE)
        fold_gate_summary = {"activeFeatures": int(np.count_nonzero(fold_gates > 0)),
                             "shrunkFeatures": int(np.count_nonzero((fold_gates > 0) & (fold_gates < 1))),
                             "lowCoverageFeatures": int(low_cov_count),
                             "featureGates": [round(float(g), 4) for g in fold_gates]}
        fold_gate_summary["featureGatesSummary"] = {
            "activeFeatures": fold_gate_summary["activeFeatures"],
            "shrunkFeatures": fold_gate_summary["shrunkFeatures"],
            "lowCoverageFeatures": fold_gate_summary["lowCoverageFeatures"],
            "gates": fold_gate_summary["featureGates"],
        }

        alpha = _select_alpha(tr_idx)
        fold_alpha[int(sp["fold"])] = alpha
        r_mod = _fit_huber(X_tr, y_tr, w_tr, alpha)
        l_mod = None
        if len(y_tr) >= 120:
            l_mod = _fit_lgbm_ranker(X_tr, lbl_tr_list, grp_tr_list, sample_weight=w_tr_list)
            if l_mod is not None:
                has_lgbm_any = True

        ensemble_weight = _select_ensemble_weight(tr_idx, alpha) if l_mod is not None else 1.0
        fold_ensemble_weight[int(sp["fold"])] = ensemble_weight

        reg_mod = None
        if len(y_tr) >= 120:
            reg_mod = _fit_lgbm_regressor(X_tr, y_tr, sample_weight=w_tr_list)
            if reg_mod is not None:
                has_lgbm_any = True
        if l_mod is not None and reg_mod is not None:
            head_weights = (0.40, 0.25, 0.35)
        elif l_mod is not None:
            head_weights = (0.60, 0.40, 0.0)
        elif reg_mod is not None:
            head_weights = (0.65, 0.0, 0.35)
        else:
            head_weights = (1.0, 0.0, 0.0)

        # Q-14: 先将 Huber abs(coef) 与 LightGBM split 次数各自做 L1 归一化后再按头权重融合
        def _accumulate_norm_importance(raw_vec: Sequence[float], weight_share: float) -> None:
            if weight_share <= 0.0:
                return
            vals = [max(0.0, ml_stats.safe_float(v, 0.0)) for v in raw_vec]
            total_imp = sum(vals)
            if total_imp <= 1e-12:
                return
            for j, name in enumerate(FEATURE_NAMES[:len(vals)]):
                feature_importance[name] += weight_share * (vals[j] / total_imp)

        _accumulate_norm_importance([abs(ml_stats.safe_float(c, 0.0)) for c in r_mod.coef_], head_weights[0])
        for model, m_weight in ((l_mod, head_weights[1]), (reg_mod, head_weights[2])):
            importances = getattr(model, "feature_importances_", None) if model is not None else None
            if importances is not None:
                _accumulate_norm_importance(importances, m_weight)

        fold_ics: Dict[str, List[float]] = {"ridge": [], "lgbm_ranker": [], "lgbm_regressor": [], "ensemble": []}
        fold_rets: Dict[str, List[float]] = {"ridge": [], "lgbm_ranker": [], "lgbm_regressor": [], "ensemble": []}

        for idx_d in te_idx:
            pd_day = prepared_days[idx_d]
            X_te = _apply_fold_feature_scaler(pd_day["X"], fold_means, fold_scales, fold_gates)
            y_te = pd_day["y"]
            pred_r = [ml_stats.safe_float(v, 0.0) for v in r_mod.predict(X_te)]
            zr, _, _ = _cross_section_z(pred_r)

            if l_mod is not None:
                pred_l = [ml_stats.safe_float(v, 0.0) for v in l_mod.predict(X_te)]
                zl, _, _ = _cross_section_z(pred_l)
            else:
                pred_l = []
                zl = []
            if reg_mod is not None:
                pred_g = [ml_stats.safe_float(v, 0.0) for v in reg_mod.predict(X_te)]
                zg, _, _ = _cross_section_z(pred_g)
            else:
                pred_g = []
                zg = []
            ridge_weight = ensemble_weight if l_mod is not None else 1.0
            tree_weight = 1.0 - ridge_weight
            tree_total = head_weights[1] + head_weights[2]
            ranker_weight = tree_weight * head_weights[1] / tree_total if tree_total else 0.0
            regressor_weight = tree_weight * head_weights[2] / tree_total if tree_total else 0.0
            z_ens = [ridge_weight * zr[i] + ranker_weight * (zl[i] if zl else 0.0) +
                     regressor_weight * (zg[i] if zg else 0.0) for i in range(len(zr))]

            def _record_day(mname: str, preds: Sequence[float], scores_for_cal: Sequence[float]) -> None:
                ic = ml_stats.cross_sectional_rank_ic(preds, y_te)
                if ic is not None:
                    model_oos[mname]["ics"].append(ic)
                    fold_ics[mname].append(ic)
                n_row = len(y_te)
                ranked = sorted(range(n_row), key=lambda i: preds[i], reverse=True)
                top5 = ranked[:min(5, n_row)]
                top10 = ranked[:min(10, n_row)]
                daily_ex = sum(float(y_te[i]) for i in top5) / max(1, len(top5))
                # 收集真实 1/H 分批组合的逐日盯市超额收益路径（若有）
                cohort_day_sums: Dict[str, List[float]] = {}
                for i in top5:
                    ex_info = pd_day["executions"][i]
                    d_path = ex_info.get("daily_excess_returns") if isinstance(ex_info, dict) else None
                    if isinstance(d_path, dict) and d_path:
                        for d_key, d_ret in d_path.items():
                            rf_v = ml_stats.safe_float(d_ret, math.nan)
                            if math.isfinite(rf_v):
                                cohort_day_sums.setdefault(str(d_key), []).append(rf_v)
                if cohort_day_sums:
                    cohort_daily = {d_key: sum(vs) / len(vs) for d_key, vs in cohort_day_sums.items()}
                    model_oos[mname]["cohorts"].append(cohort_daily)
                    model_oos[mname]["fold_cohorts"].setdefault(int(sp["fold"]), []).append(cohort_daily)
                # 纯面板退路（无日级盯市路径时）
                model_oos[mname]["daily"].append(daily_ex / (100.0 * max(1, horizon)))
                model_oos[mname]["fold_daily"].append((int(sp["fold"]), daily_ex / (100.0 * max(1, horizon))))
                model_oos[mname]["top10"].append(sum(float(y_te[i]) for i in top10) / max(1, len(top10)))
                model_oos[mname]["wins"].extend(1 if float(y_te[i]) > 0 else 0 for i in top5)
                model_oos[mname]["selected"].append({pd_day["symbols"][i] for i in top5})
                regime_vols = [float(rf.get("vol_20d") or 0.0) for rf in pd_day["raw_features"]]
                avg_vol = sum(regime_vols) / max(1, len(regime_vols))
                regime = "low_vol" if avg_vol < 20 else ("mid_vol" if avg_vol < 40 else "high_vol")
                model_oos[mname]["regimes"].setdefault(regime, []).append(daily_ex)
                model_oos[mname]["fills"].extend(1 if pd_day["executions"][i].get("filled") else 0 for i in top5 if pd_day["executions"][i])
                for i in top5:
                    execution = pd_day["executions"][i]
                    if execution:
                        model_oos[mname]["capacity"].append(float(execution.get("signal_adv20", 0.0)))
                        for scale in ("0.75x", "1.00x", "1.25x"):
                            value = (execution.get("sensitivity") or {}).get(scale)
                            if value is not None:
                                benchmark = float(execution.get("benchmark_return_pct", 0.0))
                                model_oos[mname]["sensitivity"][scale].append(float(value) - benchmark)
                model_oos[mname]["top_rets"].append(daily_ex)
                fold_rets[mname].append(daily_ex)
                for s_val, y_val in zip(scores_for_cal, y_te):
                    model_oos[mname]["scores"].append(float(s_val))
                    model_oos[mname]["y_bin"].append(1 if float(y_val) > 0.0 else 0)
                    model_oos[mname]["preds"].append(float(s_val))
                    model_oos[mname]["actuals"].append(float(y_val))
                    model_oos[mname]["dates"].append(pd_day["trade_date"])

            _record_day("ridge", pred_r, zr)
            if l_mod is not None:
                _record_day("lgbm_ranker", pred_l, zl)
            if reg_mod is not None:
                _record_day("lgbm_regressor", pred_g, zg)
            _record_day("ensemble", z_ens, z_ens)

        for mname in ("ridge", "lgbm_ranker", "lgbm_regressor", "ensemble"):
            if fold_ics[mname]:
                f_ic = sum(fold_ics[mname]) / len(fold_ics[mname])
                f_ex = sum(fold_rets[mname]) / max(len(fold_rets[mname]), 1)
                model_oos[mname]["fold_metrics"].append(
                    {
                        "fold": sp["fold"] + 1,
                        "startDate": prepared_days[te_idx[0]]["trade_date"],
                        "endDate": prepared_days[te_idx[-1]]["trade_date"],
                        "days": len(te_idx),
                        "rankIc": round(f_ic, 4),
                        "dailyExcessPct": round(f_ex, 4),
                        "alpha": fold_alpha.get(int(sp["fold"])),
                        "ensembleRidgeWeight": ensemble_weight,
                        **fold_gate_summary,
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
    baseline_rows = [rf for d in prepared_days[:psi_split] for rf in d["raw_features"]]
    recent_rows = [rf for d in prepared_days[psi_split:] for rf in d["raw_features"]]
    baseline_missing = {feat: sum(rf.get(feat) is None for rf in baseline_rows) / max(1, len(baseline_rows)) for feat in FEATURE_NAMES}
    recent_missing = {feat: sum(rf.get(feat) is None for rf in recent_rows) / max(1, len(recent_rows)) for feat in FEATURE_NAMES}
    missing_drift = ml_stats.missing_rate_drift(baseline_missing, recent_missing)
    weighted_psi_value = ml_stats.weighted_psi(baseline_feats, recent_feats, feature_importance)

    # 4. 汇总 DSR、BH-FDR、Brier 校准与晋升门控
    eval_names = ["ridge", "ensemble"] if not has_lgbm_any else ["ridge", "lgbm_ranker", "lgbm_regressor", "ensemble"]
    trials_map = {"ridge": len(ridge_alphas), "lgbm_ranker": 4, "lgbm_regressor": 4,
                  "ensemble": len(ridge_alphas) + (8 if has_lgbm_any else 0)}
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
        h_int = max(1, int(horizon))
        if mdata["cohorts"]:
            # Q-04: 真实 1/H 分批日度组合净值序列，非重叠日度收益，年化尺度严格为 252
            staggered_pairs = ml_stats.build_staggered_portfolio_returns(mdata["cohorts"], h_int)
            staggered_rets = [ret for _, ret in staggered_pairs]
            dsr_res = ml_stats.deflated_sharpe_ratio(
                staggered_rets, n_trials=trials_map[mname], annualization=252.0, overlap_horizon=1,
            )
            p_val = ml_stats.one_sided_p_value_from_sharpe(
                dsr_res["sharpe"], len(staggered_rets), annualization=252.0,
            )
        else:
            # 退路（纯面板无日度路径）：传入 H 日收益并单次校正有效样本数与年化尺度 252/H
            period_rets = [r / 100.0 for r in mdata["top_rets"]]
            ann_h = 252.0 / float(h_int)
            dsr_res = ml_stats.deflated_sharpe_ratio(
                period_rets, n_trials=trials_map[mname], annualization=ann_h, overlap_horizon=h_int,
            )
            eff_obs = max(2, int(round(len(period_rets) / float(h_int))))
            p_val = ml_stats.one_sided_p_value_from_sharpe(dsr_res["sharpe"], eff_obs, annualization=ann_h)
        cal_res = ml_stats.evaluate_calibration_oos(
            mdata["scores"], mdata["y_bin"], trade_dates=mdata["dates"], purge_days=purge_days,
        )
        mono_res = ml_stats.evaluate_quantile_monotonicity(mdata["preds"], mdata["actuals"], mdata["dates"], bootstrap_samples=120)
        drift_res = ml_stats.rolling_ic_cusum(ics, threshold=0.5, drift=0.0)
        max_dd = 0.0
        if mdata["fold_cohorts"]:
            for f_cohorts in mdata["fold_cohorts"].values():
                fold_pairs = ml_stats.build_staggered_portfolio_returns(f_cohorts, h_int)
                wealth, peak = 1.0, 1.0
                for _, ret in fold_pairs:
                    wealth *= max(0.0, 1.0 + ret)
                    peak = max(peak, wealth)
                    max_dd = max(max_dd, (peak - wealth) / peak if peak else 0.0)
        else:
            by_fold: Dict[int, List[float]] = {}
            for fold_id, ret in mdata["fold_daily"]:
                by_fold.setdefault(fold_id, []).append(ret)
            for fold_returns in by_fold.values():
                wealth, peak = 1.0, 1.0
                for ret in fold_returns:
                    wealth *= max(0.0, 1.0 + ret)
                    peak = max(peak, wealth)
                    max_dd = max(max_dd, (peak - wealth) / peak if peak else 0.0)
        selected = mdata["selected"]
        turnover = (sum(len(a.symmetric_difference(b)) for a, b in zip(selected, selected[1:])) / max(1, 2 * len(selected[1:]) * 5)) if len(selected) > 1 else 0.0
        has_execution_data = any(row.get("execution") is not None for day in day_panels for row in day.get("rows", []))
        fill_rate = sum(mdata["fills"]) / len(mdata["fills"]) if mdata["fills"] else (0.0 if has_execution_data else 1.0)
        portfolio_metrics = {
            "net_top5_excess": sum(mdata["top_rets"]) / max(1, len(mdata["top_rets"])),
            "net_top10_excess": sum(mdata["top10"]) / max(1, len(mdata["top10"])),
            "win_rate": sum(mdata["wins"]) / len(mdata["wins"]) if mdata["wins"] else 0.0,
            "max_drawdown": max_dd, "turnover_rate": turnover, "fill_rate": fill_rate,
            "capacity_est": sum(mdata["capacity"]) / len(mdata["capacity"]) if mdata["capacity"] else 0.0,
            "sensitivity": {k: (sum(v) / len(v) if v else None) for k, v in mdata["sensitivity"].items()},
            "regime_metrics": {key: sum(values) / len(values) for key, values in mdata["regimes"].items() if values},
        }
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
                "mono_spearman": ml_stats.safe_float(mono_res.get("spearman"), 0.0),
                "top_bottom_spread": ml_stats.safe_float(mono_res.get("top_bottom_spread"), 0.0),
                "concept_drift": bool(drift_res.get("concept_drift") or missing_drift >= 0.10),
                "weighted_psi": weighted_psi_value,
                "missing_rate_drift": missing_drift,
                "portfolio_metrics": portfolio_metrics,
            }
        )

    fdr_q_vals = ml_stats.benjamini_hochberg_fdr(raw_p_vals)
    now_dt = _now_utc_naive()
    pit = {"pit_verified": True, "coverage_ratio": 1.0, "pit_gate_reason": "纯计算面板默认点时元数据已验证"}
    if pit_meta is not None:
        pit.update(pit_meta)
    # Final model hyperparameter uses only the historical training tail.
    best_alpha = _select_alpha(list(range(n_days)))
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
        if pit.get("pit_verified") is False:
            gate_passed = 0
            reasons.append(str(pit.get("pit_gate_reason") or "点时股票池覆盖未验证"))
        fill_rate = float(item["portfolio_metrics"]["fill_rate"])
        if fill_rate < 0.70:
            gate_passed = 0
            reasons.append(f"可成交率={fill_rate:.3f}<0.70")
        net_top5 = float(item["portfolio_metrics"]["net_top5_excess"])
        if net_top5 <= 0:
            gate_passed = 0
            reasons.append(f"净Top-5超额收益={net_top5:.4f}<=0")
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
                pit.get("coverage_ratio"), pit.get("pit_verified"), pit.get("pit_gate_reason"),
                net_top5, fill_rate,
                item["portfolio_metrics"]["net_top10_excess"],
                item["portfolio_metrics"]["win_rate"],
                item["portfolio_metrics"]["max_drawdown"],
                item["portfolio_metrics"]["turnover_rate"],
                item["portfolio_metrics"]["capacity_est"],
                json.dumps(item["portfolio_metrics"]["sensitivity"], ensure_ascii=False),
                json.dumps({**item["portfolio_metrics"]["regime_metrics"],
                            "featureGatesSummary": (model_oos[item["model_name"]]["fold_metrics"][-1] if model_oos[item["model_name"]]["fold_metrics"] else {})}, ensure_ascii=False),
                pit.get("financial_filed_coverage", 0.0),
                MODEL_VERSION, UNIVERSE_VERSION, COST_MODEL_VERSION,
                item.get("mono_spearman", 0.0), item.get("top_bottom_spread", 0.0),
                int(bool(item.get("concept_drift"))), item.get("weighted_psi", weighted_psi_value),
            )
        )

    # 5. 全量有标签样本拟合最终 Ridge + LightGBM Ranker，在 latest_panel 计算预测与 SHAP
    X_full_list, y_full_list, w_full_list, lbl_full_list, grp_full_list = [], [], [], [], []
    max_all = n_days - 1
    reference_volatility = _training_reference_volatility(prepared_days, range(n_days))
    for idx_d, pd_day in enumerate(prepared_days):
        decay = _day_weight(idx_d, max_all, reference_volatility)
        X_full_list.append(pd_day["X"])
        y_full_list.append(pd_day["y_norm"])
        cnt = len(pd_day["y"])
        w_full_list.extend([decay] * cnt)
        lbl_full_list.extend(pd_day["labels"])
        grp_full_list.append(cnt)

    X_full_raw = np.vstack(X_full_list)
    y_full = _winsorize_training_targets(np.concatenate(y_full_list))
    w_full = np.asarray(w_full_list, dtype=float)
    dates_all = [prepared_days[idx_d]["trade_date"] for idx_d in range(n_days) for _ in range(len(prepared_days[idx_d]["y"]))]
    final_means, final_scales = _fit_fold_feature_scaler(X_full_raw)
    final_coverage = _training_feature_coverage(prepared_days, range(n_days), X_full_raw.shape[1])
    final_gates = np.asarray(ml_stats.compute_fold_feature_gates(
        _apply_fold_feature_scaler(X_full_raw, final_means, final_scales, np.ones(X_full_raw.shape[1])),
        y_full, dates_all, min_coverage=MIN_FEATURE_COVERAGE, feature_coverage=final_coverage,
    ), dtype=float)
    if final_gates.size != X_full_raw.shape[1] or not np.all(np.isfinite(final_gates)):
        final_gates = np.ones(X_full_raw.shape[1], dtype=float)
    X_full = _apply_fold_feature_scaler(X_full_raw, final_means, final_scales, final_gates)
    final_ridge = _fit_huber(X_full, y_full, w_full, best_alpha)
    final_lgbm = _fit_lgbm_ranker(X_full, lbl_full_list, grp_full_list, sample_weight=w_full_list) if len(y_full) >= 120 else None
    final_regressor = _fit_lgbm_regressor(X_full, y_full, sample_weight=w_full_list) if len(y_full) >= 120 else None
    if final_lgbm is not None and final_regressor is not None:
        final_head_weights = (0.40, 0.25, 0.35)
    elif final_lgbm is not None:
        final_head_weights = (0.60, 0.40, 0.0)
    elif final_regressor is not None:
        final_head_weights = (0.65, 0.0, 0.35)
    else:
        final_head_weights = (1.0, 0.0, 0.0)
    final_ensemble_weight = final_head_weights[0]
    oos_ens = model_oos["ensemble"]
    # Q-14: Conformal 校准切分在保序映射与残差校准区间之间预留 purge_days 间隔防标签重叠泄漏
    unique_oos_dates = sorted(set(oos_ens["dates"]))
    n_oos_dates = len(unique_oos_dates)
    conformal_purge = min(max(0, int(purge_days)), max(0, n_oos_dates - 2))
    if n_oos_dates > conformal_purge + 1:
        usable_oos = n_oos_dates - conformal_purge
        map_end = max(1, min(int(usable_oos * 0.60), n_oos_dates - conformal_purge - 1))
        conf_start = map_end + conformal_purge
        mapping_dates = set(unique_oos_dates[:map_end])
        conformal_dates = set(unique_oos_dates[conf_start:])
    else:
        conformal_purge = 0
        calibration_start = max(1, int(n_oos_dates * 0.60))
        mapping_dates = set(unique_oos_dates[:calibration_start])
        conformal_dates = set(unique_oos_dates[calibration_start:])
    mapping_indices = [i for i, date in enumerate(oos_ens["dates"]) if date in mapping_dates]
    conformal_indices = [i for i, date in enumerate(oos_ens["dates"]) if date in conformal_dates]
    if not mapping_indices:
        mapping_indices = list(range(len(oos_ens["preds"])))
    oos_mapping = _fit_isotonic_mapping([oos_ens["preds"][i] for i in mapping_indices],
                                        [oos_ens["actuals"][i] for i in mapping_indices])
    conformal_preds = [oos_ens["preds"][i] for i in conformal_indices]
    conformal_actuals = [oos_ens["actuals"][i] for i in conformal_indices]
    if not conformal_indices:
        conformal_preds = oos_ens["preds"]
        conformal_actuals = oos_ens["actuals"]
    conformal = ml_stats.conformal_interval(conformal_actuals, _apply_isotonic_mapping(oos_mapping, conformal_preds), coverage=0.80)
    conformal["purge_days"] = conformal_purge
    conformal_radius = ml_stats.safe_float(conformal.get("radius"), 0.0)

    pred_rows_db: List[Tuple[Any, ...]] = []
    if latest_panel and latest_panel.get("rows"):
        l_rows = latest_panel["rows"]
        n_model_features = prepared_days[0]["X"].shape[1]
        X_pred = _apply_fold_feature_scaler(np.asarray([r["x"][:n_model_features] for r in l_rows], dtype=float), final_means, final_scales, final_gates)
        raw_ridge_pred = [ml_stats.safe_float(v, 0.0) for v in final_ridge.predict(X_pred)]
        zr, r_mu, r_sd = _cross_section_z(raw_ridge_pred)

        ridge_coef = [ml_stats.safe_float(v, 0.0) for v in final_ridge.coef_]
        ridge_inter = ml_stats.safe_float(final_ridge.intercept_, 0.0)

        if final_lgbm is not None:
            raw_lgbm_pred = [ml_stats.safe_float(v, 0.0) for v in final_lgbm.predict(X_pred)]
            zl, l_mu, l_sd = _cross_section_z(raw_lgbm_pred)
            try:
                lgbm_contrib = final_lgbm.booster_.predict(X_pred, pred_contrib=True)
            except Exception:
                lgbm_contrib = None
        else:
            raw_lgbm_pred = []
            zl, l_mu, l_sd = [], 0.0, 1.0
            z_ens = list(zr)
            lgbm_contrib = None
        if final_regressor is not None:
            raw_reg_pred = [ml_stats.safe_float(v, 0.0) for v in final_regressor.predict(X_pred)]
            zg, g_mu, g_sd = _cross_section_z(raw_reg_pred)
            try:
                regressor_contrib = final_regressor.booster_.predict(X_pred, pred_contrib=True)
            except Exception:
                regressor_contrib = None
        else:
            raw_reg_pred, zg, g_mu, g_sd = [], [], 0.0, 1.0
            regressor_contrib = None
        z_ens = [final_head_weights[0] * zr[i] + final_head_weights[1] * (zl[i] if zl else 0.0) +
                 final_head_weights[2] * (zg[i] if zg else 0.0) for i in range(len(zr))]
        head_uncertainty = []
        z_lcb = []
        for i, z_val in enumerate(z_ens):
            heads = [zr[i]]
            if zl:
                heads.append(zl[i])
            if zg:
                heads.append(zg[i])
            mean_head = sum(heads) / len(heads)
            disagreement = math.sqrt(sum((v - mean_head) ** 2 for v in heads) / len(heads))
            head_uncertainty.append(disagreement)
            z_lcb.append(z_val - 1e-3 * disagreement)
        mapped_predictions = _apply_isotonic_mapping(oos_mapping, z_lcb)
        # Q-14: 预排序一次 O(N log N)，消除循环内重复 sorted 导致的 O(N^2 log N)
        order = sorted(range(len(mapped_predictions)), key=lambda j: z_lcb[j])
        for rank in range(1, len(order)):
            pos = order[rank]
            prev_pos = order[rank - 1]
            if mapped_predictions[pos] <= mapped_predictions[prev_pos]:
                mapped_predictions[pos] = mapped_predictions[prev_pos] + 1e-9

        raw_probs = ml_stats._default_sigmoid_probs(z_lcb)
        cal_probs = ml_stats.apply_calibrator(ensemble_cal.get("calibrator") or {}, z_lcb)
        cal_method = str(ensemble_cal.get("method") or "none")

        for i, row in enumerate(l_rows):
            ridge_sc = round(min(max(50.0 + 15.0 * zr[i], 1.0), 99.0), 2)
            lgbm_sc = round(min(max(50.0 + 15.0 * zl[i], 1.0), 99.0), 2) if final_lgbm is not None else None
            ens_sc = round(min(max(50.0 + 15.0 * z_lcb[i], 1.0), 99.0), 2)
            pred_excess = round(mapped_predictions[i], 4)
            pred_uncertainty = round(head_uncertainty[i], 6)
            pred_ci_low = round(pred_excess - conformal_radius, 4)
            pred_ci_high = round(pred_excess + conformal_radius, 4)

            # 按截面权重合成精确可加的 SHAP（单位：截面综合评分 Z 分，0 为截面中性）
            x_vec = X_pred[i]
            r_scale = 1.0 / max(r_sd, 1e-6)
            r_base_z = (ridge_inter - r_mu) * r_scale
            n_feats = min(len(x_vec), len(ridge_coef), len(FEATURE_NAMES))
            r_phi_z = [ridge_coef[j] * x_vec[j] * r_scale for j in range(n_feats)]

            if final_lgbm is not None and lgbm_contrib is not None:
                l_scale = 1.0 / max(l_sd, 1e-6)
                l_raw_vec = lgbm_contrib[i]
                l_base_z = (ml_stats.safe_float(l_raw_vec[-1], 0.0) - l_mu) * l_scale
                l_phi_z = [ml_stats.safe_float(l_raw_vec[j], 0.0) * l_scale for j in range(n_feats)]
            else:
                l_base_z, l_phi_z = 0.0, [0.0] * n_feats
            if final_regressor is not None and regressor_contrib is not None:
                g_scale = 1.0 / max(g_sd, 1e-6)
                g_raw_vec = regressor_contrib[i]
                g_base_z = (ml_stats.safe_float(g_raw_vec[-1], 0.0) - g_mu) * g_scale
                g_phi_z = [ml_stats.safe_float(g_raw_vec[j], 0.0) * g_scale for j in range(n_feats)]
            else:
                g_base_z, g_phi_z = 0.0, [0.0] * n_feats
            if final_lgbm is not None or final_regressor is not None:
                ens_base = final_head_weights[0] * r_base_z + final_head_weights[1] * l_base_z + final_head_weights[2] * g_base_z
                ens_phi = [final_head_weights[0] * r_phi_z[j] + final_head_weights[1] * l_phi_z[j] +
                           final_head_weights[2] * g_phi_z[j] for j in range(n_feats)]
                model_tag = f"ensemble({final_head_weights[0]:.2f}Huber+{final_head_weights[1]:.2f}LGBMRanker+{final_head_weights[2]:.2f}LGBMRegressor,{MODEL_VERSION})"
            else:
                ens_base = r_base_z
                ens_phi = r_phi_z
                model_tag = f"ridge({MODEL_VERSION})"
            ens_base += z_lcb[i] - z_ens[i]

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
                    pred_uncertainty,
                    pred_ci_low,
                    pred_ci_high,
                )
            )

    return {
        "market": market,
        "horizon": horizon,
        "as_of": as_of,
        "evals": eval_rows,
        "predictions": pred_rows_db,
        "ensemble_ridge_weight": final_ensemble_weight,
        "ensemble_head_weights": final_head_weights,
        "conformal_interval": conformal,
        "psi_status": psi_status,
        "psi_max": psi_max,
        "pit_meta": pit,
        "fold_alpha": fold_alpha,
        "feature_importance": feature_importance,
        "final_feature_gates": [round(float(g), 4) for g in final_gates],
        "final_feature_coverage": final_coverage,
        "portfolio_metrics": {item["model_name"]: item["portfolio_metrics"] for item in temp_evals},
    }


def _adj_ratios_to_latest(
    series: Sequence[Tuple[str, float]],
    trade_dates: Sequence[str],
    sources: Optional[Sequence[Optional[str]]] = None,
) -> List[float]:
    """按升序因子计算 f(td)/f(latest)；已前复权行保持 1.0，早于首个因子日向后锚定到 firstFactor/latestFactor（Q-05）。"""
    dates = [d for d, _ in series]
    f_latest = float(series[-1][1]) if series else 0.0
    f_first = float(series[0][1]) if series else 0.0
    ratios: List[float] = []
    for i, td in enumerate(trade_dates):
        source = sources[i] if sources is not None and i < len(sources) else None
        if "|qfq" in str(source or "").lower() or not series or not math.isfinite(f_latest) or f_latest <= 0:
            ratios.append(1.0)
            continue
        pos = bisect.bisect_right(dates, td) - 1
        if pos < 0:
            if math.isfinite(f_first) and f_first > 0:
                ratios.append(f_first / f_latest)
            else:
                ratios.append(1.0)
        else:
            f_pos = float(series[pos][1])
            if math.isfinite(f_pos) and f_pos > 0:
                ratios.append(f_pos / f_latest)
            else:
                ratios.append(1.0)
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


def _apply_cross_sectional_idio_momentum(raw_features: Sequence[Dict[str, Any]]) -> None:
    """Subtract same-day cross-sectional median 60-day momentum in place."""
    values = [float(features["ret_60d"]) for features in raw_features
              if features.get("ret_60d") is not None and math.isfinite(float(features["ret_60d"]))]
    median_momentum = statistics.median(values) if values else None
    for features in raw_features:
        value = features.get("ret_60d")
        features["idio_momentum_60d"] = (float(value) - median_momentum
            if value is not None and median_momentum is not None and math.isfinite(float(value)) else None)


def _load_market_panels(c: Any, market: str, horizons: Sequence[int], as_of_date: Optional[str] = None) -> Tuple[List[Dict[str, Any]], int]:
    """Load complete historical bars and build an independently eligible point-in-time pool each day."""
    if as_of_date is None:
        latest = _q(c, "SELECT MAX(trade_date) FROM market_price_history_daily WHERE market=%s AND symbol NOT LIKE '^%%' AND close_price > 0", [market])
        if not latest or latest[0][0] is None:
            return [], 0
        as_of_date = str(latest[0][0])[:10]
    upper = str(as_of_date)[:10]
    cutoff = (dt.date.fromisoformat(upper) - dt.timedelta(days=LOOKBACK_CAL_DAYS)).isoformat()
    # Optional daily universe snapshots retain historical names and membership.
    snapshot_by_asof: Dict[str, List[Tuple[str, str]]] = {}
    snapshot_cols = _table_columns(c, "quant_universe_snapshot")
    if {"market", "as_of_date", "symbol", "active"}.issubset(snapshot_cols):
        name_expr = "IFNULL(symbol_name,symbol)" if "symbol_name" in snapshot_cols else "symbol"
        try:
            for snap_date, sym, nm in _q(c, f"SELECT as_of_date, symbol, {name_expr} FROM quant_universe_snapshot WHERE market=%s AND as_of_date<=%s AND active=1 ORDER BY as_of_date, symbol", (market, upper)):
                snapshot_by_asof.setdefault(str(snap_date)[:10], []).append((str(sym), str(nm or sym)))
        except Exception as exc:
            logging.getLogger(__name__).warning("点时股票池快照读取失败 market=%s: %s", market, exc)
            snapshot_by_asof = {}
    price_cols = _table_columns(c, "market_price_history_daily")
    turnover_expr = "turnover" if "turnover" in price_cols else "NULL"
    source_expr = ", source" if "source" in price_cols else ""
    kline_rows = _q(
        c,
        f"""SELECT symbol, trade_date, open_price, close_price, high_price, low_price, volume, {turnover_expr}{source_expr}
            FROM market_price_history_daily
            WHERE market=%s AND trade_date >= %s AND trade_date <= %s AND symbol NOT LIKE '^%%' AND close_price > 0
            ORDER BY symbol, trade_date""",
        [market, cutoff, upper],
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
        # None means the turnover field is absent; an explicit zero keeps the
        # session non-executable and must not be reconstructed from volume.
        if turn is None:
            dv = max(0.0, cl_f * max(0.0, vol_f or 0.0) * (100.0 if str(market).upper() == "CN" else 1.0))
        elif math.isfinite(float(turn)):
            dv = max(0.0, float(turn))
        else:
            dv = 0.0
        bars_by_sym.setdefault(str(sym), []).append((td_s, op_f, cl_f, hi_f, lo_f, vol_f, dv))
        sources_by_sym.setdefault(str(sym), []).append(source)
        date_set.add(td_s)
    symbols = sorted(bars_by_sym)
    if not symbols:
        return [], 0
    ph = ",".join(["%s"] * len(symbols))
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
                f"SELECT symbol, trade_date, {f_col} FROM market_adj_factor WHERE {where_mkt}trade_date>=%s AND trade_date<=%s AND symbol IN ({ph}) AND {f_col}>0 ORDER BY symbol, trade_date",
                [*args[:2], upper, *args[2:]] if "market" in adj_cols else [cutoff, upper, *symbols],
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
                [market, cutoff, *symbols, market] if "market" in adj_cols else [cutoff, *symbols],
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
                f"FROM {table} WHERE symbol IN ({ph}){rating_mkt} AND total_score IS NOT NULL AND {as_of_expr}<=%s "
                f"ORDER BY symbol, {as_of_expr}{id_order}",
                ([*symbols, market, upper] if rating_mkt else [*symbols, upper]),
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
    pead_by_sym: Dict[str, List[Tuple[str, Optional[float]]]] = {}
    financial_quality_records: List[Tuple[str, bool]] = []
    financial_cols = _table_columns(c, "research_company_financials")
    if {"symbol", "period_end"}.issubset(financial_cols):
        period_expr = "IFNULL(period_type,'quarterly')" if "period_type" in financial_cols else "'quarterly'"
        metric_exprs = [col if col in financial_cols else "NULL" for col in ("revenue_yoy", "gross_margin", "eps_surprise_pct")]
        filed_expr = "DATE_FORMAT(filed_date,'%%Y-%%m-%%d')" if "filed_date" in financial_cols else "NULL"
        filed_bound = " AND (filed_date IS NULL OR filed_date<=%s)" if "filed_date" in financial_cols else ""
        financial_mkt = " AND market=%s" if "market" in financial_cols else ""
        try:
            financial_rows = _q(
                c,
                f"SELECT symbol, DATE_FORMAT(period_end,'%%Y-%%m-%%d'), {period_expr}, {', '.join(metric_exprs)}, {filed_expr} "
                f"FROM research_company_financials WHERE symbol IN ({ph}){financial_mkt} AND period_end<=%s{filed_bound} ORDER BY symbol, period_end",
                ([*symbols, market, upper, upper] if financial_mkt and filed_bound else
                 ([*symbols, market, upper] if financial_mkt else
                  ([*symbols, upper, upper] if filed_bound else [*symbols, upper]))),
            )
            financial_raw: Dict[str, List[Tuple[str, str, Tuple[Optional[float], ...], Optional[str]]]] = {}
            for sym, period_end, period_type, rev, margin, surprise, filed_date in financial_rows:
                if period_end is None:
                    continue
                kind = str(period_type or "quarterly").strip().lower()
                if kind not in ("quarterly", "h1", "annual"):
                    continue
                period_date = dt.date.fromisoformat(str(period_end))
                mkt = str(market).upper()
                default_lags = {
                    "CN": {"annual": 120, "h1": 62, "quarterly": 31},
                    "HK": {"annual": 120, "h1": 62, "quarterly": 45},
                    "US": {"annual": 90, "h1": 62, "quarterly": 45},
                }
                effective = period_date + dt.timedelta(days=default_lags.get(mkt, default_lags["US"]).get(kind, 45))
                reliable_filed = False
                if filed_date is not None:
                    try:
                        filed = dt.date.fromisoformat(str(filed_date))
                    except ValueError:
                        filed = None
                    if filed is not None and filed >= period_date:
                        effective = filed
                        reliable_filed = True
                financial_quality_records.append((effective.isoformat(), reliable_filed))
                values = tuple(float(v) if v is not None and math.isfinite(float(v)) else None for v in (rev, margin, surprise))
                financial_raw.setdefault(str(sym), []).append((effective.isoformat(), str(period_end), values, filed_date if reliable_filed else None))
            for sym, series in financial_raw.items():
                sorted_series = sorted(series, key=lambda item: (item[0], item[1]))
                accepted = []
                max_period = ""
                for item in sorted_series:
                    eff, period_end, vals, filed = item
                    if period_end < max_period:
                        continue
                    max_period = max(max_period, period_end)
                    accepted.append(item)
                financial_by_sym[sym] = [(eff, vals) for eff, _, vals, _ in accepted]
                pead_by_sym[sym] = [(filed, vals[2]) for _, _, vals, filed in accepted if filed]
        except Exception as exc:
            logging.getLogger(__name__).warning("点时财报加载失败，降级 market=%s: %s", market, exc)
            financial_by_sym = {}
    else:
        logging.getLogger(__name__).warning("财报表缺失或缺少 symbol/period_end 列，降级 market=%s", market)

    # 个股历史舆情
    sent_by_sym: Dict[str, List[Tuple[str, float, Optional[float], Optional[float], Optional[float], Optional[float], Optional[float]]]] = {}
    sent_cols = _table_columns(c, "algo_symbol_sentiment")
    if {"symbol", "as_of", "score"}.issubset(sent_cols):
        ts_expr = "ts_zscore" if "ts_zscore" in sent_cols else "NULL"
        extra_exprs = [col if col in sent_cols else "NULL" for col in ("absa_surprise", "absa_novelty", "propagated_score", "divergence", "sent_mom", "sent_acc", "disagreement")]
        for sent_row in _q(
            c,
            f"SELECT symbol, DATE_FORMAT(as_of,'%%Y-%%m-%%d'), score, {ts_expr}, {', '.join(extra_exprs)} FROM algo_symbol_sentiment WHERE market=%s AND as_of>=%s AND as_of<%s AND symbol IN ({ph}) ORDER BY as_of",
            [market, cutoff, upper, *symbols],
        ):
            sym, as_of_d, sc, tsz = sent_row[:4]
            extras = list(sent_row[4:11]) + [None] * max(0, 7 - len(sent_row[4:11]))
            absa_s, absa_n, propagated, divergence, sent_mom, sent_acc, disagreement = extras[:7]
            sent_by_sym.setdefault(str(sym), []).append((str(as_of_d), float(sc), float(tsz) if tsz is not None else None,
                float(absa_s) if absa_s is not None else None, float(absa_n) if absa_n is not None else None,
                float(propagated) if propagated is not None else None, float(divergence) if divergence is not None else None,
                float(sent_mom) if sent_mom is not None else None, float(sent_acc) if sent_acc is not None else None,
                float(disagreement) if disagreement is not None else None))

    sent_dates_by_sym = {sym: [x[0] for x in arr] for sym, arr in sent_by_sym.items()}

    # Optional orthogonal sources are loaded in bounded symbol batches. Daily
    # market signals are strictly prior-day; filed research is available on its
    # filed date. Missing tables/columns leave the corresponding feature None.
    def _load_optional_pit(table: str, date_col: str, value_cols: Sequence[str],
                           *, date_inclusive: bool = False, require: Sequence[str] = ()) -> Dict[str, List[Tuple[str, Tuple[Any, ...]]]]:
        cols = _table_columns(c, table)
        needed = {"symbol", date_col, *value_cols, *require}
        if not needed.issubset(cols):
            return {}
        result: Dict[str, List[Tuple[str, Tuple[Any, ...]]]] = {}
        mkt_clause = " AND market=%s" if "market" in cols else ""
        op = "<=" if date_inclusive else "<"
        for start in range(0, len(symbols), 500):
            batch = symbols[start:start + 500]
            if len(batch) == 0:
                continue
            ph_batch = ",".join(["%s"] * len(batch))
            args = [*batch]
            if "market" in cols:
                args.append(market)
            args.append(upper)
            try:
                rows = _q(c, f"SELECT symbol, DATE_FORMAT({date_col},'%%Y-%%m-%%d'), {', '.join(value_cols)} "
                          f"FROM {table} WHERE symbol IN ({ph_batch}){mkt_clause} AND {date_col}{op}%s "
                          f"ORDER BY symbol, {date_col}", args)
                for row in rows:
                    sym, effective, *values = row
                    if effective is not None:
                        result.setdefault(str(sym), []).append((str(effective)[:10], tuple(values)))
            except Exception as exc:
                logging.getLogger(__name__).warning("点时可选特征加载失败，降级 table=%s: %s", table, exc)
                return {}
        return result

    heat_series = _load_optional_pit("algo_heat_anomaly", "trade_date",
        ("clv", "atr_ratio", "chip_z", "news_resonance", "anomaly_type"))
    micro_series = _load_optional_pit("market_microstructure_daily", "trade_date",
        ("open_close_div", "vwap_dev_pct", "realized_jump_vol", "vol_concentration_hhi"))
    smart_series = _load_optional_pit("market_smart_money_daily", "trade_date", ("smart_money_score",))
    financial_quality_series = _load_optional_pit("research_company_financials", "filed_date", ("raw_json",),
        date_inclusive=True, require=("period_end",))
    filing_series = _load_optional_pit("research_filing_diff", "filed_date", ("text_change_score",), date_inclusive=True)

    def _latest_optional(series: Dict[str, List[Tuple[str, Tuple[Any, ...]]]], sym: str, td: str,
                         *, inclusive: bool = False) -> Optional[Tuple[Any, ...]]:
        entries = series.get(sym, [])
        if len(entries) == 0:
            return None
        dates = [entry[0] for entry in entries]
        pos = (bisect.bisect_right(dates, td) if inclusive else bisect.bisect_left(dates, td)) - 1
        if pos < 0:
            return None
        return entries[pos][1]

    def _json_path(value: Any, *path: str) -> Optional[float]:
        if value is None:
            return None
        try:
            obj = json.loads(value) if isinstance(value, (str, bytes, bytearray)) else value
            for key in path:
                if not isinstance(obj, dict) or key not in obj:
                    return None
                obj = obj[key]
            number = float(obj)
            return number if math.isfinite(number) else None
        except (TypeError, ValueError, json.JSONDecodeError):
            return None

    def _optional_number(value: Any) -> Optional[float]:
        try:
            number = float(value)
            return number if math.isfinite(number) else None
        except (TypeError, ValueError):
            return None

    # 资格与流动性只累计截至当日的历史；成本使用独立的 20 日成交额均值。
    rolling_dv_by_sym: Dict[str, List[float]] = {}
    adv20_by_sym: Dict[str, List[float]] = {}
    for sym, bars in bars_by_sym.items():
        rolling_dv: List[float] = []
        total_dv = 0.0
        for idx, bar in enumerate(bars):
            total_dv += bar[6]
            if idx >= 60:
                total_dv -= bars[idx - 60][6]
            rolling_dv.append(total_dv / min(idx + 1, 60) if idx >= 19 else 0.0)
        rolling_dv_by_sym[sym] = rolling_dv
        adv20_by_sym[sym] = [sum(b[6] for b in bars[max(0, i - 19):i + 1]) / min(i + 1, 20) for i in range(len(bars))]

    # 预建每支标的日期->下标索引
    sym_date_idx: Dict[str, Dict[str, int]] = {
        sym: {b[0]: idx for idx, b in enumerate(bars)}
        for sym, bars in bars_by_sym.items()
    }
    sorted_dates = sorted(date_set)

    # 预计算全市场与分行业逐日毛收益率均值（o2c 用于入场日，c2c 用于持有日），用于构造真实 1/H 分批日度超额路径
    mkt_o2c_by_date: Dict[str, List[float]] = {}
    mkt_c2c_by_date: Dict[str, List[float]] = {}
    ind_o2c_by_date: Dict[Tuple[str, str], List[float]] = {}
    ind_c2c_by_date: Dict[Tuple[str, str], List[float]] = {}
    for sym, bars in bars_by_sym.items():
        ratios = adj_ratios_by_sym.get(sym, [])
        ind_s = ind_map.get(sym, "")
        for idx_b, b in enumerate(bars):
            d_s = b[0]
            r_cur = ratios[idx_b] if idx_b < len(ratios) and ratios[idx_b] > 0 else 1.0
            c_cur = float(b[2]) * r_cur
            if b[1] is not None and b[1] > 0 and c_cur > 0:
                o_cur = float(b[1]) * r_cur
                r_o2c = c_cur / o_cur - 1.0
                if math.isfinite(r_o2c):
                    mkt_o2c_by_date.setdefault(d_s, []).append(r_o2c)
                    if ind_s:
                        ind_o2c_by_date.setdefault((d_s, ind_s), []).append(r_o2c)
            if idx_b > 0 and c_cur > 0:
                r_prev = ratios[idx_b - 1] if idx_b - 1 < len(ratios) and ratios[idx_b - 1] > 0 else 1.0
                c_prev = float(bars[idx_b - 1][2]) * r_prev
                if c_prev > 0:
                    r_c2c = c_cur / c_prev - 1.0
                    if math.isfinite(r_c2c):
                        mkt_c2c_by_date.setdefault(d_s, []).append(r_c2c)
                        if ind_s:
                            ind_c2c_by_date.setdefault((d_s, ind_s), []).append(r_c2c)
    mkt_o2c_mean = {d: sum(vs) / len(vs) for d, vs in mkt_o2c_by_date.items() if vs}
    mkt_c2c_mean = {d: sum(vs) / len(vs) for d, vs in mkt_c2c_by_date.items() if vs}
    ind_o2c_mean = {k: sum(vs) / len(vs) for k, vs in ind_o2c_by_date.items() if len(vs) >= 3}
    ind_c2c_mean = {k: sum(vs) / len(vs) for k, vs in ind_c2c_by_date.items() if len(vs) >= 3}

    def _lookup_sent(sym: str, td: str) -> Tuple[Optional[float], ...]:
        # Q-07: US/HK/CN 全部执行严格点时截断（无时间戳日表一律 as_of < td）
        arr = sent_by_sym.get(sym)
        if not arr:
            return (None,) * 9
        dates_only = sent_dates_by_sym[sym]
        pos = bisect.bisect_left(dates_only, td) - 1
        if pos < 0:
            return (None,) * 9
        # 超过 5 天视为过期不强行绑定
        try:
            gap = (dt.date.fromisoformat(td) - dt.date.fromisoformat(arr[pos][0])).days
            if gap > 5:
                return (None,) * 9
        except ValueError:
            pass
        return tuple(arr[pos][1:])

    def _lookup_pead(sym: str, td: str) -> Optional[float]:
        arr = pead_by_sym.get(sym, [])
        if not arr:
            return None
        pos = bisect.bisect_right([item[0] for item in arr], td) - 1
        if pos < 0 or arr[pos][1] is None:
            return None
        return _pead_signal(arr[pos][0], arr[pos][1], td)

    panels: List[Dict[str, Any]] = []
    universe_rows: List[Tuple[Any, ...]] = []
    ordered_snapshot_dates = sorted(snapshot_by_asof)
    for td in sorted_dates:
        day_returns: Dict[str, float] = {}
        for sym, bars in bars_by_sym.items():
            idx = sym_date_idx[sym].get(td)
            if idx is not None and idx >= 20:
                ratios = adj_ratios_by_sym.get(sym, [])
                p0 = bars[idx][2] * (ratios[idx] if idx < len(ratios) else 1.0)
                p20 = bars[idx - 20][2] * (ratios[idx-20] if idx-20 < len(ratios) else 1.0)
                if p0 > 0 and p20 > 0:
                    day_returns[sym] = (p0 / p20 - 1.0) * 100.0
        market_ret = _trimmed_mean(list(day_returns.values())) if day_returns else None
        industry_returns: Dict[str, List[float]] = {}
        for sym, ret in day_returns.items():
            industry = ind_map.get(sym, "")
            if industry:
                industry_returns.setdefault(industry, []).append(ret)
        snap_pos = bisect.bisect_right(ordered_snapshot_dates, td) - 1
        use_snapshot = snap_pos >= 0
        if use_snapshot:
            snap_day = ordered_snapshot_dates[snap_pos]
            candidates = dict(snapshot_by_asof[snap_day])
        else:
            candidates = {sym: sym for sym in symbols}
        eligible: List[Tuple[str, str, float, int]] = []
        for sym, nm in candidates.items():
            bars = bars_by_sym.get(sym, [])
            idx = sym_date_idx.get(sym, {}).get(td)
            valid_days = 0 if idx is None else idx + 1
            name = str(nm or sym)
            reason = None
            if idx is None:
                reason = "no_bar_on_date"
            elif valid_days < MIN_VALID_DAYS:
                reason = "insufficient_valid_days"
            elif use_snapshot and str(market).upper() == "CN" and "ST" in name.upper():
                reason = "st_stock"
            adv = rolling_dv_by_sym.get(sym, [0.0])[idx] if idx is not None else 0.0
            if reason is None:
                eligible.append((sym, name, adv, valid_days))
            universe_rows.append((market, td, sym, UNIVERSE_VERSION, int(reason is None), reason or "", adv, valid_days, name, _now_utc_naive()))
        eligible.sort(key=lambda item: (-item[2], item[0]))
        eligible = eligible[:POOL_CAP]
        raw_list: List[Dict[str, Any]] = []
        for sym, hist_name, _adv, _valid_days in eligible:
            bars = bars_by_sym.get(sym)
            if not bars:
                continue
            idx = sym_date_idx[sym].get(td)
            if idx is None or idx < MIN_VALID_DAYS - 1:
                continue
            sent_values = _lookup_sent(sym, td)
            sc, tsz, absa_s, absa_n, propagated, divergence = (sent_values + (None,) * 6)[:6]
            fundamental_score = _lookup_pit_value(fund_by_sym.get(sym, []), td)
            financial = _lookup_pit_value(financial_by_sym.get(sym, []), td, max_age_days=400)
            rev_yoy, gross_margin, eps_surprise = financial if financial is not None else (None, None, None)
            stock_ret = day_returns.get(sym)
            rel_ret = stock_ret - market_ret if stock_ret is not None and market_ret is not None else None
            ind_values = industry_returns.get(ind_map.get(sym, ""), [])
            ind_ret = _trimmed_mean(ind_values) if len(ind_values) >= 3 else market_ret
            ind_rel_ret = stock_ret - ind_ret if stock_ret is not None and ind_ret is not None else None
            extra_values = {"sent_mom": sent_values[6] if len(sent_values) > 6 else None,
                            "sent_acc": sent_values[7] if len(sent_values) > 7 else None,
                            "disagreement": sent_values[8] if len(sent_values) > 8 else None}
            heat = _latest_optional(heat_series, sym, td)
            if heat is not None:
                for name, value in zip(("clv", "atr_ratio", "chip_z", "news_resonance"), heat[:4]):
                    extra_values[name] = _optional_number(value)
                anomaly_type = heat[4]
                if anomaly_type is not None and str(anomaly_type).strip():
                    extra_values["stalling_flag"] = 1.0 if str(anomaly_type).strip() == "stalling_distribution" else 0.0
            micro = _latest_optional(micro_series, sym, td)
            if micro is not None:
                for name, value in zip(("open_close_div", "vwap_dev_pct", "realized_jump_vol", "vol_concentration_hhi"), micro):
                    extra_values[name] = _optional_number(value)
            smart = _latest_optional(smart_series, sym, td)
            if smart is not None:
                extra_values["smart_money_score"] = _optional_number(smart[0])
            quality = _latest_optional(financial_quality_series, sym, td, inclusive=True)
            if quality is not None:
                extra_values["piotroski_fscore"] = _json_path(quality[0], "quality", "piotroskiFScore")
                extra_values["accruals"] = _json_path(quality[0], "quality", "accruals")
            filing = _latest_optional(filing_series, sym, td, inclusive=True)
            if filing is not None:
                extra_values["filing_text_change"] = _optional_number(filing[0])
            rf = compute_bar_features(
                bars, idx, adj_ratios_by_sym.get(sym), sc, tsz, fundamental_score,
                rev_yoy=rev_yoy, gross_margin=gross_margin, eps_surprise=eps_surprise,
                rel_ret_20d=rel_ret, ind_rel_ret_20d=ind_rel_ret, pead_signal=_lookup_pead(sym, td),
                absa_surprise=absa_s, absa_novelty=absa_n, propagated_score=propagated, sent_divergence=divergence,
                extra_feature_values=extra_values,
            )
            if not rf:
                continue
            executions: Dict[int, Dict[str, Any]] = {}
            ind = ind_map.get(sym, "")
            for h in horizons:
                ex_h = simulate_holding_execution(
                    bars, adj_ratios_by_sym.get(sym), idx, h, market,
                    signal_adv20=adv20_by_sym[sym][idx], symbol=sym, name=hist_name,
                )
                ex_h["signal_adv20"] = adv20_by_sym[sym][idx]
                ex_h["sensitivity"] = {
                    f"{scale:.2f}x": simulate_holding_execution(
                        bars, adj_ratios_by_sym.get(sym), idx, h, market,
                        cost_scale=scale, signal_adv20=adv20_by_sym[sym][idx], symbol=sym, name=hist_name,
                    ).get("net_return_pct")
                    for scale in (0.75, 1.0, 1.25)
                }
                if ex_h.get("filled") and ex_h.get("daily_net_returns"):
                    entry_d = str(ex_h.get("entry_date") or "")
                    daily_ex_path: Dict[str, float] = {}
                    for d_key, d_net in ex_h["daily_net_returns"].items():
                        if d_key == entry_d:
                            bench_d = ind_o2c_mean.get((d_key, ind), mkt_o2c_mean.get(d_key, 0.0))
                        else:
                            bench_d = ind_c2c_mean.get((d_key, ind), mkt_c2c_mean.get(d_key, 0.0))
                        daily_ex_path[d_key] = d_net - bench_d
                    ex_h["daily_excess_returns"] = daily_ex_path
                executions[h] = ex_h
            fwd: Dict[int, Optional[float]] = {h: executions[h]["net_return_pct"] if executions[h]["filled"] else None for h in horizons}
            raw_list.append({"symbol": sym, "name": hist_name, "industry": ind, "raw_features": rf, "fwd": fwd, "execution": executions})

        if len(raw_list) < MIN_CROSS_SECTION:
            continue

        raw_feats = [rec["raw_features"] for rec in raw_list]
        _apply_cross_sectional_idio_momentum(raw_feats)
        inds = [rec["industry"] for rec in raw_list]
        x_mat = _mad_winsorize_and_neutralize(raw_feats, inds)
        # 使用毛收益基准：净收益减净基准会把共同成本抵消，导致虚假的正净超额。
        ind_fwd_groups: Dict[Tuple[int, str], List[float]] = {}
        mkt_fwd_groups: Dict[int, List[float]] = {h: [] for h in horizons}
        for rec in raw_list:
            for h in horizons:
                fv = rec["fwd"][h]
                if fv is not None:
                    gross = rec["execution"][h]["gross_return_pct"]
                    mkt_fwd_groups[h].append(gross)
                    if rec["industry"]:
                        ind_fwd_groups.setdefault((h, rec["industry"]), []).append(gross)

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
                rec["execution"][h]["benchmark_return_pct"] = base_ex
            rec["targets"] = targets

        historical_dates = [day for day in sorted_dates if day <= td]
        coverage = sum(1 for day in historical_dates if day in snapshot_by_asof) / max(1, len(historical_dates))
        pit_verified = bool(snapshot_by_asof) and coverage >= 0.999
        known_financial_records = [filed_ok for effective_date, filed_ok in financial_quality_records if effective_date <= td]
        filed_coverage = (sum(1 for filed_ok in known_financial_records if filed_ok) / len(known_financial_records)) if known_financial_records else 0.0
        panels.append({"trade_date": td, "rows": raw_list, "pit_meta": {
            "coverage_ratio": coverage, "pit_verified": pit_verified,
            "pit_gate_reason": "每日历史快照覆盖完整" if pit_verified else "历史点时股票池快照覆盖不完整；行情回退无法证明退市标的完整性",
            "universe_source": "snapshot" if use_snapshot else "price_history_fallback",
            "financial_filed_coverage": filed_coverage,
            "degraded_financial_source": any(not filed_ok for filed_ok in known_financial_records),
            "decision_timezone": MARKET_TIMEZONE_MAP.get(str(market).upper()),
            "sentiment_same_day_allowed": False,
        }})

    universe_cols = _table_columns(c, "algo_ml_universe_snapshot")
    universe_required = {"market", "trade_date", "symbol", "universe_version", "eligible", "exclude_reason", "rolling_dv_60", "valid_days", "symbol_name", "create_time"}
    if universe_rows and universe_required.issubset(universe_cols):
        with c.cursor() as cur:
            cur.executemany("INSERT INTO algo_ml_universe_snapshot (market,trade_date,symbol,universe_version,eligible,exclude_reason,rolling_dv_60,valid_days,symbol_name,create_time) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON DUPLICATE KEY UPDATE eligible=VALUES(eligible), exclude_reason=VALUES(exclude_reason), rolling_dv_60=VALUES(rolling_dv_60), valid_days=VALUES(valid_days), symbol_name=VALUES(symbol_name)", universe_rows)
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
                            "execution": r.get("execution", {}).get(h),
                        }
                        for r in p["rows"]
                    ],
                }
                for p in panels
            ]
            pit_meta = dict(panels[-1].get("pit_meta", {}))
            pit_meta["coverage_ratio"] = min((p.get("pit_meta", {}).get("coverage_ratio", 0.0) for p in panels), default=0.0)
            pit_meta["pit_verified"] = all(p.get("pit_meta", {}).get("pit_verified") is True for p in panels)
            if not pit_meta["pit_verified"]:
                pit_meta["pit_gate_reason"] = "；".join(sorted({p.get("pit_meta", {}).get("pit_gate_reason", "点时覆盖不完整") for p in panels if p.get("pit_meta", {}).get("pit_verified") is not True}))
            pit_meta["financial_filed_coverage"] = min((p.get("pit_meta", {}).get("financial_filed_coverage", 0.0) for p in panels), default=0.0)
            pit_meta["degraded_financial_source"] = any(p.get("pit_meta", {}).get("degraded_financial_source") for p in panels)
            res = train_and_evaluate_panel(market, h, h_panels, pit_meta=pit_meta)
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
    pick_date: Dict[int, str] = {}
    override_count = 0
    upgrade_exs: List[float] = []
    downgrade_exs: List[float] = []

    for pick_id, td, _sym, src, final_reco, rule_reco, ps, sig, ex5 in rows:
        if not math.isfinite(float(ex5)):
            continue
        f_reco = str(final_reco or "").strip()
        r_reco = str(rule_reco or "").strip() or _infer_rule_recommendation(sig, ps)
        src_s = str(src or "rule").strip().lower()
        score_f = ml_stats.safe_float(ps, 50.0)
        ex_f = float(ex5)
        pid_int = int(pick_id)
        by_pick.setdefault(pid_int, []).append((src_s, f_reco, r_reco, score_f, ex_f))
        td_s = str(td or "")
        if pid_int not in pick_date or td_s < pick_date[pid_int]:
            pick_date[pid_int] = td_s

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

    for pid_int in sorted(by_pick, key=lambda pid: (pick_date.get(pid, ""), pid)):
        items = by_pick[pid_int]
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
        # Q-14: 对 5D/10D 重叠收益使用 Newey-West HAC 校正标准误
        hac_lag = max(max(1, int(horizon)) - 1, int(math.sqrt(len(paired_diffs))))
        t_stat, p_value = ml_stats.paired_t_test(paired_diffs, max_lag=hac_lag)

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


def evaluate_debate_ab_rows(market: str, rows: Sequence[Tuple[int, str, str, Optional[str], Optional[str], int, Optional[float], str, float]], window_days: int = 60, horizon: int = 5, as_of: Optional[str] = None) -> Tuple[Tuple[Any, ...], Dict[str, Any]]:
    """Paired before/after debate excess-return attribution."""
    now_dt = _now_utc_naive()
    as_of_s = as_of or max((str(r[1]) for r in rows), default=now_dt.strftime("%Y-%m-%d"))
    positive = {"买入", "关注"}
    picks: Dict[int, List[Tuple[str, str, str, bool, float]]] = {}
    pick_date: Dict[int, str] = {}
    downgraded = []
    for pid, td, sym, pre, post, down, _score, _signal, excess in rows:
        val = ml_stats.safe_float(excess, math.nan)
        if not math.isfinite(val):
            continue
        pid_int = int(pid)
        picks.setdefault(pid_int, []).append((str(sym), str(pre or "").strip(), str(post or "").strip(), bool(down), val))
        td_s = str(td or "")
        if pid_int not in pick_date or td_s < pick_date[pid_int]:
            pick_date[pid_int] = td_s
        if down:
            downgraded.append(val)
    pre_vals, post_vals, pairs = [], [], []
    for pid_int in sorted(picks, key=lambda pid: (pick_date.get(pid, ""), pid)):
        items = picks[pid_int]
        before = [x[4] for x in items if x[1] in positive]
        after = [x[4] for x in items if x[2] in positive]
        if before: pre_vals.append(sum(before) / len(before))
        if after: post_vals.append(sum(after) / len(after))
        if before and after: pairs.append(sum(after) / len(after) - sum(before) / len(before))
    pre_avg = sum(pre_vals) / len(pre_vals) if pre_vals else None
    post_avg = sum(post_vals) / len(post_vals) if post_vals else None
    delta = round(post_avg - pre_avg, 4) if pre_avg is not None and post_avg is not None else None
    hac_lag = max(max(1, int(horizon)) - 1, int(math.sqrt(len(pairs)))) if pairs else None
    t_stat, p_value = ml_stats.paired_t_test(pairs, max_lag=hac_lag)
    sample_n, down_n = len(picks), len(downgraded)
    degraded = int(sample_n >= 20 and down_n >= 8 and delta is not None and delta <= -0.25 and t_stat is not None and t_stat <= -1.65)
    reason = (f"近{sample_n}期辩论降级{down_n}只，增量Alpha={delta:+.2f}%显著为负(t={t_stat:.2f})，已自动降级" if degraded else ("配对样本不足，维持辩论建议" if delta is None else f"近{sample_n}期辩论后增量Alpha={delta:+.2f}%，暂未触发降级"))
    detail = {"pairedPickCount": len(pairs), "downgradeCount": down_n, "downgradedAvgExcess": round(sum(downgraded)/len(downgraded), 4) if downgraded else None}
    return (market, horizon, as_of_s, window_days, sample_n, down_n, round(pre_avg,4) if pre_avg is not None else None, round(post_avg,4) if post_avg is not None else None, delta, t_stat, p_value, degraded, reason, json.dumps(detail, ensure_ascii=False), now_dt), detail


def run_debate_ab_attribution(c: Any, window_days: int = 60) -> str:
    """Read pick/backtest rows and upsert debate attribution when the new schema exists."""
    table = "algo_debate_ab_attribution"
    cols = ["market", "horizon", "as_of", "window_days", "sample_picks", "downgrade_count", "pre_debate_avg_excess", "post_debate_avg_excess", "delta_alpha", "t_stat", "p_value", "debate_degraded", "degrade_reason", "detail_json", "update_time"]
    if not _table_columns(c, table): return f"debate_ab skip (missing {table})"
    if not set(cols).issubset(_table_columns(c, table)): return f"debate_ab skip (missing columns {table})"
    item_cols = _table_columns(c, "market_stock_pick_item")
    if not {"pick_id","item_id","symbol","recommendation","pick_score","signal","pre_debate_recommendation","debate_downgraded","market"}.issubset(item_cols): return "debate_ab skip (missing debate pick columns)"
    backtest_cols = _table_columns(c, "algo_pick_backtest")
    if not {"item_id","ret_5d","bench_5d"}.issubset(backtest_cols): return "debate_ab skip (missing backtest columns)"
    cutoff = (_now_utc_naive().date() - dt.timedelta(days=max(window_days*2,120))).isoformat()
    results=[]
    try:
        horizons = [5] + ([10] if {"ret_10d", "bench_10d"}.issubset(backtest_cols) else [])
        for market in ("CN","HK","US"):
            for horizon in horizons:
                fetched=_q(c, f"""SELECT i.pick_id,p.trade_date,i.symbol,i.pre_debate_recommendation,i.recommendation,i.debate_downgraded,i.pick_score,IFNULL(i.`signal`,'HOLD'),(b.ret_{horizon}d-b.bench_{horizon}d) FROM market_stock_pick_item i JOIN market_stock_pick p ON p.pick_id=i.pick_id JOIN algo_pick_backtest b ON b.item_id=i.item_id WHERE i.market=%s AND p.trade_date>=%s AND b.ret_{horizon}d IS NOT NULL AND b.bench_{horizon}d IS NOT NULL ORDER BY p.trade_date,i.rank_no""",(market,cutoff))
                if horizon == 10 and not any(r[8] is not None for r in fetched):
                    continue
                dates=sorted({str(r[1]) for r in fetched}); keep=set(dates[-window_days:])
                rows=[(int(r[0]),str(r[1]),str(r[2]),r[3],r[4],int(r[5] or 0),r[6],str(r[7]),float(r[8])) for r in fetched if str(r[1]) in keep and r[8] is not None]
                row,_=evaluate_debate_ab_rows(market,rows,window_days=window_days,horizon=horizon); results.append(row)
        sql=f"INSERT INTO {table} ({','.join(cols)}) VALUES ({','.join(['%s']*len(cols))}) ON DUPLICATE KEY UPDATE "+','.join(f"{x}=VALUES({x})" for x in cols if x not in {"market","horizon","as_of"})
        with c.cursor() as cur: cur.executemany(sql,results)
    except Exception as exc:
        return f"debate_ab skip ({type(exc).__name__}: {exc})"
    return f"debate_ab markets={len(results)} degraded={sum(int(r[11]) for r in results)}"


def run_ai_ab_attribution(c: Any, window_days: int = 60) -> str:
    """计算三市场“AI 覆写 vs 纯规则 Top-N”增量 Alpha 并落库 algo_ai_ab_attribution。"""
    ab_cols = _table_columns(c, "algo_ai_ab_attribution")
    if not ab_cols:
        return "ai_ab skip (missing algo_ai_ab_attribution)"
    item_cols = _table_columns(c, "market_stock_pick_item")
    backtest_cols = _table_columns(c, "algo_pick_backtest")
    if not {"item_id", "ret_5d", "bench_5d"}.issubset(backtest_cols):
        return "ai_ab skip (missing backtest columns)"
    horizons = [5] + ([10] if {"ret_10d", "bench_10d"}.issubset(backtest_cols) else [])
    has_rule_col = "rule_recommendation" in item_cols
    rule_sel = "i.rule_recommendation" if has_rule_col else "NULL"

    cutoff = (_now_utc_naive().date() - dt.timedelta(days=max(window_days * 2, 120))).isoformat()
    db_rows: List[Tuple[Any, ...]] = []

    for market in ("CN", "HK", "US"):
        for horizon in horizons:
            rows = _q(
                c,
                f"""SELECT i.pick_id, p.trade_date, i.symbol, IFNULL(i.source,'rule'),
                           IFNULL(i.recommendation,''), {rule_sel}, i.pick_score, IFNULL(i.`signal`,'HOLD'),
                           (b.ret_{horizon}d - b.bench_{horizon}d) AS excess_{horizon}d
                    FROM market_stock_pick_item i
                    JOIN market_stock_pick p ON p.pick_id = i.pick_id
                    JOIN algo_pick_backtest b ON b.item_id = i.item_id
                    WHERE i.market=%s AND p.trade_date >= %s
                      AND b.ret_{horizon}d IS NOT NULL AND b.bench_{horizon}d IS NOT NULL
                    ORDER BY p.trade_date ASC, i.rank_no ASC""",
                (market, cutoff),
            )
            if horizon == 10 and not any(r[8] is not None for r in rows):
                continue
            uniq_dates = sorted({str(r[1]) for r in rows})
            keep_dates = set(uniq_dates[-window_days:]) if len(uniq_dates) > window_days else set(uniq_dates)
            filtered = [(int(r[0]), str(r[1]), str(r[2]), str(r[3]), r[4], r[5],
                         float(r[6]) if r[6] is not None else None, str(r[7]), float(r[8]))
                        for r in rows if str(r[1]) in keep_dates and r[8] is not None]
            db_row, _ = evaluate_ai_ab_rows(market, filtered, window_days=window_days, horizon=horizon)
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
