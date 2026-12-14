-- 财报实际申报日期：兼容未创建财报表和已添加列的环境。
SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'research_company_financials');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'research_company_financials' AND column_name = 'filed_date');
SET @sql := IF(@has_tbl > 0 AND @has_col = 0,
  'ALTER TABLE research_company_financials ADD COLUMN filed_date DATE NULL COMMENT ''财报实际申报/披露日期(YYYY-MM-DD)'' AFTER period_type',
  'SELECT 1');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
