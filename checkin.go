package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type result struct {
	Status       string
	Message      string
	QuotaPoints  *float64
	RewardPoints *float64
}

type quotaReading struct {
	Quota *float64 `json:"quota"`
	Used  *float64 `json:"used_quota"`
}

func observedCheckinReward(before, after quotaReading) *float64 {
	if before.Quota == nil || after.Quota == nil || before.Used == nil || after.Used == nil || *after.Used < *before.Used {
		return nil
	}
	// Include usage incurred between the reads so it does not hide the award.
	gain := (*after.Quota - *before.Quota) + (*after.Used - *before.Used)
	if gain > 0 && !math.IsInf(gain, 0) {
		return &gain
	}
	return nil
}

const (
	userInfoPath        = "/api/user/self"
	verificationMessage = "站点要求人机验证，请前往站点完成签到"
	anyRouterUserAgent  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36"
)

type checkinResponse struct {
	Success      *bool  `json:"success"`
	Code         any    `json:"code"` // Auth errors use strings. Some check-in responses use numbers.
	Ret          any    `json:"ret"`
	Message      string `json:"message"`
	Msg          string `json:"msg"`
	Verification bool   `json:"-"`
	BlockedAt    string `json:"-"`
	Data         struct {
		quotaReading
		QuotaAwarded *float64 `json:"quota_awarded"`
		Stats        struct {
			CheckedInToday bool `json:"checked_in_today"`
		} `json:"stats"`
	} `json:"data"`
}

func (p checkinResponse) succeeded() bool {
	return p.Success != nil && *p.Success
}

func checkinRequest(ctx context.Context, client *http.Client, method, address string, headers http.Header) (int, checkinResponse, error) {
	var payload checkinResponse
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return 0, payload, err
	}
	req.Header = headers.Clone()
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, payload, err
	}
	defer resp.Body.Close()
	payload, err = decodeCheckinResponse(resp.Body, req.Method, req.URL.EscapedPath(), resp.Header.Get("Cf-Mitigated"), resp.Header.Get("X-Tengine-Error"))
	return resp.StatusCode, payload, err
}

func decodeCheckinResponse(body io.Reader, method, path, challenge, denial string) (checkinResponse, error) {
	payload := checkinResponse{Verification: strings.EqualFold(challenge, "challenge")}
	if strings.HasPrefix(strings.ToLower(denial), "denied") {
		payload.BlockedAt = method + " " + path
	}
	if payload.Verification || payload.BlockedAt != "" {
		return payload, nil
	}
	err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&payload)
	return payload, err
}

func readCheckinQuota(status int, payload checkinResponse, err error) quotaReading {
	if err == nil && status == http.StatusOK && payload.succeeded() {
		return payload.Data.quotaReading
	}
	return quotaReading{}
}

func (a *app) tokenCheckin(ctx context.Context, item account, target site, proxy *url.URL) result {
	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+item.Secret)
	if item.APIUser != "" {
		headers.Set("New-Api-User", item.APIUser)
	}
	return a.newAPICheckin(ctx, target, proxy, headers)
}

func (a *app) newAPICheckin(ctx context.Context, target site, proxy *url.URL, headers http.Header) result {
	client := a.client
	if proxy != nil {
		client = newCheckinClient(proxy)
		defer client.CloseIdleConnections()
	}
	reqHeaders := headers.Clone()
	if target.Profile == "anyrouter" {
		reqHeaders.Set("User-Agent", anyRouterUserAgent)
		if origin, err := siteOrigin(target.URL); err == nil {
			if reqHeaders.Get("Origin") == "" {
				reqHeaders.Set("Origin", origin)
			}
			reqHeaders.Set("Referer", origin+"/profile")
		}
	}
	request := func(method, path string) (int, checkinResponse, error) {
		return checkinRequest(ctx, client, method, target.URL+path, reqHeaders)
	}
	return runNewAPICheckin(target.Profile, reqHeaders.Get("Authorization") == "", request)
}

