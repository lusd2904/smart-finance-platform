package platform

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// FIX 2026-11-22 (S4/R5c): 飞书 Webhook 防 SSRF。
// 仅允许 https://open.feishu.cn/ 与 https://open.larksuite.com/ 的机器人 hook；
// 专用 HTTP 客户端：总超时 10s、禁止重定向、不走环境代理、拨号阶段拒绝内网 / 回环 / 链路本地 / 元数据地址。
var feishuHookRE = regexp.MustCompile(`^https://open\.(feishu\.cn|larksuite\.com)/open-apis/bot/v2/hook/[A-Za-z0-9_-]{8,128}$`)

// ValidateFeishuWebhook 校验 Webhook 地址；空字符串表示未配置，视为合法。
func ValidateFeishuWebhook(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return errors.New("仅支持 https://open.feishu.cn/ 或 https://open.larksuite.com/ 的机器人 Webhook 地址")
	}
	host := strings.ToLower(u.Hostname())
	if host != "open.feishu.cn" && host != "open.larksuite.com" {
		return errors.New("仅支持 https://open.feishu.cn/ 或 https://open.larksuite.com/ 的机器人 Webhook 地址")
	}
	if !feishuHookRE.MatchString(raw) {
		return errors.New("飞书机器人 Webhook 地址格式不正确")
	}
	return nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// 100.64.0.0/10 运营商级 NAT、0.0.0.0/8、198.18.0.0/15 基准测试网段
		if v4[0] == 0 || (v4[0] == 100 && v4[1]&0xC0 == 64) || (v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)) {
			return true
		}
	}
	return false
}

func feishuDialControl(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if isBlockedIP(net.ParseIP(host)) {
		return fmt.Errorf("拒绝连接内网地址")
	}
	return nil
}

var feishuHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
			Control:   feishuDialControl,
		}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
	},
}

// readLimited 读取至多 limit 字节的响应体，防止超大响应耗尽内存。
func readLimited(r io.Reader, limit int64) []byte {
	b, _ := io.ReadAll(io.LimitReader(r, limit))
	return b
}

// normalizePushTime 把 "H:MM" / "HH:MM" / "HH:MM:SS" 规范化为 "HH:MM:SS"（R9）。
func normalizePushTime(raw string) (string, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 && len(parts) != 3 {
		return "", errors.New("推送时间格式应为 HH:MM")
	}
	vals := [3]int{}
	limits := [3]int{23, 59, 59}
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || len(p) > 2 {
			return "", errors.New("推送时间格式应为 HH:MM")
		}
		n := 0
		for _, ch := range p {
			if ch < '0' || ch > '9' {
				return "", errors.New("推送时间格式应为 HH:MM")
			}
			n = n*10 + int(ch-'0')
		}
		if n > limits[i] {
			return "", errors.New("推送时间格式应为 HH:MM")
		}
		vals[i] = n
	}
	return fmt.Sprintf("%02d:%02d:%02d", vals[0], vals[1], vals[2]), nil
}
