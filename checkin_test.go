package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCookieCheckinAndVerification(t *testing.T) {
	var requests atomic.Int32
	var requireVerification atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("New-Api-User") != "42" || r.Header.Get("Cookie") != "session=fixture; new_api_has_session=1" {
			t.Error("request is missing the account's session or user ID")
		}
		if requireVerification.Load() {
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<html>Verify you are human</html>")
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
			io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
		case r.Method == http.MethodGet && r.URL.Path == userInfoPath:
			io.WriteString(w, `{"success":true,"data":{"quota":1000000,"used_quota":50000}}`)
		case r.Method == http.MethodPost && r.URL.RequestURI() == "/api/user/checkin":
			io.WriteString(w, `{"success":true,"data":{"quota_awarded":100000}}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	a := &app{client: newCheckinClient(nil)}
	defer a.client.CloseIdleConnections()
	target := site{URL: upstream.URL, Profile: "anyrouter"}
	item := account{Mode: "cookie", Secret: "session=fixture; new_api_has_session=1", APIUser: "42"}
	got := a.sessionCheckin(t.Context(), item, target, nil)
	if got.Status != "success" || got.QuotaPoints == nil || *got.QuotaPoints != 1000000 ||
		got.RewardPoints == nil || *got.RewardPoints != 100000 || requests.Load() != 4 {
		t.Fatalf("cookie check-in = %#v, requests = %d", got, requests.Load())
	}
	requireVerification.Store(true)
	got = a.sessionCheckin(t.Context(), item, target, nil)
	if got.Status != "verification" || requests.Load() != 5 {
		t.Fatalf("verification was not respected: %#v, requests = %d", got, requests.Load())
	}
}

func TestAnyRouterStopsAtSiteDenial(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/user/checkin" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("New-Api-User") != "42" {
			t.Error("request is missing the account's access token or user ID")
		}
		w.Header().Set("X-Tengine-Error", "denied by http_custom")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<html>Request denied</html>")
	}))
	defer upstream.Close()

	a := &app{client: newCheckinClient(nil)}
	defer a.client.CloseIdleConnections()
	target := site{URL: upstream.URL, Profile: "anyrouter"}
	item := account{Mode: "token", Secret: "fixture", APIUser: "42"}
	got := a.tokenCheckin(t.Context(), item, target, nil)
	if got.Status != "failed" || !strings.Contains(got.Message, "GET /api/user/checkin（HTTP 200）") || requests.Load() != 1 {
		t.Fatalf("site denial = %#v, requests = %d", got, requests.Load())
	}
}

func TestAnyRouterCheckinResponseCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"ret", `{"ret":1,"data":{"quota_awarded":125000}}`, "success"},
		{"numeric code", `{"code":0,"data":{"quota_awarded":125000}}`, "success"},
		{"already signed", `{"ret":0,"msg":"Already signed in today"}`, "already"},
		{"explicit failure", `{"success":false,"code":0,"message":"Error"}`, "failed"},
		{"verification", `{"code":0,"message":"Turnstile verification required"}`, "verification"},
		{"string code", `{"code":"0"}`, "failed"},
		{"no confirmation", `{"data":{"quota_awarded":125000}}`, "failed"},
		{"non-JSON", `<html>success</html>`, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/user/checkin":
					io.WriteString(w, tc.body)
				case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
					io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
				case r.Method == http.MethodGet && r.URL.Path == userInfoPath:
					io.WriteString(w, `{"success":true,"data":{"quota":500000}}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()

			a := &app{client: newCheckinClient(nil)}
			defer a.client.CloseIdleConnections()
			got := a.tokenCheckin(t.Context(), account{Mode: "token", Secret: "fixture"},
				site{URL: upstream.URL, Profile: "anyrouter"}, nil)
			if got.Status != tc.want {
				t.Fatalf("check-in status = %q (%s), want %q", got.Status, got.Message, tc.want)
			}
			if tc.want == "success" && (got.RewardPoints == nil || *got.RewardPoints != 125000) {
				t.Fatalf("check-in reward = %v, want 125000 points", got.RewardPoints)
			}
		})
	}
}

