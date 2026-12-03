package main

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

const (
	logPageSize  = 50
	logCutoffSQL = `? - (SELECT days * 86400 FROM log_settings WHERE id = 1 AND days > 0)`
	purgeLogSQL  = `DELETE FROM checkin_logs WHERE run_at <= ` + logCutoffSQL
)

type checkinLog struct {
	AccountName string
	SiteName    string
	RunAt       int64
	Status      string
	Message     string
	Trigger     string
}

func (a *app) recordCheckin(item account, outcome result, trigger string, runAt int64) error {
	tx, err := a.db.BeginTx(a.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var quotaUpdatedAt, rewardAt *int64
	if outcome.QuotaPoints != nil {
		quotaUpdatedAt = &runAt
	}
	if outcome.RewardPoints != nil {
		rewardAt = &runAt
	}
	if _, err := tx.ExecContext(a.ctx, `UPDATE accounts SET last_run = ?, status = ?, message = ?, trigger = ?,
		quota_points = COALESCE(?, quota_points), quota_updated_at = COALESCE(?, quota_updated_at),
		reward_points = COALESCE(?, reward_points), reward_at = COALESCE(?, reward_at) WHERE id = ?`,
		runAt, outcome.Status, outcome.Message, trigger, outcome.QuotaPoints, quotaUpdatedAt, outcome.RewardPoints, rewardAt, item.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(a.ctx, `INSERT INTO checkin_logs (account_name, site, run_at, status, message, trigger, site_name)
		VALUES (?, ?, ?, ?, ?, ?, COALESCE((SELECT name FROM sites WHERE id = ?), ?))`,
		item.Name, item.Site, runAt, outcome.Status, outcome.Message, trigger, item.Site, item.Site); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) logEntries(ctx context.Context, now int64, offset int64) ([]checkinLog, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT account_name, COALESCE(NULLIF(site_name, ''), site), run_at, status, message, trigger FROM checkin_logs
		WHERE run_at > COALESCE(`+logCutoffSQL+`, 0) ORDER BY run_at DESC, id DESC LIMIT ? OFFSET ?`,
		now, logPageSize+1, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var logs []checkinLog
	for rows.Next() {
		var entry checkinLog
		if err := rows.Scan(&entry.AccountName, &entry.SiteName, &entry.RunAt, &entry.Status, &entry.Message, &entry.Trigger); err != nil {
			return nil, err
		}
		logs = append(logs, entry)
	}
	return logs, rows.Err()
}

func (a *app) updateLogRetention(ctx context.Context, days int64, now int64) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE log_settings SET days = ? WHERE id = 1`, days); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, purgeLogSQL, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *app) logsPage(w http.ResponseWriter, r *http.Request) {
	a.showLogs(w, r, http.StatusOK, "")
}

func (a *app) showLogs(w http.ResponseWriter, r *http.Request, status int, message string) {
	page, err := strconv.ParseInt(r.URL.Query().Get("page"), 10, 32)
	if err != nil || page < 1 {
		page = 1
	}
	var days int64
	if err := a.db.QueryRowContext(r.Context(), `SELECT days FROM log_settings WHERE id = 1`).Scan(&days); err != nil {
		serverError(w, err)
		return
	}
	entries, err := a.logEntries(r.Context(), time.Now().Unix(), (page-1)*logPageSize)
	if err != nil {
		serverError(w, err)
		return
	}
	var next int64
	if len(entries) > logPageSize {
		entries = entries[:logPageSize]
		next = page + 1
	}
	render(w, "logs.html", status, struct {
		Entries  []checkinLog
		Days     int64
		Page     int64
		Previous int64
		Next     int64
		Error    string
		Saved    bool
	}{entries, days, page, page - 1, next, message, r.URL.Query().Get("notice") == "saved"})
}

func (a *app) saveLogRetention(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.showLogs(w, r, http.StatusBadRequest, "日志设置表单无效")
		return
	}
	days, err := strconv.ParseInt(r.PostForm.Get("days"), 10, 64)
	if err != nil || days < 0 {
		a.showLogs(w, r, http.StatusBadRequest, "请输入 0 或正整数作为日志保留天数")
		return
	}
	if err := a.updateLogRetention(r.Context(), days, time.Now().Unix()); err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, "/logs?notice=saved", http.StatusSeeOther)
}
