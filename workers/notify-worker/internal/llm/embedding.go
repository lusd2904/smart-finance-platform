package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"math/bits"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

var (
	securitySymbolRe   = regexp.MustCompile(`(?:\$([A-Za-z]{1,5})\b|\b([A-Za-z]{1,5})\.(US)\b|\b([0-9]{4,5})\.(HK)\b|\b([0-9]{6})\.(SH|SZ|BJ)\b|\b(US|HK|CN):([A-Za-z0-9]{1,6})\b)`)
	standaloneUSCodeRe = regexp.MustCompile(`\b(?:AMD|ARM|IBM|TSM|NIO|GM|MU|GE|UBS)\b`)
	leadingSourceTagRe = regexp.MustCompile(`^(?:\[[^\]]{1,48}\]|【[^】]{1,48}】)\s*`)
	asciiWordRe        = regexp.MustCompile(`[a-z0-9]{2,16}`)
)

var bilingualEntityAliases = []struct {
	aliases []string
	anchor  string
}{
	{[]string{"英伟达", "NVIDIA"}, "US:NVDA"}, {[]string{"苹果", "APPLE"}, "US:AAPL"},
	{[]string{"特斯拉", "TESLA"}, "US:TSLA"}, {[]string{"微软", "MICROSOFT"}, "US:MSFT"},
	{[]string{"腾讯", "TENCENT"}, "HK:0700"}, {[]string{"阿里巴巴", "阿里", "ALIBABA", "BABA"}, "DUAL:BABA_9988"},
	{[]string{"台积电", "TSMC"}, "US:TSM"}, {[]string{"宁德时代", "CATL"}, "CN:300750"},
	{[]string{"比亚迪", "BYD"}, "DUAL:BYD"}, {[]string{"茅台", "MOUTAI"}, "CN:600519"},
	{[]string{"美团", "MEITUAN"}, "HK:3690"},
}

// DirectoryInstrument describes one security from the live market directory.
type DirectoryInstrument struct {
	Market string
	Symbol string
	Name   string
}

// EntityAnchorDirectory is immutable after construction and safe for concurrent reads.
type EntityAnchorDirectory struct {
	aliases map[string][]string
	trie    []anchorTrieNode
}

type anchorTrieNode struct {
	next    map[rune]int
	fail    int
	outputs []string
}

var directoryGenericAliases = map[string]struct{}{
	"集团": {}, "控股": {}, "股份": {}, "科技": {}, "中国": {}, "国际": {},
	"公司": {}, "有限": {}, "有限公司": {}, "股份有限公司": {},
	"BANK": {}, "HOLDING": {}, "HOLDINGS": {}, "GROUP": {}, "TECH": {},
	"CHINA": {}, "INTERNATIONAL": {}, "TECHNOLOGY": {}, "TECHNOLOGIES": {},
	"INC.": {}, "INCORPORATED": {}, "CORP.": {}, "CORPORATION": {},
	"LTD.": {}, "LIMITED": {}, "CO.": {}, "PLC": {},
}

func normalizeDirectoryMarket(market string) string {
	m := strings.ToUpper(strings.TrimSpace(market))
	switch m {
	case "SH", "SZ", "BJ":
		return "CN"
	case "CN", "US", "HK":
		return m
	default:
		return ""
	}
}

