package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/llm"
)

func defaultAgentTools() []llm.ToolDef {
	return []llm.ToolDef{
		{
			Type: "function",
			Function: llm.ToolFunctionDef{
				Name:        "get_kline_indicators",
				Description: "查询指定股票近期日K行情与核心技术指标（最新收盘价、涨跌幅、MA5/20/60、RSI14、年化波动率与近期K线）",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"symbol": map[string]interface{}{"type": "string", "description": "股票代码，如 AAPL、0700.HK、600519.SH"},
						"market": map[string]interface{}{"type": "string", "description": "市场代码：US、HK 或 CN"},
						"days":   map[string]interface{}{"type": "integer", "description": "回溯交易日数，默认 60"},
					},
					"required": []string{"symbol"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunctionDef{
				Name:        "get_longbridge_positions",
				Description: "查询当前已登录用户自己的实盘或模拟账户持仓明细（严格使用当前登录鉴权，无鉴权时不可查询）",
				Parameters: map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunctionDef{
				Name:        "get_symbol_news_events",
				Description: "查询指定股票近期的个股舆情评分、新闻量突增异动事件和最新新闻标题",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"symbol": map[string]interface{}{"type": "string", "description": "股票代码"},
						"market": map[string]interface{}{"type": "string", "description": "市场代码：US、HK 或 CN"},
						"limit":  map[string]interface{}{"type": "integer", "description": "返回新闻条数，默认 5"},
					},
					"required": []string{"symbol"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunctionDef{
				Name:        "get_financials",
				Description: "查询公司多期结构化财报数据（营收、净利、OCF/FCF、资产负债与 EPS 预期差）及深度研究评级",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"symbol": map[string]interface{}{"type": "string", "description": "股票代码"},
						"market": map[string]interface{}{"type": "string", "description": "市场代码：US、HK 或 CN"},
					},
					"required": []string{"symbol"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.ToolFunctionDef{
				Name:        "get_factor_shap",
				Description: "查询股票最新量化多因子评分、ML排序模型预测超额收益、校准胜率与 SHAP 特征归因解释",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"symbol": map[string]interface{}{"type": "string", "description": "股票代码"},
						"market": map[string]interface{}{"type": "string", "description": "市场代码：US、HK 或 CN"},
					},
					"required": []string{"symbol"},
				},
			},
		},
		{
			Type: "function", Function: llm.ToolFunctionDef{Name: "get_pick_ranking_and_latest", Description: "查询最新选股结果与近期高频推荐排名", Parameters: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"market": map[string]interface{}{"type": "string"}, "days": map[string]interface{}{"type": "integer"}, "limit": map[string]interface{}{"type": "integer"}}}},
		},
		{
			Type: "function", Function: llm.ToolFunctionDef{Name: "get_research_debate", Description: "查询公司最新研究评级与 Bull/Bear/Risk 辩论", Parameters: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"symbol": map[string]interface{}{"type": "string"}, "market": map[string]interface{}{"type": "string"}}, "required": []string{"symbol"}}},
		},
	}
}

func marshalToolPayload(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"error":"tool serialization failed"}`
	}
	return llm.ClipRunes(string(b), 3800)
}

func (s *Server) buildChatToolExecutor(authHeader string) llm.ToolExecutor {
	return func(ctx context.Context, name, argsJSON string) (string, error) {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()

		var args struct {
			Symbol string `json:"symbol"`
			Market string `json:"market"`
			Days   int    `json:"days"`
			Limit  int    `json:"limit"`
		}
		if strings.TrimSpace(argsJSON) != "" {
			if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
				return "", fmt.Errorf("工具参数解析失败: %w", err)
			}
		}

		switch strings.TrimSpace(name) {
		case "get_kline_indicators":
			return marshalToolPayload(s.Store.ToolKlineIndicators(tctx, args.Symbol, args.Market, args.Days)), nil
		case "get_longbridge_positions":
			// 严格透传当前登录用户 Authorization，绝不回退默认 user_id=1
			if strings.TrimSpace(authHeader) == "" {
				return marshalToolPayload(map[string]interface{}{
					"error": "未提供当前用户的登录授权凭据，无法读取持仓",
				}), nil
			}
			pos := fetchConsultantPositions(tctx, internalTradeHTTPClient, s.Cfg.TradeAPIURL, authHeader)
			return marshalToolPayload(map[string]interface{}{
				"count":     len(pos),
				"positions": pos,
			}), nil
		case "get_symbol_news_events":
			return marshalToolPayload(s.Store.ToolSymbolNewsEvents(tctx, args.Symbol, args.Market, args.Limit)), nil
		case "get_financials":
			return marshalToolPayload(s.Store.ToolFinancials(tctx, args.Symbol, args.Market)), nil
		case "get_factor_shap":
			return marshalToolPayload(s.Store.ToolFactorShap(tctx, args.Symbol, args.Market)), nil
		case "get_pick_ranking_and_latest":
			return marshalToolPayload(s.Store.ToolPickRankingLatest(tctx, args.Market, args.Days, args.Limit)), nil
		case "get_research_debate":
			return marshalToolPayload(s.Store.ToolResearchDebate(tctx, args.Symbol, args.Market)), nil
		default:
			return "", fmt.Errorf("未知只读工具: %s", name)
		}
	}
}
