package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenCheckinSelectsProxyPerRun(t *testing.T) {
	var directRequests, proxiedRequests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := directRequests.Add(1)
		if r.URL.Path == "/api/user/self" {
			if (count != 2 && count != 4) || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Error("quota requests must surround check-in and use the same credentials")
			}
			if count == 2 {
				fmt.Fprint(w, `{"success":true,"data":{"quota":1000000,"used_quota":0}}`)
			} else {
				fmt.Fprint(w, `{"success":true,"data":{"quota":1250000,"used_quota":0}}`)
			}
			return
		}
		if r.Method == http.MethodPost {
			fmt.Fprint(w, `{"success":true,"data":{"quota_awarded":150000}}`)
			return
		}
		fmt.Fprint(w, `{"success":true}`)
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := proxiedRequests.Add(1)
		if r.URL.Host != strings.TrimPrefix(upstream.URL, "http://") || (r.URL.Path != "/api/user/checkin" && r.URL.Path != "/api/user/self") {
			t.Errorf("proxy got unexpected target %s", r.URL)
		}
		if r.Header.Get("Proxy-Authorization") != "Basic Zml4dHVyZTpzZWNyZXQ=" {
			t.Error("proxy authentication was not sent")
		}
		if r.URL.Path == "/api/user/self" {
			if count == 2 {
				fmt.Fprint(w, `{"success":true,"data":{"quota":20000,"used_quota":100000}}`)
			} else {
				fmt.Fprint(w, `{"success":true,"data":{"quota":0,"used_quota":160000}}`)
			}
			return
		}
		fmt.Fprint(w, `{"success":true}`)
	}))
	defer proxy.Close()

	proxyURL, err := parseProxyURL(strings.Replace(proxy.URL, "://", "://fixture:secret@", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTP_PROXY", proxy.URL)
	a := &app{client: newCheckinClient(nil)}
	defer a.client.CloseIdleConnections()
	request := httptest.NewRequest(http.MethodGet, "http://upstream.test", nil)
	if ambientProxy, err := a.client.Transport.(*http.Transport).Proxy(request); ambientProxy != nil || err != nil {
		t.Fatal("the direct client uses an ambient proxy")
	}
	item := account{Secret: "fixture-token"}
	target := site{URL: upstream.URL}
	if got := a.tokenCheckin(t.Context(), item, target, nil); got.Status != "success" || got.QuotaPoints == nil ||
		*got.QuotaPoints != 1250000 || got.RewardPoints == nil || *got.RewardPoints != 150000 {
		t.Fatalf("direct check-in = %#v", got)
	}
	if got := a.tokenCheckin(t.Context(), item, target, proxyURL); got.Status != "success" || got.QuotaPoints == nil ||
		*got.QuotaPoints != 0 || got.RewardPoints == nil || *got.RewardPoints != 40000 {
		t.Fatalf("proxied check-in = %#v", got)
	}
	if directRequests.Load() != 4 || proxiedRequests.Load() != 4 {
		t.Fatalf("direct requests = %d, proxied requests = %d", directRequests.Load(), proxiedRequests.Load())
	}
}

func TestEnabledProxyWithoutAddressRecordsFailure(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "checkin.sqlite3"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO accounts (name, site, mode, login, secret, api_user, use_proxy)
		VALUES ('account', 'anyrouter', 'cookie', '', 'fixture', '', 1)`); err != nil {
		t.Fatal(err)
	}
	a := &app{ctx: t.Context(), db: db}
	if outcome, err := a.runAccount(1, "auto"); outcome == nil || err != nil {
		t.Fatalf("check-in recorded = %t, err = %v", outcome != nil, err)
	}
	entries, err := a.logEntries(t.Context(), time.Now().Unix(), 0)
	if err != nil || len(entries) != 1 || entries[0].Status != "failed" || !strings.Contains(entries[0].Message, "代理地址") {
		t.Fatalf("log entries = %#v, err = %v", entries, err)
	}
}