func TestAnyRouterMigratesToNewAPIWithSavedCookie(t *testing.T) {
	var posts atomic.Int32
	var checked atomic.Bool
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.UserAgent(); got != anyRouterUserAgent {
			t.Errorf("%s %s User-Agent = %q", r.Method, r.URL.Path, got)
		}
		if got := r.Referer(); got != upstreamURL+"/profile" {
			t.Errorf("%s %s Referer = %q, want %q", r.Method, r.URL.Path, got, upstreamURL+"/profile")
		}
		if r.Header.Get("Cookie") != "session=fixture; new_api_has_session=1" || r.Header.Get("New-Api-User") != "42" {
			t.Error("New API request is missing the saved session or user ID")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
			if checked.Load() {
				io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":true}}}`)
			} else {
				io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
			}
		case r.Method == http.MethodGet && r.URL.Path == userInfoPath:
			if checked.Load() {
				io.WriteString(w, `{"success":true,"data":{"quota":1125000,"used_quota":0}}`)
			} else {
				io.WriteString(w, `{"success":true,"data":{"quota":1000000,"used_quota":0}}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/user/checkin":
			posts.Add(1)
			checked.Store(true)
			io.WriteString(w, `{"success":true,"data":{"quota_awarded":125000}}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	path := filepath.Join(t.TempDir(), "checkin.sqlite3")
	db, err := openStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, client: newCheckinClient(nil)}
	defer a.client.CloseIdleConnections()
	target, err := a.getSite(t.Context(), "anyrouter")
	if err != nil || target.Profile != "anyrouter" {
		t.Fatalf("default AnyRouter site = %#v, err = %v", target, err)
	}
	if _, err := db.Exec(`
		UPDATE sites SET profile = 'token', require_api_user = 1 WHERE id = 'anyrouter';
		INSERT INTO sites VALUES ('custom', 'Custom', 'https://example.test', 'anyrouter', 0);
		INSERT INTO accounts (name, site, mode, login, secret, api_user)
			VALUES ('existing', 'anyrouter', 'cookie', '', 'session=fixture', '42');
		PRAGMA user_version = 8;
	`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a.db = db
	target, err = a.getSite(t.Context(), "anyrouter")
	if err != nil || target.Profile != "anyrouter" || target.URL != "https://anyrouter.top" || !target.RequireAPIUser {
		t.Fatalf("migrated AnyRouter site = %#v, err = %v", target, err)
	}
	custom, err := a.getSite(t.Context(), "custom")
	if err != nil || custom.Profile != "anyrouter" {
		t.Fatalf("custom site = %#v, err = %v", custom, err)
	}
	saved, err := a.getAccount(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	item, err := readAccountForm(url.Values{"name": {"existing"}, "api_user": {"42"}}, saved, target)
	if err != nil || item.Mode != "cookie" || item.Secret != "session=fixture" {
		t.Fatalf("existing Cookie account was not preserved, mode = %q, err = %v", item.Mode, err)
	}
	added, err := readAccountForm(url.Values{
		"name": {"new"}, "site": {target.ID}, "mode": {"token"}, "secret": {"bearer fixture-token"}, "api_user": {"42"},
	}, account{}, target)
	if err != nil || added.Mode != "token" || added.Secret != "fixture-token" {
		t.Fatalf("new AnyRouter token account was not accepted, mode = %q, err = %v", added.Mode, err)
	}
	addedPassword, err := readAccountForm(url.Values{
		"name": {"pwd"}, "site": {target.ID}, "email": {"alice"}, "secret": {"secret-pass"},
	}, account{}, target)
	if err != nil || addedPassword.Mode != "password" || addedPassword.Login != "alice" || addedPassword.Secret != "secret-pass" {
		t.Fatalf("new AnyRouter password account was not accepted: %#v, err = %v", addedPassword, err)
	}
	if _, err := readAccountForm(url.Values{
		"name": {"legacy"}, "site": {target.ID}, "mode": {"cookie"}, "secret": {"session=abc"}, "api_user": {"42"},
	}, account{}, target); err == nil {
		t.Fatal("new AnyRouter cookie account should be rejected")
	}
	if _, err := db.Exec(`UPDATE sites SET url = ? WHERE id = 'anyrouter'`, upstream.URL); err != nil {
		t.Fatal(err)
	}
	got, err := a.performCheckin(t.Context(), item)
	if err != nil || got.Status != "success" || got.RewardPoints == nil || *got.RewardPoints != 125000 ||
		got.QuotaPoints == nil || *got.QuotaPoints != 1125000 || posts.Load() != 1 {
		t.Fatalf("New API check-in = %#v, err = %v", got, err)
	}
	got, err = a.performCheckin(t.Context(), item)
	if err != nil || got.Status != "already" || got.QuotaPoints == nil || *got.QuotaPoints != 1125000 || posts.Load() != 1 {
		t.Fatalf("repeated check-in = %#v, posts = %d, err = %v", got, posts.Load(), err)
	}
}

func TestNewAPIV1ScopedPATAndErrorCodes(t *testing.T) {
	t.Run("write-only PAT skips scope-denied prechecks and succeeds", func(t *testing.T) {
		var selfReads, posts atomic.Int32
		var checked atomic.Bool
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer pat_write_only" {
				t.Errorf("unexpected Authorization: %q", r.Header.Get("Authorization"))
			}
			if r.Header.Get("New-Api-User") != "" {
				t.Errorf("unexpected New-Api-User header: %q", r.Header.Get("New-Api-User"))
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/user/checkin":
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"success":false,"code":"ACCESS_TOKEN_SCOPE_DENIED","message":"The access token lacks the required permission: wallet:read"}`)
			case r.Method == http.MethodGet && r.URL.Path == userInfoPath:
				selfReads.Add(1)
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"success":false,"code":"ACCESS_TOKEN_SCOPE_DENIED","message":"The access token lacks the required permission: profile:read"}`)
			case r.Method == http.MethodPost && r.URL.Path == "/api/user/checkin":
				posts.Add(1)
				if checked.Swap(true) {
					io.WriteString(w, `{"success":false,"message":"Already checked in today"}`)
					return
				}
				io.WriteString(w, `{"success":true,"message":"Check-in successful","data":{"quota_awarded":250000,"checkin_date":"2026-12-02"}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer upstream.Close()

		a := &app{client: newCheckinClient(nil)}
		defer a.client.CloseIdleConnections()
		target := site{URL: upstream.URL, Profile: "anyrouter"}
		item := account{Mode: "token", Secret: "pat_write_only"}

		got := a.tokenCheckin(t.Context(), item, target, nil)
		if got.Status != "success" || got.RewardPoints == nil || *got.RewardPoints != 250000 ||
			got.QuotaPoints != nil || selfReads.Load() != 1 || posts.Load() != 1 {
			t.Fatalf("write-only PAT check-in = %#v, selfReads = %d, posts = %d", got, selfReads.Load(), posts.Load())
		}
		got = a.tokenCheckin(t.Context(), item, target, nil)
		if got.Status != "already" || selfReads.Load() != 2 || posts.Load() != 2 {
			t.Fatalf("write-only PAT repeat = %#v, selfReads = %d, posts = %d", got, selfReads.Load(), posts.Load())
		}
	})

	t.Run("missing wallet:write scope reports clear permission error", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"success":false,"code":"ACCESS_TOKEN_SCOPE_DENIED","message":"The access token lacks the required permission: wallet:write"}`)
		}))
		defer upstream.Close()

		a := &app{client: newCheckinClient(nil)}
		defer a.client.CloseIdleConnections()
		got := a.tokenCheckin(t.Context(), account{Mode: "token", Secret: "pat_no_write"}, site{URL: upstream.URL, Profile: "anyrouter"}, nil)
		if got.Status != "failed" || !strings.Contains(got.Message, "wallet:write") {
			t.Fatalf("missing scope outcome = %#v", got)
		}
	})

	t.Run("expired and retired token codes stop immediately", func(t *testing.T) {
		for _, tc := range []struct {
			code string
			want string
		}{
			{"ACCESS_TOKEN_EXPIRED", "访问令牌已过期"},
			{"ACCESS_TOKEN_LEGACY_RETIRED", "旧版访问令牌已停用"},
		} {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"success":false,"code":"`+tc.code+`","message":"Unauthorized"}`)
			}))
			a := &app{client: newCheckinClient(nil)}
			got := a.tokenCheckin(t.Context(), account{Mode: "token", Secret: "pat"}, site{URL: upstream.URL, Profile: "anyrouter"}, nil)
			a.client.CloseIdleConnections()
			upstream.Close()
			if got.Status != "failed" || !strings.Contains(got.Message, tc.want) || requests.Load() != 1 {
				t.Fatalf("%s outcome = %#v, requests = %d", tc.code, got, requests.Load())
			}
		}
	})

	t.Run("legacy session cookie rejected by New API v1.0 explains migration", func(t *testing.T) {
		var requests atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"success":false,"code":"AUTH_UNAUTHORIZED","message":"Unauthorized, invalid access token"}`)
		}))
		defer upstream.Close()

		a := &app{client: newCheckinClient(nil)}
		defer a.client.CloseIdleConnections()
		got := a.sessionCheckin(t.Context(), account{Mode: "cookie", Secret: "session=old", APIUser: "42"},
			site{URL: upstream.URL, Profile: "anyrouter"}, nil)
		if got.Status != "failed" || !strings.Contains(got.Message, "Session Cookie 已失效") || requests.Load() != 1 {
			t.Fatalf("legacy cookie on v1.0 = %#v, requests = %d", got, requests.Load())
		}
	})
}

