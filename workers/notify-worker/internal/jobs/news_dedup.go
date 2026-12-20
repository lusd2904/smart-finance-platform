package jobs

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const nearDupJaccardThreshold = 0.72

var wireHeaderPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^(?:财联社|证券时报(?:e公司)?|上海证券报|中国证券报|中证网|人民财讯|每日经济新闻|每经AI快讯|每经|格隆汇|智通财经(?:APP)?|华尔街见闻|界面新闻|澎湃新闻|新浪财经|同花顺(?:财经)?|东方财富(?:网)?|第一财经|澎湃|新华社|央视新闻|金十数据|凤凰网财经|蓝鲸财经)(?:[^\p{Han}A-Za-z0-9]*\d{1,2}月\d{1,2}日)?(?:APP|客户端|记者)?(?:获悉|电|讯|快讯|报道|消息)?[：:，,、|丨\s]*`),
	regexp.MustCompile(`^\d{1,2}月\d{1,2}日(?:电|讯)[：:，,、|丨\s]*`),
	regexp.MustCompile(`^(?:快讯|独家|重磅|要闻|速递|快评|导读)[：:，,、|丨\s]+`),
}

var wireTrailerPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\s*(?:（来源[:：].*?）|\(来源[:：].*?\)|（完）|\(完\))\s*$`),
}

var titleURLPattern = regexp.MustCompile(`https?://[^\s<>]+`)

// stripTitleHeaders strips multi-layer 【...】 / [...] prefixes and common Chinese wire headers.
func stripTitleHeaders(title string) string {
	t := normalizeTitleURLs(strings.TrimSpace(title))
	for iter := 0; iter < 6 && t != ""; iter++ {
		before := t
		// Strip leading 【...】 or [...]
		for _, pair := range [][2]rune{{'【', '】'}, {'[', ']'}} {
			rs := []rune(t)
			if len(rs) > 0 && rs[0] == pair[0] {
				for idx := 1; idx < len(rs) && idx <= 40; idx++ {
					if rs[idx] == pair[1] {
						t = strings.TrimSpace(string(rs[idx+1:]))
						break
					}
				}
			}
		}
		for _, re := range wireHeaderPatterns {
			t = strings.TrimSpace(re.ReplaceAllString(t, ""))
		}
		for _, re := range wireTrailerPatterns {
			t = strings.TrimSpace(re.ReplaceAllString(t, ""))
		}
		if t == before {
			break
		}
	}
	return t
}

func normalizeTitleURLs(title string) string {
	return titleURLPattern.ReplaceAllStringFunc(title, func(raw string) string {
		trailing := ""
		for len(raw) > 0 && strings.ContainsRune(".,，。；;!！?？)）]】", rune(raw[len(raw)-1])) {
			trailing = raw[len(raw)-1:] + trailing
			raw = raw[:len(raw)-1]
		}
		u, err := url.Parse(raw)
		if err != nil {
			return raw + trailing
		}
		query := u.Query()
		for key := range query {
			lower := strings.ToLower(key)
			if strings.HasPrefix(lower, "utm_") || lower == "spm" || lower == "from" || lower == "hmsr" {
				query.Del(key)
			}
		}
		u.RawQuery = query.Encode()
		u.ForceQuery = false
		u.Fragment = ""
		u.Path = strings.TrimRight(u.Path, "/")
		return u.String() + trailing
	})
}

func normalizeTitleRunes(title string, maxRunes int) []rune {
	t := stripTitleHeaders(title)
	var b []rune
	for _, r := range t {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b = append(b, unicode.ToLower(r))
			if maxRunes > 0 && len(b) >= maxRunes {
				break
			}
		}
	}
	return b
}

// newsDedupKey 归一化标题：去掉空白、标点、多层来源前缀（【...】/[...]）及常见电讯头，取前 28 个字符。
// 多个来源转载同一条快讯时 key 相同，批内只发一次给模型（2026-11-01）。
func newsDedupKey(title string) string {
	b := normalizeTitleRunes(title, 28)
	if len(b) < 8 {
		return ""
	}
	return string(b)
}

func titleBigrams(rs []rune) map[string]struct{} {
	if len(rs) < 2 {
		return nil
	}
	out := make(map[string]struct{}, len(rs)-1)
	for i := 0; i < len(rs)-1; i++ {
		out[string(rs[i:i+2])] = struct{}{}
	}
	return out
}

func jaccardSimilarity(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

type titleDeduper struct {
	exact map[string]bool
	grams []map[string]struct{}
}

func newTitleDeduper() *titleDeduper {
	return &titleDeduper{exact: map[string]bool{}}
}

// SeenOrAdd reports whether title matches or is a near-duplicate (2-gram Jaccard >= 0.72)
// of a previously added title. Short titles (< 8 normalized runes) are never deduplicated.
func (d *titleDeduper) SeenOrAdd(title string) bool {
	norm := normalizeTitleRunes(title, 80)
	if len(norm) < 8 {
		return false
	}
	keyLen := 28
	if len(norm) < keyLen {
		keyLen = len(norm)
	}
	key := string(norm[:keyLen])
	if key == "" {
		return false
	}
	if d.exact[key] {
		return true
	}
	g := titleBigrams(norm)
	for _, prev := range d.grams {
		if jaccardSimilarity(g, prev) >= nearDupJaccardThreshold {
			return true
		}
	}
	d.exact[key] = true
	d.grams = append(d.grams, g)
	return false
}
