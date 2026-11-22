package platform

import (
	"net"
	"testing"
)

// FIX 2026-11-22 (S4/R9) 回归测试。
func TestValidateFeishuWebhookAllowlist(t *testing.T) {
	ok := []string{
		"",
		"https://open.feishu.cn/open-apis/bot/v2/hook/abcdef12-3456-7890",
		"https://open.larksuite.com/open-apis/bot/v2/hook/ABCDEFGH1234",
	}
	for _, u := range ok {
		if err := ValidateFeishuWebhook(u); err != nil {
			t.Fatalf("expected %q allowed, got %v", u, err)
		}
	}
	bad := []string{
		"http://open.feishu.cn/open-apis/bot/v2/hook/abcdef12",
		"https://open.feishu.cn.evil.com/open-apis/bot/v2/hook/abcdef12",
		"https://evil.com/open-apis/bot/v2/hook/abcdef12",
		"https://open.feishu.cn:8443/open-apis/bot/v2/hook/abcdef12",
		"https://user@open.feishu.cn/open-apis/bot/v2/hook/abcdef12",
		"https://open.feishu.cn/other/path",
		"http://sentiment-mysql:3306",
		"http://169.254.169.254/latest/meta-data",
	}
	for _, u := range bad {
		if err := ValidateFeishuWebhook(u); err == nil {
			t.Fatalf("expected %q rejected", u)
		}
	}
}

func TestIsBlockedIP(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1", "0.0.0.0"} {
		if !isBlockedIP(net.ParseIP(s)) {
			t.Fatalf("expected %s blocked", s)
		}
	}
	if isBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public IP must not be blocked")
	}
}

func TestNormalizePushTime(t *testing.T) {
	cases := map[string]string{"18:30": "18:30:00", "9:05": "09:05:00", "07:00:15": "07:00:15"}
	for in, want := range cases {
		got, err := normalizePushTime(in)
		if err != nil || got != want {
			t.Fatalf("normalizePushTime(%q)=%q,%v want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "18", "25:00", "18:60", "ab:cd", "1:2:3:4", "123:00"} {
		if _, err := normalizePushTime(in); err == nil {
			t.Fatalf("expected %q rejected", in)
		}
	}
}
