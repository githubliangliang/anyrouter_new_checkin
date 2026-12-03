package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

var (
	errLoginVerification = errors.New(verificationMessage)
	errLoginSecondFactor = errors.New("站点要求登录二次验证，请改用访问令牌或前往站点完成签到")
)

type browserSession struct {
	AccessToken string
	SessionID   string
	Cookie      string
	APIUser     string
}

func siteOrigin(address string) (string, error) {
	u, err := parseWebURL(address)
	if err != nil {
		return "", err
	}
	host := strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	return u.Scheme + "://" + host, nil
}

// This is the ordinary site login form, including its email tab when present.
const submitLoginForm = `(origin, email, secret) => {
	if (location.origin !== new URL(origin).origin) return "other-origin";
	const visible = el => el && el.getClientRects().length && getComputedStyle(el).visibility === "visible";
	const firstVisible = (selector, root = document) => [...root.querySelectorAll(selector)].find(visible);
	if (firstVisible('iframe[src*="captcha"], iframe[src*="turnstile"], .nc-container, #nocaptcha')) {
		return "verification";
	}
	const user = firstVisible('#username, input[name="username"], input[name="email"], input[type="email"]');
	const password = firstVisible('input[type="password"]');
	if (!user || !password) {
		if (/verify you are human|人机验证|请进行验证/i.test(document.body?.innerText || "")) return "verification";
		const entry = [...document.querySelectorAll('button, [role="tab"]')].find(el =>
			visible(el) && !el.closest('form') &&
			(el.querySelector('.semi-icon-mail, [aria-label="mail"]') ||
			 /邮箱或用户名|使用.*邮箱|邮箱登录|sign in with email|email or username/i.test(el.textContent)));
		if (entry && !entry.dataset.checkinOpened) {
			entry.dataset.checkinOpened = "true";
			entry.click();
		}
		return false;
	}
	const form = user.form;
	if (!form || password.form !== form) return false;
	const submit = firstVisible('button[type="submit"], input[type="submit"]', form) || firstVisible('button:not([type])', form);
	if (!submit) return false;
	const action = submit.getAttribute("formaction") || form.getAttribute("action") || location.href;
	if (new URL(action, document.baseURI).origin !== location.origin) return "other-origin";
	const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set;
	let changed = false;
	for (const [field, value] of [[user, email], [password, secret]]) {
		if (field.value === value) continue;
		setValue.call(field, value);
		field.dispatchEvent(new Event("input", {bubbles: true}));
		field.dispatchEvent(new Event("change", {bubbles: true}));
		changed = true;
	}
	if (changed || submit.disabled) return false;
	submit.click();
	return "submitted";
}`

func (a *app) browserLogin(ctx context.Context, item account, target site, proxy *url.URL, origin string) (browserSession, error) {
	browser, closeBrowser, err := a.openLoginBrowser(ctx, proxy)
	if err != nil {
		return browserSession{}, err
	}
	defer closeBrowser()
	return loginInBrowser(browser, item, target, proxy, origin)
}

func (a *app) openLoginBrowser(ctx context.Context, proxy *url.URL) (context.Context, func(), error) {
	options := append([]chromedp.ExecAllocatorOption(nil), chromedp.DefaultExecAllocatorOptions[:]...)
	if a.chromePath != "" {
		options = append(options, chromedp.ExecPath(a.chromePath))
	}
	options = append(options, chromedp.Env(
		"CHECKIN_ADMIN_PASSWORD=", "CHECKIN_ADMIN_PASSWORD_FILE=", "CHECKIN_DATA_KEY_FILE=", "CREDENTIALS_DIRECTORY=",
		"CHECKIN_PROXY_URL=", "HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=", "http_proxy=", "https_proxy=", "all_proxy=",
	))
	if proxy == nil {
		options = append(options, chromedp.Flag("no-proxy-server", true))
	} else {
		address := *proxy
		address.User = nil
		if address.Scheme == "socks5h" {
			address.Scheme = "socks5"
		}
		if address.Scheme == "socks5" && proxy.User != nil {
			return nil, nil, errors.New("Chromium 的 SOCKS5 浏览器登录需要无身份认证的代理，请使用 HTTP/HTTPS 代理或更新代理设置")
		}
		options = append(options, chromedp.ProxyServer(address.String()))
	}
	allocator, stopAllocator := chromedp.NewExecAllocator(ctx, options...)
	browser, closeBrowser := chromedp.NewContext(allocator)
	return browser, func() {
		closeBrowser()
		stopAllocator()
	}, nil
}