func runNewAPICheckin(profile string, cookieAuth bool, request func(method, path string) (int, checkinResponse, error)) result {
	const path = "/api/user/checkin"
	postCheckin := func() result {
		status, payload, err := request(http.MethodPost, path)
		if profile == "anyrouter" && err == nil && status == http.StatusOK && payload.Success == nil &&
			(payload.Ret == float64(1) || payload.Code == float64(0)) && !isCheckinVerification(payload) {
			success := true
			payload.Success = &success
		}
		outcome := checkinOutcomeFor(status, payload, err, cookieAuth)
		if reward := payload.Data.QuotaAwarded; outcome.Status == "success" && reward != nil && *reward >= 0 {
			outcome.RewardPoints = reward
		}
		return outcome
	}

	status, payload, err := request(http.MethodGet, path+"?month="+time.Now().In(beijing).Format("2006-01"))
	if stopCheckin(status, payload) {
		return checkinOutcomeFor(status, payload, err, cookieAuth)
	}
	already := err == nil && status == http.StatusOK && payload.succeeded() && payload.Data.Stats.CheckedInToday

	status, payload, err = request(http.MethodGet, userInfoPath)
	before := readCheckinQuota(status, payload, err)
	canReadProfile := !isScopeDenied(status, payload)
	if already {
		return result{Status: "already", Message: "今日已签到", QuotaPoints: before.Quota}
	}
	if stopCheckin(status, payload) {
		return checkinOutcomeFor(status, payload, err, cookieAuth)
	}
	outcome := postCheckin()
	if outcome.Status != "success" && outcome.Status != "already" {
		return outcome
	}
	if canReadProfile {
		after := readCheckinQuota(request(http.MethodGet, userInfoPath))
		outcome.QuotaPoints = after.Quota
		if outcome.Status == "success" && outcome.RewardPoints == nil {
			outcome.RewardPoints = observedCheckinReward(before, after)
		}
	}
	return outcome
}

func isScopeDenied(status int, payload checkinResponse) bool {
	return status == http.StatusForbidden && payload.Code == "ACCESS_TOKEN_SCOPE_DENIED"
}

func stopCheckin(status int, payload checkinResponse) bool {
	return payload.BlockedAt != "" || isCheckinVerification(payload) || status == http.StatusUnauthorized ||
		(status == http.StatusForbidden && !isScopeDenied(status, payload)) || status == http.StatusTooManyRequests
}

func isCheckinVerification(payload checkinResponse) bool {
	message := strings.ToLower(payload.Message + " " + payload.Msg)
	return payload.Verification || (!payload.succeeded() && (strings.Contains(message, "turnstile") ||
		strings.Contains(message, "verify you are human") || strings.Contains(message, "人机验证") || strings.Contains(message, "challenge")))
}

func checkinOutcome(status int, payload checkinResponse, err error) result {
	return checkinOutcomeFor(status, payload, err, false)
}

func checkinOutcomeFor(status int, payload checkinResponse, err error, cookieAuth bool) result {
	message := strings.ToLower(payload.Message + " " + payload.Msg)
	switch {
	case isCheckinVerification(payload):
		return result{Status: "verification", Message: verificationMessage}
	case payload.BlockedAt != "":
		return result{Status: "failed", Message: fmt.Sprintf("站点安全策略拦截了 %s（HTTP %d），请打开站点网页签到", payload.BlockedAt, status)}
	case payload.Code == "ACCESS_TOKEN_EXPIRED":
		return result{Status: "failed", Message: "访问令牌已过期，请在站点重新生成并更新"}
	case payload.Code == "ACCESS_TOKEN_LEGACY_RETIRED":
		return result{Status: "failed", Message: "旧版访问令牌已停用，请在站点安全设置中创建新的访问令牌"}
	case isScopeDenied(status, payload):
		return result{Status: "failed", Message: "访问令牌缺少签到权限（wallet:write），请在站点重新配置权限"}
	case status == http.StatusForbidden && payload.Code == "AUTH_SESSION_REQUIRED":
		return result{Status: "failed", Message: "站点要求登录会话访问该接口，请检查账号凭据或进入站点查看"}
	case status == http.StatusForbidden && payload.Code == "AUTH_ORIGIN_FORBIDDEN":
		return result{Status: "failed", Message: "站点拒绝了请求来源，请检查站点基础地址或进入站点查看"}
	case status == http.StatusUnauthorized:
		if cookieAuth && payload.Code == "AUTH_UNAUTHORIZED" && strings.Contains(message, "access token") {
			return result{Status: "failed", Message: "站点已改用访问令牌认证（Session Cookie 已失效），请改用访问令牌或邮箱密码登录"}
		}
		return result{Status: "failed", Message: "账号凭据或用户 ID 无效，请更新账号凭据"}
	case status == http.StatusForbidden, status == http.StatusTooManyRequests, status == http.StatusServiceUnavailable:
		return result{Status: "failed", Message: fmt.Sprintf("站点拒绝请求（HTTP %d），请检查代理或进入站点查看", status)}
	case status >= 200 && status < 300 && err == nil && payload.succeeded():
		return result{Status: "success", Message: "签到成功"}
	case strings.Contains(message, "已签到"), strings.Contains(message, "已经签到"),
		strings.Contains(message, "重复签到"), strings.Contains(message, "already checked"), strings.Contains(message, "already signed"):
		return result{Status: "already", Message: "今日已签到"}
	case strings.Contains(message, "check-in feature is not enabled"):
		return result{Status: "failed", Message: "站点未开启签到功能"}
	case status == 0:
		return result{Status: "failed", Message: "无法连接站点，请检查网络或代理"}
	case err != nil || status < 200 || status >= 300:
		return result{Status: "failed", Message: fmt.Sprintf("签到接口返回异常（HTTP %d）", status)}
	default:
		return result{Status: "failed", Message: "站点未确认签到，请检查账号凭据或进入站点查看"}
	}
}

