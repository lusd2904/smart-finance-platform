package jobs

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const nearDupJaccardThreshold = 0.72
const nearDupTrigramThreshold = 0.55

var sentP4TitleNumberPattern = regexp.MustCompile(`(?i)(?:¥|\$)?[+-]?\d+(?:\.\d+)?%?`)
var sentP4TitleEntityPattern = regexp.MustCompile(`(?i)\$?[A-Z]{2,8}\b|\b[0-9]{4,6}\.(?:HK|SH|SZ|BJ)\b`)

var wireHeaderPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^(?:财联社|证券时报(?:e公司)?|上海证券报|中国证券报|中证网|人民财讯|每日经济新闻|每经AI快讯|每经|格隆汇|智通财经(?:APP)?|华尔街见闻|界面新闻|澎湃新闻|新浪财经|同花顺(?:财经)?|东方财富(?:网)?|第一财经|澎湃|新华社|央视新闻|金十数据|凤凰网财经|蓝鲸财经)(?:[^\p{Han}A-Za-z0-9]*\d{1,2}月\d{1,2}日)?(?:APP|客户端|记者)?(?:获悉|电|讯|快讯|报道|消息)?[：:，,、|丨\s]*`),
	regexp.MustCompile(`^\d{1,2}月\d{1,2}日(?:电|讯)[：:，,、|丨\s]*`),
	regexp.MustCompile(`^(?:快讯|独家|重磅|要闻|速递|快评|导读)[：:，,、|丨\s]+`),
}

var wireTrailerPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\s*(?:（来源[:：].*?）|\(来源[:：].*?\)|（完）|\(完\))\s*$`),
}

var titleURLPattern = regexp.MustCompile(`https?://[^\s<>]+`)

// stripTitleHeaders strips only known wire labels and explicit dispatch prefixes.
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
						label := strings.TrimSpace(string(rs[1:idx]))
						if sentP4IsKnownTitleHeader(label) {
							t = strings.TrimSpace(string(rs[idx+1:]))
						}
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

func sentP4IsKnownTitleHeader(label string) bool {
	label = strings.TrimSpace(label)
	known := map[string]bool{"财联社": true, "快讯": true, "独家": true, "重磅": true, "要闻": true, "速递": true, "快评": true, "导读": true, "Reuters": true, "Bloomberg": true, "AP": true}
	if known[label] {
		return true
	}
	for _, re := range wireHeaderPatterns {
		if re.MatchString(label+"：") || re.MatchString(label+" ") {
			return true
		}
	}
	return regexp.MustCompile(`^\d{1,2}月\d{1,2}日电$`).MatchString(label)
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
	exact   map[string]bool
	items   []sentP4TitleDedupItem
	buckets map[uint16][]int
}
type sentP4TitleDedupItem struct {
	bigrams   map[string]struct{}
	trigrams  map[string]struct{}
	signature string
	simhash   uint64
}

func newTitleDeduper() *titleDeduper {
	return &titleDeduper{exact: map[string]bool{}, buckets: map[uint16][]int{}}
}

// SeenOrAdd reports whether a title is an exact or near duplicate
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
	sig := sentP4TitleDirectionNumberSignature(stripTitleHeaders(title))
	key := string(norm[:keyLen]) + "|" + sig
	if key == "" {
		return false
	}
	if d.exact[key] {
		return true
	}
	bi := titleBigrams(norm)
	tri := sentP4TitleTrigrams(norm)
	fp := sentP4TitleWeightedSimHash(norm)
	// SimHash is an acceleration path, not a filter for the legacy 2-gram
	// contract: small edits can change every band of the fingerprint.
	for _, prev := range d.items {
		if !sentP4SignaturesConflict(prev.signature, sig) && jaccardSimilarity(bi, prev.bigrams) >= nearDupJaccardThreshold {
			return true
		}
	}
	candidates := map[int]bool{}
	for band := 0; band < 4; band++ {
		for _, idx := range d.buckets[uint16(fp>>(band*16))] {
			candidates[idx] = true
		}
	}
	for idx := range candidates {
		prev := d.items[idx]
		if sentP4SignaturesConflict(prev.signature, sig) {
			continue
		}
		if jaccardSimilarity(tri, prev.trigrams) >= nearDupTrigramThreshold || sentP4GramContainment(tri, prev.trigrams) >= 0.78 {
			return true
		}
	}
	d.exact[key] = true
	idx := len(d.items)
	d.items = append(d.items, sentP4TitleDedupItem{bigrams: bi, trigrams: tri, signature: sig, simhash: fp})
	for band := 0; band < 4; band++ {
		key := uint16(fp >> (band * 16))
		d.buckets[key] = append(d.buckets[key], idx)
	}
	return false
}