func TestAnyRouterDirectPasswordCheckin(t *testing.T) {
	t.Run("New API v1.0 Bearer login check-in and logout via HTTP", func(t *testing.T) {
		const token = "eyJ.fixture.jwt"
		const sid = "sid-http-1"
		var reads, posts, logouts atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/user/login":
				if r.Method != http.MethodPost || r.URL.RawQuery != "turnstile=" {
					t.Errorf("unexpected login request: %s %s", r.Method, r.URL.RequestURI())
				}
				var creds struct {
					Username string `json:"username"`
					Password string `json:"password"`
				}
				if err := json.NewDecoder(r.Body).Decode(&creds); err != nil || creds.Username != "alice" || creds.Password != "secret-pass" {
					t.Errorf("unexpected login payload: %#v, err = %v", creds, err)
					http.Error(w, "bad creds", http.StatusUnauthorized)
					return
				}
				io.WriteString(w, `{"success":true,"message":"","data":{"access_token":"`+token+`","token_type":"Bearer","session":{"sid":"`+sid+`"},"user":{"id":42,"username":"alice"}}}`)
			case "/api/user/checkin", userInfoPath:
				if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("New-Api-User") != "42" {
					t.Errorf("%s %s missing Bearer token or user ID", r.Method, r.URL.Path)
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				switch {
				case r.URL.Path == "/api/user/checkin" && r.Method == http.MethodGet:
					io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
				case r.URL.Path == "/api/user/checkin" && r.Method == http.MethodPost:
					posts.Add(1)
					io.WriteString(w, `{"success":true,"data":{"quota_awarded":125000}}`)
				case reads.Add(1) == 1:
					io.WriteString(w, `{"success":true,"data":{"quota":1000000,"used_quota":0}}`)
				default:
					io.WriteString(w, `{"success":true,"data":{"quota":1125000,"used_quota":0}}`)
				}
			case "/api/user/auth/logout":
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Auth-Session") != sid {
					t.Errorf("unexpected logout: %s auth=%q sid=%q", r.Method, r.Header.Get("Authorization"), r.Header.Get("X-Auth-Session"))
				}
				logouts.Add(1)
				io.WriteString(w, `{"success":true,"message":""}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer upstream.Close()

		a := &app{client: newCheckinClient(nil)}
		defer a.client.CloseIdleConnections()
		got := a.passwordCheckin(t.Context(), account{Mode: "password", Login: "alice", Secret: "secret-pass"},
			site{URL: upstream.URL, Profile: "anyrouter"}, nil)
		if got.Status != "success" || got.QuotaPoints == nil || *got.QuotaPoints != 1125000 ||
			got.RewardPoints == nil || *got.RewardPoints != 125000 || reads.Load() != 2 || posts.Load() != 1 || logouts.Load() != 1 {
			t.Fatalf("direct password check-in = %#v, reads=%d posts=%d logouts=%d", got, reads.Load(), posts.Load(), logouts.Load())
		}
	})

	t.Run("legacy session cookie login response remains supported", func(t *testing.T) {
		var posts atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/user/login":
				http.SetCookie(w, &http.Cookie{Name: "session", Value: "legacy-sess", Path: "/", HttpOnly: true})
				io.WriteString(w, `{"success":true,"data":{"id":"42"}}`)
			case "/api/user/checkin", userInfoPath:
				if r.Header.Get("Cookie") != "session=legacy-sess; new_api_has_session=1" || r.Header.Get("New-Api-User") != "42" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				switch {
				case r.URL.Path == "/api/user/checkin" && r.Method == http.MethodGet:
					io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
				case r.URL.Path == "/api/user/checkin" && r.Method == http.MethodPost:
					posts.Add(1)
					io.WriteString(w, `{"success":true,"data":{"quota_awarded":100000}}`)
				default:
					io.WriteString(w, `{"success":true,"data":{"quota":500000,"used_quota":0}}`)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer upstream.Close()

		a := &app{client: newCheckinClient(nil)}
		defer a.client.CloseIdleConnections()
		got := a.passwordCheckin(t.Context(), account{Mode: "password", Login: "alice", Secret: "secret-pass"},
			site{URL: upstream.URL, Profile: "anyrouter"}, nil)
		if got.Status != "success" || got.RewardPoints == nil || *got.RewardPoints != 100000 || posts.Load() != 1 {
			t.Fatalf("legacy HTTP login check-in = %#v, posts=%d", got, posts.Load())
		}
	})

	t.Run("handles 2FA, site denial, and rejected credentials", func(t *testing.T) {
		cases := []struct {
			name   string
			handle func(w http.ResponseWriter, r *http.Request)
			status string
			substr string
		}{
			{
				name: "2fa",
				handle: func(w http.ResponseWriter, r *http.Request) {
					io.WriteString(w, `{"success":true,"data":{"require_verification":true,"flow_token":"f1"}}`)
				},
				status: "verification",
				substr: "二次验证",
			},
			{
				name: "site-denied",
				handle: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Tengine-Error", "denied by http_custom")
					io.WriteString(w, "<html>denied</html>")
				},
				status: "failed",
				substr: "POST /api/user/login（HTTP 200）",
			},
			{
				name: "bad-creds",
				handle: func(w http.ResponseWriter, r *http.Request) {
					io.WriteString(w, `{"success":false,"message":"Username or password is incorrect, or user has been banned"}`)
				},
				status: "failed",
				substr: "拒绝账号密码登录",
			},
			{
				name: "disabled",
				handle: func(w http.ResponseWriter, r *http.Request) {
					io.WriteString(w, `{"success":false,"message":"Password login has been disabled by administrator"}`)
				},
				status: "failed",
				substr: "已关闭密码登录",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var requests atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					tc.handle(w, r)
				}))
				defer upstream.Close()
				a := &app{client: newCheckinClient(nil)}
				defer a.client.CloseIdleConnections()
				got := a.passwordCheckin(t.Context(), account{Mode: "password", Login: "alice", Secret: "secret"},
					site{URL: upstream.URL, Profile: "anyrouter"}, nil)
				if got.Status != tc.status || !strings.Contains(got.Message, tc.substr) || requests.Load() != 1 {
					t.Fatalf("%s = %#v, requests=%d", tc.name, got, requests.Load())
				}
			})
		}
	})
}

func TestDisabledAccountIsExcludedFromAutoCheckin(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "checkin.sqlite3"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	checkins := make(chan string, 8)
	notices := make(chan string, 8)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/robot/send":
			var notice struct{ Text struct{ Content string } }
			if err := json.NewDecoder(r.Body).Decode(&notice); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			notices <- notice.Text.Content
			io.WriteString(w, `{"errcode":0}`)
		case r.URL.Path == "/api/user/self":
			io.WriteString(w, `{"success":true,"data":{"quota":500000}}`)
		case r.Method == http.MethodPost:
			auth := r.Header.Get("Authorization")
			checkins <- auth
			if auth == "Bearer active-account" {
				io.WriteString(w, `{"code":0,"data":{"quota_awarded":100000}}`)
				return
			}
			io.WriteString(w, `{"success":true,"data":{"quota_awarded":100000}}`)
		default:
			io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
		}
	}))
	defer mock.Close()

	if _, err := db.Exec(`INSERT INTO sites (id, name, url, profile, require_api_user) VALUES ('fixture', 'Example', ?, 'anyrouter', false)`, mock.URL); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"active-account", "paused-account"} {
		if _, err := db.Exec(`INSERT INTO accounts (name, site, mode, login, secret, api_user)
			VALUES (?, 'fixture', 'token', '', ?, '')`, name, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE notification_settings SET webhook = ? WHERE id = 1`, mock.URL+"/robot/send"); err != nil {
		t.Fatal(err)
	}
	dueAt := time.Now().Add(-time.Minute).Unix()
	if _, err := db.Exec(`UPDATE schedule SET enabled = 1, next_run = ? WHERE id = 1`, dueAt); err != nil {
		t.Fatal(err)
	}

	a := &app{
		ctx:      t.Context(),
		db:       db,
		client:   newCheckinClient(nil),
		sessions: map[string]time.Time{"test": time.Now().Add(time.Hour)},
	}
	handler := a.routes()
	setEnabled := func(id, value, notice string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/accounts/"+id+"/enabled", strings.NewReader("enabled="+value))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: a.sessionCookie(), Value: "test"})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/?notice="+notice+"#account-"+id {
			t.Fatalf("toggle returned HTTP %d, location %q", res.Code, res.Header().Get("Location"))
		}
	}

	setEnabled("2", "0", "account-disabled")
	if _, err := a.runAccount(2, "auto"); !errors.Is(err, errAutoCheckinDisabled) {
		t.Fatalf("automatic worker did not respect the current account setting: %v", err)
	}
	if outcome, err := a.runAccount(2, "manual"); err != nil || outcome == nil || outcome.Status != "success" {
		t.Fatalf("manual sign-in for the disabled account failed: %v", err)
	}
	if err := a.runDue(); err != nil {
		t.Fatal(err)
	}
	if len(checkins) != 2 || <-checkins != "Bearer paused-account" || <-checkins != "Bearer active-account" {
		t.Fatal("expected only the manual request for the paused account and an automatic request for the active account")
	}
	items, err := a.accounts(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatalf("load dashboard accounts: count=%d err=%v", len(items), err)
	}
	item := items[0]
	if item.Name != "active-account" || item.Status != "success" || item.Trigger != "auto" || item.RewardPoints == nil || *item.RewardPoints != 100000 {
		t.Fatalf("scheduled AnyRouter check-in was not saved: account=%q status=%q trigger=%q reward=%v", item.Name, item.Status, item.Trigger, item.RewardPoints)
	}
	if len(notices) != 1 {
		t.Fatalf("expected one scheduled summary, got %d", len(notices))
	}
	if summary := <-notices; !strings.Contains(summary, "active-account") || strings.Contains(summary, "paused-account") {
		t.Fatalf("unexpected scheduled summary: %s", summary)
	}

	setEnabled("1", "0", "account-disabled")
	if _, err := db.Exec(`UPDATE schedule SET next_run = ? WHERE id = 1`, dueAt); err != nil {
		t.Fatal(err)
	}
	if err := a.runDue(); err != nil {
		t.Fatal(err)
	}
	schedule, err := a.schedule(t.Context())
	if err != nil || schedule.NextRun <= dueAt || len(checkins) != 0 || len(notices) != 0 {
		t.Fatalf("schedule should advance quietly when all accounts are disabled: %#v, %v", schedule, err)
	}
	setEnabled("2", "1", "account-enabled")
	if item, err := a.getAccount(t.Context(), 2); err != nil || !item.Enabled || len(checkins) != 0 {
		t.Fatalf("re-enabling did not persist or unexpectedly triggered a sign-in: %v", err)
	}
}
