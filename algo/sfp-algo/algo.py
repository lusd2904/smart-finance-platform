#!/usr/bin/env python3
"""sfp-algo：预计算算法任务（2026-11-01）。只读业务表，只写 algo_* 新表。
用法：python algo.py [all|backtest|symsent|corr|event|anomaly|rating] ；--loop N 每 N 分钟跑一次。
数据库连接取环境变量 DB_HOST DB_PORT DB_USER DB_PASSWORD DB_NAME（或 MYSQL_CNF 指向 my.cnf）。
时间：库内 DATETIME 为 UTC；trade_date 为各市场当地交易日。"""
import math, os, re, sys, time, statistics, datetime as dt
import pymysql

def conn():
    if os.getenv("MYSQL_CNF"):
        return pymysql.connect(read_default_file=os.getenv("MYSQL_CNF"), database=os.getenv("DB_NAME", "sentiment-ai"), charset="utf8mb4", autocommit=True)
    return pymysql.connect(host=os.getenv("DB_HOST", "127.0.0.1"), port=int(os.getenv("DB_PORT", "3306")), user=os.getenv("DB_USER"),
                           password=os.getenv("DB_PASSWORD"), database=os.getenv("DB_NAME", "sentiment-ai"), charset="utf8mb4", autocommit=True)

def q(c, sql, args=None):
    with c.cursor() as cur:
        cur.execute(sql, args); return cur.fetchall()

def ex(c, sql, rows):
    if not rows: return 0
    with c.cursor() as cur:
        return cur.executemany(sql, rows)

NOW = lambda: dt.datetime.now(dt.timezone.utc).replace(tzinfo=None).replace(microsecond=0)

# ---------- 1. 选股回测 ----------
def closes(c, symbol, start):
    return q(c, "SELECT trade_date, close_price FROM market_price_history_daily WHERE symbol=%s AND trade_date>=%s AND close_price>0 ORDER BY trade_date LIMIT 25", (symbol, start))

def bench_series(c, market):
    rows = q(c, "SELECT trade_date, index_change_pct FROM market_heat_daily WHERE market=%s AND index_change_pct IS NOT NULL ORDER BY trade_date", (market,))
    return {str(d): float(p) for d, p in rows}

def compound(series_dates, bench, start_excl, k):
    vals = [bench[d] for d in series_dates if d > start_excl][:k]
    if len(vals) < k: return None
    r = 1.0
    for v in vals: r *= 1 + v / 100
    return (r - 1) * 100

def backtest(c):
    items = q(c, """SELECT i.item_id,i.pick_id,p.trade_date,p.market,p.session_type,i.symbol,i.name,i.market,i.recommendation,i.pick_score,i.price
                    FROM market_stock_pick_item i JOIN market_stock_pick p USING(pick_id) WHERE i.price>0""")
    benches, out = {}, []
    for (item_id, pick_id, td, pm, sess, sym, name, im, reco, ps, price) in items:
        mkt = im or pm
        if mkt not in benches: benches[mkt] = bench_series(c, mkt)
        b = benches[mkt]; bdates = sorted(b)
        cl = closes(c, sym, td)
        after = [(str(d), float(p)) for d, p in cl if str(d) > td]
        # 入选价：盘中版用入选时价格；收盘版用当日收盘（与 price 一致）
        def ret(k):
            return (after[k-1][1] / float(price) - 1) * 100 if len(after) >= k else None
        out.append((item_id, pick_id, td, mkt, sess, sym, name, reco, ps, price, ret(1), ret(5), ret(20),
                    compound(bdates, b, td, 1), compound(bdates, b, td, 5), compound(bdates, b, td, 20), NOW()))
    ex(c, """REPLACE INTO algo_pick_backtest (item_id,pick_id,trade_date,market,session_type,symbol,name,recommendation,pick_score,entry_price,
             ret_1d,ret_5d,ret_20d,bench_1d,bench_5d,bench_20d,update_time) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)""", out)
    agg = {}
    for r in out:
        ver = "v1" if r[2] < "2026-10-28" else "v2"
        for h, ri, bi in ((1, 10, 13), (5, 11, 14), (20, 12, 15)):
            if r[ri] is None: continue
            for key in ((r[3], r[7]), (r[3], "全部"), ("全部", "全部")):
                agg.setdefault((key[0], key[1], h, ver), []).append((r[ri], None if r[bi] is None else r[ri] - r[bi]))
    rows = []
    for (m, reco, h, ver), v in agg.items():
        rets = [x for x, _ in v]; exs = [e for _, e in v if e is not None]
        rows.append((m, reco, h, ver, len(v), round(100 * sum(x > 0 for x in rets) / len(rets), 1), round(statistics.mean(rets), 3),
                     round(statistics.mean(exs), 3) if exs else None, NOW()))
    q(c, "DELETE FROM algo_pick_backtest_summary")
    ex(c, "INSERT INTO algo_pick_backtest_summary VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s)", rows)
    return f"backtest items={len(out)} summary={len(rows)}"

