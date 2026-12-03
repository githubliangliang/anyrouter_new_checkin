package main

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenStoreMigratesLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checkin.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE accounts (
			id INTEGER PRIMARY KEY, name TEXT NOT NULL, site TEXT NOT NULL, mode TEXT NOT NULL,
			login TEXT NOT NULL, secret TEXT NOT NULL, api_user TEXT NOT NULL,
			last_run INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '', trigger TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO accounts VALUES (5, 'existing', 'tabitoken', 'token', '', 'fixture', '', 100, 'success', 'done', 'auto');
		CREATE TABLE schedule (id INTEGER PRIMARY KEY, enabled INTEGER NOT NULL, clock TEXT NOT NULL, next_run INTEGER NOT NULL);
		INSERT INTO schedule VALUES (1, 1, '22:00', 120);
	`)
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("prepare legacy database: %v, close: %v", err, closeErr)
	}

	const initialProxy = "http://127.0.0.1:7890"
	for _, startupValue := range []string{initialProxy, "http://127.0.0.1:7891"} {
		db, err = openStore(path, startupValue)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{db: db}
		item, err := a.getAccount(t.Context(), 5)
		if err != nil || item.Secret != "fixture" || item.Name != "existing" || !item.UseProxy {
			t.Fatalf("account migration failed: %v", err)
		}
		sites, err := a.configuredSites(t.Context())
		if err != nil || len(sites) != 3 || sites[2].ID != "tabitoken" || sites[2].Profile != "token" {
			t.Fatalf("migrated sites = %#v, err = %v", sites, err)
		}
		address, err := a.proxyAddress(t.Context())
		if err != nil || address != initialProxy {
			t.Fatalf("proxy address = %q, err = %v", address, err)
		}
		schedule, err := a.schedule(t.Context())
		if err != nil || !schedule.Enabled || schedule.Clock != "22:00" || schedule.NextRun != 120 {
			t.Fatalf("schedule = %#v, err = %v", schedule, err)
		}
		entries, err := a.logEntries(t.Context(), 120, 0)
		if err != nil || len(entries) != 1 || entries[0].AccountName != "existing" || entries[0].Trigger != "auto" {
			t.Fatalf("legacy logs = %#v, err = %v", entries, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAccountQuotaRetainsLastReading(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "checkin.sqlite3"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO accounts (name, site, mode, login, secret, api_user)
		VALUES ('account', 'gorouter', 'token', '', 'fixture', '1')`); err != nil {
		t.Fatal(err)
	}
	a := &app{ctx: t.Context(), db: db}
	item := account{ID: 1, Name: "account", Site: "gorouter"}
	quota := float64(1250000)
	for index, attempt := range []struct {
		value     *float64
		points    float64
		updatedAt int64
	}{
		{&quota, 1250000, 100},
		{nil, 1250000, 100},
		{new(float64), 0, 102},
	} {
		if err := a.recordCheckin(item, result{Status: "success", Message: "done", QuotaPoints: attempt.value}, "manual", 100+int64(index)); err != nil {
			t.Fatal(err)
		}
		items, err := a.accounts(t.Context())
		if err != nil || len(items) != 1 || items[0].QuotaPoints == nil || *items[0].QuotaPoints != attempt.points || items[0].QuotaUpdatedAt != attempt.updatedAt {
			t.Fatalf("quota reading after attempt = %#v, err = %v", items, err)
		}
	}
}

func TestAccountRetainsLatestRecordedCheckinReward(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "checkin.sqlite3"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO accounts (name, site, mode, login, secret, api_user)
		VALUES ('account', 'anyrouter', 'cookie', '', 'fixture', '1')`); err != nil {
		t.Fatal(err)
	}
	a := &app{ctx: t.Context(), db: db}
	item := account{ID: 1, Name: "account", Site: "anyrouter"}
	reward, zero := float64(125000), float64(0)
	for _, attempt := range []struct {
		at       int64
		status   string
		value    *float64
		expected float64
		rewardAt int64
	}{
		{100, "success", &reward, reward, 100},
		{101, "already", nil, reward, 100},
		{102, "failed", nil, reward, 100},
		{103, "success", nil, reward, 100},
		{104, "success", &zero, zero, 104},
	} {
		if err := a.recordCheckin(item, result{Status: attempt.status, RewardPoints: attempt.value}, "manual", attempt.at); err != nil {
			t.Fatal(err)
		}
		items, err := a.accounts(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		saved := items[0]
		if saved.RewardPoints == nil || *saved.RewardPoints != attempt.expected || saved.RewardAt != attempt.rewardAt || saved.LastRun != attempt.at {
			t.Fatalf("reward not recorded correctly after %s at %d: %#v", attempt.status, attempt.at, saved)
		}
	}
}

func TestLogRetentionAndAccountDeletion(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "checkin.sqlite3"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := &app{ctx: t.Context(), db: db}
	insertAccount := `INSERT INTO accounts (name, site, mode, login, secret, api_user) VALUES ('account', 'gorouter', 'token', '', 'fixture', '1')`
	if _, err := db.Exec(insertAccount); err != nil {
		t.Fatal(err)
	}
	item, err := a.getAccount(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC).Unix()
	if err := a.recordCheckin(item, result{Status: "failed", Message: "failed"}, "auto", now-86400); err != nil {
		t.Fatal(err)
	}
	if err := a.recordCheckin(item, result{Status: "success", Message: "done"}, "manual", now); err != nil {
		t.Fatal(err)
	}

	if err := a.updateLogRetention(t.Context(), 0, now+100*86400); err != nil {
		t.Fatal(err)
	}
	entries, err := a.logEntries(t.Context(), now+100*86400, 0)
	if err != nil || len(entries) != 2 || entries[0].Status != "success" || entries[1].Trigger != "auto" {
		t.Fatalf("unlimited logs = %#v, err = %v", entries, err)
	}
	if err := a.updateLogRetention(t.Context(), 1, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM accounts WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	fresh, err := db.Exec(insertAccount)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := fresh.LastInsertId(); err != nil || id <= 1 {
		t.Fatalf("account ID reused: %d, err = %v", id, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM checkin_logs`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("retained log count = %d, err = %v", count, err)
	}
	entries, err = a.logEntries(t.Context(), now, 0)
	if err != nil || len(entries) != 1 || entries[0].AccountName != item.Name || entries[0].Trigger != "manual" {
		t.Fatalf("logs after deletion = %#v, err = %v", entries, err)
	}
}
