package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var errProxyAddress = errors.New("请输入有效的 HTTP、HTTPS 或 SOCKS5 代理地址")

func parseProxyURL(address string) (*url.URL, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, nil
	}
	proxy, err := url.Parse(address)
	if err != nil || proxy.Hostname() == "" || strings.HasSuffix(proxy.Host, ":") ||
		(proxy.Path != "" && proxy.Path != "/") || proxy.ForceQuery || proxy.RawQuery != "" || proxy.Fragment != "" {
		return nil, errProxyAddress
	}
	switch proxy.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errProxyAddress
	}
	if port := proxy.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, errProxyAddress
		}
	}
	proxy.Path, proxy.RawPath = "", ""
	return proxy, nil
}

func newCheckinClient(proxy *url.URL) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxy)
	return &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (a *app) proxyAddress(ctx context.Context) (string, error) {
	var address string
	err := a.db.QueryRowContext(ctx, `SELECT address FROM proxy_settings WHERE id = 1`).Scan(&address)
	if err != nil {
		return "", err
	}
	return a.secrets.open(credentialProxy, address)
}

func (a *app) saveProxy(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "代理设置表单无效"})
		return
	}
	var address string
	notice := "proxy-cleared"
	if r.PostForm.Get("action") != "clear" {
		proxy, err := parseProxyURL(r.PostForm.Get("proxy_url"))
		if err != nil || proxy == nil {
			a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: errProxyAddress.Error()})
			return
		}
		if !a.public.allowsProxy(proxy.String()) {
			a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "该地址不是 VPS 批准的签到代理"})
			return
		}
		address, notice = proxy.String(), "proxy-saved"
	}
	if _, err := a.db.ExecContext(r.Context(), `UPDATE proxy_settings SET address = ? WHERE id = 1`, a.secrets.seal(credentialProxy, address)); err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, "/?notice="+notice+"#proxy", http.StatusSeeOther)
}
