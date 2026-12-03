package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

func (a *app) batchCheckin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "批量签到表单无效"})
		return
	}
	ids := make(map[int64]struct{})
	for _, value := range r.PostForm["account_id"] {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "选中的账号无效，请重新选择"})
			return
		}
		ids[id] = struct{}{}
	}
	if len(ids) == 0 {
		a.showDashboard(w, r, http.StatusBadRequest, dashboardView{Error: "请至少选择一个签到账号"})
		return
	}
	if !a.batchMu.TryLock() {
		a.showDashboard(w, r, http.StatusConflict, dashboardView{Error: "已有批量签到正在执行"})
		return
	}
	defer a.batchMu.Unlock()

	accounts, err := a.accounts(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	selected := make([]account, 0, len(ids))
	for _, item := range accounts {
		if _, ok := ids[item.ID]; ok {
			selected = append(selected, item)
		}
	}
	if len(selected) != len(ids) {
		a.showDashboard(w, r, http.StatusConflict, dashboardView{Error: "部分所选账号已删除，请重新选择"})
		return
	}

	for i := range selected {
		if a.ctx.Err() != nil {
			return
		}
		item := &selected[i]
		item.QuotaPoints = nil
		outcome, err := a.runAccount(item.ID, "batch")
		switch {
		case errors.Is(err, sql.ErrNoRows):
			item.Status, item.Message = "skipped", "账号已删除"
		case err != nil:
			log.Printf("batch check-in for account %d: %v", item.ID, err)
			item.Status, item.Message = "failed", "账号处理失败，请查看服务日志"
		case outcome == nil:
			item.Status, item.Message = "skipped", "该账号正在处理"
		default:
			item.Status, item.Message, item.QuotaPoints = outcome.Status, outcome.Message, outcome.QuotaPoints
		}
	}

	notification := "unconfigured"
	sent, err := a.notifyCheckinSummary("批量签到汇总", selected, time.Now())
	if err != nil {
		notification = "failed"
		log.Printf("批量签到钉钉通知发送失败：%v", err)
	} else if sent {
		notification = "sent"
	}
	totals := countCheckins(selected)
	query := url.Values{
		"notice": {"batch-done"},
		"ok":     {strconv.Itoa(totals.success)},
		"failed": {strconv.Itoa(totals.failed)},
		"skip":   {strconv.Itoa(totals.skipped)},
		"notify": {notification},
	}
	http.Redirect(w, r, "/?"+query.Encode(), http.StatusSeeOther)
}

func batchCheckinNotice(query url.Values) string {
	success, _ := strconv.Atoi(query.Get("ok"))
	failed, _ := strconv.Atoi(query.Get("failed"))
	skipped, _ := strconv.Atoi(query.Get("skip"))
	notification := map[string]string{
		"sent":         "钉钉汇总已发送。",
		"failed":       "钉钉汇总发送失败。",
		"unconfigured": "钉钉 Webhook 未配置。",
	}[query.Get("notify")]
	return fmt.Sprintf("批量签到完成，成功 %d，失败 %d，跳过 %d。%s", success, failed, skipped, notification)
}
