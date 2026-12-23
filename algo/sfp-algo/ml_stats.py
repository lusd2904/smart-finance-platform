#!/usr/bin/env python3
"""P6 机构级统计检验、Purged+Embargo Walk-Forward CV、DSR、BH-FDR、概率校准与 PSI 漂移监控。

全部函数保证返回有限数值（不产出 NaN/Inf），并可在无重依赖的单测桩下安全降级。
"""

from __future__ import annotations

import math
from typing import Any, Dict, List, Optional, Sequence, Tuple

try:
    import numpy as np
except ImportError:  # pragma: no cover - 运行时 Docker / CI 必装，仅作兼容保护
    np = None  # type: ignore[assignment]

try:
    from scipy.stats import norm as _scipy_norm
    from scipy.stats import spearmanr as _scipy_spearmanr
    from scipy.stats import t as _scipy_t
except ImportError:  # pragma: no cover
    _scipy_norm = None  # type: ignore[assignment]
    _scipy_spearmanr = None  # type: ignore[assignment]
    _scipy_t = None  # type: ignore[assignment]

try:
    from sklearn.isotonic import IsotonicRegression
    from sklearn.linear_model import LogisticRegression
except ImportError:  # pragma: no cover
    IsotonicRegression = None  # type: ignore[assignment,misc]
    LogisticRegression = None  # type: ignore[assignment,misc]


def safe_float(val: Any, default: float = 0.0) -> float:
    """安全转为有限 float，非有限或异常返回 default。"""
    try:
        f = float(val)
    except (TypeError, ValueError):
        return default
    return f if math.isfinite(f) else default


MIN_FEATURE_COVERAGE = 0.15


def compute_fold_feature_gates(
    X_train: Any,
    y_train: Any,
    date_groups: Optional[Sequence[Any]] = None,
    min_std: float = 1e-6,
    min_coverage: float = MIN_FEATURE_COVERAGE,
    feature_coverage: Optional[Sequence[float]] = None,
) -> List[float]:
    """训练折内按覆盖率、方差与 RankIC 稳定性计算逐特征门控系数。

    Q-18: 训练期有效覆盖率低于 min_coverage（默认 15%）的僵尸/低覆盖特征自动置零剔除，
    输入无效时尽量返回与可识别特征维数相同的全 1 门控，避免诊断逻辑中断训练。
    """
    try:
        if np is None:
            return []
        x = np.asarray(X_train, dtype=float)
        y = np.asarray(y_train, dtype=float).reshape(-1)
        if x.ndim != 2:
            return [1.0] * (int(x.shape[1]) if x.ndim > 1 else 0)
        n_rows, n_features = x.shape
        gates = [1.0] * n_features
        if n_rows == 0 or n_features == 0 or y.size != n_rows:
            return gates
        groups = None
        if date_groups is not None:
            try:
                if len(date_groups) == n_rows:
                    groups = np.asarray(date_groups, dtype=object)
            except Exception:
                groups = None
        try:
            min_std = max(0.0, float(min_std))
            if not math.isfinite(min_std):
                min_std = 1e-6
        except Exception:
            min_std = 1e-6
        try:
            min_cov = min(1.0, max(0.0, float(min_coverage)))
            if not math.isfinite(min_cov):
                min_cov = MIN_FEATURE_COVERAGE
        except Exception:
            min_cov = MIN_FEATURE_COVERAGE

        for j in range(n_features):
            col = x[:, j]
            finite_mask = np.isfinite(col)
            valid = finite_mask & np.isfinite(y)
            vals = col[finite_mask]
            finite_ratio = float(vals.size) / float(n_rows)
            if feature_coverage is not None and j < len(feature_coverage):
                eff_cov = min(finite_ratio, max(0.0, safe_float(feature_coverage[j], 0.0)))
            else:
                eff_cov = finite_ratio
            if eff_cov < min_cov or vals.size < 10:
                gates[j] = 0.0
                continue
            std = float(np.std(vals, ddof=1)) if vals.size > 1 else 0.0
            if not math.isfinite(std) or std < min_std:
                gates[j] = 0.0
                continue

            daily_ics: List[float] = []
            if groups is not None:
                unique_groups = []
                seen = set()
                for group in groups:
                    key = str(group)
                    if key not in seen:
                        seen.add(key)
                        unique_groups.append(key)
                if len(unique_groups) > 1:
                    for group in unique_groups:
                        mask = (groups.astype(str) == group) & valid
                        if int(mask.sum()) < 3:
                            continue
                        ic = _rank_ic_finite(col[mask], y[mask])
                        if ic is not None:
                            daily_ics.append(ic)
            if len(daily_ics) >= 10:
                ics = daily_ics
            elif groups is None or len(set(map(str, groups))) <= 1:
                ic = _rank_ic_finite(col[valid], y[valid])
                ics = [ic] if ic is not None and int(valid.sum()) >= 60 else []
            else:
                ics = []
            if len(ics) >= 10 or (len(ics) == 1 and int(valid.sum()) >= 60):
                mu = sum(ics) / len(ics)
                if len(ics) > 1:
                    sd = math.sqrt(sum((v - mu) ** 2 for v in ics) / (len(ics) - 1))
                    t_stat = mu / (sd / math.sqrt(len(ics))) if sd > 1e-12 else (99.0 if mu > 0 else -99.0 if mu < 0 else 0.0)
                else:
                    # 单一全训练截面按 Spearman rho 的近似 t 分布检验。
                    n_eff = int(valid.sum())
                    t_stat = mu * math.sqrt(max(n_eff - 2, 0) / max(1.0 - mu * mu, 1e-12))
                weak = abs(mu) < 0.01 and abs(t_stat) < 0.8
                unstable = False
                if groups is not None and len(daily_ics) >= 6:
                    half = len(daily_ics) // 2
                    first, second = daily_ics[:half], daily_ics[half:]
                    m1, m2 = sum(first) / len(first), sum(second) / len(second)
                    pooled = math.sqrt((sum((v-m1)**2 for v in first) + sum((v-m2)**2 for v in second)) / max(1, len(daily_ics)-2))
                    unstable = m1 * m2 < 0 and pooled > 1e-12 and abs(m1-m2) / (pooled * math.sqrt(1/len(first)+1/len(second))) >= 2.0
                if weak or unstable:
                    gates[j] = 0.5
        return gates
    except Exception:
        try:
            cols = np.asarray(X_train).shape[1] if np is not None and np.asarray(X_train).ndim > 1 else 0
            return [1.0] * int(cols)
        except Exception:
            return []


