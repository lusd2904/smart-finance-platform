-- FIX 2026-11-22 (Q1): 按日记录历史成分股快照，供因子 QC 按 as_of 时点回溯历史标的池，消除幸存者偏差。
CREATE TABLE IF NOT EXISTS quant_universe_snapshot (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  as_of_date DATE NOT NULL COMMENT '快照日期',
  market VARCHAR(16) NOT NULL COMMENT '市场 US/HK/CN',
  symbol VARCHAR(32) NOT NULL COMMENT '标的代码',
  symbol_name VARCHAR(64) NOT NULL DEFAULT '' COMMENT '名称',
  category VARCHAR(32) NOT NULL DEFAULT '' COMMENT '分类',
  active TINYINT(1) NOT NULL DEFAULT 1 COMMENT '当日是否在目标池内',
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE KEY uk_qus_date_mkt_sym (as_of_date, market, symbol),
  KEY ix_qus_mkt_date (market, as_of_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='量化目标池历史日快照(Q1)';