func directoryNameAliases(name string) []string {
	name = strings.TrimSpace(name)
	seen := map[string]struct{}{}
	add := func(v string) {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "" {
			return
		}
		if _, bad := directoryGenericAliases[v]; bad {
			return
		}
		han, letters := 0, 0
		for _, r := range v {
			if unicode.Is(unicode.Han, r) {
				han++
			}
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				letters++
			}
		}
		if letters < 2 || (han > 0 && han < 2) || (isASCIIName(v) && letters < 4) {
			return
		}
		seen[v] = struct{}{}
	}
	add(name)
	stripped := strings.ToUpper(name)
	for {
		previous := stripped
		for _, suffix := range []string{"股份有限公司", "有限公司", "控股", "集团", "股份", "科技", "-SW", "-W", "-B", "INC.", "INCORPORATED", "CORP.", "CORPORATION", "LTD.", "LIMITED", "CO.", "PLC", "BANK", "HOLDINGS", "HOLDING", "GROUP", "TECHNOLOGY", "TECHNOLOGIES", "TECH"} {
			if !strings.HasSuffix(stripped, suffix) {
				continue
			}
			cut := len(stripped) - len(suffix)
			// English legal suffixes are separate words, never a tail inside a name.
			if isASCIIName(suffix) && suffix[0] != '-' && cut > 0 && isASCIIAlnum(stripped[cut-1]) {
				continue
			}
			stripped = strings.TrimRight(strings.TrimSpace(stripped[:cut]), ",，. ")
			add(stripped)
			break
		}
		if previous == stripped {
			break
		}
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	return out
}

