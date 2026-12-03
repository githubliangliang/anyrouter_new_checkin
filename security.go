package main

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type publicConfig struct {
	origin   *url.URL
	access   *accessVerifier
	siteURLs map[string]bool
	proxy    string
}

func loadPublicConfig(origin, listen, initialProxy string) (*publicConfig, error) {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, errors.New("CHECKIN_ADDR 必须监听环回 IP，例如 127.0.0.1:8080")
	}
	if origin == "" {
		return nil, nil
	}
	address, err := parseWebURL(origin)
	if err != nil || address.Scheme != "https" || (address.Path != "" && address.Path != "/") || address.RawQuery != "" || address.ForceQuery {
		return nil, errors.New("CHECKIN_PUBLIC_ORIGIN 必须是 HTTPS 源地址，例如 https://checkin.example.com")
	}
	address.Path, address.RawPath = "", ""
	config := &publicConfig{
		origin:   address,
		siteURLs: make(map[string]bool),
	}
	if os.Getenv("CHECKIN_CF_ACCESS_REQUIRED") != "0" {
		team := strings.TrimSpace(os.Getenv("CHECKIN_CF_ACCESS_TEAM"))
		audience := strings.TrimSpace(os.Getenv("CHECKIN_CF_ACCESS_AUD"))
		if !accessTeamName.MatchString(team) || audience == "" {
			return nil, errors.New("Cloudflare Access 校验需要 CHECKIN_CF_ACCESS_TEAM 和 CHECKIN_CF_ACCESS_AUD")
		}
		client := newCheckinClient(nil)
		client.Timeout = 5 * time.Second
		config.access = &accessVerifier{issuer: "https://" + team + ".cloudflareaccess.com", audience: audience, client: client}
	}
	for _, raw := range strings.Fields(envOr("CHECKIN_ALLOWED_SITE_URLS", "https://anyrouter.top https://agentrouter.org")) {
		address, err := parseWebURL(raw)
		if err != nil || address.Scheme != "https" || address.RawQuery != "" || address.ForceQuery {
			return nil, errors.New("CHECKIN_ALLOWED_SITE_URLS 必须包含以空格分隔的 HTTPS 基础地址")
		}
		config.siteURLs[strings.TrimRight(address.String(), "/")] = true
	}
	proxy, err := parseProxyURL(initialProxy)
	if err != nil {
		return nil, errProxyAddress
	}
	if proxy != nil {
		config.proxy = proxy.String()
	}
	return config, nil
}

func (p *publicConfig) guard(w http.ResponseWriter, r *http.Request) bool {
	if p == nil {
		return true
	}
	if !strings.EqualFold(r.Host, p.origin.Host) {
		http.Error(w, "访问域名无效", http.StatusMisdirectedRequest)
		return false
	}
	w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	if p.access != nil && !p.access.valid(r.Context(), r.Header.Get("Cf-Access-Jwt-Assertion")) {
		http.Error(w, "需要通过 Cloudflare Access 验证", http.StatusForbidden)
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		origin := r.Header.Get("Origin")
		if origin != p.origin.String() && (origin != "" || r.Header.Get("Sec-Fetch-Site") != "same-origin") {
			http.Error(w, "请求来源无效", http.StatusForbidden)
			return false
		}
	}
	return true
}

func (p *publicConfig) allowsSite(address string) bool {
	return p == nil || p.siteURLs[address]
}

func (p *publicConfig) allowsProxy(address string) bool {
	return p == nil || address == p.proxy
}

func (p *publicConfig) allowsWebhook(address *url.URL) bool {
	return p == nil || (address.Scheme == "https" && strings.EqualFold(address.Host, "oapi.dingtalk.com") &&
		address.EscapedPath() == "/robot/send" && address.Query().Get("access_token") != "")
}

type loginLimiter struct {
	mu       sync.Mutex
	count    int
	deadline time.Time
}

func (l *loginLimiter) take(now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !now.Before(l.deadline) {
		l.count = 0
		l.deadline = now.Add(5 * time.Minute)
	}
	if l.count >= 5 {
		return l.deadline.Sub(now)
	}
	l.count++
	return 0
}

func (l *loginLimiter) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.count, l.deadline = 0, time.Time{}
}