# ---------- 2. 个股舆情分 + 3. 事件检测 ----------
POS = ["利好", "上涨", "大涨", "涨停", "增长", "超预期", "上调", "回购", "增持", "中标", "创新高", "获批", "盈利", "扭亏", "突破", "签约", "分红"]
NEG = ["利空", "下跌", "大跌", "跌停", "下滑", "不及预期", "下调", "减持", "亏损", "调查", "诉讼", "处罚", "违约", "暴雷", "退市", "裁员", "召回", "做空"]

STOP_NAMES = {"机器人", "东方财富", "同花顺", "新华网", "中国证券", "证券时报"}  # 泛词/来源名，不当作个股命中

def name_dict(c):
    rows = q(c, """SELECT s.symbol, s.name, s.market FROM market_heat_snapshot s
                   JOIN (SELECT market, MAX(snap_time) t FROM market_heat_snapshot GROUP BY market) m ON m.market=s.market AND m.t=s.snap_time""")
    d = {}
    for sym, name, mkt in rows:
        n = (name or "").strip()
        n = re.sub(r"[-－(（].*$", "", n).strip()
        if len(n) >= 3 and not n.isascii():
            d.setdefault(n, (sym, mkt, name))
    return d

def polarity(text):
    p = sum(text.count(w) for w in POS); n = sum(text.count(w) for w in NEG)
    return 0 if p == n else (1 if p > n else -1) * min(1.0, abs(p - n) / 2)

def match_news(c, hours):
    names = name_dict(c)
    if not names: return names, []
    pat = re.compile("|".join(re.escape(n) for n in sorted(names, key=len, reverse=True)))
    news = q(c, "SELECT news_id, title, COALESCE(LEFT(content,400),''), create_time FROM sentiment_news WHERE create_time>=DATE_SUB(UTC_TIMESTAMP(), INTERVAL %s HOUR)", (hours,))
    hits = []
    for nid, title, content, ct in news:
        t = re.sub(r"\s+[-－|]\s*[^-－|]{2,12}$", "", title or "")  # 去掉“ - 东方财富”这类来源后缀
        for n in set(pat.findall(t)) - STOP_NAMES:
            hits.append((names[n], title, polarity((title or "") + content), ct))
    return names, hits

def symsent(c):
    _, hits = match_news(c, 72)
    now = NOW(); acc = {}
    for (sym, mkt, name), title, pol, ct in hits:
        age = max(0.0, (now - ct).total_seconds() / 3600)
        w = math.exp(-age / 24)
        a = acc.setdefault(sym, {"m": mkt, "n": name, "s": 0.0, "w": 0.0, "c": 0, "t": (ct, title)})
        a["s"] += pol * w; a["w"] += w; a["c"] += 1
        if ct > a["t"][0]: a["t"] = (ct, title)
    today = (now + dt.timedelta(hours=8)).date()
    rows = [(s, a["m"], today, a["n"], round(100 * a["s"] / a["w"], 1) if a["w"] else 0, a["c"], a["t"][1][:500], now) for s, a in acc.items()]
    ex(c, "REPLACE INTO algo_symbol_sentiment VALUES (%s,%s,%s,%s,%s,%s,%s,%s)", rows)
    q(c, "DELETE FROM algo_symbol_sentiment WHERE as_of < DATE_SUB(CURDATE(), INTERVAL 90 DAY)")
    return f"symsent symbols={len(rows)} mentions={len(hits)}"

def event(c):
    _, hits = match_news(c, 24 * 8)
    now = NOW(); daily = {}
    for (sym, mkt, name), title, pol, ct in hits:
        day = (ct + dt.timedelta(hours=8)).date()
        d = daily.setdefault(sym, {"m": mkt, "n": name, "days": {}, "t": {}})
        d["days"][day] = d["days"].get(day, 0) + 1; d["t"][day] = title
    today = (now + dt.timedelta(hours=8)).date(); rows = []
    for sym, d in daily.items():
        for day in (today, today - dt.timedelta(days=1)):
            cnt = d["days"].get(day, 0)
            base = sum(d["days"].get(day - dt.timedelta(days=i), 0) for i in range(1, 8)) / 7
            if cnt >= 3 and cnt >= 3 * max(base, 0.5):
                rows.append((sym, day, d["m"], d["n"], cnt, round(base, 2), round(cnt / max(base, 0.5), 1), d["t"][day][:500], now))
    ex(c, "REPLACE INTO algo_news_event VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s)", rows)
    return f"event rows={len(rows)}"

# ---------- 4. 舆情-价格相关性 ----------
def pearson(x, y):
    if len(x) < 5: return None
    mx, my = statistics.mean(x), statistics.mean(y)
    sx = math.sqrt(sum((a - mx) ** 2 for a in x)); sy = math.sqrt(sum((b - my) ** 2 for b in y))
    return None if sx == 0 or sy == 0 else round(sum((a - mx) * (b - my) for a, b in zip(x, y)) / (sx * sy), 3)

