-- Phase P8: Agentic Research 三市场结构化财报表与多角色辩论支持（幂等增量迁移）

CREATE TABLE IF NOT EXISTS research_company_financials (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  symbol VARCHAR(32) NOT NULL,
  market VARCHAR(16) NOT NULL DEFAULT 'US',
  period_end DATE NOT NULL,
  period_type VARCHAR(16) NOT NULL DEFAULT 'quarterly' COMMENT 'quarterly/annual',
  fiscal_year INT NOT NULL DEFAULT 0,
  fiscal_period VARCHAR(16) NOT NULL DEFAULT '' COMMENT 'Q1/Q2/Q3/FY/H1',
  revenue DOUBLE NULL COMMENT '营业收入',
  revenue_yoy DOUBLE NULL COMMENT '营收同比%',
  net_income DOUBLE NULL COMMENT '净利润',
  net_income_yoy DOUBLE NULL COMMENT '净利同比%',
  operating_income DOUBLE NULL COMMENT '营业利润',
  gross_margin DOUBLE NULL COMMENT '毛利率%',
  operating_margin DOUBLE NULL COMMENT '营业利润率%',
  operating_cash_flow DOUBLE NULL COMMENT '经营现金流OCF',
  free_cash_flow DOUBLE NULL COMMENT '自由现金流FCF',
  total_assets DOUBLE NULL COMMENT '总资产',
  total_liabilities DOUBLE NULL COMMENT '总负债',
  total_equity DOUBLE NULL COMMENT '股东权益',
  eps_actual DOUBLE NULL COMMENT '实际EPS',
  eps_estimate DOUBLE NULL COMMENT '一致预期EPS',
  eps_surprise_pct DOUBLE NULL COMMENT 'EPS预期差%',
  source VARCHAR(32) NOT NULL DEFAULT 'sec_xbrl' COMMENT 'sec_xbrl/hkex/cninfo',
  filing_url VARCHAR(512) NOT NULL DEFAULT '',
  raw_json MEDIUMTEXT NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  UNIQUE KEY uk_rcf_sym_mkt_period (symbol, market, period_end, period_type),
  KEY ix_rcf_sym_mkt (symbol, market, period_end)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='三市场上市公司结构化财务三表与EPS预期差';

SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'research_company_rating');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'research_company_rating' AND column_name = 'market');
SET @sql := IF(@has_tbl > 0 AND @has_col = 0,
  'ALTER TABLE research_company_rating ADD COLUMN market VARCHAR(16) NOT NULL DEFAULT ''US'' COMMENT ''市场(US/HK/CN)''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'research_company_rating_version');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'research_company_rating_version' AND column_name = 'market');
SET @sql := IF(@has_tbl > 0 AND @has_col = 0,
  'ALTER TABLE research_company_rating_version ADD COLUMN market VARCHAR(16) NOT NULL DEFAULT ''US'' COMMENT ''市场(US/HK/CN)''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'research_company_rating_version' AND column_name = 'debate_json');
SET @sql := IF(@has_tbl > 0 AND @has_col = 0,
  'ALTER TABLE research_company_rating_version ADD COLUMN debate_json LONGTEXT NULL COMMENT ''Bull/Bear/Risk多角色辩论JSON''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'research_reanalysis_task');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'research_reanalysis_task' AND column_name = 'market');
SET @sql := IF(@has_tbl > 0 AND @has_col = 0,
  'ALTER TABLE research_reanalysis_task ADD COLUMN market VARCHAR(16) NOT NULL DEFAULT ''US'' COMMENT ''市场(US/HK/CN)''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
