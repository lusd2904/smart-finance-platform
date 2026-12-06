package quantfactor

// GetSchema returns static factor metadata for API schema endpoints.
func GetSchema() map[string]interface{} {
	families := []map[string]interface{}{
		{
			"key": "trend", "label": "趋势因子",
			"inputs": []string{"ma5", "ma10", "ma20", "ma30", "ma60", "ma120", "ema12", "ema26",
				"return20", "return60", "maSlope20", "maSpread20_60", "adx14", "macdHist"},
			"desc": "均线多空排列、真20日斜率、ADX/MACD 趋势确认（连续平滑映射）",
		},
		{
			"key": "priceAction", "label": "价型因子",
			"inputs": []string{"kMid", "upperShadow", "lowerShadow", "pricePosition20", "pricePosition60",
				"bollPercentB20", "vwapDistance20"},
			"desc": "K线实体/影线形态、区间位置、布林%B、VWAP 偏离",
		},
		{
			"key": "momentum", "label": "动量因子",
			"inputs": []string{"rsi6", "rsi14", "rsi28", "roc12", "returnVolatilityRatio20", "stochK14", "cci20"},
			"desc":   "Wilder RSI / ROC / 风险调整动量 / KDJ / CCI（去除重复威廉指标）",
		},
		{
			"key": "breakout", "label": "突破因子",
			"inputs": []string{"distanceHigh20", "distanceHigh60", "volumeRatio20", "volumeRatio60",
				"dayChangePercent", "bollBandwidth20"},
			"desc": "相对前20/60日高点突破、放量确认、布林收口",
		},
		{
			"key": "volumeFlow", "label": "量能资金因子",
			"inputs": []string{"volumeRatio5", "volumeRatio20", "obvSlope20", "mfi14", "cmf20", "closeVolumeCorr20"},
			"desc":   "标准化OBV净量占比、MFI/CMF 资金流向、量价相关性",
		},
		{
			"key": "reversion", "label": "回归因子",
			"inputs": []string{"rsi14", "bollPercentB20", "supportDistance", "distanceLow20", "return5"},
			"desc":   "超卖回升、支撑反弹、布林下轨回归",
		},
		{
			"key": "volatility", "label": "波动因子",
			"inputs": []string{"volatility5", "volatility20", "volatility60", "atr14Percent",
				"bollBandwidth20", "downsideVol20"},
			"desc": "收益波动率、Wilder ATR%、下行半方差",
		},
		{
			"key": "liquidity", "label": "流动性因子",
			"inputs": []string{"avgVolume20", "avgDollarVolume20", "volumeTrend20", "vwapDistance20"},
			"desc":   "跨市场汇率归一化美元成交额、量能趋势、VWAP 偏离",
		},
		{
			"key": "fundamental", "label": "基本面与评级因子",
			"inputs": []string{"ratingScore", "valuationScore", "growthScore", "qualityScore", "targetUpside"},
			"desc":   "研究综合评级、估值/成长/财务质量分位数及目标价空间",
		},
		{
			"key": "sentiment", "label": "舆情与预期差因子",
			"inputs": []string{"sentimentScore", "absaScore", "tsZscore", "csRank", "divergence", "propagatedScore"},
			"desc":   "簇级ABSA定向情感、时序Z-Score、舆情-涨跌背离及二跳产业链传导",
		},
		{
			"key": "sectorFlow", "label": "板块动量与资金异动因子",
			"inputs": []string{"sectorChangePct", "sectorHeatScore", "anomalyScore", "turnoverZ"},
			"desc":   "行业板块均值动量、市场热度快照及量价异常资金流向",
		},
		{
			"key": "alpha101", "label": "WorldQuant Alpha101",
			"desc": "固定 60 日窗口 Alpha101 时序实现，覆盖动量、量价相关、日内形态等",
			"inputs": []string{"alpha001", "alpha006", "alpha012", "alpha013", "alpha018", "alpha023",
				"alpha041", "alpha054", "alpha101"},
		},
		{
			"key": "alpha158", "label": "Qlib Alpha158",
			"desc":   "K 线形态 + OPEN/HIGH/LOW/VWAP/VOLUME 相对收盘 + 5/10/20/30/60 滚动算子",
			"inputs": []string{"KMID", "KLEN", "ROC5", "MA20", "STD20", "CORR20", "RSV20", "SUMD20"},
		},
		{
			"key": "alpha101Cs", "label": "Alpha101 分市场截面 rank",
			"desc": "按市场独立计算当日平均秩百分位，还原截面 rank() 口径",
			"inputs": []string{"csMom20", "csVolRatio20", "csRsi14", "csBreakout",
				"csAlpha001", "csAlpha006", "csAlpha012", "csAlpha023", "csAlpha041", "csAlpha101"},
		},
	}
	return map[string]interface{}{
		"version":            SchemaVersion,
		"familyCount":        len(families),
		"profiles":           []string{"conservative", "balanced", "aggressive"},
		"families":           families,
		"alphaEngine":        "alpha-101-158-v2",
		"crossSectionEngine": "mad-ols-neutral-v1",
	}
}
