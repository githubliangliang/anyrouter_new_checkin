package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testChrome(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("Chrome or Chromium is needed for the browser integration tests")
	return ""
}

func TestBrowserCheckinProfiles(t *testing.T) {
	chromePath := testChrome(t)
	for _, useProxy := range []bool{false, true} {
		name := "agentrouter"
		if useProxy {
			name = "agentrouter-proxy"
		}
		t.Run(name, func(t *testing.T) {
			const login = "fixture+email@example.test"
			const password = "example-pass\"word"
			var reads atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login":
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					fmt.Fprint(w, `<button type="button" onclick="document.querySelector('form').hidden=false">邮箱登录</button>
						<form action="/api/user/login" method="post" hidden>
						<input name="username"><input type="password" name="password">
						<button type="submit">登录</button></form>
						<script>
						document.querySelector('form').addEventListener('submit', event => {
							event.preventDefault();
							fetch(event.target.action, {method:'POST',body:new URLSearchParams(new FormData(event.target))});
						});
						</script>`)
				case "/api/user/login":
					if r.Method != http.MethodPost || r.FormValue("username") != login || r.FormValue("password") != password {
						t.Error("login form did not submit the configured credentials")
						http.Error(w, "invalid fixture credentials", http.StatusUnauthorized)
						return
					}
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "fixture", Path: "/", HttpOnly: true})
					http.SetCookie(w, &http.Cookie{Name: "other", Value: "not-needed", Path: "/"})
					fmt.Fprint(w, `{"success":true,"data":{"id":"42"}}`)
				case userInfoPath:
					if r.Header.Get("Cookie") != "session=fixture" || r.Header.Get("New-Api-User") != "42" {
						t.Error("sign-in API did not use the approved account session and user ID")
						http.Error(w, "invalid fixture session", http.StatusUnauthorized)
						return
					}
					if reads.Add(1) == 1 {
						fmt.Fprint(w, `{"success":true,"data":{"quota":1000000,"used_quota":50000}}`)
					} else {
						fmt.Fprint(w, `{"success":true,"data":{"quota":1100000,"used_quota":50000}}`)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()

			target := site{URL: upstream.URL, Profile: "agentrouter"}
			var proxy *url.URL
			if useProxy {
				// An ordinary authenticated HTTP proxy serves the approved fixture host.
				target.URL = "http://browser-fixture.test"
				forward := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Host != "browser-fixture.test" {
						http.NotFound(w, r)
						return
					}
					if r.Header.Get("Proxy-Authorization") != "Basic Zml4dHVyZTpzZWNyZXQ=" {
						w.Header().Set("Proxy-Authenticate", `Basic realm="fixture"`)
						w.WriteHeader(http.StatusProxyAuthRequired)
						return
					}
					upstream.Config.Handler.ServeHTTP(w, r)
				}))
				defer forward.Close()
				var err error
				proxy, err = parseProxyURL(strings.Replace(forward.URL, "://", "://fixture:secret@", 1))
				if err != nil {
					t.Fatal(err)
				}
			}

			a := &app{client: newCheckinClient(nil), chromePath: chromePath}
			defer a.client.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			got := a.sessionCheckin(ctx, account{Mode: "password", Login: login, Secret: password}, target, proxy)
			if got.Status != "success" || got.RewardPoints == nil || *got.RewardPoints != 100000 ||
				got.QuotaPoints == nil || *got.QuotaPoints != 1100000 || reads.Load() != 2 {
				t.Fatalf("check-in = %#v, reads = %d", got, reads.Load())
			}
		})
	}
}