def corr(c):
    rows = []
    for mkt, col, tz in (("US", "us_score", -4), ("HK", "hk_score", 8), ("CN", "a_score", 8)):
        sent = q(c, f"SELECT DATE(DATE_ADD(create_time, INTERVAL %s HOUR)) d, AVG({col}) FROM sentiment_analysis WHERE status IN ('0','success','ok') AND {col} IS NOT NULL GROUP BY d", (tz,))
        if not sent:
            sent = q(c, f"SELECT DATE(DATE_ADD(create_time, INTERVAL %s HOUR)) d, AVG({col}) FROM sentiment_analysis WHERE {col} IS NOT NULL GROUP BY d", (tz,))
        s = {str(d): float(v) for d, v in sent}
        b = bench_series(c, mkt); bd = sorted(b)
        for win in (30, 90):
            cutoff = str((NOW() - dt.timedelta(days=win)).date())
            xs, ys, xn, yn = [], [], [], []
            for i, d in enumerate(bd):
                if d < cutoff or d not in s: continue
                xs.append(s[d]); ys.append(b[d])
                if i + 1 < len(bd): xn.append(s[d]); yn.append(b[bd[i + 1]])
            hit = round(100 * sum((a > 0) == (y > 0) for a, y in zip(xn, yn)) / len(xn), 1) if xn else None
            rows.append((mkt, win, len(xs), pearson(xs, ys), pearson(xn, yn), hit, NOW()))
    ex(c, "REPLACE INTO algo_sentiment_price_corr VALUES (%s,%s,%s,%s,%s,%s,%s)", rows)
    return "corr " + "; ".join(f"{r[0]}{r[1]}d n={r[2]} same={r[3]} next={r[4]} hit={r[5]}" for r in rows)

# ---------- 5. 热度异动 ----------
def anomaly(c):
    rows = []
    for mkt, td, t in q(c, "SELECT market, MAX(trade_date), MAX(snap_time) FROM market_heat_snapshot GROUP BY market"):
        snap = q(c, "SELECT symbol,name,change_pct,volume_ratio,turnover FROM market_heat_snapshot WHERE market=%s AND snap_time=%s AND turnover>0", (mkt, t))
        tv = [math.log10(float(r[4])) for r in snap]
        if len(tv) < 30: continue
        mu, sd = statistics.mean(tv), statistics.pstdev(tv) or 1
        for sym, name, chg, vr, turn in snap:
            z = (math.log10(float(turn)) - mu) / sd
            if vr is not None and float(vr) >= 2.5 and z >= 2:
                score = round(float(vr) * 10 + z * 10 + abs(float(chg or 0)), 1)
                rows.append((mkt, td, sym, name, chg, vr, turn, round(z, 2), score, NOW()))
    q(c, "DELETE FROM algo_heat_anomaly WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 60 DAY), '%%Y-%%m-%%d')")
    ex(c, "REPLACE INTO algo_heat_anomaly VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)", rows)
    return f"anomaly rows={len(rows)}"

# ---------- 6. 研究评级变动 ----------
def rating(c):
    vs = q(c, "SELECT id,symbol,version_no,rating,total_score,trigger_type,create_time FROM research_company_rating_version ORDER BY symbol, version_no")
    prev, rows = {}, []
    order = {"建议买入": 4, "买入": 4, "逢低关注": 3, "关注": 3, "持有": 2, "持有观望": 2, "观望": 2, "不建议买入": 1, "回避": 0}
    for vid, sym, vno, r, sc, trig, ct in vs:
        p = prev.get(sym)
        if p and (p[0] != r):
            o, n = order.get(p[0]), order.get(r)
            dirn = "up" if (o is not None and n is not None and n > o) or (o == n and (sc or 0) > (p[1] or 0)) else "down"
            rows.append((vid, sym, vno, p[0], r, p[1], sc, dirn, trig, ct, NOW()))
        prev[sym] = (r, sc)
    ex(c, """INSERT INTO algo_rating_change (id,symbol,version_no,old_rating,new_rating,old_score,new_score,direction,trigger_type,change_time,update_time)
             VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON DUPLICATE KEY UPDATE update_time=VALUES(update_time)""", rows)
    return f"rating changes={len(rows)}"

TASKS = {"backtest": backtest, "symsent": symsent, "corr": corr, "event": event, "anomaly": anomaly, "rating": rating}

def run(names):
    c = conn()
    for n in names:
        t = time.time()
        try: print(time.strftime("%F %T"), n, TASKS[n](c), f"{time.time()-t:.1f}s", flush=True)
        except Exception as e: print(time.strftime("%F %T"), n, "ERROR", repr(e)[:300], flush=True)
    c.close()

if __name__ == "__main__":
    args = [a for a in sys.argv[1:] if not a.startswith("--") and not a.isdigit()]
    names = list(TASKS) if not args or args == ["all"] else args
    if "--loop" in sys.argv:
        every = int(sys.argv[sys.argv.index("--loop") + 1]) if len(sys.argv) > sys.argv.index("--loop") + 1 else 30
        names = [n for n in names if not n.isdigit()]
        while True:
            run(names); time.sleep(every * 60)
    run(names)
