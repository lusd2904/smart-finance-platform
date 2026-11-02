package jobs

import (
	"strings"
	"unicode"
)

// newsDedupKey 归一化标题：去掉空白、标点、来源前缀（【...】/[...]），取前 28 个字符。
// 多个来源转载同一条快讯时 key 相同，批内只发一次给模型（2026-11-01）。
func newsDedupKey(title string) string {
	t := strings.TrimSpace(title)
	for _, p := range [][2]string{{"【", "】"}, {"[", "]"}} {
		if strings.HasPrefix(t, p[0]) {
			if i := strings.Index(t, p[1]); i > 0 && i < 40 {
				t = t[i+len(p[1]):]
			}
		}
	}
	var b []rune
	for _, r := range t {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b = append(b, unicode.ToLower(r))
			if len(b) >= 28 {
				break
			}
		}
	}
	if len(b) < 8 {
		return ""
	}
	return string(b)
}
