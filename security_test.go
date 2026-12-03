package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestPublicAccessAndSecureSession(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var fetches atomic.Int32
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cdn-cgi/access/certs" {
			t.Error("unexpected Cloudflare signing keys path")
		}
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kid": "test-key", "kty": "RSA", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	defer keys.Close()
	const audience = "test-audience"
	origin := &url.URL{Scheme: "https", Host: "checkin.example.test"}
	a := &app{
		public: &publicConfig{origin: origin, access: &accessVerifier{issuer: keys.URL, audience: audience, client: keys.Client()}},
		admin:  sha256.Sum256([]byte("admin")), password: sha256.Sum256([]byte("test-admin-password")),
		sessions: make(map[string]time.Time),
	}
	handler := a.routes()
	sign := func(issuer, aud string, expiry time.Time) string {
		t.Helper()
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
			Issuer: issuer, Audience: jwt.ClaimStrings{aud}, ExpiresAt: jwt.NewNumericDate(expiry),
		})
		token.Header["kid"] = "test-key"
		signed, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	login := func(assertion, host, requestOrigin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/login", strings.NewReader("username=admin&password=test-admin-password"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", requestOrigin)
		req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
		req.Header.Set("CF-Connecting-IP", "198.51.100.2")
		req.Header.Set("X-Forwarded-Proto", "https")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	now := time.Now()
	good := sign(keys.URL, audience, now.Add(time.Hour))
	for _, test := range []struct {
		token, host, referer string
		status               int
	}{
		{"", origin.Host, origin.String(), http.StatusForbidden},
		{good, "wrong.example.test", origin.String(), http.StatusMisdirectedRequest},
		{sign(keys.URL, "another-app", now.Add(time.Hour)), origin.Host, origin.String(), http.StatusForbidden},
		{sign("https://another-team.example.test", audience, now.Add(time.Hour)), origin.Host, origin.String(), http.StatusForbidden},
		{sign(keys.URL, audience, now.Add(-time.Hour)), origin.Host, origin.String(), http.StatusForbidden},
		{good, origin.Host, "https://wrong.example.test", http.StatusForbidden},
		{good, origin.Host, "", http.StatusForbidden},
	} {
		if res := login(test.token, test.host, test.referer); res.Code != test.status {
			t.Fatalf("got HTTP %d, expected %d", res.Code, test.status)
		}
	}
	res := login(good, origin.Host, origin.String())
	if res.Code != http.StatusSeeOther || res.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("valid login returned %d", res.Code)
	}
	cookies := res.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-checkin_session" || !cookies[0].Secure || !cookies[0].HttpOnly ||
		cookies[0].Domain != "" || cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("public session cookie attributes are invalid")
	}
	if fetches.Load() != 1 {
		t.Fatalf("signing keys fetched %d times", fetches.Load())
	}
}

func TestLoginLimitCannotBeResetByForwardingHeaders(t *testing.T) {
	a := &app{admin: sha256.Sum256([]byte("admin")), password: sha256.Sum256([]byte("correct"))}
	handler := a.routes()
	for i := range 6 {
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=wrong"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", string(rune('a'+i)))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if i < 5 && res.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, res.Code)
		}
		if i == 5 && (res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") == "") {
			t.Fatalf("attempt after limit = %d", res.Code)
		}
	}
}