func (a *app) logoutNewAPISession(ctx context.Context, target site, proxy *url.URL, origin, accessToken, sessionID string) {
	if accessToken == "" {
		return
	}
	logoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client := a.client
	if proxy != nil {
		client = newCheckinClient(proxy)
		defer client.CloseIdleConnections()
	}
	req, err := http.NewRequestWithContext(logoutCtx, http.MethodPost, target.URL+"/api/user/auth/logout", nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	if target.Profile == "anyrouter" {
		req.Header.Set("User-Agent", anyRouterUserAgent)
	}
	if sessionID != "" {
		req.Header.Set("X-Auth-Session", sessionID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

func (a *app) passwordCheckin(ctx context.Context, item account, target site, proxy *url.URL) result {
	origin, err := siteOrigin(target.URL)
	if err != nil {
		return result{Status: "failed", Message: "站点基础地址无效"}
	}
	client := a.client
	if proxy != nil {
		client = newCheckinClient(proxy)
		defer client.CloseIdleConnections()
	}
	body, err := json.Marshal(struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{item.Login, item.Secret})
	if err != nil {
		return result{Status: "failed", Message: "无法构造登录请求"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL+"/api/user/login?turnstile=", bytes.NewReader(body))
	if err != nil {
		return result{Status: "failed", Message: "无法构造登录请求"}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/sign-in")
	if target.Profile == "anyrouter" {
		req.Header.Set("User-Agent", anyRouterUserAgent)
	}
	resp, err := client.Do(req)
	if err != nil {
		return result{Status: "failed", Message: "无法连接站点，请检查网络或代理"}
	}
	defer resp.Body.Close()

	if strings.EqualFold(resp.Header.Get("Cf-Mitigated"), "challenge") {
		return result{Status: "verification", Message: verificationMessage}
	}
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("X-Tengine-Error")), "denied") {
		return result{Status: "failed", Message: fmt.Sprintf("站点安全策略拦截了 %s %s（HTTP %d），请打开站点网页签到", req.Method, req.URL.EscapedPath(), resp.StatusCode)}
	}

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
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload)
	if isCheckinVerification(payload.checkinResponse) {
		return result{Status: "verification", Message: verificationMessage}
	}
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return result{Status: "failed", Message: fmt.Sprintf("站点拒绝请求（HTTP %d），请检查代理或进入站点查看", resp.StatusCode)}
	}
	if decodeErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || !payload.succeeded() {
		message := strings.ToLower(payload.Message + " " + payload.Msg)
		switch {
		case strings.Contains(message, "password login has been disabled"):
			return result{Status: "failed", Message: "站点已关闭密码登录，请改用访问令牌"}
		case strings.Contains(message, "invalid parameters"):
			return result{Status: "failed", Message: "登录参数被站点拒绝（可能启用了密码加密或人机验证），请改用访问令牌"}
		case decodeErr != nil:
			return result{Status: "failed", Message: fmt.Sprintf("登录接口返回异常（HTTP %d）", resp.StatusCode)}
		default:
			return result{Status: "failed", Message: "站点拒绝账号密码登录，请检查用户名或密码"}
		}
	}
	if payload.Data.RequireVerification || payload.Data.Require2FA {
		return result{Status: "verification", Message: errLoginSecondFactor.Error()}
	}

	headers := make(http.Header)
	headers.Set("Origin", origin)
	headers.Set("Referer", origin+"/")
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("Content-Type", "application/json")

	apiUser := parsePositiveID(payload.Data.ID)
	if apiUser == "" {
		apiUser = parsePositiveID(payload.Data.User.ID)
	}
	if token := strings.TrimSpace(payload.Data.AccessToken); token != "" {
		headers.Set("Authorization", "Bearer "+token)
		if apiUser != "" {
			headers.Set("New-Api-User", apiUser)
		}
		outcome := a.newAPICheckin(ctx, target, proxy, headers)
		if outcome.Status == "success" || outcome.Status == "already" {
			a.logoutNewAPISession(ctx, target, proxy, origin, token, strings.TrimSpace(payload.Data.Session.SID))
		}
		return outcome
	}

	requestCookies := &http.Request{Header: headers}
	hasSession := false
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "session" && cookie.Value != "" {
			session := &http.Cookie{Name: cookie.Name, Value: cookie.Value}
			if session.Valid() == nil {
				requestCookies.AddCookie(session)
				hasSession = true
				break
			}
		}
	}
	if !hasSession || apiUser == "" {
		return result{Status: "failed", Message: "站点登录未返回访问令牌或有效会话，请检查账号或改用访问令牌"}
	}
	if target.Profile == "anyrouter" {
		requestCookies.AddCookie(&http.Cookie{Name: "new_api_has_session", Value: "1"})
	}
	headers.Set("New-Api-User", apiUser)
	return a.newAPICheckin(ctx, target, proxy, headers)
}

func (a *app) sessionCheckin(ctx context.Context, item account, target site, proxy *url.URL) result {
	if item.Mode == "password" && target.Profile == "anyrouter" {
		return a.anyRouterBrowserCheckin(ctx, item, target, proxy)
	}
	if item.Mode == "password" && target.Profile != "agentrouter" {
		return a.passwordCheckin(ctx, item, target, proxy)
	}
	origin, err := siteOrigin(target.URL)
	if err != nil {
		return result{Status: "failed", Message: "站点基础地址无效"}
	}
	cookieHeader, apiUser := item.Secret, item.APIUser
	var accessToken, sessionID string
	if item.Mode == "password" {
		auth, err := a.browserLogin(ctx, item, target, proxy, origin)
		if errors.Is(err, errLoginVerification) || errors.Is(err, errLoginSecondFactor) {
			return result{Status: "verification", Message: err.Error()}
		}
		if err != nil {
			return result{Status: "failed", Message: err.Error()}
		}
		accessToken, sessionID, cookieHeader, apiUser = auth.AccessToken, auth.SessionID, auth.Cookie, auth.APIUser
	}
	headers := make(http.Header)
	if accessToken != "" {
		headers.Set("Authorization", "Bearer "+accessToken)
		if apiUser != "" {
			headers.Set("New-Api-User", apiUser)
		}
	} else {
		cookies, err := http.ParseCookie(cookieHeader)
		if err != nil || apiUser == "" {
			return result{Status: "failed", Message: "Cookie 或用户 ID 无效，请更新账号凭据"}
		}
		requestCookies := &http.Request{Header: headers}
		hasSession := false
		for _, cookie := range cookies {
			requestCookies.AddCookie(cookie)
			hasSession = hasSession || (cookie.Name == "session" && cookie.Value != "")
		}
		if !hasSession {
			return result{Status: "failed", Message: "Cookie 缺少有效的 session"}
		}
		if target.Profile == "anyrouter" {
			if _, err := requestCookies.Cookie("new_api_has_session"); err == http.ErrNoCookie {
				requestCookies.AddCookie(&http.Cookie{Name: "new_api_has_session", Value: "1"})
			}
		}
		headers.Set("New-Api-User", apiUser)
	}
	headers.Set("Origin", origin)
	headers.Set("Referer", origin+"/")
	headers.Set("X-Requested-With", "XMLHttpRequest")
	headers.Set("Content-Type", "application/json")
	if target.Profile != "agentrouter" {
		outcome := a.newAPICheckin(ctx, target, proxy, headers)
		if accessToken != "" && (outcome.Status == "success" || outcome.Status == "already") {
			a.logoutNewAPISession(ctx, target, proxy, origin, accessToken, sessionID)
		}
		return outcome
	}
	client := a.client
	if proxy != nil {
		client = newCheckinClient(proxy)
		defer client.CloseIdleConnections()
	}
	request := func(method, path string) (int, checkinResponse, error) {
		return checkinRequest(ctx, client, method, target.URL+path, headers)
	}
	status, payload, err := request(http.MethodGet, userInfoPath)
	if stopCheckin(status, payload) {
		return checkinOutcomeFor(status, payload, err, accessToken == "")
	}
	before := readCheckinQuota(status, payload, err)
	// AgentRouter confirms its automatic check-in through the user info endpoint.
	status, payload, err = request(http.MethodGet, userInfoPath)
	after := readCheckinQuota(status, payload, err)
	outcome := checkinOutcomeFor(status, payload, err, accessToken == "")
	outcome.QuotaPoints = after.Quota
	if outcome.Status == "success" {
		outcome.Message = "站点已确认签到"
		outcome.RewardPoints = observedCheckinReward(before, after)
	}
	if accessToken != "" && outcome.Status == "success" {
		a.logoutNewAPISession(ctx, target, proxy, origin, accessToken, sessionID)
	}
	return outcome
}

var errAutoCheckinDisabled = errors.New("automatic check-in disabled for account")

func (a *app) runAccount(id int64, trigger string) (*result, error) {
	if _, busy := a.running.LoadOrStore(id, true); busy {
		return nil, nil
	}
	defer a.running.Delete(id)
	item, err := a.getAccount(a.ctx, id)
	if err != nil {
		return nil, err
	}
	if trigger == "auto" && !item.Enabled {
		return nil, errAutoCheckinDisabled
	}
	ctx, cancel := context.WithTimeout(a.ctx, 3*time.Minute)
	defer cancel()
	outcome, err := a.performCheckin(ctx, item)
	if err != nil {
		return nil, err
	}
	return &outcome, a.recordCheckin(item, outcome, trigger, time.Now().Unix())
}

func (a *app) performCheckin(ctx context.Context, item account) (result, error) {
	target, err := a.getSite(ctx, item.Site)
	if errors.Is(err, sql.ErrNoRows) {
		return result{Status: "failed", Message: "该账号的站点尚未配置"}, nil
	}
	if err != nil {
		return result{}, err
	}
	if !a.public.allowsSite(target.URL) {
		return result{Status: "failed", Message: "此站点基础地址未获 VPS 批准"}, nil
	}
	var proxy *url.URL
	if item.UseProxy {
		address, err := a.proxyAddress(ctx)
		if err != nil {
			return result{}, err
		}
		proxy, err = parseProxyURL(address)
		if err != nil {
			return result{Status: "failed", Message: "代理地址无效，请更新代理设置"}, nil
		}
		if proxy == nil {
			return result{Status: "failed", Message: "该账号已启用代理，请先设置代理地址"}, nil
		}
		if !a.public.allowsProxy(proxy.String()) {
			return result{Status: "failed", Message: "此签到代理未获 VPS 批准"}, nil
		}
	}
	if item.Mode == "token" {
		return a.tokenCheckin(ctx, item, target, proxy), nil
	}
	return a.sessionCheckin(ctx, item, target, proxy), nil
}

func (a *app) runDue() error {
	s, err := a.schedule(a.ctx)
	if err != nil || !s.Enabled || s.NextRun > time.Now().Unix() {
		return err
	}
	items, err := a.accounts(a.ctx)
	if err != nil {
		return err
	}
	for _, item := range items {
		if !item.Enabled {
			continue
		}
		if item.LastRun >= s.NextRun && (item.Trigger == "auto" || item.Status == "success" || item.Status == "already") {
			continue
		}
		outcome, err := a.runAccount(item.ID, "auto")
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errAutoCheckinDisabled) {
			continue
		}
		if err != nil {
			return err
		}
		if outcome == nil {
			return nil // Revisit the due run after the concurrent action finishes.
		}
	}
	finishedAt := time.Now()
	updated, err := a.db.ExecContext(a.ctx, `UPDATE schedule SET next_run = ? WHERE id = 1 AND enabled = 1 AND next_run = ?`,
		nextDaily(finishedAt, s.Clock).Unix(), s.NextRun)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil || count == 0 || len(items) == 0 {
		return err
	}
	if err := a.notifyAutomaticCheckin(s.NextRun, finishedAt); err != nil && a.ctx.Err() == nil {
		log.Printf("钉钉通知发送失败：%v", err)
	}
	return nil
}

func (a *app) runScheduler() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var nextCleanup time.Time
	for {
		if now := time.Now(); !now.Before(nextCleanup) {
			nextCleanup = now.Add(time.Hour)
			if _, err := a.db.ExecContext(a.ctx, purgeLogSQL, now.Unix()); err != nil && a.ctx.Err() == nil {
				log.Printf("clean up check-in logs: %v", err)
				nextCleanup = now.Add(time.Minute)
			}
		}
		if err := a.runDue(); err != nil && a.ctx.Err() == nil {
			log.Printf("automatic check-in: %v", err)
		}
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