func TestBrowserCheckinNewAPIV1BearerAndLogout(t *testing.T) {
	chromePath := testChrome(t)
	const login = "fixture_user"
	const password = "example-pass\"word"
	const token = "eyJ.fixture.access"
	const sid = "sid-12345"

	var reads, logouts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login", "/sign-in":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<script>
				if (location.pathname === '/login') history.replaceState(null, '', '/sign-in');
			</script>
			<form>
				<button type="button">GitHub</button>
				<input name="username">
				<input type="password" name="password">
				<button type="submit">Sign in</button>
			</form>
			<script>
			document.querySelector('form').addEventListener('submit', event => {
				event.preventDefault();
				const body = JSON.stringify({
					username: event.target.username.value,
					password: event.target.password.value
				});
				fetch('/api/user/login?turnstile=', {
					method: 'POST',
					headers: {'Content-Type': 'application/json'},
					body
				});
			});
			</script>`)
		case "/api/user/login":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "new_api_refresh", Value: sid + ".secret", Path: "/api/user/auth", HttpOnly: true})
			http.SetCookie(w, &http.Cookie{Name: "new_api_has_session", Value: "1", Path: "/"})
			fmt.Fprintf(w, `{"success":true,"message":"","data":{"access_token":%q,"token_type":"Bearer","session":{"sid":%q},"user":{"id":42,"username":%q}}}`,
				token, sid, login)
		case userInfoPath:
			if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("New-Api-User") != "42" {
				t.Errorf("%s %s missing Bearer token or user ID: auth=%q user=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("New-Api-User"))
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Cookie") != "" {
				t.Errorf("%s %s unexpectedly sent Cookie header with Bearer auth: %q", r.Method, r.URL.Path, r.Header.Get("Cookie"))
			}
			if reads.Add(1) == 1 {
				fmt.Fprint(w, `{"success":true,"data":{"quota":1000000,"used_quota":0}}`)
			} else {
				fmt.Fprint(w, `{"success":true,"data":{"quota":1125000,"used_quota":0}}`)
			}
		case "/api/user/auth/logout":
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Auth-Session") != sid {
				t.Errorf("unexpected logout request: %s auth=%q sid=%q", r.Method, r.Header.Get("Authorization"), r.Header.Get("X-Auth-Session"))
				http.Error(w, "bad logout", http.StatusBadRequest)
				return
			}
			logouts.Add(1)
			fmt.Fprint(w, `{"success":true,"message":""}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	a := &app{client: newCheckinClient(nil), chromePath: chromePath}
	defer a.client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	got := a.sessionCheckin(ctx, account{Mode: "password", Login: login, Secret: password},
		site{URL: upstream.URL, Profile: "agentrouter"}, nil)
	if got.Status != "success" || got.QuotaPoints == nil || *got.QuotaPoints != 1125000 ||
		got.RewardPoints == nil || *got.RewardPoints != 125000 {
		t.Fatalf("New API v1.0 browser check-in = %#v", got)
	}
	if reads.Load() != 2 || logouts.Load() != 1 {
		t.Fatalf("reads = %d, logouts = %d", reads.Load(), logouts.Load())
	}
}