func sentP4TitleTrigrams(rs []rune) map[string]struct{} {
	if len(rs) < 3 {
		return nil
	}
	out := make(map[string]struct{}, len(rs)-2)
	for i := 0; i+2 < len(rs); i++ {
		out[string(rs[i:i+3])] = struct{}{}
	}
	return out
}
func sentP4GramContainment(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	n := 0
	for g := range a {
		if _, ok := b[g]; ok {
			n++
		}
	}
	return float64(n) / float64(len(a))
}
func sentP4TitleDirectionNumberSignature(text string) string {
	lower := strings.ToLower(text)
	parts := []string{}
	for _, term := range []string{
		"涨", "跌", "增", "减", "盈", "亏", "超预期", "低于预期",
		"上调", "下调", "买入", "卖出", "增持", "减持", "利好", "利空",
		"beat", "miss", "upgrade", "downgrade", "raise", "cut", "lowered",
	} {
		if strings.Contains(lower, term) {
			parts = append(parts, term)
		}
	}
	nums := sentP4TitleNumberPattern.FindAllString(text, -1)
	sort.Strings(nums)
	return strings.Join(parts, ",") + "|" + strings.Join(nums, ",")
}
func sentP4SignaturesConflict(a, b string) bool {
	if a == b {
		return false
	}
	split := func(s string) (map[string]bool, []string) {
		p := strings.SplitN(s, "|", 2)
		w := map[string]bool{}
		for _, x := range strings.Split(p[0], ",") {
			if x != "" {
				w[x] = true
			}
		}
		var n []string
		if len(p) > 1 && p[1] != "" {
			n = strings.Split(p[1], ",")
		}
		return w, n
	}
	aw, an := split(a)
	bw, bn := split(b)
	for _, p := range [][2]string{
		{"涨", "跌"}, {"增", "减"}, {"盈", "亏"}, {"超预期", "低于预期"},
		{"上调", "下调"}, {"买入", "卖出"}, {"增持", "减持"}, {"利好", "利空"},
		{"beat", "miss"}, {"upgrade", "downgrade"}, {"raise", "cut"}, {"raise", "lowered"},
	} {
		if aw[p[0]] && bw[p[1]] || aw[p[1]] && bw[p[0]] {
			return true
		}
	}
	return len(an) > 0 && len(bn) > 0 && strings.Join(an, ",") != strings.Join(bn, ",")
}
func sentP4TitleWeightedSimHash(rs []rune) uint64 {
	var weights [64]int
	for i := 0; i+2 < len(rs); i++ {
		g := string(rs[i : i+3])
		w := 1
		if sentP4TitleEntityPattern.MatchString(g) {
			w = 4
		}
		h := uint64(14695981039346656037)
		for j := 0; j < len(g); j++ {
			h ^= uint64(g[j])
			h *= 1099511628211
		}
		for bit := 0; bit < 64; bit++ {
			if h&(uint64(1)<<bit) != 0 {
				weights[bit] += w
			} else {
				weights[bit] -= w
			}
		}
	}
	for _, entity := range sentP4TitleEntityPattern.FindAllString(strings.ToUpper(string(rs)), -1) {
		h := uint64(14695981039346656037)
		for j := 0; j < len(entity); j++ {
			h ^= uint64(entity[j])
			h *= 1099511628211
		}
		for bit := 0; bit < 64; bit++ {
			if h&(uint64(1)<<bit) != 0 {
				weights[bit] += 4
			} else {
				weights[bit] -= 4
			}
		}
	}
	var out uint64
	for bit, v := range weights {
		if v >= 0 {
			out |= uint64(1) << bit
		}
	}
	return out
}
