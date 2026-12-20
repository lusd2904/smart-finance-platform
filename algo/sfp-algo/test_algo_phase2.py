#!/usr/bin/env python3
"""WP-10 tests for dynamic ABSA blending, calibration, and graph mining."""
import datetime as dt
import sys
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import algo


class Cursor:
    def __init__(self, conn): self.conn, self.rows = conn, []
    def __enter__(self): return self
    def __exit__(self, *args): return False
    def execute(self, sql, args=None):
        self.conn.sql.append((sql, args, False))
        self.rows = self.conn.route(sql, args, False) or []
        return len(self.rows)
    def executemany(self, sql, rows):
        rows = list(rows)
        self.conn.sql.append((sql, rows, True))
        self.conn.route(sql, rows, True)
        return len(rows)
    def fetchall(self): return self.rows


class Conn:
    def __init__(self, route): self.route, self.sql = route, []
    def cursor(self): return Cursor(self)


def columns(table, values):
    return [(c,) for c in values]


class TestPhase2(unittest.TestCase):
    def test_calibration_parameters_only_take_latest_calibrated_row(self):
        def route(sql, args, many):
            if sql.startswith('SHOW COLUMNS FROM `sentiment_event_calibration`'):
                return columns('sentiment_event_calibration', ('market','event_type','as_of','calibrated','recommended_weight','recommended_half_life_hours'))
            if 'FROM sentiment_event_calibration' in sql:
                return [('US','earnings',0.6,48,'2026-12-02'), ('US','earnings',0.2,12,'2026-12-01')]
            return []
        got = algo._load_calibrated_event_params(Conn(route))
        self.assertEqual(got[('US','earnings')], (0.6,48.0))

    def test_calibrated_half_life_and_weight_are_used_and_manual_zero_blocks(self):
        now = dt.datetime(2026,12,17)
        cols = ('symbol','market','role','event_type','sentiment','surprise','novelty','horizon_hours','summary','event_time')
        event = ('AAA','US','direct','earnings',0.8,0.0,1.0,6.0,'headline',now-dt.timedelta(hours=24))
        def route(sql,args,many):
            if 'SHOW COLUMNS FROM `sentiment_entity_impact`' in sql: return columns('',cols)
            if 'SHOW COLUMNS FROM `sentiment_event_cluster`' in sql: return []
            if 'SHOW COLUMNS FROM `sentiment_event_calibration`' in sql:
                return columns('',('market','event_type','as_of','calibrated','recommended_weight','recommended_half_life_hours'))
            if 'FROM sentiment_entity_impact' in sql: return [event]
            if 'FROM sentiment_event_calibration' in sql: return [('US','earnings',0.9,48,'2026-12-16')]
            return []
        got = algo._load_absa_impacts(Conn(route),now,event_weights={'markets':{}})
        self.assertIn(('US','AAA'),got)  # 24h event survives calibrated 48h half-life; raw 6h would expire
        expected_weight = (0.5 ** (24/48)) * 0.9
        self.assertAlmostEqual(got[('US','AAA')]['absa_score'], round(100*0.8*expected_weight/(expected_weight+0.35),1))
        blocked = algo._load_absa_impacts(Conn(route),now,event_weights={'markets':{'US':{'event_types':{'earnings':0}}}})
        self.assertEqual(blocked,{})

    def test_absa_done_and_high_risk_features_and_fallback_mix(self):
        now = dt.datetime(2026, 12, 17)
        matcher = algo.EntityMatcher(ticker_map={'AAA': ('AAA','US','AAA')}, code_map={})
        row = ('AAA','US','direct','earnings',0.8,1.2,0.9,24,'title',now,'done',0,1)
        def route(sql,args,many):
            if 'SHOW COLUMNS FROM `sentiment_entity_impact`' in sql:
                return columns('', ('symbol','market','role','event_type','sentiment','surprise','novelty','horizon_hours','summary','event_time','cluster_id','revoked','high_risk'))
            if 'SHOW COLUMNS FROM `sentiment_event_cluster`' in sql: return columns('', ('cluster_id','absa_status'))
            if 'SHOW COLUMNS FROM `sentiment_event_calibration`' in sql: return []
            if 'FROM sentiment_entity_impact' in sql: return [row]
            return []
        impact = algo._load_absa_impacts(Conn(route), now, matcher, {'default':1})[('US','AAA')]
        self.assertEqual(impact['done_count'], 1)
        self.assertEqual(impact['high_risk_count'], 0)
        self.assertAlmostEqual(impact['avg_surprise'], 1.2)

        # Exercise the blending branch while keeping the output table at legacy width.
        def run_blend(info, extended=False):
            c = Conn(lambda sql,args,many: [] if sql.startswith('DELETE FROM') else [])
            old_cols = {'symbol','market','as_of','name','score','news_count','last_title','update_time'}
            ext_cols = {'ts_zscore','cs_rank','divergence','absa_score','event_count','dominant_event','propagated_score'}
            feature_cols = {'absa_surprise','absa_novelty','absa_done_count','high_risk_count'}
            with mock.patch.object(algo, 'match_news', return_value=(None, [])) as matches, \
                 mock.patch.object(algo, 'NOW', return_value=now), \
                 mock.patch.object(algo, '_canonicalize_directory_keys', return_value={('US','AAA')}), \
                 mock.patch.object(algo, '_load_absa_impacts', return_value={('US','AAA'): info}), \
                 mock.patch.object(algo, '_propagate_entity_graph', return_value={}), \
                 mock.patch.object(algo, 'table_columns', side_effect=lambda _c,t: {'algo_symbol_sentiment': old_cols | (ext_cols | (feature_cols if extended else set()) if extended else set())}.get(t,set())), \
                 mock.patch.object(algo, 'ex') as write:
                # Add one dictionary score through a matching news hit.
                hit = ((('AAA','US','AAA'),'headline',1.0,now,1.0,'k'),)
                matches.return_value = (None, hit)
                algo.symsent(c)
                return write.call_args.args[1], write.call_args.args[2][0]
        base = {'absa_score':80.0,'event_count':1,'done_count':1,'avg_surprise':1.2,'avg_novelty':0.8,'high_risk_count':0,'dominant_event':'earnings','latest_title':'title'}
        _, row = run_blend(base)
        strong = row[4]
        expected = .95*80 + .05*(100/(1+algo.BAYES_PRIOR_K))
        self.assertAlmostEqual(strong, expected, places=1)
        fallback = dict(base, done_count=0, avg_surprise=0.0)
        _, fallback_row = run_blend(fallback)
        fallback_score = fallback_row[4]
        lexical = 100/(1+algo.BAYES_PRIOR_K)
        self.assertAlmostEqual(fallback_score, .7*80+.3*lexical, places=1)
        ordinary = dict(base, avg_surprise=0.0)
        _, ordinary_row = run_blend(ordinary)
        self.assertAlmostEqual(ordinary_row[4], .88*80+.12*lexical, places=1)
        risky = dict(base, high_risk_count=1)
        _, risky_row = run_blend(risky)
        self.assertEqual(risky_row[4],80.0)

    def test_candidate_mining_and_approved_sync(self):
        def route(sql,args,many):
            if 'SHOW COLUMNS FROM `sentiment_entity_impact`' in sql:
                return columns('', ('cluster_id','symbol','market','role','event_time','revoked'))
            if 'SHOW COLUMNS FROM `symbol_entity_graph_candidate`' in sql:
                return columns('', ('src_market','src_symbol','dst_market','dst_symbol','relation_type','cooccurrence_count','return_corr','suggested_weight','evidence_json','status'))
            if 'SHOW COLUMNS FROM `market_price_history_daily`' in sql:
                return columns('', ('symbol','market','trade_date','close_price'))
            if 'FROM sentiment_entity_impact' in sql:
                return [(1,'US','AAA','direct'),(1,'US','BBB','upstream'),(2,'US','AAA','direct'),(2,'US','BBB','upstream'),
                        (1,'US','AAA','direct'),(1,'US','CCC','competitor'),(2,'US','AAA','direct'),(2,'US','CCC','competitor')]
            if 'FROM market_price_history_daily' in sql:
                return [('2026-12-01',10),('2026-12-02',11),('2026-12-03',12),('2026-12-04',13)] if args[0]=='AAA' else [('2026-12-01',20),('2026-12-02',22),('2026-12-03',24),('2026-12-04',26)]
            return []
        c = Conn(route)
        self.assertEqual(algo.mine_entity_graph_candidates(c), 2)
        insert = [x for x in c.sql if x[2]][0]
        self.assertIn("IF(status='pending'", insert[0])
        self.assertEqual({r[4] for r in insert[1]}, {'supply_chain','competitor'})
        self.assertTrue(all(r[6] is not None for r in insert[1]))

        def sync_route(sql,args,many):
            if 'SHOW COLUMNS FROM `symbol_entity_graph_candidate`' in sql:
                return columns('', ('src_market','src_symbol','dst_market','dst_symbol','relation_type','status','suggested_weight'))
            if 'SHOW COLUMNS FROM `symbol_entity_graph`' in sql:
                return columns('', ('src_symbol','src_market','dst_symbol','dst_market','relation_type','weight','source','note','enabled'))
            if 'FROM symbol_entity_graph_candidate' in sql:
                return [('AAA','US','BBB','US','supply_chain',0.3)]
            return []
        sync = Conn(sync_route)
        self.assertEqual(algo.sync_approved_graph_candidates(sync), 1)
        write = [x for x in sync.sql if x[2]][0]
        self.assertIn('mined_approved', write[0])
        self.assertEqual(write[1][0], ('AAA','US','BBB','US','supply_chain',0.3))

    def test_extended_columns_are_written_when_present_and_legacy_width_falls_back(self):
        info = {'absa_score':31.0,'event_count':2,'done_count':1,'avg_surprise':1.4,'avg_novelty':0.75,'high_risk_count':1,'dominant_event':'earnings','latest_title':'headline'}
        sql, row = self._run_output(info, True)
        self.assertIn('absa_surprise,absa_novelty,absa_done_count,high_risk_count', sql)
        self.assertEqual(row[-4:], (1.4,0.75,1,1))
        sql_legacy, legacy_row = self._run_output(info, False)
        self.assertNotIn('absa_surprise', sql_legacy)
        self.assertEqual(len(legacy_row), 8)

    def _run_output(self, info, extended):
        now = dt.datetime(2026,12,17)
        c = Conn(lambda sql,args,many: [])
        old_cols = {'symbol','market','as_of','name','score','news_count','last_title','update_time'}
        base_ext = {'ts_zscore','cs_rank','divergence','absa_score','event_count','dominant_event','propagated_score'}
        feat = {'absa_surprise','absa_novelty','absa_done_count','high_risk_count'}
        cols = old_cols | (base_ext | feat if extended else set())
        hit = ((('AAA','US','AAA'),'headline',1.0,now,1.0,'k'),)
        with mock.patch.object(algo, 'match_news', return_value=(None,hit)), \
             mock.patch.object(algo, 'NOW', return_value=now), \
             mock.patch.object(algo, '_canonicalize_directory_keys', return_value={('US','AAA')}), \
             mock.patch.object(algo, '_load_absa_impacts', return_value={('US','AAA'):info}), \
             mock.patch.object(algo, '_propagate_entity_graph', return_value={}), \
             mock.patch.object(algo, 'table_columns', side_effect=lambda _c,t: cols if t == 'algo_symbol_sentiment' else set()):
            algo.symsent(c)
        write = [call for call in c.sql if call[2]]
        # REPLACE is captured by patched executemany in the specialized output collector below.
        return write[0][0], write[0][1][0]


if __name__ == '__main__':
    unittest.main()
