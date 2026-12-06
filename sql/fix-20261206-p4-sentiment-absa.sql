-- Phase P4: 语义事件聚类、簇级 ABSA 实体影响、轻量产业链传导图谱与扩展个股舆情指标（幂等增量迁移）

CREATE TABLE IF NOT EXISTS sentiment_event_cluster (
  cluster_id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  fingerprint VARCHAR(64) NOT NULL,
  rep_news_id BIGINT NOT NULL,
  rep_source VARCHAR(64) NOT NULL DEFAULT '',
  rep_title VARCHAR(512) NOT NULL,
  rep_url VARCHAR(1024) NULL,
  embedding_json MEDIUMTEXT NULL,
  event_type VARCHAR(32) NOT NULL DEFAULT 'general',
  novelty DOUBLE NOT NULL DEFAULT 1.0,
  surprise DOUBLE NOT NULL DEFAULT 0.0,
  sentiment DOUBLE NOT NULL DEFAULT 0.0,
  horizon_hours DOUBLE NOT NULL DEFAULT 24.0,
  first_seen_at DATETIME NOT NULL,
  last_seen_at DATETIME NOT NULL,
  news_count INT NOT NULL DEFAULT 1,
  source_count INT NOT NULL DEFAULT 1,
  sources_json VARCHAR(1000) NULL,
  cascade_velocity DOUBLE NOT NULL DEFAULT 0.0,
  absa_status VARCHAR(16) NOT NULL DEFAULT 'pending',
  absa_model VARCHAR(128) NULL,
  raw_absa_json MEDIUMTEXT NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  KEY ix_sec_last_seen (last_seen_at),
  KEY ix_sec_event_type (event_type, last_seen_at),
  KEY ix_sec_rep_news (rep_news_id),
  KEY ix_sec_fp (fingerprint)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='48h 语义事件聚类与簇级 ABSA 结果表';

CREATE TABLE IF NOT EXISTS sentiment_cluster_news (
  news_id BIGINT NOT NULL PRIMARY KEY,
  cluster_id BIGINT NOT NULL,
  similarity DOUBLE NOT NULL DEFAULT 1.0,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  KEY ix_scn_cluster (cluster_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='资讯-事件簇映射关系表';

CREATE TABLE IF NOT EXISTS sentiment_entity_impact (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  cluster_id BIGINT NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  market VARCHAR(10) NOT NULL DEFAULT '',
  role VARCHAR(24) NOT NULL DEFAULT 'direct',
  event_type VARCHAR(32) NOT NULL DEFAULT 'general',
  sentiment DOUBLE NOT NULL DEFAULT 0.0,
  surprise DOUBLE NOT NULL DEFAULT 0.0,
  novelty DOUBLE NOT NULL DEFAULT 1.0,
  horizon_hours DOUBLE NOT NULL DEFAULT 24.0,
  high_risk TINYINT(1) NOT NULL DEFAULT 0,
  summary VARCHAR(500) NULL,
  event_time DATETIME NOT NULL,
  alerted TINYINT(1) NOT NULL DEFAULT 0,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE KEY uk_sei_cluster_sym_role (cluster_id, symbol, role),
  KEY ix_sei_sym_time (symbol, event_time),
  KEY ix_sei_high_risk (high_risk, alerted, event_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='簇级 ABSA 多实体定向情感与高危风控事件表';

CREATE TABLE IF NOT EXISTS symbol_entity_graph (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  src_symbol VARCHAR(32) NOT NULL,
  src_market VARCHAR(10) NOT NULL DEFAULT '',
  dst_symbol VARCHAR(32) NOT NULL,
  dst_market VARCHAR(10) NOT NULL DEFAULT '',
  relation_type VARCHAR(24) NOT NULL DEFAULT 'supply_chain',
  weight DOUBLE NOT NULL DEFAULT 0.35,
  note VARCHAR(255) NULL,
  enabled CHAR(1) NOT NULL DEFAULT '1',
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  UNIQUE KEY uk_seg_edge (src_symbol, dst_symbol, relation_type),
  KEY ix_seg_src (src_symbol, enabled),
  KEY ix_seg_dst (dst_symbol, enabled)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='轻量证券产业链上下游与竞品二跳传导图谱';

INSERT IGNORE INTO symbol_entity_graph (src_symbol, src_market, dst_symbol, dst_market, relation_type, weight, note, enabled) VALUES
('NVDA', 'US', 'TSM', 'US', 'supply_chain', 0.35, 'GPU 晶圆代工核心上游', '1'),
('NVDA', 'US', 'AVGO', 'US', 'supply_chain', 0.35, 'AI 网络与加速生态协同', '1'),
('NVDA', 'US', 'MU', 'US', 'supply_chain', 0.35, 'HBM 高带宽存储上游', '1'),
('NVDA', 'US', 'AMD', 'US', 'competitor', -0.20, 'AI 加速器核心竞品', '1'),
('AAPL', 'US', 'TSM', 'US', 'supply_chain', 0.35, 'SoC 核心晶圆代工', '1'),
('AAPL', 'US', '002475', 'CN', 'supply_chain', 0.35, '立讯精密果链核心组装与模组', '1'),
('AAPL', 'US', '601138', 'CN', 'supply_chain', 0.35, '工业富联消费电子精密制造', '1'),
('AAPL', 'US', 'QCOM', 'US', 'supply_chain', 0.35, '基带与射频芯片供应链', '1'),
('TSLA', 'US', '300750', 'CN', 'supply_chain', 0.35, '宁德时代动力电池核心供应商', '1'),
('TSLA', 'US', '1211', 'HK', 'competitor', -0.20, '全球新能源汽车直接竞品', '1'),
('TSLA', 'US', '002594', 'CN', 'competitor', -0.20, 'A股新能源车直接竞品', '1'),
('0700', 'HK', '9988', 'HK', 'competitor', -0.20, '港股互联网平台核心竞品', '1'),
('0700', 'HK', '3690', 'HK', 'supply_chain', 0.35, '本地生活与生态协同关联', '1'),
('600519', 'CN', '000858', 'CN', 'peer', 0.35, '高端白酒板块龙头共振', '1'),
('BABA', 'US', '9988', 'HK', 'dual_listing', 0.35, '阿里巴巴美港两地同源映射', '1'),
('9988', 'HK', 'BABA', 'US', 'dual_listing', 0.35, '阿里巴巴港美两地同源映射', '1'),
('TSM', 'US', 'ASML', 'US', 'supply_chain', 0.35, 'EUV 光刻设备关键上游', '1'),
('002475', 'CN', 'AAPL', 'US', 'supply_chain', 0.25, '果链景气度反向印证', '1');

SET @has_ass_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment');

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'ts_zscore');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN ts_zscore DOUBLE NULL COMMENT ''60-90日个股时序Z-Score''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'cs_rank');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN cs_rank DOUBLE NULL COMMENT ''行业/市场中性横截面百分位Rank[-1,1]''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'divergence');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN divergence DOUBLE NULL COMMENT ''舆情-涨跌幅背离度''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'absa_score');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN absa_score DOUBLE NULL COMMENT ''簇级ABSA直接结构化情感分''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'event_count');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN event_count INT NULL COMMENT ''有效衰减窗口内结构化事件数''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'dominant_event');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN dominant_event VARCHAR(32) NULL COMMENT ''主导事件类型''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'algo_symbol_sentiment' AND column_name = 'propagated_score');
SET @sql := IF(@has_ass_tbl > 0 AND @has_col = 0,
  'ALTER TABLE algo_symbol_sentiment ADD COLUMN propagated_score DOUBLE NULL COMMENT ''产业链二跳传导情感贡献分''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