func TestAnyRouterPasswordUsesSameBrowserForCheckin(t *testing.T) {
	chromePath := testChrome(t)
	var posts, logouts atomic.Int32
	var deny, rejectLogin atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sign-in":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<form action="/api/user/login" method="post"><input name="username"><input type="password" name="password"><button type="submit">Sign in</button></form>
			<script>document.querySelector('form').addEventListener('submit', event => {
				event.preventDefault();
				fetch(event.target.action, {method: 'POST', body: new URLSearchParams(new FormData(event.target))});
			});</script>`)
		case "/api/user/login":
			if r.Method != http.MethodPost || r.FormValue("username") != "alice" || r.FormValue("password") != "fixture" {
				http.Error(w, "invalid form credentials", http.StatusUnauthorized)
				return
			}
			if rejectLogin.Load() {
				fmt.Fprint(w, `{"success":false,"message":"Invalid parameters"}`)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "new_api_has_session", Value: "1", Path: "/"})
			fmt.Fprint(w, `{"success":true,"data":{"access_token":"fixture-token","session":{"sid":"fixture-sid"},"user":{"id":42}}}`)
		case "/api/user/checkin", userInfoPath, "/api/user/auth/logout":
			if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Cookie") != "new_api_has_session=1" {
				http.Error(w, "missing browser login session", http.StatusUnauthorized)
				return
			}
			switch {
			case r.URL.Path == "/api/user/auth/logout" && r.Method == http.MethodPost:
				if r.Header.Get("X-Auth-Session") != "fixture-sid" {
					t.Error("logout did not identify the login session")
				}
				logouts.Add(1)
				fmt.Fprint(w, `{"success":true}`)
			case r.URL.Path == userInfoPath && r.Method == http.MethodGet:
				fmt.Fprint(w, `{"success":true,"data":{"quota":500000}}`)
			case r.URL.Path == "/api/user/checkin" && r.Method == http.MethodPost:
				posts.Add(1)
				fmt.Fprint(w, `{"code":0,"data":{"quota_awarded":125000}}`)
			default:
				if deny.Load() {
					w.Header().Set("X-Tengine-Error", "denied by http_custom")
					fmt.Fprint(w, `<html>Request denied</html>`)
					return
				}
				fmt.Fprint(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	a := &app{client: newCheckinClient(nil), chromePath: chromePath}
	defer a.client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	item := account{Mode: "password", Login: "alice", Secret: "fixture"}
	target := site{URL: upstream.URL, Profile: "anyrouter"}
	got := a.sessionCheckin(ctx, item, target, nil)
	if got.Status != "success" || got.RewardPoints == nil || *got.RewardPoints != 125000 || posts.Load() != 1 || logouts.Load() != 1 {
		t.Fatalf("AnyRouter browser check-in = %#v, posts=%d, logouts=%d", got, posts.Load(), logouts.Load())
	}
	deny.Store(true)
	got = a.sessionCheckin(ctx, item, target, nil)
	if got.Status != "failed" || !strings.Contains(got.Message, "GET /api/user/checkin（HTTP 200）") || posts.Load() != 1 {
		t.Fatalf("AnyRouter browser check-in after site denial = %#v, posts=%d", got, posts.Load())
	}
	rejectLogin.Store(true)
	got = a.sessionCheckin(ctx, item, target, nil)
	if got.Status != "failed" || !strings.Contains(got.Message, "登录参数无效") || posts.Load() != 1 {
		t.Fatalf("AnyRouter browser check-in after login rejection = %#v, posts=%d", got, posts.Load())
	}
}

func TestBrowserLoginDetectsNewAPIV1SecondFactor(t *testing.T) {
	chromePath := testChrome(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<form><input name="username"><input type="password" name="password"><button type="submit">Sign in</button></form>
				<script>
				document.querySelector('form').addEventListener('submit', event => {
					event.preventDefault();
					fetch('/api/user/login?turnstile=', {method: 'POST'});
				});
				</script>`)
		case "/api/user/login":
			fmt.Fprint(w, `{"success":true,"data":{"require_verification":true,"flow_token":"flow-1","methods":[{"type":"totp"}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	a := &app{client: newCheckinClient(nil), chromePath: chromePath}
	defer a.client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	got := a.sessionCheckin(ctx, account{Mode: "password", Login: "fixture", Secret: "password"},
		site{URL: upstream.URL, Profile: "agentrouter"}, nil)
	if got.Status != "verification" || !strings.Contains(got.Message, "二次验证") {
		t.Fatalf("2FA login outcome = %#v", got)
	}
}

func TestBrowserLoginDoesNotSubmitToAnotherOrigin(t *testing.T) {
	chromePath := testChrome(t)
	var received atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Store(true)
	}))
	defer other.Close()
	login := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<form action="%s" method="post"><input name="username"><input type="password">
			<button type="submit">登录</button></form>`, other.URL)
	}))
	defer login.Close()
	a := &app{client: newCheckinClient(nil), chromePath: chromePath}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	got := a.sessionCheckin(ctx, account{Mode: "password", Login: "fixture", Secret: "password"},
		site{URL: login.URL, Profile: "agentrouter"}, nil)
	if got.Status != "failed" || !strings.Contains(got.Message, "其他源") || received.Load() {
		t.Fatalf("unexpected cross-origin form handling: %#v, foreign endpoint called = %t", got, received.Load())
	}
}