func loginInBrowser(browser context.Context, item account, target site, proxy *url.URL, origin string) (browserSession, error) {
	var proxyCredentials *url.Userinfo
	if proxy != nil {
		proxyCredentials = proxy.User
	}
	listenBrowserRequests(browser, origin, proxyCredentials)
	responses := listenLoginResponses(browser, target.URL, origin)
	if err := chromedp.Run(browser, network.Enable(), fetch.Enable().WithHandleAuthRequests(proxyCredentials != nil)); err != nil {
		return browserSession{}, errors.New("无法启动 Chromium，请检查 CHECKIN_CHROME_PATH 和浏览器运行依赖")
	}
	login, stopLogin := context.WithTimeout(browser, 60*time.Second)
	defer stopLogin()
	path := "/login"
	if target.Profile == "anyrouter" {
		path = "/sign-in"
	}
	var formStatus string
	err := chromedp.Run(login, chromedp.Navigate(target.URL+path),
		chromedp.PollFunction(submitLoginForm, &formStatus, chromedp.WithPollingArgs(origin, item.Login, item.Secret)))
	if err != nil {
		return browserSession{}, fmt.Errorf("无法完成浏览器登录，请检查站点登录表单 %s、网络或代理", path)
	}
	switch formStatus {
	case "verification":
		return browserSession{}, errLoginVerification
	case "other-origin":
		return browserSession{}, errors.New("登录页面或表单跳转到其他源，已停止提交凭据")
	}
	if formStatus != "submitted" {
		return browserSession{}, errors.New("未找到可提交的账号登录表单")
	}

	auth, err := awaitLogin(login, responses)
	if err != nil {
		return browserSession{}, err
	}
	if auth.AccessToken != "" || target.Profile == "anyrouter" {
		return auth, nil
	}
	var cookies []*network.Cookie
	err = chromedp.Run(login, chromedp.ActionFunc(func(current context.Context) error {
		var err error
		cookies, err = network.GetCookies().WithURLs([]string{target.URL + userInfoPath}).Do(current)
		return err
	}))
	if err == nil {
		for _, cookie := range cookies {
			if cookie.Name == "session" && cookie.Value != "" {
				session := &http.Cookie{Name: cookie.Name, Value: cookie.Value}
				if session.Valid() == nil {
					auth.Cookie = session.String()
					return auth, nil
				}
			}
		}
	}
	return browserSession{}, errors.New("站点登录未建立有效的 session，请检查账号或在浏览器完成登录")
}

func (a *app) anyRouterBrowserCheckin(ctx context.Context, item account, target site, proxy *url.URL) result {
	origin, err := siteOrigin(target.URL)
	if err != nil {
		return result{Status: "failed", Message: "站点基础地址无效"}
	}
	browser, closeBrowser, err := a.openLoginBrowser(ctx, proxy)
	if err != nil {
		return result{Status: "failed", Message: err.Error()}
	}
	defer closeBrowser()
	auth, err := loginInBrowser(browser, item, target, proxy, origin)
	if errors.Is(err, errLoginVerification) || errors.Is(err, errLoginSecondFactor) {
		return result{Status: "verification", Message: err.Error()}
	}
	if err != nil {
		return result{Status: "failed", Message: err.Error()}
	}
	headers := map[string]string{
		"Accept": "application/json", "Content-Type": "application/json", "X-Requested-With": "XMLHttpRequest",
	}
	if auth.AccessToken != "" {
		headers["Authorization"] = "Bearer " + auth.AccessToken
	}
	if auth.APIUser != "" {
		headers["New-Api-User"] = auth.APIUser
	}
	outcome := runNewAPICheckin(target.Profile, auth.AccessToken == "", func(method, path string) (int, checkinResponse, error) {
		return browserCheckinRequest(browser, method, target.URL+path, headers)
	})
	if auth.AccessToken != "" && (outcome.Status == "success" || outcome.Status == "already") {
		if auth.SessionID != "" {
			headers["X-Auth-Session"] = auth.SessionID
		}
		logout, stop := context.WithTimeout(browser, 5*time.Second)
		defer stop()
		_, _, _ = browserCheckinRequest(logout, http.MethodPost, target.URL+"/api/user/auth/logout", headers)
	}
	return outcome
}

