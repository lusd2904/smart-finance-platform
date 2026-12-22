"""Phase 4 regression tests for the standalone algorithm helpers."""
import datetime as dt
import sys
import unittest
from unittest import mock
import math
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import algo  # noqa: E402


class Phase4Tests(unittest.TestCase):
    def test_source_tiers(self):
        self.assertEqual(algo.source_weight("sec_edgar"), 1.0)
        self.assertEqual(algo.source_weight("longbridge"), 0.80)
        self.assertEqual(algo.source_weight("eastmoney"), 0.65)
        self.assertEqual(algo.source_weight("x_monitor"), 0.35)

    def test_progress_projection_and_robust_mad(self):
        morning = dt.datetime(2026, 12, 21, 2, 0, tzinfo=dt.timezone.utc)
        close = dt.datetime(2026, 12, 21, 7, 0, tzinfo=dt.timezone.utc)
        self.assertLess(algo.intraday_progress("CN", morning), algo.intraday_progress("CN", close))
        self.assertEqual(algo.intraday_progress("CN", close), 1.0)
        self.assertAlmostEqual(algo.robust_mad_z(4.0, [1.0, 1.0, 1.0]), 60.0)

    def test_polarity_uses_bayesian_denominator_and_mitigator_is_not_negation(self):
        self.assertAlmostEqual(algo.polarity("shares surge"), 1 / 2.5)
        self.assertGreater(algo.polarity("亏损收窄"), 0.0)

    def test_market_cost_reference_scales(self):
        liquid = [("2026-12-18", 1, 1, 1, 1, 1, None, 1e7)]
        self.assertGreater(algo._backtest_cost_pct(liquid, "2026-12-21", "HK"),
                           algo._backtest_cost_pct(liquid, "2026-12-21", "US"))

    def test_overdispersed_burst_and_direction(self):
        self.assertGreater(algo.poisson_burst(12, 1), algo.poisson_burst(5, 1))
        self.assertEqual(algo.classify_event_burst(10, 1, .8)["direction"], "利好爆发")
        self.assertEqual(algo.classify_event_burst(10, 1, -.8)["direction"], "黑天鹅")
        self.assertEqual(algo.classify_event_burst(10, 1, 0, .7)["direction"], "多空激辩")

    def test_anomaly_features_and_legacy_schema_fallback(self):
        bars=[]
        for i in range(25):
            close=10+i*.05
            bars.append((f"2026-11-{i+1:02d}",close+.2,close-.2,close,1000,10000))
        feat=algo.anomaly_features(bars,3,True)
        self.assertAlmostEqual(feat["clv"],0)
        self.assertGreater(feat["atr_ratio"],0)
        self.assertEqual(feat["news_resonance"],1)
        self.assertIn(feat["anomaly_type"],{"breakout_up","stalling_distribution"})
        c=type("C",(),{})()
        with unittest.mock.patch.object(algo,"table_columns",return_value=set()):
            self.assertEqual(algo.event_cal(c),"event_cal skipped: legacy schema")

    def test_lead_lag_and_granger_helpers_fail_closed_on_small_samples(self):
        self.assertIsNone(algo.granger_ar2([1,2,3],[1,2,3]))
        sentiment={str(i):float(i%5) for i in range(30)}
        returns={str(i):float(i%5) for i in range(30)}
        spectrum, asym=algo.lead_lag_spectrum(sentiment,returns,min_n=20)
        self.assertEqual(set(spectrum),set(range(-3,6)))
        self.assertGreaterEqual(asym,-1)
        self.assertLessEqual(asym,1)
        self.assertEqual(algo.align_market_date("2026-12-18","US","CN"),"2026-12-21")
        self.assertEqual(algo.align_market_date("2026-12-21","CN","US"),"2026-12-21")

    def test_sentence_local_attribution_and_simhash(self):
        text="AAA 涨停。BBB 暴跌"
        spans=[(0,3),(7,10)]
        self.assertGreater(algo.polarity(algo.extract_entity_context(text,[spans[0]])),0)
        self.assertLess(algo.polarity(algo.extract_entity_context(text,[spans[1]])),0)
        self.assertLessEqual(algo.hamming64(algo.char3gram_simhash("公司宣布营收增长显著"),algo.char3gram_simhash("公司宣布营收增长显著")),3)
        self.assertGreater(algo.hamming64(algo.char3gram_simhash("公司宣布营收增长显著"),algo.char3gram_simhash("天气预报说明天可能下雨")),3)


    def test_sliding_boundaries_dedup_and_timezone(self):
        now = dt.datetime(2026, 12, 21, 12)
        records = [(now-dt.timedelta(hours=h), str(h), .8, str(h))
                   for h in (0, 12, 24, 24.0001, 360.01, -1)]
        records += [(now, 'duplicate', -.8, '0')]
        stats = algo._sliding_event_stats(records, now, 'US')
        self.assertEqual(stats['count'], 3)
        self.assertEqual(stats['direction'], '利好爆发')
        aware = [(t.replace(tzinfo=dt.timezone.utc).astimezone(
                  dt.timezone(dt.timedelta(hours=8))), *r)
                 for t, *r in records]
        self.assertEqual(stats, algo._sliding_event_stats(aware, now, 'US'))
        self.assertGreater(stats['baseline'], 0)

    def test_sliding_weekday_weekend_baselines_include_zero_windows(self):
        for now in (dt.datetime(2026, 12, 21, 12), dt.datetime(2026, 12, 20, 12)):
            records = []
            expected = []
            for i in range(14):
                end = now-dt.timedelta(days=i+1)
                count = 2 if end.weekday() >= 5 else 8
                if (end.weekday() >= 5) == (now.weekday() >= 5):
                    expected.append(count)
                records.extend((end-dt.timedelta(hours=1, seconds=j), '', 0, (i,j))
                               for j in range(count))
            stats = algo._sliding_event_stats(records, now, 'CN')
            self.assertEqual(stats['baseline_counts'], expected)
            self.assertAlmostEqual(stats['baseline'],
                (sum(expected)+2*(4*2+10*8)/14+.5)/(len(expected)+2))
        # UTC Sunday is already Monday in China; US remains on the weekend.
        now = dt.datetime(2026, 12, 20, 23)
        self.assertEqual(len(algo._sliding_event_stats([], now, 'CN')['baseline_counts']), 10)
        self.assertEqual(len(algo._sliding_event_stats([], now, 'US')['baseline_counts']), 4)

    def test_event_persists_sliding_counts_and_disagreement(self):
        now = dt.datetime(2026, 12, 21, 1)
        hits = [(('AAA', 'US', 'A'), str(i), pol,
                 now-dt.timedelta(hours=i*7), 1, i)
                for i, pol in enumerate((1, -1, 1, -1))]
        for extended in (False, True):
            cols = {'burst_z','direction','disagreement'} if extended else set()
            with mock.patch.object(algo, 'NOW', return_value=now), \
                 mock.patch.object(algo, 'match_news', return_value=(None,hits)) as news, \
                 mock.patch.object(algo, '_canonicalize_directory_keys', return_value={('US','AAA')}), \
                 mock.patch.object(algo, 'table_columns', return_value=cols), \
                 mock.patch.object(algo, 'ex') as save:
                self.assertEqual(algo.event(None), 'event rows=1')
            news.assert_called_once_with(None, 240, history_hours=120)
            row = save.call_args.args[2][0]
            self.assertEqual(row[1], dt.date(2026,12,20))  # US local date
            self.assertEqual(row[4], 4)
            self.assertEqual(len(row), 12 if extended else 9)
            if extended:
                self.assertEqual(row[10:], ('多空激辩', 1.0))

    @staticmethod
    def _return_fixture(corr=.8):
        # Orthogonal periodic components, exactly sixty observations.
        market = {str(i).zfill(2): math.sin(2*math.pi*i/60)*.01 for i in range(60)}
        x = {d: math.cos(2*math.pi*i/60)*.01 for i,d in enumerate(market)}
        y = {d: math.cos(4*math.pi*i/60)*.01 for i,d in enumerate(market)}
        left = {d: 2*market[d]+x[d] for d in market}
        right = {d: 3*market[d]+corr*x[d]+math.sqrt(1-corr*corr)*y[d] for d in market}
        return left, right, market

    def test_residual_corr_removes_market_beta_and_enforces_sample_size(self):
        for corr in (.8, .45, .449, 0, -.8):
            left,right,market = self._return_fixture(corr)
            self.assertAlmostEqual(algo._residual_return_corr(left,right,market), corr)
        self.assertIsNone(algo._residual_return_corr(left,right,dict(list(market.items())[:19])))
        self.assertIsNone(algo._residual_return_corr(market,market,market))
        self.assertIsNone(algo._residual_return_corr(left,right,{}))
        self.assertIsNone(algo._residual_return_corr(left,right,{d:0 for d in market}))

    def _peer_context(self, corr):
        left,right,market = self._return_fixture(corr)
        returns = {('US','AAA'): left, ('US','BBB'):right, ('US','SPY'):market}
        def columns(c, table):
            return {'market','symbol','trade_date','market_cap'}
        def query(c, sql, *args):
            if 'market_symbol_industry' in sql:
                return [('AAA','US','Tech'),('BBB','US','Tech'),('CCC','US','Other')]
            return [('AAA','US',100),('BBB','US',50),('CCC','US',200)]
        return columns,query,returns

    def test_peer_threshold_leader_and_novel_absa_gates(self):
        info = {'absa_score':40, 'latest_absa_score':40, 'avg_novelty':.6,
                'latest_novelty':.6, 'latest_done':True, 'done_count':1, 'recent_event':True}
        for corr, expected in ((.8,True),(.45,True),(.449,False),(0,False),(-.8,False)):
            columns,query,returns = self._peer_context(corr)
            with mock.patch.object(algo,'table_columns',side_effect=columns), \
                 mock.patch.object(algo,'q',side_effect=query), \
                 mock.patch.object(algo,'_load_symbol_returns',return_value=returns):
                edges = algo._peer_resonance_edges(None,{('US','AAA'):info})
            self.assertEqual(bool(edges),expected)
            if expected:
                self.assertEqual(edges[0][:2], (('US','AAA'),('US','BBB')))
                self.assertAlmostEqual(edges[0][2], .25*corr)
        columns,query,returns = self._peer_context(.8)
        with mock.patch.object(algo,'table_columns',side_effect=columns), \
             mock.patch.object(algo,'q',side_effect=query), \
             mock.patch.object(algo,'_load_symbol_returns',return_value=returns):
            for field,value in (('latest_absa_score',39.99),('latest_novelty',.599),
                                ('latest_done',False),('recent_event',False)):
                self.assertEqual(algo._peer_resonance_edges(None,
                                 {('US','AAA'):dict(info,**{field:value})}),[])
            self.assertEqual(algo._peer_resonance_edges(None,{('US','BBB'):info}),[])
        with mock.patch.object(algo,'table_columns',return_value=set()):
            self.assertEqual(algo._peer_resonance_edges(None,{('US','AAA'):info}),[])

    def test_peer_propagation_no_resonance_no_echo_or_double_count(self):
        src, dst, third = ('US','AAA'),('US','BBB'),('US','CCC')
        info = {'absa_score':80, 'latest_absa_score':80, 'latest_novelty':.8,
                'latest_done':True, 'done_count':1, 'recent_event':True}
        with mock.patch.object(algo,'table_columns',return_value=set()), \
             mock.patch.object(algo,'_peer_resonance_edges',return_value=[]):
            self.assertEqual(algo._propagate_entity_graph(None,{src:info}),{})
        dynamic = [(src,dst,.2),(src,dst,.2),(src,src,.2)]
        with mock.patch.object(algo,'table_columns',return_value=set()), \
             mock.patch.object(algo,'_peer_resonance_edges',return_value=dynamic):
            self.assertEqual(algo._propagate_entity_graph(None,{src:info}),
                             {dst:{'market':'US','val':16}})
            self.assertEqual(algo._propagate_entity_graph(None,{src:info,dst:info}),{})
        edges = [('AAA','US','BBB','US',.3,'peer'),('BBB','US','CCC','US',.3,'peer')]
        with mock.patch.object(algo,'table_columns',return_value={'weight'}), \
             mock.patch.object(algo,'q',return_value=edges), \
             mock.patch.object(algo,'_peer_resonance_edges',return_value=[]):
            baseline = algo._propagate_entity_graph(None,{src:info})
        with mock.patch.object(algo,'table_columns',return_value={'weight'}), \
             mock.patch.object(algo,'q',return_value=edges), \
             mock.patch.object(algo,'_peer_resonance_edges',return_value=dynamic+[(src,third,.2)]):
            self.assertEqual(algo._propagate_entity_graph(None,{src:info}),baseline)


if __name__ == "__main__":
    unittest.main()
