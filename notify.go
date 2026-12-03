package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (a *app) saveNotification(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "通知设置表单无效"})
		return
	}
	var webhook, secret string
	notice := "notify-cleared"
	if r.PostForm.Get("action") != "clear" {
		address, err := parseWebURL(r.PostForm.Get("webhook"))
		if err != nil {
			a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "请输入有效的钉钉机器人 Webhook"})
			return
		}
		if !a.public.allowsWebhook(address) {
			a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "公网模式需要钉钉官方机器人 Webhook"})
			return
		}
		webhook = address.String()
		secret = strings.TrimSpace(r.PostForm.Get("secret"))
		notice = "notify-saved"
	}
	if _, err := a.db.ExecContext(r.Context(), `UPDATE notification_settings SET webhook = ?, secret = ? WHERE id = 1`,
		a.secrets.seal(credentialWebhook, webhook), a.secrets.seal(credentialSigning, secret)); err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, "/?notice="+notice+"#notification", http.StatusSeeOther)
}

func (a *app) notifyAutomaticCheckin(dueAt int64, finishedAt time.Time) error {
	items, err := a.accounts(a.ctx)
	if err != nil {
		return err
	}
	var completed []account
	for _, item := range items {
		if item.Enabled && item.LastRun >= dueAt {
			completed = append(completed, item)
		}
	}
	_, err = a.notifyCheckinSummary("自动签到汇总", completed, finishedAt)
	return err
}

type checkinCounts struct {
	success, failed, skipped int
}

func countCheckins(items []account) checkinCounts {
	var totals checkinCounts
	for _, item := range items {
		switch item.Status {
		case "success", "already":
			totals.success++
		case "skipped":
			totals.skipped++
		default:
			totals.failed++
		}
	}
	return totals
}

func (a *app) notifyCheckinSummary(title string, items []account, finishedAt time.Time) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	var webhook, secret string
	err := a.db.QueryRowContext(a.ctx, `SELECT webhook, secret FROM notification_settings WHERE id = 1`).Scan(&webhook, &secret)
	if err != nil || webhook == "" {
		return false, err
	}
	webhook, err = a.secrets.open(credentialWebhook, webhook)
	if err != nil {
		return false, err
	}
	secret, err = a.secrets.open(credentialSigning, secret)
	if err != nil {
		return false, err
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		line := fmt.Sprintf("%s / %s | %s", item.SiteName, item.Name, item.Message)
		if item.QuotaPoints != nil {
			line += " | 额度 " + formatQuota(*item.QuotaPoints)
		}
		lines = append(lines, line)
	}
	totals := countCheckins(items)
	summary := fmt.Sprintf("总计 %d | 成功 %d | 失败 %d", len(items), totals.success, totals.failed)
	if totals.skipped != 0 {
		summary += fmt.Sprintf(" | 跳过 %d", totals.skipped)
	}
	content := fmt.Sprintf("AnyRouter %s\n执行时间 %s（北京时间）\n%s\n\n%s",
		title, finishedAt.In(beijing).Format("2006-01-02 15:04:05"), summary, strings.Join(lines, "\n"))
	err = a.sendDingTalk(webhook, secret, content, finishedAt)
	return err == nil, err
}

func (a *app) sendDingTalk(webhook, secret, content string, now time.Time) error {
	address, err := parseWebURL(webhook)
	if err != nil {
		return err
	}
	if !a.public.allowsWebhook(address) {
		return errors.New("VPS 只允许发送到钉钉官方机器人 Webhook")
	}
	if secret != "" {
		timestamp := strconv.FormatInt(now.UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(timestamp + "\n" + secret))
		query := address.Query()
		query.Set("timestamp", timestamp)
		query.Set("sign", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		address.RawQuery = query.Encode()
	}
	body, _ := json.Marshal(struct {
		MsgType string            `json:"msgtype"`
		Text    map[string]string `json:"text"`
	}{"text", map[string]string{"content": content}})
	req, err := http.NewRequestWithContext(a.ctx, http.MethodPost, address.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("无法构造钉钉通知请求")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return errors.New("无法连接钉钉机器人")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("钉钉机器人返回 HTTP %d", resp.StatusCode)
	}
	var reply struct {
		ErrCode *int `json:"errcode"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&reply); err != nil || reply.ErrCode == nil {
		return errors.New("钉钉机器人返回了无法识别的响应")
	}
	if *reply.ErrCode != 0 {
		return fmt.Errorf("钉钉机器人拒绝通知，错误码 %d", *reply.ErrCode)
	}
	return nil
}
