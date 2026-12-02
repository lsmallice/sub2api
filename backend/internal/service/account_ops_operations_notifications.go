package service

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"
)

// Notification projection consumes committed operations events only. It never
// controls health, recovery, fallback or procurement and may be disabled alone.
type accountOperationsNotificationProjector interface {
	ProjectOperationsNotifications(context.Context, AccountOpsConfig) error
}

func (s *AccountOpsService) projectOperationsNotifications(ctx context.Context) {
	projector, ok := s.repo.(accountOperationsNotificationProjector)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := projector.ProjectOperationsNotifications(ctx, s.currentConfig()); err != nil {
		s.failures.Add(1)
	}
}

func isAccountHealthNotification(kind string) bool {
	return kind == "health_paused" || kind == "health_recovered"
}

func isAccountOperationsNotification(kind string) bool {
	return isAccountHealthNotification(kind) || kind == "request_fallback_enabled" || kind == "request_fallback_disabled" || kind == "request_fallback_unavailable"
}

func (s *AccountOpsService) operationsNotificationMessage(e *AccountOpsEvent) accountOpsMessage {
	title, action, color := "账号运营状态变更", "请核对账号运营记录。", "orange"
	switch e.Kind {
	case "health_paused":
		title, action = "账号已暂停调度", "请检查账号健康规则与故障原因；恢复需要新的成功验证。"
	case "health_recovered":
		title, action, color = "账号已确认恢复", "已撤销运营控制器持有的暂停。", "green"
	case "request_fallback_enabled":
		title, action = "请求兜底已启用", "指定 API 账号仅承接有兜底需求的分组；不会计入 OAuth 储备。"
	case "request_fallback_disabled":
		title, action, color = "请求兜底已退出", "健康 OAuth 已恢复；已在执行的请求继续完成。", "green"
	case "request_fallback_unavailable":
		title, action, color = "请求兜底不可用", "请核对指定 API 账号的状态、分组、模型与协议。", "red"
	}
	account := strings.Join(strings.Fields(e.AccountName), " ")
	if account == "" {
		account = "未指定账号"
	}
	if e.AccountID > 0 {
		account = fmt.Sprintf("%s (#%d)", account, e.AccountID)
	}
	observed := e.LastSeen.In(s.timezone).Format("2006-01-02 15:04:05 MST")
	fields := [][2]string{{"账号", account}, {"分组", e.GroupName}, {"状态", title}, {"时间", observed}, {"处理", action}}
	plain, markdown := make([]string, 0, len(fields)), "### "+title
	body := "<h2>" + html.EscapeString(title) + "</h2><table>"
	for _, field := range fields {
		if field[1] == "" {
			continue
		}
		plain = append(plain, field[0]+"："+field[1])
		markdown += "\n**" + field[0] + "**：" + escapeOpsMarkdown(field[1])
		body += "<tr><th>" + html.EscapeString(field[0]) + "</th><td>" + html.EscapeString(field[1]) + "</td></tr>"
	}
	body += "</table>"
	return accountOpsMessage{title: title, robotTitle: title, plain: strings.Join(plain, "\n"), markdown: markdown,
		html: body, color: color, account: account, balance: "不适用", threshold: "不适用", observedTime: observed}
}
