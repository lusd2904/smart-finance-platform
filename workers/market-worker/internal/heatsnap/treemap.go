package heatsnap

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"time"
)

// Sector treemap (行业热力图) precomputed with every snapshot: sector ->
// sub-industry -> top stocks, with market-cap and turnover sizes and the
// cap-weighted % change per node. Read-only consumers: data-api
// /market/heat/snapshot/treemap. Numbers are all computed here.

type tmStock struct {
	S string  `json:"s"`           // symbol
	N string  `json:"n"`           // name
	C float64 `json:"c"`           // change %
	M float64 `json:"m"`           // market cap
	T float64 `json:"t"`           // turnover
	L int     `json:"l,omitempty"` // limit flag
}

type tmNode struct {
	Name   string    `json:"name"`
	Chg    float64   `json:"chg"`  // cap-weighted change %
	ChgT   float64   `json:"chgT"` // turnover-weighted change %
	Cap    float64   `json:"cap"`
	Turn   float64   `json:"turn"`
	N      int       `json:"n"`
	Up     int       `json:"up"`
	Down   int       `json:"down"`
	Subs   []*tmNode `json:"subs,omitempty"`
	Stocks []tmStock `json:"stocks,omitempty"`
	More   int       `json:"more,omitempty"` // stocks not listed (small caps)
	acc    *tmAcc
}

type tmAcc struct{ wc, cap, wt, turn float64 }

type treemapPayload struct {
	Market     string    `json:"market"`
	TradeDate  string    `json:"tradeDate"`
	SnapTime   string    `json:"snapTime"`
	Currency   string    `json:"currency"`
	Covered    int       `json:"covered"`
	Total      int       `json:"total"`
	CapCovered float64   `json:"capCoveragePct"`
	Sectors    []*tmNode `json:"sectors"`
	Source     string    `json:"source"`
}

const tmStocksPerSub = 40

func buildTreemap(market, currency, tradeDate string, snap time.Time, rows []*Row, inds map[string]industryInfo) *treemapPayload {
	p := &treemapPayload{Market: market, TradeDate: tradeDate, SnapTime: snap.Format("2006-01-02 15:04:05"), Currency: currency, Total: len(rows)}
	switch market {
	case "CN":
		p.Source = "申万一级/二级行业"
	case "HK":
		p.Source = "恒生行业分类"
	default:
		p.Source = "GICS 行业(美股研究覆盖池)"
	}
	secs := map[string]*tmNode{}
	subs := map[string]map[string]*tmNode{}
	subStocks := map[*tmNode][]tmStock{}
	var capAll, capCov float64
	for _, r := range rows {
		cap := 0.0
		if r.MarketCap != nil && *r.MarketCap > 0 {
			cap = *r.MarketCap
		}
		capAll += cap
		inf, ok := inds[r.Symbol]
		if !ok || inf.Industry == "" || (cap <= 0 && r.Turnover <= 0) {
			continue
		}
		sec, sub := inf.Industry, inf.Sub
		if market == "HK" {
			sec = hkSectorOf(inf.Industry)
			if sub == "" {
				sub = inf.Industry
			}
		}
		if sub == "" {
			sub = "其他" + sec
		}
		capCov += cap
		p.Covered++
		sn := secs[sec]
		if sn == nil {
			sn = &tmNode{Name: sec, acc: &tmAcc{}}
			secs[sec] = sn
			subs[sec] = map[string]*tmNode{}
		}
		bn := subs[sec][sub]
		if bn == nil {
			bn = &tmNode{Name: sub, acc: &tmAcc{}}
			subs[sec][sub] = bn
			sn.Subs = append(sn.Subs, bn)
		}
		for _, n := range []*tmNode{sn, bn} {
			n.N++
			if r.ChangePct > 0 {
				n.Up++
			} else if r.ChangePct < 0 {
				n.Down++
			}
			n.acc.wc += r.ChangePct * cap
			n.acc.cap += cap
			n.acc.wt += r.ChangePct * r.Turnover
			n.acc.turn += r.Turnover
		}
		subStocks[bn] = append(subStocks[bn], tmStock{S: r.Symbol, N: r.Name, C: r2(r.ChangePct), M: math.Round(cap), T: math.Round(r.Turnover), L: r.Limit})
	}
	fin := func(n *tmNode) {
		n.Cap, n.Turn = math.Round(n.acc.cap), math.Round(n.acc.turn)
		if n.acc.cap > 0 {
			n.Chg = r2(n.acc.wc / n.acc.cap)
		}
		if n.acc.turn > 0 {
			n.ChgT = r2(n.acc.wt / n.acc.turn)
		}
		n.acc = nil
	}
	for _, sn := range secs {
		for _, bn := range sn.Subs {
			st := subStocks[bn]
			sort.Slice(st, func(i, j int) bool {
				if st[i].M != st[j].M {
					return st[i].M > st[j].M
				}
				return st[i].T > st[j].T
			})
			// keep the largest by cap plus any top-turnover names
			keep := st
			if len(st) > tmStocksPerSub {
				keep = append([]tmStock(nil), st[:tmStocksPerSub]...)
				rest := append([]tmStock(nil), st[tmStocksPerSub:]...)
				sort.Slice(rest, func(i, j int) bool { return rest[i].T > rest[j].T })
				for _, x := range rest[:min(10, len(rest))] {
					keep = append(keep, x)
				}
				bn.More = len(st) - len(keep)
			}
			bn.Stocks = keep
			fin(bn)
		}
		sort.Slice(sn.Subs, func(i, j int) bool { return sn.Subs[i].Cap > sn.Subs[j].Cap })
		fin(sn)
		p.Sectors = append(p.Sectors, sn)
	}
	sort.Slice(p.Sectors, func(i, j int) bool { return p.Sectors[i].Cap > p.Sectors[j].Cap })
	if capAll > 0 {
		p.CapCovered = r2(capCov / capAll * 100)
	}
	return p
}

