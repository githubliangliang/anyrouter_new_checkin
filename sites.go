package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type site struct {
	ID, Name, URL, Profile string
	RequireAPIUser         bool
}

func initSiteStore(tx *sql.Tx) error {
	if _, err := tx.Exec(`
		CREATE TABLE sites (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			url TEXT NOT NULL,
			profile TEXT NOT NULL CHECK (profile IN ('anyrouter', 'agentrouter', 'token')),
			require_api_user INTEGER NOT NULL CHECK (require_api_user IN (0, 1))
		);
		ALTER TABLE checkin_logs ADD COLUMN site_name TEXT NOT NULL DEFAULT '';
	`); err != nil {
		return err
	}
	// Keep the previous presets only where an existing account depends on them.
	for _, item := range []site{
		{"anyrouter", "AnyRouter", "https://anyrouter.top", "anyrouter", false},
		{"agentrouter", "AgentRouter", "https://agentrouter.org", "agentrouter", false},
		{"tabitoken", "Tabitoken", "https://tabitoken.com", "token", false},
		{"gorouter", "GoRouter", "https://gorouter.app", "token", true},
		{"justwoker", "JustWoker", "https://api.justwoker.icu", "token", false},
		{"kktoken", "KKToken", "https://kktoken.cc", "token", false},
	} {
		if _, err := tx.Exec(`INSERT INTO sites (id, name, url, profile, require_api_user)
			SELECT ?, ?, ?, ?, ? WHERE ? != 'token' OR EXISTS (SELECT 1 FROM accounts WHERE site = ?)`,
			item.ID, item.Name, item.URL, item.Profile, item.RequireAPIUser, item.Profile, item.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE checkin_logs SET site_name = ? WHERE site = ?`, item.Name, item.ID); err != nil {
			return err
		}
	}
	return nil
}

const siteColumns = `id, name, url, profile, require_api_user`

func (a *app) configuredSites(ctx context.Context) ([]site, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT `+siteColumns+` FROM sites ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []site
	for rows.Next() {
		var item site
		if err := rows.Scan(&item.ID, &item.Name, &item.URL, &item.Profile, &item.RequireAPIUser); err != nil {
			return nil, err
		}
		sites = append(sites, item)
	}
	return sites, rows.Err()
}

func (a *app) getSite(ctx context.Context, id string) (site, error) {
	var item site
	err := a.db.QueryRowContext(ctx, `SELECT `+siteColumns+` FROM sites WHERE id = ?`, id).
		Scan(&item.ID, &item.Name, &item.URL, &item.Profile, &item.RequireAPIUser)
	return item, err
}

func parseWebURL(raw string) (*url.URL, error) {
	address, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Hostname() == "" ||
		address.User != nil || address.Fragment != "" {
		return nil, errors.New("需要填写有效的 HTTP 或 HTTPS 地址")
	}
	return address, nil
}

func (a *app) sitesPage(w http.ResponseWriter, r *http.Request) {
	var form site
	if id := r.URL.Query().Get("edit"); id != "" {
		var err error
		form, err = a.getSite(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
	}
	a.showSites(w, r, http.StatusOK, form, "")
}

func (a *app) showSites(w http.ResponseWriter, r *http.Request, status int, form site, message string) {
	sites, err := a.configuredSites(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	notice := ""
	if status == http.StatusOK {
		notice = map[string]string{"saved": "站点配置已保存", "deleted": "站点已删除"}[r.URL.Query().Get("notice")]
	}
	render(w, "sites.html", status, struct {
		Sites  []site
		Form   site
		Error  string
		Notice string
	}{sites, form, message, notice})
}

func (a *app) saveSite(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.showSites(w, r, http.StatusBadRequest, site{}, "站点表单无效")
		return
	}
	form := site{
		ID: r.PathValue("id"), Name: strings.TrimSpace(r.PostForm.Get("name")),
		URL: strings.TrimSpace(r.PostForm.Get("url")), Profile: r.PostForm.Get("profile"),
		RequireAPIUser: r.PostForm.Get("require_api_user") == "1",
	}
	if form.ID != "" {
		current, err := a.getSite(r.Context(), form.ID)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		form.Profile = current.Profile
	}
	address, err := parseWebURL(form.URL)
	if err != nil || address.RawQuery != "" || address.ForceQuery {
		a.showSites(w, r, http.StatusBadRequest, form, "请填写站点的 HTTP 或 HTTPS 基础地址")
		return
	}
	if form.Name == "" || len([]rune(form.Name)) > 80 {
		a.showSites(w, r, http.StatusBadRequest, form, "请填写 1 至 80 个字符的站点名称")
		return
	}
	switch form.Profile {
	case "agentrouter":
		form.RequireAPIUser = false
	case "anyrouter", "token":
	default:
		a.showSites(w, r, http.StatusBadRequest, form, "请选择站点的签到类型")
		return
	}
	form.URL = strings.TrimRight(address.String(), "/")
	if !a.public.allowsSite(form.URL) {
		a.showSites(w, r, http.StatusBadRequest, form, "此站点基础地址未获 VPS 批准")
		return
	}
	if form.ID == "" {
		_, err = a.db.ExecContext(r.Context(), `INSERT INTO sites (`+siteColumns+`) VALUES (?, ?, ?, ?, ?)`,
			strings.ToLower(rand.Text()), form.Name, form.URL, form.Profile, form.RequireAPIUser)
	} else {
		_, err = a.db.ExecContext(r.Context(), `UPDATE sites SET name = ?, url = ?, require_api_user = ? WHERE id = ?`,
			form.Name, form.URL, form.RequireAPIUser, form.ID)
	}
	if err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, "/sites?notice=saved", http.StatusSeeOther)
}

func (a *app) deleteSite(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleted, err := a.db.ExecContext(r.Context(), `DELETE FROM sites WHERE id = ? AND NOT EXISTS (SELECT 1 FROM accounts WHERE site = ?)`, id, id)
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
		a.showSites(w, r, http.StatusConflict, site{}, "站点不存在或仍有账号在使用")
		return
	}
	http.Redirect(w, r, "/sites?notice=deleted", http.StatusSeeOther)
}
