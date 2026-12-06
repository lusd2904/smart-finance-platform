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
	leadingSourceTagRe = regexp.MustCompile(`^(?:\[[^\]]{1,48}\]|【[^】]{1,48}】)\s*`)
	asciiWordRe        = regexp.MustCompile(`[a-z0-9]{2,16}`)
)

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
