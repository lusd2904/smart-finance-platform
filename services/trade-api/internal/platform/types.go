package platform

import "github.com/lusd2904/smart-finance-platform/services/trade-api/internal/backtest"

// FIX 2026-11-22 (A5): 核心回测、风控与策略域模型强类型化，替代松散 map[string]interface{}，
// 保持全部 JSON 字段名与既有前端契约完全一致。

type BacktestRunResult struct {
	ID              int64                  `json:"id,omitempty"`
	Symbol          string                 `json:"symbol"`
	Market          string                 `json:"market,omitempty"`
	Days            int                    `json:"days,omitempty"`
	Trades          int                    `json:"trades"`
	RoundTrips      int                    `json:"roundTrips"`
	ReturnPct       float64                `json:"returnPct"`
	AnnualReturnPct float64                `json:"annualReturnPct"`
	FinalEquity     float64                `json:"finalEquity"`
	MaxDrawdown     float64                `json:"maxDrawdown"`
	WinRate         float64                `json:"winRate"`
	Sharpe          float64                `json:"sharpe"`
	Sortino         float64                `json:"sortino"`
	Calmar          float64                `json:"calmar"`
	Turnover        float64                `json:"turnover"`
	CVaR95          float64                `json:"cvar95,omitempty"`
	DryRun          bool                   `json:"dryRun,omitempty"`
	SampleWarning   string                 `json:"sampleWarning,omitempty"`
	WeightMode      string                 `json:"weightMode,omitempty"`
	WeightSource    string                 `json:"weightSource,omitempty"`
	InSampleWarning string                 `json:"inSampleWarning,omitempty"`
	Equity          []backtest.EquityPoint `json:"equity,omitempty"`
	TradeDetails    []backtest.TradeDetail `json:"tradeDetails,omitempty"`
	Message         string                 `json:"message"`
	OK              bool                   `json:"ok"`
}

type BacktestSummaryView struct {
	ID          int     `json:"id"`
	Symbol      string  `json:"symbol"`
	Market      string  `json:"market"`
	Days        int     `json:"days"`
	Strategy    string  `json:"strategy"`
	Trades      int     `json:"trades"`
	ReturnPct   float64 `json:"returnPct"`
	FinalEquity float64 `json:"finalEquity"`
	MaxDrawdown float64 `json:"maxDrawdown"`
	WinRate     float64 `json:"winRate"`
	Message     string  `json:"message"`
	RunType     string  `json:"runType,omitempty"`
	CreateTime  string  `json:"createTime"`
}

type BacktestDetailView struct {
	ID          int                    `json:"id"`
	Symbol      string                 `json:"symbol"`
	Market      string                 `json:"market"`
	Days        int                    `json:"days"`
	Strategy    string                 `json:"strategy"`
	Trades      int                    `json:"trades"`
	ReturnPct   float64                `json:"returnPct"`
	FinalEquity float64                `json:"finalEquity"`
	MaxDrawdown float64                `json:"maxDrawdown"`
	WinRate     float64                `json:"winRate"`
	Equity      []interface{}          `json:"equity"`
	Message     string                 `json:"message"`
	RunType     string                 `json:"runType,omitempty"`
	Symbols     []string               `json:"symbols,omitempty"`
	Metrics     map[string]interface{} `json:"metrics,omitempty"`
	CreateTime  string                 `json:"createTime"`
}

type PortfolioMetrics struct {
	Days        int      `json:"days"`
	Sharpe      *float64 `json:"sharpe"`
	Sortino     *float64 `json:"sortino"`
	MaxDrawdown *float64 `json:"maxDrawdown"`
	VaR95       *float64 `json:"var95"`
	CVaR95      *float64 `json:"cvar95"`
	Volatility  *float64 `json:"volatility"`
	TotalReturn *float64 `json:"totalReturn"`
}

func (m PortfolioMetrics) ToMap() map[string]interface{} {
	toVal := func(p *float64) interface{} {
		if p == nil {
			return nil
		}
		return *p
	}
	return map[string]interface{}{
		"days":        m.Days,
		"sharpe":      toVal(m.Sharpe),
		"sortino":     toVal(m.Sortino),
		"maxDrawdown": toVal(m.MaxDrawdown),
		"var95":       toVal(m.VaR95),
		"cvar95":      toVal(m.CVaR95),
		"volatility":  toVal(m.Volatility),
		"totalReturn": toVal(m.TotalReturn),
	}
}

type RiskTearsheetResult struct {
	Days        int                `json:"days"`
	Sharpe      *float64           `json:"sharpe,omitempty"`
	Sortino     *float64           `json:"sortino,omitempty"`
	MaxDrawdown *float64           `json:"maxDrawdown,omitempty"`
	VaR95       *float64           `json:"var95,omitempty"`
	CVaR95      *float64           `json:"cvar95,omitempty"`
	Volatility  *float64           `json:"volatility,omitempty"`
	TotalReturn *float64           `json:"totalReturn,omitempty"`
	Positions   int                `json:"positions"`
	Covered     int                `json:"covered,omitempty"`
	Names       []string           `json:"names,omitempty"`
	Weights     map[string]float64 `json:"weights,omitempty"`
	Message     string             `json:"message"`
}

type StrategyProfileView struct {
	ProfileCode  string                 `json:"profileCode"`
	ProfileName  string                 `json:"profileName"`
	Config       map[string]interface{} `json:"config"`
	UpdateTime   interface{}            `json:"updateTime"`
	AccountOwned bool                   `json:"accountOwned"`
	Active       bool                   `json:"active"`
}

type RiskRuleView struct {
	RuleID     int     `json:"ruleId"`
	UserID     int     `json:"userId,omitempty"`
	RuleName   string  `json:"ruleName"`
	RuleType   string  `json:"ruleType"`
	Symbol     string  `json:"symbol"`
	Threshold  float64 `json:"threshold"`
	Enabled    string  `json:"enabled"`
	Remark     string  `json:"remark"`
	CreateTime string  `json:"createTime"`
}

type EvaluateRiskResult struct {
	Created          int    `json:"created"`
	Rules            int    `json:"rules"`
	SignalsChecked   int    `json:"signalsChecked"`
	PositionsChecked int    `json:"positionsChecked"`
	Message          string `json:"message,omitempty"`
}

type FeishuConfigView struct {
	SubID                     int    `json:"subId,omitempty"`
	UserID                    int    `json:"userId,omitempty"`
	PersonalEnabled           bool   `json:"personalEnabled"`
	GroupEnabled              bool   `json:"groupEnabled"`
	PersonalWebhook           string `json:"personalWebhook"`
	GroupWebhook              string `json:"groupWebhook"`
	PersonalWebhookConfigured bool   `json:"personalWebhookConfigured"`
	GroupWebhookConfigured    bool   `json:"groupWebhookConfigured"`
	PushTime                  string `json:"pushTime"`
	Timezone                  string `json:"timezone"`
	LastPersonalKey           string `json:"lastPersonalKey,omitempty"`
	LastGroupKey              string `json:"lastGroupKey,omitempty"`
	LastError                 string `json:"lastError,omitempty"`
}

type FeishuTestResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}