func isASCIIName(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

func NewEntityAnchorDirectory(insts []DirectoryInstrument) *EntityAnchorDirectory {
	d := &EntityAnchorDirectory{aliases: map[string][]string{}, trie: []anchorTrieNode{{next: map[rune]int{}}}}
	for _, inst := range insts {
		m := normalizeDirectoryMarket(inst.Market)
		if m == "" {
			continue
		}
		sym := CanonicalizeSymbol(inst.Symbol, m)
		if sym == "" {
			continue
		}
		anchor := m + ":" + sym
		for _, alias := range directoryNameAliases(inst.Name) {
			d.aliases[alias] = append(d.aliases[alias], anchor)
		}
	}
	for key, values := range d.aliases {
		seen := map[string]struct{}{}
		uniq := values[:0]
		for _, v := range values {
			if _, ok := seen[v]; !ok {
				seen[v] = struct{}{}
				uniq = append(uniq, v)
			}
		}
		sort.Strings(uniq)
		d.aliases[key] = uniq
		state := 0
		for _, r := range key {
			next, ok := d.trie[state].next[r]
			if !ok {
				next = len(d.trie)
				d.trie[state].next[r] = next
				d.trie = append(d.trie, anchorTrieNode{next: map[rune]int{}})
			}
			state = next
		}
		d.trie[state].outputs = append(d.trie[state].outputs, key)
	}
	d.buildFailureLinks()
	return d
}

func (d *EntityAnchorDirectory) buildFailureLinks() {
	queue := make([]int, 0, len(d.trie))
	for _, child := range d.trie[0].next {
		queue = append(queue, child)
	}
	for head := 0; head < len(queue); head++ {
		state := queue[head]
		for r, child := range d.trie[state].next {
			queue = append(queue, child)
			fail := d.trie[state].fail
			for fail != 0 {
				if next, ok := d.trie[fail].next[r]; ok {
					fail = next
					break
				}
				fail = d.trie[fail].fail
			}
			if next, ok := d.trie[fail].next[r]; ok && next != child {
				d.trie[child].fail = next
			}
			d.trie[child].outputs = append(d.trie[child].outputs, d.trie[d.trie[child].fail].outputs...)
		}
	}
}

func ExtractEntityAnchorsWithDir(text string, dir *EntityAnchorDirectory) []string {
	anchors := map[string]struct{}{}
	for _, a := range extractEntityAnchorsBase(text) {
		anchors[a] = struct{}{}
	}
	if dir != nil {
		upper := strings.ToUpper(text)
		state := 0
		matched := map[string]bool{}
		upperRunes := []rune(upper)
		for pos, r := range upperRunes {
			for state != 0 {
				if _, ok := dir.trie[state].next[r]; ok {
					break
				}
				state = dir.trie[state].fail
			}
			if next, ok := dir.trie[state].next[r]; ok {
				state = next
			}
			for _, alias := range dir.trie[state].outputs {
				start := pos + 1 - len([]rune(alias))
				if directoryAliasBoundaryAt(upperRunes, start, pos+1, alias) {
					matched[alias] = true
				}
			}
		}
		for alias := range matched {
			if !directoryAliasAllowed(upper, alias) {
				continue
			}
			for _, v := range dir.aliases[alias] {
				anchors[v] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(anchors))
	for a := range anchors {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func directoryAliasBoundaryAt(text []rune, start, end int, alias string) bool {
	if !isASCIIName(alias) {
		return true
	}
	leftOK := start == 0 || (text[start-1] <= unicode.MaxASCII && !isASCIIAlnum(byte(text[start-1])) && text[start-1] != '_')
	rightOK := end == len(text) || (text[end] <= unicode.MaxASCII && !isASCIIAlnum(byte(text[end])) && text[end] != '_')
	return leftOK && rightOK
}

func directoryAliasAllowed(text, alias string) bool {
	ambiguous := map[string]bool{"苹果": true, "小米": true, "长城": true, "平安": true}
	if !ambiguous[alias] {
		return true
	}
	for _, term := range []string{"股票", "公司", "集团", "股份", "财报", "业绩", "股价", "公告", "收购", "营收", "利润", "上市", "银行", "汽车", "科技"} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func containsAlias(upper, aliasUpper string) bool {
	if aliasUpper == "" {
		return false
	}
	asciiOnly := true
	for i := 0; i < len(aliasUpper); i++ {
		if aliasUpper[i] > 127 {
			asciiOnly = false
			break
		}
	}
	if !asciiOnly {
		return strings.Contains(upper, aliasUpper)
	}
	for start := 0; start < len(upper); {
		idx := strings.Index(upper[start:], aliasUpper)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(aliasUpper)
		leftOK := pos == 0 || !isASCIIAlnum(upper[pos-1])
		rightOK := end == len(upper) || !isASCIIAlnum(upper[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
	return false
}

// ExtractEntityAnchors returns normalized security identifiers and bilingual aliases.
func ExtractEntityAnchors(text string) []string {
	return ExtractEntityAnchorsWithDir(text, nil)
}

func extractEntityAnchorsBase(text string) []string {
	upper := strings.ToUpper(text)
	anchors := map[string]struct{}{}
	for _, code := range standaloneUSCodeRe.FindAllString(upper, -1) {
		anchors["US:"+code] = struct{}{}
	}
	for _, match := range securitySymbolRe.FindAllStringSubmatch(upper, -1) {
		switch {
		case match[1] != "":
			anchors["US:"+match[1]] = struct{}{}
		case match[2] != "" && match[3] == "US":
			anchors["US:"+match[2]] = struct{}{}
		case match[4] != "" && match[5] == "HK":
			code := match[4]
			if len(code) == 5 && code[0] == '0' {
				code = code[1:]
			}
			anchors["HK:"+code] = struct{}{}
		case match[6] != "" && match[7] != "":
			anchors["CN:"+match[6]] = struct{}{}
		case match[8] != "" && match[9] != "":
			code := match[9]
			if match[8] == "HK" && len(code) == 5 && code[0] == '0' {
				code = code[1:]
			}
			anchors[match[8]+":"+code] = struct{}{}
		}
	}
	for _, entry := range bilingualEntityAliases {
		for _, alias := range entry.aliases {
			if containsAlias(upper, strings.ToUpper(alias)) && directoryAliasAllowed(upper, strings.ToUpper(alias)) {
				anchors[entry.anchor] = struct{}{}
				break
			}
		}
	}
	out := make([]string, 0, len(anchors))
	for anchor := range anchors {
		out = append(out, anchor)
	}
	sort.Strings(out)
	return out
}

// ExtractEventTopicTags maps common English and Chinese event language to shared labels.
// Opposite-polarity actions (e.g. guidance_up vs guidance_down, rating_upgrade vs rating_downgrade,
// insider_buy vs insider_sell) are separated so opposing stories never merge into one cluster.
func ExtractEventTopicTags(text string) []string {
	s := strings.ToLower(text)
	terms := map[string][]string{
		"earnings_beat":      {"beat", "beats", "超预期", "业绩优于", "盈利超"},
		"earnings_miss":      {"miss", "misses", "低于预期", "不及预期", "业绩下滑", "盈利预警"},
		"guidance_up":        {"raise guidance", "raises guidance", "raised guidance", "guidance raised", "raised outlook", "raises outlook", "raise outlook", "上调指引", "预期上调", "上调业绩指引", "上调展望"},
		"guidance_down":      {"cut guidance", "cuts guidance", "lowered guidance", "lowers guidance", "lower guidance", "guidance cut", "guidance lowered", "lowered outlook", "cuts outlook", "下调指引", "下调业绩指引", "下调展望", "预期下调"},
		"regulatory_probe":   {"probe", "investigation", "antitrust", "regulatory", "立案调查", "反垄断", "监管调查", "调查"},
		"litigation":         {"lawsuit", "litigation", "sued", "诉讼", "起诉", "被告"},
		"buyback":            {"buyback", "repurchase", "回购"},
		"ma":                 {"merger", "acquisition", "takeover", "并购", "收购", "合并"},
		"delisting_risk":     {"delist", "delisting", "退市", "摘牌"},
		"supply_chain":       {"supply chain", "supplier", "shortage", "供应链", "供应商", "缺货", "断供"},
		"product_launch":     {"launch", "unveils", "release", "发布", "推出"},
		"dividend":           {"dividend", "distribution", "分红", "派息"},
		"shareholder_reduce": {"stake sale", "sell shares", "shareholder reduction", "大股东减持", "拟减持", "清仓减持", "出售股份"},
		"insider_buy":        {"insider buying", "insider purchase", "高管增持", "增持", "増持"},
		"insider_sell":       {"insider selling", "insider sale", "高管减持", "减持"},
		"rating_upgrade":     {"upgrade", "upgraded", "upgrades", "price target raised", "raised price target", "上调评级", "上调目标价"},
		"rating_downgrade":   {"downgrade", "downgraded", "downgrades", "price target cut", "lowered price target", "cut price target", "下调评级", "下调目标价"},
		"rating_init":        {"initiates coverage", "initiated coverage", "首次覆盖"},
		"capital_raise":      {"secondary offering", "private placement", "convertible", "定向增发", "定增", "配股", "可转债", "增发"},
		"management_change":  {"resign", "step down", "appointed", "ceo transition", "辞职", "卸任", "换帅", "任命", "新任ceo", "新任董事长"},
		"clinical_approval":  {"fda approval", "phase 3", "clinical trial", "获批", "临床试验", "新药", "突破性疗法"},
		"contract_order":     {"contract win", "major order", "awarded contract", "中标", "重大合同", "中选", "战略合作协议", "定点通知"},
	}
	found := make(map[string]bool)
	for tag, needles := range terms {
		for _, needle := range needles {
			if strings.Contains(s, strings.ToLower(needle)) {
				found[tag] = true
				break
			}
		}
	}
	if !found["guidance_up"] && !found["guidance_down"] {
		hasGuidanceWord := containsAnySubstring(s, "guidance", "outlook", "forecast", "指引", "展望")
		if hasGuidanceWord {
			hasUp := containsAnySubstring(s, "raise", "raises", "raised", "boost", "boosted", "higher", "上调", "提高", "调高")
			hasDown := containsAnySubstring(s, "cut", "cuts", "lower", "lowers", "lowered", "slash", "slashed", "trim", "trimmed", "下调", "调低", "调降")
			if hasUp && !hasDown {
				found["guidance_up"] = true
			} else if hasDown && !hasUp {
				found["guidance_down"] = true
			} else {
				found["guidance_neutral"] = true
			}
		}
	}
	if !found["rating_upgrade"] && !found["rating_downgrade"] {
		hasRatingWord := containsAnySubstring(s, "rating", "price target", "评级", "目标价")
		if hasRatingWord {
			hasUp := containsAnySubstring(s, "raise", "raises", "raised", "boost", "higher", "上调", "提高", "调高")
			hasDown := containsAnySubstring(s, "cut", "cuts", "lower", "lowers", "lowered", "slash", "下调", "调低", "调降")
			if hasUp && !hasDown {
				found["rating_upgrade"] = true
			} else if hasDown && !hasUp {
				found["rating_downgrade"] = true
			}
		}
	}
	out := make([]string, 0, len(found))
	for tag := range found {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

func containsAnySubstring(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

var opposingTopicPairs = [][2]string{
	{"earnings_beat", "earnings_miss"},
	{"guidance_up", "guidance_down"},
	{"rating_upgrade", "rating_downgrade"},
	{"insider_buy", "insider_sell"},
	{"insider_buy", "shareholder_reduce"},
}

// HasOpposingTopicTags reports whether two event topic sets express opposite
// directional polarity on the same financial dimension.
func HasOpposingTopicTags(topicsA, topicsB []string) bool {
	if len(topicsA) == 0 || len(topicsB) == 0 {
		return false
	}
	setA := make(map[string]bool, len(topicsA))
	for _, t := range topicsA {
		setA[t] = true
	}
	setB := make(map[string]bool, len(topicsB))
	for _, t := range topicsB {
		setB[t] = true
	}
	for _, pair := range opposingTopicPairs {
		pos, neg := pair[0], pair[1]
		if (setA[pos] && !setA[neg] && setB[neg] && !setB[pos]) ||
			(setA[neg] && !setA[pos] && setB[pos] && !setB[neg]) {
			return true
		}
	}
	return false
}

// CrossLingualClusterScore scores same-entity, same-topic news within a 24-hour window.
func CrossLingualClusterScore(anchorsA, topicsA, anchorsB, topicsB []string, timeGapHours float64) float64 {
	if timeGapHours < 0 {
		timeGapHours = -timeGapHours
	}
	if timeGapHours > 24 || HasOpposingTopicTags(topicsA, topicsB) {
		return 0
	}
	sharedAnchors, sharedTopics := 0, 0
	for _, a := range anchorsA {
		for _, b := range anchorsB {
			if a == b {
				sharedAnchors++
				break
			}
		}
	}
	for _, a := range topicsA {
		for _, b := range topicsB {
			if a == b {
				sharedTopics++
				break
			}
		}
	}
	if sharedAnchors == 0 || sharedTopics == 0 {
		return 0
	}
	score := 0.82
	if sharedAnchors >= 2 {
		score += 0.08
	}
	if sharedTopics >= 2 {
		score += 0.04
	}
	score -= timeGapHours * 0.0017
	if score > 0.96 {
		score = 0.96
	}
	return score
}

// Embed requests OpenAI-compatible dense embeddings for texts.
func (c *Client) Embed(ctx context.Context, baseURL, apiKey, model string, texts []string) ([][]float32, error) {
	if c == nil || c.http == nil {
		c = NewClient()
	}
	if len(texts) == 0 {
		return nil, nil
	}
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u = strings.TrimSuffix(u, "/chat/completions")
	if !strings.HasSuffix(u, "/embeddings") {
		u += "/embeddings"
	}
	payload := map[string]interface{}{
		"model": model,
		"input": texts,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	rawBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rerr != nil {
		return nil, fmt.Errorf("read embeddings response: %w", rerr)
	}
	if resp.StatusCode >= 400 {
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Body: TruncateRunes(string(rawBytes), 400)}
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		return nil, fmt.Errorf("decode embeddings json: %w", err)
	}
	if len(parsed.Data) == 0 {
		return nil, fmt.Errorf("empty embeddings data")
	}
	sort.Slice(parsed.Data, func(i, j int) bool { return parsed.Data[i].Index < parsed.Data[j].Index })
	out := make([][]float32, len(texts))
	for _, item := range parsed.Data {
		if item.Index >= 0 && item.Index < len(out) {
			out[item.Index] = item.Embedding
		}
	}
	return out, nil
}

func cleanSemanticText(text string) string {
	s := strings.TrimSpace(text)
	for i := 0; i < 3; i++ {
		next := strings.TrimSpace(leadingSourceTagRe.ReplaceAllString(s, ""))
		if next == s {
			break
		}
		s = next
	}
	return s
}

func semanticTokens(text string) []string {
	s := strings.ToLower(cleanSemanticText(text))
	if s == "" {
		return nil
	}
	tokens := make([]string, 0, 48)
	var cjkRunes []rune
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			cjkRunes = append(cjkRunes, r)
		} else if len(cjkRunes) > 0 {
			for i := 0; i+1 < len(cjkRunes); i++ {
				tokens = append(tokens, string(cjkRunes[i:i+2]))
			}
			for i := 0; i+2 < len(cjkRunes); i++ {
				tokens = append(tokens, string(cjkRunes[i:i+3]))
			}
			cjkRunes = cjkRunes[:0]
		}
	}
	if len(cjkRunes) > 0 {
		for i := 0; i+1 < len(cjkRunes); i++ {
			tokens = append(tokens, string(cjkRunes[i:i+2]))
		}
		for i := 0; i+2 < len(cjkRunes); i++ {
			tokens = append(tokens, string(cjkRunes[i:i+3]))
		}
	}
	words := asciiWordRe.FindAllString(s, -1)
	tokens = append(tokens, words...)
	for i := 0; i+1 < len(words); i++ {
		tokens = append(tokens, words[i]+"_"+words[i+1])
	}
	if len(tokens) == 0 {
		var compact []rune
		for _, r := range s {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				compact = append(compact, r)
			}
		}
		for i := 0; i+1 < len(compact); i++ {
			tokens = append(tokens, string(compact[i:i+2]))
		}
	}
	return tokens
}

func fnvHash64(tok string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(tok))
	return h.Sum64()
}

// ComputeSimHash64 computes a 64-bit semantic fingerprint over local CJK/ASCII n-grams.
func ComputeSimHash64(text string) uint64 {
	toks := semanticTokens(text)
	if len(toks) == 0 {
		return 0
	}
	var weights [64]int
	for _, tok := range toks {
		hv := fnvHash64(tok)
		for b := 0; b < 64; b++ {
			if (hv>>uint(b))&1 == 1 {
				weights[b]++
			} else {
				weights[b]--
			}
		}
	}
	var fp uint64
	for b := 0; b < 64; b++ {
		if weights[b] > 0 {
			fp |= uint64(1) << uint(b)
		}
	}
	return fp
}

// HammingDistance64 returns the bit distance between two 64-bit SimHash fingerprints.
func HammingDistance64(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// SparseNgramVector builds an L2-normalized local n-gram TF vector for similarity fallback.
func SparseNgramVector(text string) map[string]float64 {
	toks := semanticTokens(text)
	if len(toks) == 0 {
		return nil
	}
	vec := make(map[string]float64, len(toks))
	for _, tok := range toks {
		vec[tok]++
	}
	var sumSq float64
	for _, v := range vec {
		sumSq += v * v
	}
	if sumSq <= 0 {
		return nil
	}
	inv := 1.0 / math.Sqrt(sumSq)
	for k, v := range vec {
		vec[k] = v * inv
	}
	return vec
}

// CosineSimSparse computes cosine similarity between two sparse vectors.
func CosineSimSparse(a, b map[string]float64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	var dot, normA, normB float64
	for k, va := range a {
		normA += va * va
		if vb, ok := b[k]; ok {
			dot += va * vb
		}
	}
	for _, vb := range b {
		normB += vb * vb
	}
	if normA <= 0 || normB <= 0 {
		return 0
	}
	sim := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if sim < 0 {
		return 0
	}
	if sim > 1 {
		return 1
	}
	return sim
}

// CosineSimFloat32 computes cosine similarity between two dense embedding vectors.
func CosineSimFloat32(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		va := float64(a[i])
		vb := float64(b[i])
		dot += va * vb
		na += va * va
		nb += vb * vb
	}
	if na <= 0 || nb <= 0 {
		return 0
	}
	sim := dot / (math.Sqrt(na) * math.Sqrt(nb))
	if sim < -1 {
		return -1
	}
	if sim > 1 {
		return 1
	}
	return sim
}
