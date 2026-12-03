package main

import (
	"context"
	"database/sql"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

type account struct {
	ID             int64
	Name           string
	Site           string
	SiteName       string
	SiteURL        string
	Mode           string
	Login          string
	Secret         string
	APIUser        string
	UseProxy       bool
	Enabled        bool
	QuotaPoints    *float64
	QuotaUpdatedAt int64
	RewardPoints   *float64
	RewardAt       int64
	LastRun        int64
	Status         string
	Message        string
	Trigger        string
}

type schedule struct {
	Enabled bool
	Clock   string
	NextRun int64
}

var beijing = time.FixedZone("CST", 8*60*60)

func openStore(path, initialProxy string) (*sql.DB, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initStore(db, initialProxy); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func initStore(db *sql.DB, initialProxy string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 9 {
		return tx.Commit()
	}
	if version == 0 {
		if err := initBaseStore(tx); err != nil {
			return err
		}
	}
	if version < 2 {
		if err := initProxyStore(tx, initialProxy); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err := tx.Exec(`
			ALTER TABLE accounts ADD COLUMN quota_points REAL;
			ALTER TABLE accounts ADD COLUMN quota_updated_at INTEGER NOT NULL DEFAULT 0;
		`); err != nil {
			return err
		}
	}
	if version < 4 {
		if err := initSiteStore(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			CREATE TABLE notification_settings (
				id INTEGER PRIMARY KEY CHECK (id = 1), webhook TEXT NOT NULL, secret TEXT NOT NULL
			);
			INSERT INTO notification_settings VALUES (1, '', '');
		`); err != nil {
			return err
		}
	}
	if version < 5 {
		if _, err := tx.Exec(`
			CREATE TABLE credential_settings (
				id INTEGER PRIMARY KEY CHECK (id = 1), key_check TEXT NOT NULL, scrub_pending INTEGER NOT NULL
			);
			INSERT INTO credential_settings VALUES (1, '', 0);
		`); err != nil {
			return err
		}
	}
	if version < 6 {
		if _, err := tx.Exec(`
			ALTER TABLE accounts ADD COLUMN reward_points REAL;
			ALTER TABLE accounts ADD COLUMN reward_at INTEGER NOT NULL DEFAULT 0;
		`); err != nil {
			return err
		}
	}
	if version < 7 {
		if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1))`); err != nil {
			return err
		}
	}
	if version < 8 {
		if _, err := tx.Exec(`UPDATE sites SET profile = 'token' WHERE url = 'https://anyrouter.top' AND profile = 'anyrouter'`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`
		UPDATE sites SET profile = 'anyrouter'
			WHERE id = 'anyrouter' AND url = 'https://anyrouter.top' AND profile = 'token';
		PRAGMA user_version = 9;
	`); err != nil {
		return err
	}
	return tx.Commit()
}

func initProxyStore(tx *sql.Tx, initialProxy string) error {
	proxy, err := parseProxyURL(initialProxy)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`
		ALTER TABLE accounts ADD COLUMN use_proxy INTEGER NOT NULL DEFAULT 0 CHECK (use_proxy IN (0, 1));
		CREATE TABLE proxy_settings (id INTEGER PRIMARY KEY CHECK (id = 1), address TEXT NOT NULL);
		INSERT INTO proxy_settings VALUES (1, '');
	`); err != nil {
		return err
	}
	if proxy != nil {
		if _, err := tx.Exec(`UPDATE proxy_settings SET address = ? WHERE id = 1`, proxy.String()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE accounts SET use_proxy = 1`); err != nil {
			return err
		}
	}
	return nil
}

func initBaseStore(tx *sql.Tx) error {
	var legacy bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'accounts')`).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		if _, err := tx.Exec(`ALTER TABLE accounts RENAME TO accounts_legacy`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`
		CREATE TABLE accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			site TEXT NOT NULL,
			mode TEXT NOT NULL,
			login TEXT NOT NULL,
			secret TEXT NOT NULL,
			api_user TEXT NOT NULL,
			last_run INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL DEFAULT '',
			trigger TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS schedule (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER NOT NULL,
			clock TEXT NOT NULL,
			next_run INTEGER NOT NULL
		);
		INSERT OR IGNORE INTO schedule VALUES (1, 0, '09:00', 0);
		CREATE TABLE checkin_logs (
			id INTEGER PRIMARY KEY,
			account_name TEXT NOT NULL,
			site TEXT NOT NULL,
			run_at INTEGER NOT NULL,
			status TEXT NOT NULL,
			message TEXT NOT NULL,
			trigger TEXT NOT NULL
		);
		CREATE INDEX checkin_logs_run_at ON checkin_logs(run_at DESC, id DESC);
		CREATE TABLE log_settings (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			days INTEGER NOT NULL CHECK (days >= 0)
		);
		INSERT INTO log_settings VALUES (1, 30);
	`); err != nil {
		return err
	}
	if legacy {
		if _, err := tx.Exec(`
			INSERT INTO accounts (id, name, site, mode, login, secret, api_user, last_run, status, message, trigger)
				SELECT id, name, site, mode, login, secret, api_user, last_run, status, message, trigger FROM accounts_legacy;
			INSERT INTO checkin_logs (account_name, site, run_at, status, message, trigger)
				SELECT name, site, last_run, status, message, trigger FROM accounts_legacy WHERE last_run > 0;
			DROP TABLE accounts_legacy;
		`); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) accounts(ctx context.Context) ([]account, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT a.id, a.name, a.site, COALESCE(s.name, a.site), COALESCE(s.url, ''), a.mode, a.login, a.api_user,
		a.use_proxy, a.enabled, a.quota_points, a.quota_updated_at, a.reward_points, a.reward_at, a.last_run, a.status, a.message, a.trigger
		FROM accounts a LEFT JOIN sites s ON s.id = a.site ORDER BY a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []account
	for rows.Next() {
		var item account
		if err := rows.Scan(&item.ID, &item.Name, &item.Site, &item.SiteName, &item.SiteURL, &item.Mode, &item.Login, &item.APIUser, &item.UseProxy, &item.Enabled,
			&item.QuotaPoints, &item.QuotaUpdatedAt, &item.RewardPoints, &item.RewardAt, &item.LastRun, &item.Status, &item.Message, &item.Trigger); err != nil {
			return nil, err
		}
		accounts = append(accounts, item)
	}
	return accounts, rows.Err()
}

func (a *app) getAccount(ctx context.Context, id int64) (account, error) {
	var item account
	err := a.db.QueryRowContext(ctx, `SELECT id, name, site, mode, login, secret, api_user, use_proxy, enabled
		FROM accounts WHERE id = ?`, id).Scan(&item.ID, &item.Name, &item.Site, &item.Mode,
		&item.Login, &item.Secret, &item.APIUser, &item.UseProxy, &item.Enabled)
	if err == nil {
		item.Secret, err = a.secrets.open(credentialAccount, item.Secret)
	}
	return item, err
}

func (a *app) schedule(ctx context.Context) (schedule, error) {
	var s schedule
	err := a.db.QueryRowContext(ctx, `SELECT enabled, clock, next_run FROM schedule WHERE id = 1`).
		Scan(&s.Enabled, &s.Clock, &s.NextRun)
	return s, err
}

func nextDaily(now time.Time, clock string) time.Time {
	wall, _ := time.Parse("15:04", clock)
	year, month, day := now.In(beijing).Date()
	next := time.Date(year, month, day, wall.Hour(), wall.Minute(), 0, 0, beijing)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}