func TestDirectHTTPSRetainsPublicModeProtections(t *testing.T) {
	const host, origin = "checkin.example.test", "https://checkin.example.test"
	t.Setenv("CHECKIN_CF_ACCESS_TEAM", "")
	t.Setenv("CHECKIN_CF_ACCESS_AUD", "")
	t.Setenv("CHECKIN_CF_ACCESS_REQUIRED", "")
	if _, err := loadPublicConfig(origin, "127.0.0.1:8080", ""); err == nil {
		t.Fatal("public mode accepted missing Access settings by default")
	}
	t.Setenv("CHECKIN_CF_ACCESS_REQUIRED", "0")
	t.Setenv("CHECKIN_ALLOWED_SITE_URLS", "https://site.example.test")
	public, err := loadPublicConfig(origin, "127.0.0.1:8080", "")
	if err != nil {
		t.Fatal(err)
	}
	if !public.allowsSite("https://site.example.test") || public.allowsSite("https://wrong.example.test") {
		t.Fatal("direct HTTPS ignored the approved site list")
	}
	a := &app{
		public:   public,
		admin:    sha256.Sum256([]byte("admin")),
		password: sha256.Sum256([]byte("test-admin-password")),
		sessions: make(map[string]time.Time),
	}
	handler := a.routes()
	for _, test := range []struct {
		method, target, requestOrigin string
		status                        int
	}{
		{http.MethodGet, "http://" + host + "/login", "", http.StatusOK},
		{http.MethodGet, "http://" + host + "/", "", http.StatusSeeOther},
		{http.MethodGet, "http://wrong.example.test/login", "", http.StatusMisdirectedRequest},
		{http.MethodPost, "http://" + host + "/login", "https://wrong.example.test", http.StatusForbidden},
	} {
		req := httptest.NewRequest(test.method, test.target, nil)
		req.Header.Set("Origin", test.requestOrigin)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != test.status {
			t.Fatalf("%s %s returned %d; expected %d", test.method, test.target, res.Code, test.status)
		}
		if test.status == http.StatusOK && res.Header().Get("Referrer-Policy") != "same-origin" {
			t.Fatalf("login must allow the browser to send its same-origin form Origin, got Referrer-Policy %q", res.Header().Get("Referrer-Policy"))
		}
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/login", strings.NewReader("username=admin&password=test-admin-password"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	cookies := res.Result().Cookies()
	if res.Code != http.StatusSeeOther || res.Header().Get("Strict-Transport-Security") == "" ||
		len(cookies) != 1 || cookies[0].Name != "__Host-checkin_session" || !cookies[0].Secure || !cookies[0].HttpOnly ||
		cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("direct HTTPS requires HSTS and a secure app session cookie")
	}
}

func TestCredentialMigrationEncryptsAndRejectsWrongKey(t *testing.T) {
	dir := t.TempDir()
	codecFor := func(value byte) *secretCodec {
		t.Helper()
		key := filepath.Join(dir, "key")
		if err := os.WriteFile(key, []byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{value}, 32))), 0600); err != nil {
			t.Fatal(err)
		}
		codec, err := loadSecretCodec(key)
		if err != nil {
			t.Fatal(err)
		}
		return codec
	}
	dbPath := filepath.Join(dir, "checkin.sqlite3")
	db, err := openStore(dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const accountSecret = "test-credential-for-account"
	const proxy = "http://test-user:test-credential-for-proxy@127.0.0.1:7890"
	const hook = "https://oapi.dingtalk.com/robot/send?access_token=test-credential-for-hook"
	const signing = "test-credential-for-signing"
	if _, err := db.Exec(`INSERT INTO accounts (name, site, mode, login, secret, api_user) VALUES ('account', 'anyrouter', 'cookie', '', ?, '1')`, accountSecret); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE proxy_settings SET address = ? WHERE id = 1`, proxy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE notification_settings SET webhook = ?, secret = ? WHERE id = 1`, hook, signing); err != nil {
		t.Fatal(err)
	}
	codec := codecFor(1)
	if err := prepareSecrets(db, codec); err != nil {
		t.Fatal(err)
	}
	if prepareSecrets(db, nil) == nil || prepareSecrets(db, codecFor(2)) == nil {
		t.Fatal("encrypted database opened without the original key")
	}
	if err := prepareSecrets(db, codec); err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, secrets: codec}
	if item, err := a.getAccount(t.Context(), 1); err != nil || item.Secret != accountSecret {
		t.Fatalf("account credential failed to load: %v", err)
	}
	if address, err := a.proxyAddress(t.Context()); err != nil || address != proxy {
		t.Fatalf("proxy credential failed to load: %v", err)
	}
	var rawHook, rawSigning string
	if err := db.QueryRow(`SELECT webhook, secret FROM notification_settings WHERE id = 1`).Scan(&rawHook, &rawSigning); err != nil {
		t.Fatal(err)
	}
	if value, err := codec.open(credentialWebhook, rawHook); err != nil || value != hook {
		t.Fatalf("webhook failed to load: %v", err)
	}
	if value, err := codec.open(credentialSigning, rawSigning); err != nil || value != signing {
		t.Fatalf("signing key failed to load: %v", err)
	}
	if _, err := codec.open(credentialWebhook, rawSigning); err == nil {
		t.Fatal("credential authenticated in the wrong field")
	}
	data, err := os.ReadFile(dbPath)
	if err != nil || bytes.Contains(data, []byte("test-credential-for-")) {
		t.Fatal("migrated SQLite file contains plaintext credentials")
	}
}
