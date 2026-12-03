package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBatchCheckinProcessesOnlySelectedAccountsAndSendsOneSummary(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "checkin.sqlite3"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	checkins := make(chan string, 8)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/user/self":
			io.WriteString(w, `{"success":true,"data":{"quota":2000000}}`)
		case r.Method != http.MethodPost:
			io.WriteString(w, `{"success":true,"data":{"stats":{"checked_in_today":false}}}`)
		default:
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			checkins <- token
			if token == "broken" {
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"success":false}`)
				return
			}
			io.WriteString(w, `{"success":true}`)
		}
	}))
	defer site.Close()

	messages := make(chan string, 8)
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message struct {
			Text struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		messages <- message.Text.Content
		io.WriteString(w, `{"errcode":0}`)
	}))
	defer webhook.Close()

	if _, err := db.Exec(`INSERT INTO sites (id, name, url, profile, require_api_user) VALUES ('fixture', '示例站点', ?, 'token', false)`, site.URL); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"working", "broken", "busy", "unselected"} {
		if _, err := db.Exec(`INSERT INTO accounts (name, site, mode, login, secret, api_user) VALUES (?, 'fixture', 'token', '', ?, '')`, name, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE notification_settings SET webhook = ? WHERE id = 1`, webhook.URL); err != nil {
		t.Fatal(err)
	}
	a := &app{
		ctx:      t.Context(),
		db:       db,
		client:   newCheckinClient(nil),
		sessions: map[string]time.Time{"test": time.Now().Add(time.Hour)},
	}
	a.running.Store(int64(3), true)
	handler := a.routes()
	req := httptest.NewRequest(http.MethodPost, "/accounts/checkin",
		strings.NewReader(url.Values{"account_id": {"1", "2", "3", "1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: a.sessionCookie(), Value: "test"})
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusSeeOther {
		t.Fatalf("batch request returned HTTP %d", res.Code)
	}
	location, err := url.Parse(res.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	query := location.Query()
	if query.Get("ok") != "1" || query.Get("failed") != "1" || query.Get("skip") != "1" || query.Get("notify") != "sent" {
		t.Fatalf("unexpected completion status: %s", query.Encode())
	}
	if len(checkins) != 2 || <-checkins != "working" || <-checkins != "broken" {
		t.Fatal("batch must process each selected and available account exactly once")
	}
	if len(messages) != 1 {
		t.Fatalf("expected one DingTalk summary, got %d", len(messages))
	}
	message := <-messages
	for _, expected := range []string{"AnyRouter 批量签到汇总", "成功 1 | 失败 1 | 跳过 1", "working", "broken", "busy", "$4.00"} {
		if !strings.Contains(message, expected) {
			t.Errorf("summary missing %q: %s", expected, message)
		}
	}
	if strings.Contains(message, "unselected") {
		t.Fatal("summary included an unselected account")
	}
	logs, err := a.logEntries(t.Context(), time.Now().Unix(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 || logs[0].Trigger != "batch" || logs[1].Trigger != "batch" {
		t.Fatalf("expected batch records for the signed accounts, got %+v", logs)
	}
}