func browserCheckinRequest(ctx context.Context, method, address string, headers map[string]string) (int, checkinResponse, error) {
	const request = `async (method, address, headers) => {
		const url = new URL(address);
		if (url.origin !== location.origin) throw new Error("unexpected origin");
		const response = await fetch(url, {method, headers, credentials: "same-origin", redirect: "error", cache: "no-store"});
		const challenge = response.headers.get("Cf-Mitigated") || "";
		const denial = response.headers.get("X-Tengine-Error") || "";
		const blocked = challenge.toLowerCase() === "challenge" || denial.toLowerCase().startsWith("denied");
		return {status: response.status, path: url.pathname, challenge, denial, body: blocked ? "" : await response.text()};
	}`
	args, err := json.Marshal([]any{method, address, headers})
	if err != nil {
		return 0, checkinResponse{}, err
	}
	var response struct {
		Status    int    `json:"status"`
		Path      string `json:"path"`
		Challenge string `json:"challenge"`
		Denial    string `json:"denial"`
		Body      string `json:"body"`
	}
	err = chromedp.Run(ctx, chromedp.Evaluate("("+request+")(..."+string(args)+")", &response,
		func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }))
	if err != nil {
		return 0, checkinResponse{}, err
	}
	payload, err := decodeCheckinResponse(strings.NewReader(response.Body), method, response.Path, response.Challenge, response.Denial)
	return response.Status, payload, err
}

type browserLoginResponse struct {
	requestID network.RequestID
	status    int
	challenge bool
	denied    bool
	login     bool
}

func listenLoginResponses(ctx context.Context, baseURL, origin string) <-chan browserLoginResponse {
	base, _ := url.Parse(baseURL)
	responses := make(chan browserLoginResponse, 8)
	pending := make(map[network.RequestID]browserLoginResponse)
	chromedp.ListenTarget(ctx, func(event any) {
		switch event := event.(type) {
		case *network.EventResponseReceived:
			address, err := url.Parse(event.Response.URL)
			if err != nil || (address.Path != base.Path+"/api/user/login" && address.Path != base.Path+userInfoPath) {
				return
			}
			actualOrigin, err := siteOrigin(event.Response.URL)
			if err != nil || actualOrigin != origin {
				return
			}
			response := browserLoginResponse{
				requestID: event.RequestID, status: int(event.Response.Status),
				login: address.Path == base.Path+"/api/user/login",
			}
			for key, value := range event.Response.Headers {
				header, _ := value.(string)
				if strings.EqualFold(key, "Cf-Mitigated") && strings.EqualFold(header, "challenge") {
					response.challenge = true
				}
				if strings.EqualFold(key, "X-Tengine-Error") && strings.HasPrefix(strings.ToLower(header), "denied") {
					response.denied = true
				}
			}
			pending[event.RequestID] = response
		case *network.EventLoadingFinished:
			if response, ok := pending[event.RequestID]; ok {
				delete(pending, event.RequestID)
				select {
				case responses <- response:
				default:
				}
			}
		case *network.EventLoadingFailed:
			delete(pending, event.RequestID)
		}
	})
	return responses
}