func saveTreemap(ctx context.Context, db *sql.DB, p *treemapPayload) error {
	js, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO market_heat_treemap (market, trade_date, snap_time, payload, update_time) VALUES (?,?,?,?,NOW())
ON DUPLICATE KEY UPDATE snap_time=VALUES(snap_time), payload=VALUES(payload), update_time=NOW()`, p.Market, p.TradeDate, p.SnapTime, string(js))
	if err == nil {
		_, _ = db.ExecContext(ctx, `DELETE FROM market_heat_treemap WHERE market=? AND trade_date<?`, p.Market, time.Now().AddDate(0, 0, -45).Format("2006-01-02"))
	}
	return err
}

// hkSectorOf groups Hang Seng industries (Sina hk_hshy nodes) into the
// 12 Hang Seng sectors.
func hkSectorOf(ind string) string {
	switch ind {
	case "石油及天然气", "煤炭":
		return "能源业"
	case "原材料", "一般金属及矿石", "黄金及贵金属":
		return "原材料业"
	case "工业工程", "工用运输", "工用支援":
		return "工业"
	case "汽车", "家庭电器及用品", "纺织及服饰", "旅游及消闲设施", "媒体及娱乐", "支援服务", "专业零售":
		return "非必需性消费"
	case "食物饮品", "农业产品", "消费者主要零售商":
		return "必需性消费"
	case "药品及生物科技", "其他医疗保健":
		return "医疗保健业"
	case "电讯":
		return "电讯业"
	case "公用事业":
		return "公用事业"
	case "银行", "保险", "其他金融":
		return "金融业"
	case "地产", "建筑":
		return "地产建筑业"
	case "软件服务", "资讯科技器材", "半导体":
		return "资讯科技业"
	case "综合企业":
		return "综合企业"
	}
	return ind
}

func usSectorCN(s string) string {
	switch strings.TrimSpace(s) {
	case "Technology", "Information Technology":
		return "信息技术"
	case "Communication Services":
		return "通信服务"
	case "Consumer Cyclical", "Consumer Discretionary":
		return "可选消费"
	case "Consumer Defensive", "Consumer Staples":
		return "必需消费"
	case "Healthcare", "Health Care":
		return "医疗保健"
	case "Industrials":
		return "工业"
	case "Financial Services", "Financials":
		return "金融"
	case "Energy":
		return "能源"
	case "Basic Materials", "Materials":
		return "原材料"
	case "Real Estate":
		return "房地产"
	case "Utilities":
		return "公用事业"
	}
	return s
}

var usSubMap = map[string]string{
	"Advertising": "广告", "Aerospace & Defense": "航空航天与国防", "Agricultural & Farm Machinery": "农用机械",
	"Agricultural Products & Services": "农产品", "Air Freight & Logistics": "航空货运与物流", "Apparel Retail": "服装零售",
	"Apparel, Accessories & Luxury Goods": "服饰与奢侈品", "Application Software": "应用软件", "Software - Application": "应用软件",
	"Asset Management & Custody Banks": "资产管理与托管", "Automobile Manufacturers": "汽车制造", "Automotive Parts & Equipment": "汽车零部件",
	"Automotive Retail": "汽车零售", "Beverages - Non-Alcoholic": "软饮料", "Soft Drinks & Non-alcoholic Beverages": "软饮料",
	"Biotechnology": "生物科技", "Broadcasting": "广播电视", "Broadline Retail": "综合零售", "Building Products": "建筑产品",
	"Cable & Satellite": "有线与卫星", "Cargo Ground Transportation": "陆路货运", "Casinos & Gaming": "博彩",
	"Commodity Chemicals": "基础化工", "Communications Equipment": "通信设备", "Computer & Electronics Retail": "电子产品零售",
	"Construction & Engineering": "建筑工程", "Engineering & Construction": "建筑工程",
	"Construction Machinery & Heavy Transportation Equipment": "工程机械与重型运输设备", "Construction Materials": "建筑材料",
	"Consumer Electronics": "消费电子", "Consumer Finance": "消费金融", "Consumer Staples Merchandise Retail": "日用品零售",
	"Copper": "铜", "Data Center REITs": "数据中心REIT", "Data Processing & Outsourced Services": "数据处理与外包",
	"Distillers & Vintners": "酒类", "Distributors": "分销商", "Diversified Banks": "综合性银行", "Diversified Support Services": "综合支持服务",
	"Electric Utilities": "电力", "Electrical Components & Equipment": "电气部件与设备", "Electronic Components": "电子元件",
	"Electronic Equipment & Instruments": "电子设备与仪器", "Electronic Manufacturing Services": "电子制造服务",
	"Environmental & Facilities Services": "环境与设施服务", "Fertilizers & Agricultural Chemicals": "化肥与农化",
	"Financial Exchanges & Data": "交易所与金融数据", "Food Distributors": "食品分销", "Food Retail": "食品零售", "Footwear": "鞋类",
	"Gas Utilities": "燃气", "Gold": "黄金", "Health Care Distributors": "医疗分销", "Health Care Equipment": "医疗设备",
	"Health Care Facilities": "医疗机构", "Health Care REITs": "医疗REIT", "Health Care Services": "医疗服务",
	"Health Care Supplies": "医疗用品", "Health Care Technology": "医疗科技", "Heavy Electrical Equipment": "重型电气设备",
	"Home Improvement Retail": "家装零售", "Homebuilding": "住宅建筑", "Homefurnishing Retail": "家居零售",
	"Hotel & Resort REITs": "酒店REIT", "Hotels, Resorts & Cruise Lines": "酒店与邮轮", "Household Products": "家庭用品",
	"Human Resource & Employment Services": "人力资源服务", "Independent Power Producers & Energy Traders": "独立发电与能源交易",
	"Industrial Conglomerates": "工业集团", "Industrial Gases": "工业气体", "Industrial Machinery & Supplies & Components": "工业机械",
	"Industrial REITs": "工业REIT", "Insurance Brokers": "保险经纪", "Integrated Oil & Gas": "综合油气",
	"Integrated Telecommunication Services": "综合电信", "Interactive Home Entertainment": "游戏娱乐",
	"Interactive Media & Services": "互动媒体", "Internet Content & Information": "互联网内容", "Internet Retail": "网络零售",
	"Internet Services & Infrastructure": "互联网服务与基础设施", "Investment Banking & Brokerage": "投行与券商",
	"IT Consulting & Other Services": "IT咨询服务", "Leisure Products": "休闲用品", "Life & Health Insurance": "寿险与健康险",
	"Life Sciences Tools & Services": "生命科学工具", "Managed Health Care": "管理式医疗", "Metal, Glass & Plastic Containers": "金属玻璃塑料容器",
	"Movies & Entertainment": "影视娱乐", "Multi-Family Residential REITs": "多户住宅REIT", "Multi-line Insurance": "综合保险",
	"Multi-Sector Holdings": "多元控股", "Multi-Utilities": "综合公用事业", "Office REITs": "写字楼REIT",
	"Oil & Gas Equipment & Services": "油气设备与服务", "Oil & Gas Exploration & Production": "油气勘探开采",
	"Oil & Gas Refining & Marketing": "炼油与销售", "Oil & Gas Storage & Transportation": "油气储运", "Other Specialized REITs": "其他专业REIT",
	"Other Specialty Retail": "其他专业零售", "Packaged Foods & Meats": "包装食品与肉类", "Paper & Plastic Packaging Products & Materials": "纸与塑料包装",
	"Passenger Airlines": "客运航空", "Passenger Ground Transportation": "陆路客运", "Personal Care Products": "个人护理",
	"Pharmaceuticals": "制药", "Property & Casualty Insurance": "财产险", "Publishing": "出版", "Rail Transportation": "铁路运输",
	"Real Estate Services": "房地产服务", "Regional Banks": "区域银行", "Reinsurance": "再保险", "Research & Consulting Services": "研究与咨询",
	"Restaurants": "餐饮", "Retail REITs": "零售REIT", "Self-Storage REITs": "自助仓储REIT", "Semiconductor Equipment & Materials": "半导体设备与材料",
	"Semiconductor Materials & Equipment": "半导体设备与材料", "Semiconductors": "半导体", "Single-Family Residential REITs": "独栋住宅REIT",
	"Software - Infrastructure": "系统软件", "Systems Software": "系统软件", "Specialized Consumer Services": "专业消费服务",
	"Specialty Business Services": "专业商业服务", "Specialty Chemicals": "特种化学品", "Steel": "钢铁", "Technology Distributors": "科技分销",
	"Technology Hardware, Storage & Peripherals": "硬件存储与外设", "Telecom Tower REITs": "通信铁塔REIT", "Timber REITs": "林木REIT",
	"Tobacco": "烟草", "Trading Companies & Distributors": "贸易与分销", "Transaction & Payment Processing Services": "支付处理",
	"Water Utilities": "水务", "Wireless Telecommunication Services": "无线电信",
}

func usSubCN(s string) string {
	if v, ok := usSubMap[strings.TrimSpace(s)]; ok {
		return v
	}
	return s
}
