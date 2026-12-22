package newscollect

import (
	"math"
	"strings"
	"unicode"
)

// NewsQualityAssessment summarizes the textual quality and source credibility of an item.
type NewsQualityAssessment struct {
	Entropy       float64
	ContentRatio  float64
	IsNoise       bool
	QualityFactor float64
	Reason        string
}

var noisePhrases = []string{"午评", "收评", "一览", "涨跌播报", "涨跌情况", "暴涨", "暴跌", "惊天", "重磅炸裂", "马上起飞", "必看", "速看"}
var eventWords = []string{"公告", "披露", "发布", "签署", "中标", "调查", "处罚", "立案", "回购", "减持", "增持", "并购", "收购", "停牌", "复牌", "业绩", "营收", "净利", "批准", "获批", "事故", "制裁", "加息", "降息", "交易", "融资", "违约"}

// SourceCredibility returns the shared credibility weight for a news source.
func SourceCredibility(source string) float64 {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "sec_edgar", "hkex", "cninfo":
		return 1.00
	case "cls", "wallstreetcn", "caixin", "reuters", "bloomberg", "longbridge":
		return 0.80
	case "eastmoney", "sina", "ths", "jin10", "google_news", "rss":
		return 0.65
	case "x_monitor":
		return 0.35
	default:
		return 0.35
	}
}

// AssessNewsQuality scores text diversity and useful content while preserving official filings.
func AssessNewsQuality(title, content, source string) NewsQualityAssessment {
	text := strings.TrimSpace(title + " " + content)
	assessment := NewsQualityAssessment{Entropy: characterEntropy(text), ContentRatio: usefulCharacterRatio(text)}
	normalizedSource := strings.ToLower(strings.TrimSpace(source))
	official := normalizedSource == "sec_edgar" || normalizedSource == "hkex" || normalizedSource == "cninfo"
	lowerTitle := strings.ToLower(strings.TrimSpace(title))
	if !official {
		for _, phrase := range noisePhrases {
			if strings.Contains(lowerTitle, strings.ToLower(phrase)) {
				assessment.IsNoise = true
				assessment.Reason = "标题含有盘中汇总或煽动性措辞"
				break
			}
		}
	}
	if !assessment.IsNoise && !official && looksLikePriceTicker(text) && !containsAny(text, eventWords) {
		assessment.IsNoise = true
		assessment.Reason = "纯涨跌播报且缺少事件描述"
	}
	credibility := SourceCredibility(source)
	textFactor := 0.55 + 0.25*math.Min(assessment.Entropy/4.5, 1) + 0.20*assessment.ContentRatio
	assessment.QualityFactor = credibility * textFactor
	if assessment.IsNoise {
		assessment.QualityFactor *= 0.35
	}
	if assessment.Reason == "" {
		assessment.Reason = "文本包含可区分的信息内容"
	}
	return assessment
}

func characterEntropy(text string) float64 {
	counts := make(map[rune]int)
	total := 0
	for _, r := range text {
		if unicode.IsSpace(r) {
			continue
		}
		counts[r]++
		total++
	}
	if total == 0 {
		return 0
	}
	entropy := 0.0
	for _, count := range counts {
		p := float64(count) / float64(total)
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func usefulCharacterRatio(text string) float64 {
	total, useful := 0, 0
	for _, r := range text {
		if unicode.IsSpace(r) {
			continue
		}
		total++
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			useful++
		}
	}
	if total == 0 {
		return 0
	}
	return float64(useful) / float64(total)
}

func looksLikePriceTicker(text string) bool {
	return strings.ContainsAny(text, "%％↑↓涨跌") && !strings.ContainsAny(text, "。；;，,")
}

func containsAny(text string, words []string) bool {
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}