def _rank_ic_finite(x: Any, y: Any) -> Optional[float]:
    try:
        xs = [safe_float(v, math.nan) for v in x]
        ys = [safe_float(v, math.nan) for v in y]
        pairs = [(a, b) for a, b in zip(xs, ys) if math.isfinite(a) and math.isfinite(b)]
        if len(pairs) < 3:
            return None
        xs, ys = zip(*pairs)
        if len(set(xs)) < 2 or len(set(ys)) < 2:
            return None
        if _scipy_spearmanr is not None:
            result = _scipy_spearmanr(xs, ys)
            value = safe_float(getattr(result, "statistic", result[0]), math.nan)
        else:
            value = safe_float(_pearson(_avg_ranks(xs), _avg_ranks(ys)), math.nan)
        return value if math.isfinite(value) else None
    except Exception:
        return None


def normal_cdf(x: float) -> float:
    """标准正态分布 CDF。"""
    x = safe_float(x, 0.0)
    if _scipy_norm is not None:
        return safe_float(_scipy_norm.cdf(x), 0.5)
    return 0.5 * (1.0 + math.erf(x / math.sqrt(2.0)))


def normal_ppf(p: float) -> float:
    """标准正态分布分位数函数，Acklam 有理逼近作无 scipy 备选。"""
    p = min(max(safe_float(p, 0.5), 1e-12), 1.0 - 1e-12)
    if _scipy_norm is not None:
        return safe_float(_scipy_norm.ppf(p), 0.0)
    # Peter J. Acklam 标准正态逆 CDF 有理逼近
    a = (
        -3.969683028665376e01,
        2.209460984245205e02,
        -2.759285104469687e02,
        1.383577518672690e02,
        -3.066479806614716e01,
        2.506628277459239e00,
    )
    b = (
        -5.447609879822406e01,
        1.615858368580409e02,
        -1.556989798598866e02,
        6.680131188771972e01,
        -1.328068155288572e01,
    )
    c = (
        -7.784894002430293e-03,
        -3.223964580411365e-01,
        -2.400758277161838e00,
        -2.549732539343734e00,
        4.374664141464968e00,
        2.938163982698783e00,
    )
    d = (
        7.784695709041462e-03,
        3.224671290700398e-01,
        2.445134137142996e00,
        3.754408661907416e00,
    )
    plow = 0.02425
    phigh = 1.0 - plow
    if p < plow:
        q = math.sqrt(-2.0 * math.log(p))
        return (((((c[0] * q + c[1]) * q + c[2]) * q + c[3]) * q + c[4]) * q + c[5]) / (
            (((d[0] * q + d[1]) * q + d[2]) * q + d[3]) * q + 1.0
        )
    if p > phigh:
        q = math.sqrt(-2.0 * math.log(1.0 - p))
        return -(((((c[0] * q + c[1]) * q + c[2]) * q + c[3]) * q + c[4]) * q + c[5]) / (
            (((d[0] * q + d[1]) * q + d[2]) * q + d[3]) * q + 1.0
        )
    q = p - 0.5
    r = q * q
    return (((((a[0] * r + a[1]) * r + a[2]) * r + a[3]) * r + a[4]) * r + a[5]) * q / (
        ((((b[0] * r + b[1]) * r + b[2]) * r + b[3]) * r + b[4]) * r + 1.0
    )


