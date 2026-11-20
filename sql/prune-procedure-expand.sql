-- 扩展 sp_sfp_prune_old_data() 覆盖范围与有上限分批循环裁剪（防单日积压）
-- 字母序排在 platform-optimization-202611.sql 之后，同时兼容全新库与存量库升级。

DROP PROCEDURE IF EXISTS sp_sfp_prune_old_data;
DELIMITER ;;
CREATE PROCEDURE sp_sfp_prune_old_data()
BEGIN
  DECLARE v_rows INT DEFAULT 0;
  DECLARE v_iter INT DEFAULT 0;

  -- 1. 分钟 K 线（保留近 35 自然日，单次最多 10 批 × 50000 行）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_price_history_minute') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_price_history_minute
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 35 DAY), '%Y-%m-%d')
      LIMIT 50000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 2. 调度运行日志（保留近 30 天）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sys_job_log') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sys_job_log
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 30 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 3. AI 交易运行日志（保留近 60 天）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='plat_ai_trade_run_log') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM plat_ai_trade_run_log
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 60 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 4. 补分析归档废稿表（保留近 90 天）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_news_dropped') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_news_dropped
      WHERE drop_time < DATE_SUB(NOW(), INTERVAL 90 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 5. 原始舆情资讯（保留近 270 天，安全覆盖 sfp-algo 210 天滚动窗口）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_news') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_news
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 270 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 6. 大盘舆情分析记录（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_analysis') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_analysis
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 7. 个股舆情算法得分（保留近 270 天，安全覆盖 210 天滚动基准）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='algo_symbol_sentiment') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM algo_symbol_sentiment
      WHERE as_of < DATE_SUB(CURDATE(), INTERVAL 270 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 8. 市场热度与 Top50 历史快照（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_heat_daily') THEN
    DELETE FROM market_heat_daily
    WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 365 DAY), '%Y-%m-%d')
    LIMIT 20000;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_top50_snapshot') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_top50_snapshot
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 365 DAY), '%Y-%m-%d')
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 9. 读模型聚合历史快照（保留近 30 天）
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='quant_readmodel_snapshot') THEN
    DELETE FROM quant_readmodel_snapshot
    WHERE create_time < DATE_SUB(NOW(), INTERVAL 30 DAY)
    LIMIT 20000;
  END IF;
END ;;
DELIMITER ;
