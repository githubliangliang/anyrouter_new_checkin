package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

//go:embed templates/*.html static/*
var webFiles embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"stamp":    func(unix int64) string { return time.Unix(unix, 0).In(beijing).Format("2006-01-02 15:04") },
	"logStamp": func(unix int64) string { return time.Unix(unix, 0).In(beijing).Format("2006-01-02 15:04:05") },
	"quota":    formatQuota,
	"profileName": func(profile string) string {
		return map[string]string{"anyrouter": "AnyRouter", "agentrouter": "AgentRouter", "token": "New API（访问令牌）"}[profile]
	},
	"modeName": func(mode string) string {
		return map[string]string{"password": "账号密码", "cookie": "Session Cookie", "token": "访问令牌"}[mode]
	},
	"triggerName": func(trigger string) string {
		switch trigger {
		case "auto":
			return "自动签到"
		case "batch":
			return "批量签到"
		default:
			return "手动签到"
		}
	},
	"statusName": func(status string) string {
		return map[string]string{"success": "成功", "already": "已签到", "failed": "失败", "verification": "需验证"}[status]
	},
}).ParseFS(webFiles, "templates/*.html"))

func formatQuota(points float64) string { return fmt.Sprintf("$%.2f", points/500_000) }

func (a *app) sessionCookie() string {
	if a.public != nil {
		return "__Host-checkin_session"
	}
	return "checkin_session"
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFiles, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", a.requireLogin(a.dashboard))
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("POST /logout", a.requireLogin(a.logout))
	mux.HandleFunc("POST /accounts", a.requireLogin(a.saveAccount))
	mux.HandleFunc("POST /accounts/checkin", a.requireLogin(a.batchCheckin))
	mux.HandleFunc("POST /accounts/{id}/edit", a.requireLogin(a.saveAccount))
	mux.HandleFunc("POST /accounts/{id}/enabled", a.requireLogin(a.setAccountEnabled))
	mux.HandleFunc("POST /accounts/{id}/checkin", a.requireLogin(a.manualCheckin))
	mux.HandleFunc("POST /accounts/{id}/delete", a.requireLogin(a.deleteAccount))
	mux.HandleFunc("POST /schedule", a.requireLogin(a.saveSchedule))
	mux.HandleFunc("POST /notifications", a.requireLogin(a.saveNotification))
	mux.HandleFunc("POST /proxy", a.requireLogin(a.saveProxy))
	mux.HandleFunc("GET /sites", a.requireLogin(a.sitesPage))
	mux.HandleFunc("POST /sites", a.requireLogin(a.saveSite))
	mux.HandleFunc("POST /sites/{id}/edit", a.requireLogin(a.saveSite))
	mux.HandleFunc("POST /sites/{id}/delete", a.requireLogin(a.deleteSite))
	mux.HandleFunc("GET /logs", a.requireLogin(a.logsPage))
	mux.HandleFunc("POST /logs/retention", a.requireLogin(a.saveLogRetention))
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; form-action 'self'")
		// Preserve the Origin header on same-origin browser form submissions.
		w.Header().Set("Referrer-Policy", "same-origin")
		if !a.public.guard(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		protected.ServeHTTP(w, r)
	})
}

func render(w http.ResponseWriter, name string, status int, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pages.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

func (a *app) requireLogin(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(a.sessionCookie())
		if err == nil {
			a.sessionsMu.Lock()
			expires := a.sessions[cookie.Value]
			a.sessionsMu.Unlock()
			if expires.After(time.Now()) {
				handler(w, r)
				return
			}
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
}

func (a *app) setSession(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: a.sessionCookie(), Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: a.public != nil || r.TLS != nil,
	})
}