def purged_embargoed_walk_forward_splits(
    n_dates: int,
    n_splits: int = 4,
    purge_days: int = 5,
    embargo_days: int = 2,
    min_train_days: int = 30,
    min_test_days: int = 8,
) -> List[Dict[str, Any]]:
    """构造带 Purge + Embargo 的扩展式 Walk-Forward 时序交叉验证切分。

    每折满足：
    - train_idx 严格结束于 test_start - purge_days（不含），确保训练集持有期与测试起点之间存在至少 purge_days 个隔离日，彻底消除标签重叠前视泄漏。
    - 相邻测试折之间预留 embargo_days 个缓冲日，减少短期市场自相关粘连。
    """
    n_dates = int(n_dates)
    purge_days = max(0, int(purge_days))
    embargo_days = max(0, int(embargo_days))
    min_train_days = max(5, int(min_train_days))
    min_test_days = max(2, int(min_test_days))
    n_splits = max(1, int(n_splits))

    first_test_start = min_train_days + purge_days
    available = n_dates - first_test_start
    if available < min_test_days:
        return []

    # 动态缩减折数，保证每折至少拥有 min_test_days 且折间能容纳 embargo_days
    eff_splits = min(n_splits, max(1, (available + embargo_days) // (min_test_days + embargo_days)))
    if eff_splits <= 0:
        eff_splits = 1

    while eff_splits > 1:
        usable = available - (eff_splits - 1) * embargo_days
        if usable >= eff_splits * min_test_days:
            break
        eff_splits -= 1

    usable = available - (eff_splits - 1) * embargo_days
    if usable < eff_splits * min_test_days:
        return []

    base_len, rem = divmod(usable, eff_splits)
    splits: List[Dict[str, Any]] = []
    cur = first_test_start
    for fold in range(eff_splits):
        seg_len = base_len + (1 if fold < rem else 0)
        test_start = cur
        test_end = min(n_dates, test_start + seg_len)
        train_end = test_start - purge_days
        if train_end >= min_train_days and test_end - test_start >= min_test_days:
            splits.append(
                {
                    "fold": fold,
                    "train_idx": list(range(0, train_end)),
                    "test_idx": list(range(test_start, test_end)),
                    "purge_days": purge_days,
                    "embargo_days": embargo_days,
                }
            )
        cur = test_end + embargo_days
    return splits


def purged_embargoed_cv_splits(
    n_dates: int,
    n_splits: int = 4,
    purge_days: int = 5,
    embargo_days: int = 2,
) -> List[Dict[str, Any]]:
    """标准 Purged K-Fold 切分：验证折左侧剔除 purge_days、右侧剔除 embargo_days 后余下索引作为训练集。"""
    n_dates = int(n_dates)
    n_splits = max(2, int(n_splits))
    purge_days = max(0, int(purge_days))
    embargo_days = max(0, int(embargo_days))
    if n_dates < n_splits * 4:
        return []
    base, rem = divmod(n_dates, n_splits)
    splits: List[Dict[str, Any]] = []
    cur = 0
    for fold in range(n_splits):
        sz = base + (1 if fold < rem else 0)
        ts, te = cur, cur + sz
        cur = te
        left_end = max(0, ts - purge_days)
        right_start = min(n_dates, te + embargo_days)
        train_idx = list(range(0, left_end)) + list(range(right_start, n_dates))
        test_idx = list(range(ts, te))
        if train_idx and test_idx:
            splits.append(
                {
                    "fold": fold,
                    "train_idx": train_idx,
                    "test_idx": test_idx,
                    "purge_days": purge_days,
                    "embargo_days": embargo_days,
                }
            )
    return splits


def build_staggered_portfolio_returns(
    cohort_daily_returns: Sequence[Dict[str, float]],
    horizon: int,
) -> List[Tuple[str, float]]:
    """Q-04: 按真实 1/H 分批日度组合构造非重叠逐日净值收益率序列 [(trade_date, daily_ret), ...]。

    每个信号日新开一个占总资金 1/H 的批次，在持有期内逐日贡献其当日盯市超额收益，
    从而消除重叠持有期收益自相关，并可直接按年化 252 交易日计算 Sharpe / DSR 与净值回撤。
    """
    h = max(1, int(horizon))
    daily_totals: Dict[str, float] = {}
    for cohort in cohort_daily_returns:
        if not cohort:
            continue
        for day, ret in cohort.items():
            rf = safe_float(ret, math.nan)
            if math.isfinite(rf):
                day_s = str(day)
                daily_totals[day_s] = daily_totals.get(day_s, 0.0) + rf / float(h)
    return sorted(daily_totals.items(), key=lambda kv: kv[0])


def deflated_sharpe_ratio(
    returns: Sequence[float],
    n_trials: int = 1,
    annualization: float = 252.0,
    overlap_horizon: int = 1,
) -> Dict[str, float]:
    """计算 Deflated Sharpe Ratio (Bailey & López de Prado, 2014)。

    Q-04 修复：
    - 使用真实样本标准差（ddof=1）计算 SR = mu / sd，彻底消除旧实现中同时用 HAC 压低分子
      并收缩有效样本量 t_eff 的双重惩罚，以及负自相关时虚假抬高 Sharpe 的缺陷。
    - 推荐传入由 build_staggered_portfolio_returns 构造的真实 1/H 分批日度组合净值序列
      （overlap_horizon=1, annualization=252.0）；若仅有 H 日重叠收益退路，则按
      t_eff = max(2, T / overlap_horizon) 做单次有效样本数修正且保持年化尺度一致。

    返回:
    - sharpe: 年化 Sharpe 比率
    - sr0: 多重检验预期最大伪 Sharpe 基准（年化尺度）
    - dsr: 观测 Sharpe 显著超越 sr0 的置信概率 [0, 1]
    """
    vals = [safe_float(r, math.nan) for r in returns]
    vals = [v for v in vals if math.isfinite(v)]
    t = len(vals)
    if t < 5:
        return {"sharpe": 0.0, "sr0": 0.0, "dsr": 0.0}

    n_trials = max(1, int(n_trials))
    h_overlap = max(1, int(overlap_horizon))
    t_eff = max(2.0, float(t) / float(h_overlap))
    mu = sum(vals) / t
    centered = [v - mu for v in vals]
    sample_var = sum(v * v for v in centered) / max(t - 1, 1)
    sd = math.sqrt(max(sample_var, 0.0))
    ann_scale = math.sqrt(max(annualization, 1e-12))

    if sd <= 1e-12:
        if mu > 1e-12:
            sr_period = 10.0
            se_sr = 1.0 / math.sqrt(max(t_eff - 1.0, 1.0))
            euler = 0.5772156649015329
            if n_trials <= 1:
                sr0_period = 0.0
            else:
                z1 = normal_ppf(1.0 - 1.0 / n_trials)
                z2 = normal_ppf(1.0 - 1.0 / (n_trials * math.e))
                sr0_period = ((1.0 - euler) * z1 + euler * z2) / math.sqrt(max(t_eff - 1.0, 1.0))
            return {
                "sharpe": round(sr_period * ann_scale, 4),
                "sr0": round(sr0_period * ann_scale, 4),
                "dsr": round(normal_cdf((sr_period - sr0_period) / se_sr), 4),
            }
        return {"sharpe": 0.0, "sr0": 0.0, "dsr": 0.0}

    sr_period = mu / sd
    z_vals = [c / sd for c in centered]
    gamma3 = sum(z ** 3 for z in z_vals) / t
    gamma4 = sum(z ** 4 for z in z_vals) / t

    # Bailey & López de Prado (2014) Eq.(8): 非正态样本 Sharpe 标准误
    numer = 1.0 - gamma3 * sr_period + ((gamma4 - 1.0) / 4.0) * (sr_period ** 2)
    numer = max(numer, 0.05)
    se_sr = math.sqrt(numer / max(t_eff - 1.0, 1.0))

    if n_trials <= 1:
        sr0_period = 0.0
    else:
        euler = 0.5772156649015329
        z1 = normal_ppf(1.0 - 1.0 / n_trials)
        z2 = normal_ppf(1.0 - 1.0 / (n_trials * math.e))
        # 原假定 H0: SR=0 下独立试验 Sharpe 标准差为 1/sqrt(T_eff - 1)
        sr0_period = ((1.0 - euler) * z1 + euler * z2) / math.sqrt(max(t_eff - 1.0, 1.0))

    z_stat = (sr_period - sr0_period) / max(se_sr, 1e-12)
    dsr = normal_cdf(z_stat)
    return {
        "sharpe": round(sr_period * ann_scale, 4),
        "sr0": round(sr0_period * ann_scale, 4),
        "dsr": round(min(max(dsr, 0.0), 1.0), 4),
    }


def benjamini_hochberg_fdr(p_values: Sequence[float]) -> List[float]:
    """Benjamini-Hochberg FDR 多重检验校正，返回与原序一致的 q-value 列表。"""
    m = len(p_values)
    if m == 0:
        return []
    cleaned = [min(max(safe_float(p, 1.0), 0.0), 1.0) for p in p_values]
    order = sorted(range(m), key=lambda idx: cleaned[idx])
    q_sorted = [1.0] * m
    prev_min = 1.0
    for rev_i in range(m - 1, -1, -1):
        rank = rev_i + 1
        raw_q = cleaned[order[rev_i]] * m / rank
        prev_min = min(prev_min, raw_q, 1.0)
        q_sorted[rev_i] = round(max(0.0, prev_min), 6)
    out = [1.0] * m
    for pos, orig_idx in enumerate(order):
        out[orig_idx] = q_sorted[pos]
    return out


def one_sided_p_value_from_sharpe(sharpe_ann: float, n_obs: int, annualization: float = 252.0) -> float:
    """根据年化 Sharpe 与样本数近似计算 H1: SR > 0 的单侧 p-value。"""
    if n_obs < 3 or not math.isfinite(sharpe_ann):
        return 1.0
    sr_period = sharpe_ann / math.sqrt(max(annualization, 1.0))
    se = math.sqrt(max(1.0 + 0.5 * sr_period * sr_period, 0.1) / max(n_obs - 1, 1))
    z = sr_period / max(se, 1e-12)
    return round(min(max(1.0 - normal_cdf(z), 0.0), 1.0), 6)


def cross_sectional_rank_ic(preds: Sequence[float], targets: Sequence[float]) -> Optional[float]:
    """横截面 Spearman 秩相关系数（RankIC）。有效配对 < 5 或常数列返回 None。"""
    pairs: List[Tuple[float, float]] = []
    for p, t in zip(preds, targets):
        pf = safe_float(p, math.nan)
        tf = safe_float(t, math.nan)
        if math.isfinite(pf) and math.isfinite(tf):
            pairs.append((pf, tf))
    if len(pairs) < 5:
        return None
    xs = [x for x, _ in pairs]
    ys = [y for _, y in pairs]
    if len(set(xs)) < 2 or len(set(ys)) < 2:
        return 0.0
    if _scipy_spearmanr is not None:
        res = _scipy_spearmanr(xs, ys)
        rho = safe_float(getattr(res, "statistic", res[0]), 0.0)
        return rho
    # 纯 Python 平均秩 fallback
    rx = _avg_ranks(xs)
    ry = _avg_ranks(ys)
    return _pearson(rx, ry)


def paired_t_test(differences: Sequence[float], max_lag: Optional[int] = None) -> Tuple[Optional[float], Optional[float]]:
    """Two-sided paired mean test with Newey-West HAC standard error."""
    vals = [safe_float(v, math.nan) for v in differences]
    vals = [v for v in vals if math.isfinite(v)]
    if len(vals) < 2:
        return None, None
    mean = sum(vals) / len(vals)
    variance = sum((v - mean) ** 2 for v in vals) / (len(vals) - 1)
    n = len(vals)
    lag = min(max_lag if max_lag is not None else int(math.sqrt(n)), n - 1)
    lrv = variance
    centered = [v - mean for v in vals]
    for k in range(1, lag + 1):
        cov = sum(centered[i] * centered[i-k] for i in range(k, n)) / n
        lrv += 2.0 * (1.0 - k / (lag + 1.0)) * cov
    se = math.sqrt(max(lrv, 0.0) / n)
    if se <= 1e-12:
        stat = 0.0 if abs(mean) <= 1e-12 else (99.0 if mean > 0 else -99.0)
        return stat, (1.0 if stat == 0.0 else 0.0)
    stat = mean / se
    p_value = float(2.0 * _scipy_t.sf(abs(stat), max(1, n - 1))) if _scipy_t is not None else 2.0 * (1.0 - normal_cdf(abs(stat)))
    return round(stat, 4), round(min(max(p_value, 0.0), 1.0), 6)


def _avg_ranks(vals: Sequence[float]) -> List[float]:
    n = len(vals)
    indexed = sorted(enumerate(vals), key=lambda kv: kv[1])
    ranks = [0.0] * n
    i = 0
    while i < n:
        j = i
        while j + 1 < n and indexed[j + 1][1] == indexed[i][1]:
            j += 1
        avg_r = (i + j) / 2.0 + 1.0
        for k in range(i, j + 1):
            ranks[indexed[k][0]] = avg_r
        i = j + 1
    return ranks


def _pearson(xs: Sequence[float], ys: Sequence[float]) -> float:
    n = len(xs)
    if n < 2:
        return 0.0
    mx = sum(xs) / n
    my = sum(ys) / n
    num = sum((x - mx) * (y - my) for x, y in zip(xs, ys))
    dx = sum((x - mx) ** 2 for x in xs)
    dy = sum((y - my) ** 2 for y in ys)
    denom = math.sqrt(dx * dy)
    if denom <= 1e-12:
        return 0.0
    return num / denom


def compute_psi(expected: Sequence[float], actual: Sequence[float], bins: int = 10) -> float:
    """计算 Population Stability Index (PSI)。样本不足返回 0.0。"""
    exp = [safe_float(v, math.nan) for v in expected]
    exp = [v for v in exp if math.isfinite(v)]
    act = [safe_float(v, math.nan) for v in actual]
    act = [v for v in act if math.isfinite(v)]
    if len(exp) < 10 or len(act) < 5:
        return 0.0

    exp_sorted = sorted(exp)
    n_bins = max(2, min(int(bins), len(exp_sorted) // 2))
    edges: List[float] = []
    for k in range(n_bins + 1):
        pos = (len(exp_sorted) - 1) * k / n_bins
        lo = int(math.floor(pos))
        hi = min(len(exp_sorted) - 1, lo + 1)
        frac = pos - lo
        val = exp_sorted[lo] * (1.0 - frac) + exp_sorted[hi] * frac
        if not edges or val > edges[-1] + 1e-12:
            edges.append(val)

    if len(edges) < 2:
        # 基准分布为常数，比较当前分布与基准偏移比例
        const_v = exp_sorted[0]
        diff_ratio = sum(1 for v in act if abs(v - const_v) > 1e-9) / len(act)
        if diff_ratio <= 1e-6:
            return 0.0
        eps = 1e-4
        e0, e1 = 1.0 - eps, eps
        a0 = max(1.0 - diff_ratio, eps)
        a1 = max(diff_ratio, eps)
        return round((a0 - e0) * math.log(a0 / e0) + (a1 - e1) * math.log(a1 / e1), 4)

    edges[0] = -math.inf
    edges[-1] = math.inf
    m_bins = len(edges) - 1

    def _hist_probs(vals: Sequence[float]) -> List[float]:
        cnts = [0] * m_bins
        import bisect

        mid_edges = edges[1:-1]
        for v in vals:
            idx = bisect.bisect_right(mid_edges, v)
            cnts[idx] += 1
        total = float(len(vals))
        eps = 1e-4
        probs = [(c / total) + eps for c in cnts]
        s = sum(probs)
        return [p / s for p in probs]

    pe = _hist_probs(exp)
    pa = _hist_probs(act)
    psi = sum((a - e) * math.log(a / e) for e, a in zip(pe, pa))
    return round(max(0.0, safe_float(psi, 0.0)), 4)


def psi_status_label(psi_max: float) -> str:
    """PSI 状态分级：<0.10 正常(ok)，0.10~0.25 轻度预警(warn)，>=0.25 显著漂移(drift)。"""
    v = safe_float(psi_max, 0.0)
    if v >= 0.25:
        return "drift"
    if v >= 0.10:
        return "warn"
    return "ok"


def compute_feature_psi(
    baseline: Dict[str, Sequence[float]],
    current: Dict[str, Sequence[float]],
    bins: int = 10,
) -> Dict[str, Any]:
    """批量计算特征字典的 PSI，返回 psi_max / status / features 明细。"""
    features: Dict[str, Dict[str, Any]] = {}
    psi_max = 0.0
    for feat in sorted(baseline):
        psi = compute_psi(baseline.get(feat, ()), current.get(feat, ()), bins=bins)
        st = psi_status_label(psi)
        features[feat] = {"psi": psi, "status": st}
        if psi > psi_max:
            psi_max = psi
    return {
        "psi_max": round(psi_max, 4),
        "status": psi_status_label(psi_max),
        "features": features,
    }


def weighted_psi(baseline: Dict[str, Sequence[float]], current: Dict[str, Sequence[float]],
                 importance: Optional[Dict[str, float]] = None) -> float:
    """Feature-importance-weighted PSI, with uniform weights as a safe fallback."""
    names = sorted(set(baseline) & set(current))
    if not names:
        return 0.0
    weights = [max(0.0, safe_float((importance or {}).get(name), 1.0)) for name in names]
    total = sum(weights)
    if total <= 1e-12:
        weights, total = [1.0] * len(names), float(len(names))
    return round(sum(w * compute_psi(baseline[name], current[name]) for name, w in zip(names, weights)) / total, 4)


def missing_rate_drift(baseline_missing: Dict[str, float], current_missing: Dict[str, float]) -> float:
    """最大特征缺失率变化，缺失键按 0 处理。"""
    names = set(baseline_missing) | set(current_missing)
    if not names:
        return 0.0
    return round(max(abs(safe_float(current_missing.get(name), 0.0) -
                         safe_float(baseline_missing.get(name), 0.0)) for name in names), 4)


def rolling_ic_cusum(values: Sequence[float], threshold: float = 0.5, drift: float = 0.0) -> Dict[str, Any]:
    """One-sided negative RankIC CUSUM for persistent concept decay."""
    clean = [safe_float(v, math.nan) for v in values]
    clean = [v for v in clean if math.isfinite(v)]
    score = 0.0
    peak = 0.0
    for value in clean:
        score = max(0.0, score + drift - value)
        peak = max(peak, score)
    return {"concept_drift": bool(peak >= max(0.0, threshold)), "cusum": round(peak, 6), "n": len(clean)}


def _default_sigmoid_probs(raw_scores: Sequence[float]) -> List[float]:
    vals = [safe_float(v, 0.0) for v in raw_scores]
    if not vals:
        return []
    mu = sum(vals) / len(vals)
    var = sum((v - mu) ** 2 for v in vals) / max(len(vals), 1)
    sd = math.sqrt(max(var, 1e-8))
    out: List[float] = []
    for v in vals:
        z = min(max((v - mu) / sd, -8.0), 8.0)
        p = 1.0 / (1.0 + math.exp(-0.85 * z))
        out.append(min(max(p, 0.01), 0.99))
    return out


def brier_score(y_binary: Sequence[int], probs: Sequence[float]) -> Optional[float]:
    """计算 Brier Score = mean((p - y)^2)。"""
    pairs = [
        (1.0 if int(y) > 0 else 0.0, min(max(safe_float(p, 0.5), 0.0), 1.0))
        for y, p in zip(y_binary, probs)
        if y is not None
    ]
    if not pairs:
        return None
    val = sum((p - y) ** 2 for y, p in pairs) / len(pairs)
    return round(safe_float(val, 0.25), 5)


def fit_calibrator(raw_scores: Sequence[float], y_binary: Sequence[int], method: str = "auto",
                   trade_dates: Optional[Sequence[Any]] = None) -> Dict[str, Any]:
    """训练 Isotonic 或 Platt 概率校准器，返回纯 Python 可序列化字典。"""
    clean = [
        (safe_float(s, 0.0), 1 if int(y) > 0 else 0)
        for s, y in zip(raw_scores, y_binary)
        if math.isfinite(safe_float(s, math.nan))
    ]
    if len(clean) < 12:
        return {"method": "none", "mean": 0.0, "std": 1.0}
    ys = [y for _, y in clean]
    pos = sum(ys)
    neg = len(ys) - pos
    if pos < 3 or neg < 3:
        return {"method": "none", "mean": 0.0, "std": 1.0}

    xs = [x for x, _ in clean]
    mu = sum(xs) / len(xs)
    sd = math.sqrt(max(sum((x - mu) ** 2 for x in xs) / len(xs), 1e-12))

    # 小样本或显式指定 Platt 时用 LogisticRegression
    use_isotonic = (
        method in ("auto", "isotonic")
        and IsotonicRegression is not None
        and len(clean) >= 500
        and trade_dates is not None and len(set(map(str, trade_dates))) >= 30
        and pos >= 12
        and neg >= 12
    )
    if use_isotonic:
        iso = IsotonicRegression(y_min=0.01, y_max=0.99, out_of_bounds="clip")
        iso.fit(xs, ys)
        return {
            "method": "isotonic",
            "x_thresholds": [safe_float(v, 0.0) for v in iso.X_thresholds_],
            "y_thresholds": [min(max(safe_float(v, 0.5), 0.01), 0.99) for v in iso.y_thresholds_],
            "mean": mu,
            "std": sd,
        }

    if LogisticRegression is not None and np is not None:
        x_norm = np.array([[(x - mu) / sd] for x in xs], dtype=float)
        y_arr = np.array(ys, dtype=int)
        lr = LogisticRegression(C=1.0, max_iter=200)
        lr.fit(x_norm, y_arr)
        return {
            "method": "platt",
            "coef": safe_float(lr.coef_[0][0], 1.0),
            "intercept": safe_float(lr.intercept_[0], 0.0),
            "mean": mu,
            "std": sd,
        }

    return {"method": "none", "mean": mu, "std": sd}


def apply_calibrator(calibrator: Dict[str, Any], raw_scores: Sequence[float]) -> List[float]:
    """应用概率校准器将原始模型分映射到校准概率 [0.01, 0.99]。"""
    if raw_scores is None or len(raw_scores) == 0:
        return []
    method = str((calibrator or {}).get("method") or "none")
    mu = safe_float((calibrator or {}).get("mean"), 0.0)
    sd = max(safe_float((calibrator or {}).get("std"), 1.0), 1e-8)

    if method == "isotonic":
        xt = calibrator.get("x_thresholds") or []
        yt = calibrator.get("y_thresholds") or []
        if len(xt) >= 2 and len(xt) == len(yt):
            import bisect

            out: List[float] = []
            for raw in raw_scores:
                x = safe_float(raw, mu)
                if x <= xt[0]:
                    p = yt[0]
                elif x >= xt[-1]:
                    p = yt[-1]
                else:
                    idx = bisect.bisect_right(xt, x) - 1
                    idx = max(0, min(idx, len(xt) - 2))
                    span = xt[idx + 1] - xt[idx]
                    frac = (x - xt[idx]) / span if span > 1e-12 else 0.0
                    p = yt[idx] * (1.0 - frac) + yt[idx + 1] * frac
                out.append(round(min(max(safe_float(p, 0.5), 0.01), 0.99), 4))
            return out

    if method == "platt":
        coef = safe_float(calibrator.get("coef"), 1.0)
        intercept = safe_float(calibrator.get("intercept"), 0.0)
        out = []
        for raw in raw_scores:
            z = min(max(coef * ((safe_float(raw, mu) - mu) / sd) + intercept, -8.0), 8.0)
            p = 1.0 / (1.0 + math.exp(-z))
            out.append(round(min(max(p, 0.01), 0.99), 4))
        return out

    # none fallback：标准化逻辑回归近似
    out = []
    for raw in raw_scores:
        z = min(max((safe_float(raw, mu) - mu) / sd, -8.0), 8.0)
        p = 1.0 / (1.0 + math.exp(-0.85 * z))
        out.append(round(min(max(p, 0.01), 0.99), 4))
    return out


def evaluate_calibration_oos(
    raw_scores: Sequence[float],
    y_binary: Sequence[int],
    trade_dates: Optional[Sequence[Any]] = None,
    purge_days: int = 0,
) -> Dict[str, Any]:
    """用前半拟合、后半验证的 OOS 方式（按交易日切分并保留 purge_days 隔离）评估校准后 Brier Score。"""
    has_dates = trade_dates is not None and len(trade_dates) == len(raw_scores)
    full_clean: List[Tuple[float, int]] = []
    full_dates: Optional[List[str]] = [] if has_dates else None
    for idx, (s, y) in enumerate(zip(raw_scores, y_binary)):
        sf = safe_float(s, math.nan)
        if math.isfinite(sf):
            full_clean.append((sf, 1 if int(y) > 0 else 0))
            if full_dates is not None and trade_dates is not None:
                full_dates.append(str(trade_dates[idx]))

    n = len(full_clean)
    if n < 24:
        raw_probs = _default_sigmoid_probs([x for x, _ in full_clean])
        ys = [y for _, y in full_clean]
        bs = brier_score(ys, raw_probs)
        return {
            "raw_brier": bs,
            "calibrated_brier": bs,
            "calibrator": {"method": "none", "mean": 0.0, "std": 1.0},
            "method": "none",
        }

    # 按完整交易日切分并在训练/验证之间预留 purge_days 间隔，消除标签重叠泄漏
    train_x: List[float]
    train_y: List[int]
    eval_x: List[float]
    eval_y: List[int]
    train_dates_for_fit: Optional[List[str]] = None
    used_date_split = False

    if full_dates is not None:
        unique = sorted(set(full_dates))
        gap = max(0, int(purge_days))
        if len(unique) > gap + 2:
            usable = len(unique) - gap
            train_end = max(1, min(int(usable * 0.6), len(unique) - gap - 1))
            eval_start = train_end + gap
            train_date_set = set(unique[:train_end])
            eval_date_set = set(unique[eval_start:])
            fit_indices = [i for i, d in enumerate(full_dates) if d in train_date_set]
            eval_indices = [i for i, d in enumerate(full_dates) if d in eval_date_set]
            if len(fit_indices) >= 12 and len(eval_indices) >= 6:
                train_x = [full_clean[i][0] for i in fit_indices]
                train_y = [full_clean[i][1] for i in fit_indices]
                eval_x = [full_clean[i][0] for i in eval_indices]
                eval_y = [full_clean[i][1] for i in eval_indices]
                train_dates_for_fit = [full_dates[i] for i in fit_indices]
                used_date_split = True

    if not used_date_split:
        split = max(12, int(n * 0.6))
        split = min(split, n - 6)
        if split >= n - 6:
            split = n // 2
        train_x = [x for x, _ in full_clean[:split]]
        train_y = [y for _, y in full_clean[:split]]
        eval_x = [x for x, _ in full_clean[split:]]
        eval_y = [y for _, y in full_clean[split:]]
        train_dates_for_fit = full_dates[:split] if full_dates is not None else None

    # 基准未校准概率用训练集均值/方差做对称 sigmoid
    mu = sum(train_x) / len(train_x)
    sd = math.sqrt(max(sum((x - mu) ** 2 for x in train_x) / len(train_x), 1e-8))
    raw_eval_probs = [min(max(1.0 / (1.0 + math.exp(-0.85 * min(max((x - mu) / sd, -8.0), 8.0))), 0.01), 0.99) for x in eval_x]
    raw_brier = brier_score(eval_y, raw_eval_probs)

    best_cal: Optional[Dict[str, Any]] = None
    best_brier: Optional[float] = None
    for cand_method in ("isotonic", "platt"):
        cal = fit_calibrator(train_x, train_y, method=cand_method, trade_dates=train_dates_for_fit)
        if cal.get("method") == "none":
            continue
        probs = apply_calibrator(cal, eval_x)
        bs = brier_score(eval_y, probs)
        if bs is not None and (best_brier is None or bs < best_brier):
            best_brier = bs
            best_cal = cal

    if best_cal is None:
        best_cal = fit_calibrator(
            [x for x, _ in full_clean],
            [y for _, y in full_clean],
            method="auto",
            trade_dates=full_dates,
        )
        return {
            "raw_brier": raw_brier,
            "calibrated_brier": raw_brier,
            "calibrator": best_cal,
            "method": str(best_cal.get("method") or "none"),
        }

    chosen_method = str(best_cal.get("method") or "platt")
    # 在全量 OOS 数据上重拟合获胜方法供线上推理使用（保留 trade_dates 避免 Isotonic 降级）
    prod_cal = fit_calibrator(
        [x for x, _ in full_clean],
        [y for _, y in full_clean],
        method=chosen_method,
        trade_dates=full_dates,
    )
    return {
        "raw_brier": raw_brier,
        "calibrated_brier": best_brier if best_brier is not None else raw_brier,
        "calibrator": prod_cal,
        "method": str(prod_cal.get("method") or chosen_method),
    }


def conformal_interval(actual: Sequence[float], predicted: Sequence[float],
                       coverage: float = 0.80) -> Dict[str, Any]:
    """Split conformal symmetric interval from finite calibration residuals."""
    residuals = sorted(abs(safe_float(a, math.nan) - safe_float(p, math.nan))
                       for a, p in zip(actual, predicted)
                       if math.isfinite(safe_float(a, math.nan)) and math.isfinite(safe_float(p, math.nan)))
    if not residuals:
        return {"coverage": coverage, "radius": 0.0, "n": 0}
    q = min(1.0, max(0.0, safe_float(coverage, 0.8)))
    idx = min(len(residuals)-1, max(0, math.ceil((len(residuals)+1)*q)-1))
    return {"coverage": q, "radius": residuals[idx], "n": len(residuals)}


def evaluate_quantile_monotonicity(predictions: Sequence[float], targets: Sequence[float],
                                   groups: Optional[Sequence[Any]] = None,
                                   n_quantiles: Optional[int] = None,
                                   bootstrap_samples: int = 300, seed: int = 17) -> Dict[str, Any]:
    """Quantile returns, top-bottom spread, HAC t-stat, Spearman rho and H0-centered block bootstrap p."""
    pairs = [(safe_float(p, math.nan), safe_float(y, math.nan), str(groups[i]) if groups is not None and i < len(groups) else str(i))
             for i, (p, y) in enumerate(zip(predictions, targets))
             if math.isfinite(safe_float(p, math.nan)) and math.isfinite(safe_float(y, math.nan))]
    if len(pairs) < 5:
        return {"quantile_means": [], "top_bottom_spread": 0.0, "nw_t": 0.0, "spearman": None, "bootstrap_p": 1.0}
    q = int(n_quantiles or (10 if len(pairs) >= 30 else 5))

    def _bucket_means(rows: Sequence[Tuple[float, float, str]]) -> List[float]:
        ordered_rows = sorted(rows, key=lambda row: row[0])
        n_rows = len(ordered_rows)
        buckets: List[List[float]] = [[] for _ in range(q)]
        for rank, item in enumerate(ordered_rows):
            buckets[min(q - 1, rank * q // n_rows)].append(item[1])
        return [sum(b) / len(b) if b else 0.0 for b in buckets]

    means = _bucket_means(pairs)
    by_day: Dict[str, List[Tuple[float, float, str]]] = {}
    for item in pairs:
        by_day.setdefault(item[2], []).append(item)

    daily_spreads: List[float] = []
    for day in sorted(by_day):
        day_rows = by_day[day]
        if len(day_rows) < q:
            continue
        day_means = _bucket_means(day_rows)
        daily_spreads.append(day_means[-1] - day_means[0])

    spread = means[-1] - means[0]
    t_stat, _ = paired_t_test(daily_spreads) if len(daily_spreads) >= 2 else (0.0, 1.0)
    rho = cross_sectional_rank_ic([r[0] for r in pairs], [r[1] for r in pairs])

    # Q-13: 按日期块重抽样并在零假设 H0: spread=0 下中心化检验统计量（|bs - spread| >= |spread|），
    # 修复未中心化导致 bootstrap_p 恒趋 ~0.50 的统计错误。
    import random
    rng = random.Random(seed)
    blocks: List[List[Tuple[float, float, str]]] = list(by_day.values()) if groups is not None else [[r] for r in pairs]
    n_boot = max(1, int(bootstrap_samples))
    exceed = 0
    for _ in range(n_boot):
        sampled = [rng.choice(blocks) for _ in blocks]
        flat = [item for block in sampled for item in block]
        if len(flat) >= 2:
            b_means = _bucket_means(flat)
            bs = b_means[-1] - b_means[0]
            centered_bs = bs - spread
            exceed += int(abs(centered_bs) >= abs(spread))
    return {"quantile_means": means, "top_bottom_spread": spread, "nw_t": t_stat or 0.0,
            "spearman": rho, "bootstrap_p": (exceed + 1) / (n_boot + 1)}