func parsePositiveID(value json.Number) string {
	id, err := value.Int64()
	if err != nil || id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func awaitLogin(ctx context.Context, responses <-chan browserLoginResponse) (browserSession, error) {
	for {
		select {
		case <-ctx.Done():
			return browserSession{}, errors.New("站点未确认浏览器登录，请检查账号凭据或是否需要手动验证")
		case response := <-responses:
			if response.challenge {
				return browserSession{}, errLoginVerification
			}
			if response.denied {
				if response.login {
					return browserSession{}, fmt.Errorf("站点安全策略拦截了 POST /api/user/login（HTTP %d），请打开站点网页签到", response.status)
				}
				continue
			}
			var body []byte
			err := chromedp.Run(ctx, chromedp.ActionFunc(func(current context.Context) error {
				var err error
				body, err = network.GetResponseBody(response.requestID).Do(current)
				return err
			}))
			var payload struct {
				checkinResponse
				Data struct {
					ID                  json.Number `json:"id"`
					AccessToken         string      `json:"access_token"`
					RequireVerification bool        `json:"require_verification"`
					Require2FA          bool        `json:"require_2fa"`
					Session             struct {
						SID string `json:"sid"`
					} `json:"session"`
					User struct {
						ID json.Number `json:"id"`
					} `json:"user"`
				} `json:"data"`
			}
			if err != nil || json.Unmarshal(body, &payload) != nil {
				if response.login {
					if response.status >= http.StatusBadRequest {
						return browserSession{}, browserLoginFailure(response.status, checkinResponse{})
					}
					return browserSession{}, fmt.Errorf("无法读取站点登录响应（HTTP %d）", response.status)
				}
				continue
			}
			if isCheckinVerification(payload.checkinResponse) {
				return browserSession{}, errLoginVerification
			}
			if response.status == http.StatusOK && payload.succeeded() {
				if payload.Data.RequireVerification || payload.Data.Require2FA {
					return browserSession{}, errLoginSecondFactor
				}
				id := parsePositiveID(payload.Data.ID)
				if id == "" {
					id = parsePositiveID(payload.Data.User.ID)
				}
				if token := strings.TrimSpace(payload.Data.AccessToken); token != "" {
					return browserSession{
						AccessToken: token,
						SessionID:   strings.TrimSpace(payload.Data.Session.SID),
						APIUser:     id,
					}, nil
				}
				if id != "" {
					return browserSession{APIUser: id}, nil
				}
			}
			if response.login && (response.status >= 400 || !payload.succeeded()) {
				return browserSession{}, browserLoginFailure(response.status, payload.checkinResponse)
			}
		}
	}
}

func browserLoginFailure(status int, payload checkinResponse) error {
	message := strings.ToLower(payload.Message + " " + payload.Msg)
	switch {
	case status == http.StatusTooManyRequests:
		return errors.New("站点限制了登录频率（HTTP 429），请稍后重试")
	case payload.Code == "AUTH_ORIGIN_FORBIDDEN":
		return errors.New("站点拒绝登录请求的来源，请检查配置的站点地址")
	case status == http.StatusForbidden:
		return errors.New("站点拒绝了登录请求（HTTP 403），请在站点登录页查看提示")
	case status >= http.StatusInternalServerError, strings.Contains(message, "database error"), strings.Contains(message, "数据库错误"):
		return fmt.Errorf("站点登录服务异常（HTTP %d），请稍后重试", status)
	case strings.Contains(message, "password login has been disabled"), strings.Contains(message, "关闭密码登录"), strings.Contains(message, "禁用密码登录"):
		return errors.New("站点已关闭密码登录，请改用访问令牌")
	case strings.Contains(message, "invalid parameters"), strings.Contains(message, "参数无效"), strings.Contains(message, "无效的参数"):
		return errors.New("站点返回登录参数无效，请在站点登录页检查密码登录要求")
	case strings.Contains(message, "username or password is incorrect"), strings.Contains(message, "用户名或密码"), strings.Contains(message, "user has been banned"):
		return errors.New("站点提示用户名或密码有误，或账号已被停用，请在站点登录页核实")
	default:
		return fmt.Errorf("站点未确认登录（HTTP %d），请在站点登录页查看提示", status)
	}
}

func listenBrowserRequests(ctx context.Context, origin string, credentials *url.Userinfo) {
	attempted := make(map[fetch.RequestID]bool)
	chromedp.ListenTarget(ctx, func(event any) {
		var action chromedp.Action
		switch event := event.(type) {
		case *fetch.EventRequestPaused:
			action = fetch.ContinueRequest(event.RequestID)
			// A redirect must not forward a login POST outside the approved site.
			switch event.Request.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
			default:
				requestOrigin, err := siteOrigin(event.Request.URL)
				if err != nil || requestOrigin != origin {
					action = fetch.FailRequest(event.RequestID, network.ErrorReasonBlockedByClient)
				}
			}
		case *fetch.EventAuthRequired:
			auth := &fetch.AuthChallengeResponse{Response: fetch.AuthChallengeResponseResponseCancelAuth}
			if credentials != nil && event.AuthChallenge.Source == fetch.AuthChallengeSourceProxy && !attempted[event.RequestID] {
				attempted[event.RequestID] = true
				auth.Response = fetch.AuthChallengeResponseResponseProvideCredentials
				auth.Username = credentials.Username()
				auth.Password, _ = credentials.Password()
			}
			action = fetch.ContinueWithAuth(event.RequestID, auth)
		}
		if action != nil {
			go func() { _ = action.Do(cdp.WithExecutor(ctx, chromedp.FromContext(ctx).Target)) }()
		}
	})
}