func (a *app) loginPage(w http.ResponseWriter, _ *http.Request) {
	render(w, "login.html", http.StatusOK, "")
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		render(w, "login.html", http.StatusBadRequest, "登录表单无效")
		return
	}
	now := time.Now()
	if wait := a.loginLimit.take(now); wait > 0 {
		seconds := (wait + time.Second - 1) / time.Second
		w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		render(w, "login.html", http.StatusTooManyRequests, "登录尝试次数过多，请稍后再试")
		return
	}
	user := sha256.Sum256([]byte(strings.TrimSpace(r.PostForm.Get("username"))))
	pass := sha256.Sum256([]byte(r.PostForm.Get("password")))
	if subtle.ConstantTimeCompare(user[:], a.admin[:])&subtle.ConstantTimeCompare(pass[:], a.password[:]) != 1 {
		render(w, "login.html", http.StatusUnauthorized, "用户名或密码有误")
		return
	}
	a.loginLimit.reset()
	const lifetime = 12 * time.Hour
	token := rand.Text()
	a.sessionsMu.Lock()
	for key, expiry := range a.sessions {
		if !expiry.After(now) {
			delete(a.sessions, key)
		}
	}
	if previous, err := r.Cookie(a.sessionCookie()); err == nil {
		delete(a.sessions, previous.Value)
	}
	a.sessions[token] = now.Add(lifetime)
	a.sessionsMu.Unlock()
	a.setSession(w, r, token, int(lifetime.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	cookie, _ := r.Cookie(a.sessionCookie())
	a.sessionsMu.Lock()
	delete(a.sessions, cookie.Value)
	a.sessionsMu.Unlock()
	a.setSession(w, r, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

type dashboardView struct {
	Accounts         []account
	Sites            []site
	Schedule         schedule
	ProxyEndpoint    string
	NotifyConfigured bool
	Form             account
	FormError        string
	Error            string
	Notice           string
}

func (a *app) dashboard(w http.ResponseWriter, r *http.Request) {
	a.showDashboard(w, r, http.StatusOK, dashboardView{})
}

func (a *app) showDashboard(w http.ResponseWriter, r *http.Request, status int, view dashboardView) {
	items, err := a.accounts(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	s, err := a.schedule(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	address, err := a.proxyAddress(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	if proxy, _ := parseProxyURL(address); proxy != nil {
		view.ProxyEndpoint = proxy.Scheme + "://" + proxy.Host
	}
	sites, err := a.configuredSites(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	if err := a.db.QueryRowContext(r.Context(), `SELECT webhook != '' FROM notification_settings WHERE id = 1`).Scan(&view.NotifyConfigured); err != nil {
		serverError(w, err)
		return
	}
	view.Accounts, view.Sites, view.Schedule = items, sites, s
	if status == http.StatusOK {
		query := r.URL.Query()
		view.Notice = map[string]string{
			"added": "账号已添加", "updated": "账号已更新", "deleted": "账号已删除", "scheduled": "自动签到设置已保存",
			"proxy-saved": "代理设置已保存", "proxy-cleared": "代理地址已清除",
			"notify-saved": "钉钉通知已配置", "notify-cleared": "钉钉通知已关闭",
			"account-enabled": "账号已启用", "account-disabled": "账号已停用",
		}[query.Get("notice")]
		if query.Get("notice") == "batch-done" {
			view.Notice = batchCheckinNotice(query)
		}
	}
	render(w, "dashboard.html", status, view)
}

func serverError(w http.ResponseWriter, err error) {
	log.Print(err)
	http.Error(w, "服务暂时无法处理请求，请稍后重试", http.StatusInternalServerError)
}

func readAccountForm(form url.Values, existing account, target site) (account, error) {
	item := account{
		ID: existing.ID, Name: strings.TrimSpace(form.Get("name")), Site: form.Get("site"), Mode: form.Get("mode"),
		Login: strings.TrimSpace(form.Get("email")), APIUser: strings.TrimSpace(form.Get("api_user")),
		UseProxy: form.Get("use_proxy") == "1",
	}
	if existing.ID != 0 {
		item.Site, item.Mode = existing.Site, existing.Mode
	}
	if item.Name == "" || len([]rune(item.Name)) > 80 || target.ID == "" {
		return item, errors.New("请填写 1 至 80 个字符的账号名称并选择站点")
	}
	switch target.Profile {
	case "agentrouter":
		item.Mode = "password"
	case "token":
		if existing.ID == 0 {
			item.Mode = "token"
		}
	case "anyrouter":
		if existing.ID == 0 {
			switch item.Mode {
			case "":
				item.Mode = "password"
			case "password", "token":
			default:
				return item, errors.New("AnyRouter 新账号仅支持账号密码或访问令牌")
			}
		}
	}
	if item.Mode == "password" {
		item.APIUser = ""
	} else {
		item.Login = ""
	}
	secret := form.Get("secret")
	if secret == "" && existing.ID != 0 {
		secret = existing.Secret
	}
	if secret == "" || len(secret) > 12<<10 || strings.ContainsAny(secret, "\r\n\x00") {
		return item, errors.New("请填写有效的账号凭据")
	}
	item.Secret = secret
	switch item.Mode {
	case "password":
		if item.Login == "" || len(item.Login) > 320 {
			if target.Profile == "anyrouter" {
				return item, errors.New("请填写用户名或邮箱")
			}
			return item, errors.New("请填写邮箱")
		}
	case "cookie":
		item.Secret = strings.TrimSpace(secret)
		if !strings.Contains(item.Secret, "session=") && !strings.Contains(item.Secret, ";") {
			item.Secret = "session=" + item.Secret
		}
		cookies, err := http.ParseCookie(item.Secret)
		if err != nil {
			return item, errors.New("Cookie 格式有误")
		}
		hasSession := false
		for _, cookie := range cookies {
			if cookie.Name == "session" && cookie.Value != "" {
				hasSession = true
			}
		}
		if !hasSession {
			return item, errors.New("Cookie 必须包含 session")
		}
	case "token":
		trimmed := strings.TrimSpace(secret)
		if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "bearer ") {
			trimmed = strings.TrimSpace(trimmed[7:])
		}
		item.Secret = trimmed
		if item.Secret == "" || strings.ContainsAny(item.Secret, " \t") {
			return item, errors.New("请填写有效的访问令牌")
		}
	default:
		return item, errors.New("请选择登录方式")
	}
	if item.Mode != "password" {
		if len(item.APIUser) > 100 || strings.ContainsAny(item.APIUser, "\r\n\x00") ||
			(item.APIUser == "" && (item.Mode == "cookie" || target.RequireAPIUser)) {
			return item, errors.New("请填写有效的 New-Api-User")
		}
	}
	return item, nil
}

func (a *app) saveAccount(w http.ResponseWriter, r *http.Request) {
	var existing account
	if param := r.PathValue("id"); param != "" {
		id, err := strconv.ParseInt(param, 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		if _, busy := a.running.LoadOrStore(id, true); busy {
			a.showDashboard(w, r, http.StatusConflict, dashboardView{Error: "该账号正在处理，请稍后编辑"})
			return
		}
		defer a.running.Delete(id)
		existing, err = a.getAccount(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
	}
	if err := r.ParseForm(); err != nil {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{FormError: "账号表单无效"})
		return
	}
	siteID := r.PostForm.Get("site")
	if existing.ID != 0 {
		siteID = existing.Site
	}
	target, err := a.getSite(r.Context(), siteID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		serverError(w, err)
		return
	}
	item, err := readAccountForm(r.PostForm, existing, target)
	if err != nil {
		item.Secret = ""
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Form: item, FormError: err.Error()})
		return
	}
	location := "/?notice=added"
	storedSecret := a.secrets.seal(credentialAccount, item.Secret)
	if item.ID == 0 {
		var inserted sql.Result
		inserted, err = a.db.ExecContext(r.Context(), `INSERT INTO accounts (name, site, mode, login, secret, api_user, use_proxy)
			SELECT ?, id, ?, ?, ?, ?, ? FROM sites WHERE id = ?`,
			item.Name, item.Mode, item.Login, storedSecret, item.APIUser, item.UseProxy, item.Site)
		if err == nil {
			var count int64
			count, err = inserted.RowsAffected()
			if err == nil && count == 0 {
				item.Secret = ""
				a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Form: item, FormError: "站点配置已删除，请重新选择"})
				return
			}
		}
	} else {
		credentialsChanged := item.Login != existing.Login || item.Secret != existing.Secret || item.APIUser != existing.APIUser
		_, err = a.db.ExecContext(r.Context(), `UPDATE accounts SET name = ?, login = ?, secret = ?, api_user = ?, use_proxy = ?,
			quota_points = CASE WHEN ? THEN NULL ELSE quota_points END,
			quota_updated_at = CASE WHEN ? THEN 0 ELSE quota_updated_at END,
			reward_points = CASE WHEN ? THEN NULL ELSE reward_points END,
			reward_at = CASE WHEN ? THEN 0 ELSE reward_at END WHERE id = ?`,
			item.Name, item.Login, storedSecret, item.APIUser, item.UseProxy,
			credentialsChanged, credentialsChanged, credentialsChanged, credentialsChanged, item.ID)
		location = "/?notice=updated#account-" + strconv.FormatInt(item.ID, 10)
	}
	if err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func (a *app) setAccountEnabled(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "账号状态表单无效", http.StatusBadRequest)
		return
	}
	value := r.PostForm.Get("enabled")
	if value != "0" && value != "1" {
		http.Error(w, "账号状态无效", http.StatusBadRequest)
		return
	}
	enabled := value == "1"
	updated, err := a.db.ExecContext(r.Context(), `UPDATE accounts SET enabled = ? WHERE id = ?`, enabled, id)
	if err != nil {
		serverError(w, err)
		return
	}
	count, err := updated.RowsAffected()
	if err != nil {
		serverError(w, err)
		return
	}
	if count == 0 {
		http.NotFound(w, r)
		return
	}
	notice := "account-disabled"
	if enabled {
		notice = "account-enabled"
	}
	http.Redirect(w, r, "/?notice="+notice+"#account-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (a *app) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if _, busy := a.running.LoadOrStore(id, true); busy {
		a.showDashboard(w, r, http.StatusConflict, dashboardView{Error: "该账号正在处理，请稍后删除"})
		return
	}
	defer a.running.Delete(id)
	deleted, err := a.db.ExecContext(r.Context(), `DELETE FROM accounts WHERE id = ?`, id)
	if err != nil {
		serverError(w, err)
		return
	}
	count, err := deleted.RowsAffected()
	if err != nil {
		serverError(w, err)
		return
	}
	if count == 0 {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/?notice=deleted", http.StatusSeeOther)
}

func (a *app) manualCheckin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	outcome, err := a.runAccount(id, "manual")
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if outcome == nil {
		a.showDashboard(w, r, http.StatusConflict, dashboardView{Error: "该账号正在处理，请稍后刷新查看签到结果"})
		return
	}
	http.Redirect(w, r, "/#account-"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (a *app) saveSchedule(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "定时表单无效"})
		return
	}
	clock := r.PostForm.Get("clock")
	wall, err := time.Parse("15:04", clock)
	if err != nil || wall.Format("15:04") != clock {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "请填写有效的签到时间"})
		return
	}
	enabled := r.PostForm.Get("enabled") == "1"
	var next int64
	if enabled {
		next = nextDaily(time.Now(), clock).Unix()
	}
	_, err = a.db.ExecContext(r.Context(), `UPDATE schedule SET enabled = ?, clock = ?, next_run = ?
		WHERE id = 1 AND (enabled != ? OR clock != ?)`, enabled, clock, next, enabled, clock)
	if err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, "/?notice=scheduled", http.StatusSeeOther)
}
