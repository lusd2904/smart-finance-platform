from __future__ import annotations

import json
import re
import subprocess
import sys
import tempfile
import unittest
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SQL = ROOT / 'sql/fix-20261222-phase5-signals-microstructure-smartmoney.sql'
DATASET = ROOT / 'docs/optimization/sentiment_eval_sample.jsonl'
BENCHMARK = ROOT / 'scripts/sentiment_eval_benchmark.py'
EVENTS = {'earnings_beat', 'earnings_miss', 'guidance_up', 'guidance_down', 'regulatory_probe', 'litigation', 'delisting_risk', 'shareholder_reduce', 'buyback', 'ma', 'policy', 'supply_chain', 'rumor', 'general'}

class Phase5ContractTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.sql = SQL.read_text(encoding='utf-8')
        cls.rows = [json.loads(line) for line in DATASET.read_text(encoding='utf-8').splitlines() if line.strip()]

    def test_sql_contract(self):
        sql = self.sql
        self.assertNotIn('DELIMITER', sql.upper())
        self.assertNotIn('<CHANGE_ME', sql)
        self.assertIn('information_schema', sql.lower())
        self.assertIn('PREPARE stmt FROM @sql', sql)
        for name, kind in [('burst_z', 'DOUBLE NULL'), ('direction', 'VARCHAR(32) NULL'), ('disagreement', 'DOUBLE NULL')]:
            self.assertRegex(sql, rf'ADD COLUMN {name} {re.escape(kind)}')
        tables = ('market_smart_money_daily', 'market_microstructure_daily', 'market_macro_event', 'market_stock_pick_falsification', 'research_filing_diff')
        for table in tables:
            match = re.search(rf'CREATE TABLE IF NOT EXISTS {table} \(.*?\) ENGINE=InnoDB', sql, re.S)
            self.assertIsNotNone(match, table)
            self.assertIn('id BIGINT NOT NULL AUTO_INCREMENT', match.group())
            self.assertIn('PRIMARY KEY (id)', match.group())
        required = ['insider_buy_count_30d INT NOT NULL DEFAULT 0', 'insider_buy_usd_30d DOUBLE NULL', 'insider_sell_count_30d INT NOT NULL DEFAULT 0', 'southbound_hold_pct DOUBLE NULL', 'southbound_chg_5d DOUBLE NULL', 'southbound_chg_20d DOUBLE NULL', 'short_sell_ratio DOUBLE NULL', 'lhb_inst_net_buy DOUBLE NULL', 'margin_balance_chg_5d DOUBLE NULL', 'smart_money_score DOUBLE NULL', 'detail_json LONGTEXT NULL', 'uk_msmd_mkt_sym_date', 'ix_msmd_mkt_date_score', 'open30_ret DOUBLE NULL', 'close30_ret DOUBLE NULL', 'open_close_div DOUBLE NULL', 'vwap_dev_pct DOUBLE NULL', 'vwap_support_ratio DOUBLE NULL', 'realized_jump_vol DOUBLE NULL', 'vol_concentration_hhi DOUBLE NULL', 'micro_score DOUBLE NULL', 'bar_count INT NOT NULL DEFAULT 0', 'uk_mmd_mkt_sym_date', 'ix_mmd_mkt_date_score', 'event_key VARCHAR(64) NOT NULL', 'event_time_utc DATETIME NULL', 'event_type VARCHAR(32) NOT NULL', 'title VARCHAR(160) NOT NULL', "impact_level VARCHAR(16) NOT NULL DEFAULT 'medium'", 'expected_val VARCHAR(64) NULL', 'actual_val VARCHAR(64) NULL', 'source VARCHAR(32) NULL', 'uk_mme_key', 'ix_mme_mkt_date', 'pick_id BIGINT NOT NULL', 'item_id BIGINT NULL', 'pick_date DATE NOT NULL', 'check_date DATE NOT NULL', 'trigger_metric VARCHAR(64) NOT NULL', 'trigger_op VARCHAR(16) NOT NULL', 'trigger_threshold DOUBLE NULL', 'actual_value DOUBLE NULL', 'triggered TINYINT(1) NOT NULL DEFAULT 0', "status VARCHAR(24) NOT NULL DEFAULT 'watching'", 'reason VARCHAR(255) NULL', 'alerted TINYINT(1) NOT NULL DEFAULT 0', 'uk_mspf_pick_sym_metric', 'ix_mspf_trig_alert', 'period_end DATE NOT NULL', 'prev_period_end DATE NULL', 'form_type VARCHAR(24) NULL', 'filed_date DATE NULL', 'cosine_similarity DOUBLE NULL', 'text_change_score DOUBLE NULL', 'risk_tone_delta DOUBLE NULL', 'summary VARCHAR(255) NULL', 'uk_rfd_mkt_sym_period', 'ix_rfd_mkt_filed']
        for value in required:
            self.assertIn(value, sql)
        for target in ('sector_backfill', 'microstructure_compute', 'smart_money_sync', 'macro_calendar_sync', 'falsification_watch'):
            self.assertIn(f"invoke_target=''{target}''", sql)
        self.assertEqual(sql.count('Phase 5 job seed; paused by default'), 5)
        self.assertEqual(sql.count("''3'',''1'',''1''"), 5)
        self.assertEqual(sql.count('NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target='), 5)

    def test_dataset_contract(self):
        self.assertGreaterEqual(len(self.rows), 160)
        counts = Counter(row['market'] for row in self.rows)
        self.assertEqual(set(counts), {'US', 'HK', 'CN'})
        self.assertLessEqual(max(counts.values()) - min(counts.values()), 5)
        self.assertTrue(EVENTS.issubset({row['gold_event_type'] for row in self.rows}))
        fields = {'id', 'market', 'pub_time', 'reprint_group', 'source', 'title', 'content', 'gold_entities', 'gold_event_type', 'gold_sentiment', 'gold_surprise', 'gold_novelty', 'gold_horizon_hours', 'gold_high_risk', 'annotators', 'adjudicated'}
        self.assertEqual(len({row['id'] for row in self.rows}), len(self.rows))
        for row in self.rows:
            self.assertEqual(set(row), fields)
            self.assertIn(row['gold_event_type'], EVENTS)
            self.assertIn(row['gold_sentiment'], {'positive', 'negative', 'neutral'})
            self.assertTrue(row['gold_entities'])
            self.assertTrue(row['adjudicated'])
            for entity in row['gold_entities']:
                self.assertEqual(entity['market'], row['market'])
                self.assertIn(entity['role'], {'direct', 'incidental'})
        self.assertTrue(any(e['role'] == 'incidental' for row in self.rows for e in row['gold_entities']))
        self.assertTrue(any(row['gold_event_type'] == 'rumor' and '澄清' in row['content'] for row in self.rows))
        self.assertTrue(any(row['gold_high_risk'] and row['gold_event_type'] == 'regulatory_probe' and '处罚' in row['content'] and '传闻' in row['content'] for row in self.rows))

    def test_benchmark_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            pred = Path(tmp) / 'predictions.jsonl'
            pred.write_text('', encoding='utf-8')
            result = subprocess.run([sys.executable, str(BENCHMARK), str(DATASET), str(pred), '--json-out', str(Path(tmp) / 'report.json'), '--markdown-out', str(Path(tmp) / 'report.md')], cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            report = json.loads((Path(tmp) / 'report.json').read_text(encoding='utf-8'))
            self.assertEqual(sum(report['split_counts'].values()), len(self.rows))
            self.assertGreaterEqual(report['split_counts']['test'], 20)
            self.assertEqual(set(report['markets']), {'US', 'HK', 'CN', 'ALL'})

if __name__ == '__main__':
    unittest.main()
