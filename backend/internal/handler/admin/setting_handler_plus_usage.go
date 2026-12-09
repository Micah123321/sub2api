package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const (
	plusUsageAlertSubject = "Plus / Team号池用量告警"
	plusUsageAlertMaxBody = 256 << 10
)

type plusUsageAlert struct {
	Window        string  `json:"window"`
	UsedPercent   float64 `json:"used_percent"`
	AccountCount  int     `json:"account_count"`
	UsedUnits     float64 `json:"used_units"`
	CapacityUnits float64 `json:"capacity_units"`
}

type sendPlusUsageAlertsRequest struct {
	Scope  string           `json:"scope"`
	Alerts []plusUsageAlert `json:"alerts"`
}

// SendPlusUsageAlerts sends one fixed notification to the current administrator.
// POST /api/v1/admin/settings/plus-usage-alerts
func (h *SettingHandler) SendPlusUsageAlerts(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.ErrorWithDetails(c, http.StatusUnauthorized, "请先登录管理员账号", "PLUS_USAGE_ALERT_AUTH_REQUIRED", nil)
		return
	}
	if h == nil || h.userService == nil {
		response.ErrorWithDetails(c, http.StatusServiceUnavailable, "用量告警服务未就绪", "PLUS_USAGE_ALERT_UNAVAILABLE", nil)
		return
	}
	user, err := h.userService.GetByID(c.Request.Context(), subject.UserID)
	if errors.Is(err, service.ErrUserNotFound) || (err == nil && user == nil) {
		response.ErrorWithDetails(c, http.StatusUnauthorized, "管理员账号不存在", "PLUS_USAGE_ALERT_AUTH_REQUIRED", nil)
		return
	}
	if err != nil {
		response.ErrorWithDetails(c, http.StatusInternalServerError, "读取管理员信息失败", "PLUS_USAGE_ALERT_USER_LOOKUP_FAILED", nil)
		return
	}
	if user.ID != subject.UserID || !user.IsAdmin() || !user.IsActive() || user.DeletedAt != nil {
		response.ErrorWithDetails(c, http.StatusForbidden, "仅启用的管理员可发送用量告警", "PLUS_USAGE_ALERT_FORBIDDEN", nil)
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, plusUsageAlertMaxBody)
	req, err := decodePlusUsageAlerts(c.Request.Body)
	if err != nil {
		response.ErrorWithDetails(c, http.StatusBadRequest, "用量告警请求无效", "PLUS_USAGE_ALERT_INVALID_PAYLOAD", nil)
		return
	}
	to := strings.TrimSpace(user.Email)
	address, err := mail.ParseAddress(to)
	if err != nil || len(to) > 254 || address.Address != to || strings.ContainsAny(to, "\r\n") {
		response.ErrorWithDetails(c, http.StatusUnprocessableEntity, "管理员邮箱无效", "PLUS_USAGE_ALERT_RECIPIENT_INVALID", nil)
		return
	}
	if h.emailService == nil {
		response.ErrorWithDetails(c, http.StatusServiceUnavailable, "邮件服务未配置", "EMAIL_NOT_CONFIGURED", nil)
		return
	}
	config, err := h.emailService.GetSMTPConfig(c.Request.Context())
	if errors.Is(err, service.ErrEmailNotConfigured) || (err == nil && (config == nil || config.Host == "" || config.Port <= 0 || config.Port > 65535)) {
		response.ErrorWithDetails(c, http.StatusServiceUnavailable, "邮件服务未配置", "EMAIL_NOT_CONFIGURED", nil)
		return
	}
	if err != nil {
		response.ErrorWithDetails(c, http.StatusInternalServerError, "读取邮件配置失败", "PLUS_USAGE_ALERT_SMTP_CONFIG_FAILED", nil)
		return
	}
	if err := h.emailService.SendEmail(c.Request.Context(), to, plusUsageAlertSubject, renderPlusUsageAlerts(req.Alerts)); err != nil {
		if errors.Is(err, service.ErrEmailNotConfigured) {
			response.ErrorWithDetails(c, http.StatusServiceUnavailable, "邮件服务未配置", "EMAIL_NOT_CONFIGURED", nil)
			return
		}
		response.ErrorWithDetails(c, http.StatusBadGateway, "用量告警邮件发送失败", "PLUS_USAGE_ALERT_SEND_FAILED", nil)
		return
	}
	response.Success(c, gin.H{"message": "用量告警邮件已发送"})
}

func decodePlusUsageAlerts(body io.Reader) (sendPlusUsageAlertsRequest, error) {
	var req sendPlusUsageAlertsRequest
	// Pointers distinguish required numeric fields from omitted or null values.
	var payload struct {
		Scope  string `json:"scope"`
		Alerts []struct {
			Window        string   `json:"window"`
			UsedPercent   *float64 `json:"used_percent"`
			AccountCount  *int     `json:"account_count"`
			UsedUnits     *float64 `json:"used_units"`
			CapacityUnits *float64 `json:"capacity_units"`
		} `json:"alerts"`
	}
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return req, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return req, fmt.Errorf("expected a single JSON object")
	}
	if payload.Scope != "pool" {
		return req, fmt.Errorf("scope must be pool")
	}
	if len(payload.Alerts) < 1 || len(payload.Alerts) > 2 {
		return req, fmt.Errorf("alerts must contain 1 to 2 windows")
	}
	req.Scope = payload.Scope
	seen := make(map[string]bool, 2)
	for _, alert := range payload.Alerts {
		if (alert.Window != "5h" && alert.Window != "7d") || seen[alert.Window] {
			return req, fmt.Errorf("invalid or duplicate usage window")
		}
		seen[alert.Window] = true
		if alert.UsedPercent == nil || alert.AccountCount == nil || alert.UsedUnits == nil || alert.CapacityUnits == nil {
			return req, fmt.Errorf("all pool usage fields are required")
		}
		if *alert.AccountCount < 1 || *alert.AccountCount > 1_000_000 {
			return req, fmt.Errorf("account_count must be between 1 and 1000000")
		}
		percent, used, capacity := *alert.UsedPercent, *alert.UsedUnits, *alert.CapacityUnits
		if math.IsNaN(percent) || math.IsInf(percent, 0) || percent < 95 {
			return req, fmt.Errorf("used_percent must be finite and at least 95")
		}
		// Match the panel weights: Plus 100 units, Team/Business 70/15 for 5h and 5 for 7d.
		minCapacity := float64(*alert.AccountCount) * 100
		maxCapacity := minCapacity * 5
		if alert.Window == "5h" {
			maxCapacity = minCapacity * (70.0 / 15.0)
		}
		if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 ||
			math.IsNaN(capacity) || math.IsInf(capacity, 0) || capacity < minCapacity || capacity > maxCapacity*(1+1e-12) {
			return req, fmt.Errorf("invalid pool usage or capacity units")
		}
		expectedPercent := used / capacity * 100
		tolerance := 1e-8 * math.Max(1, math.Max(math.Abs(percent), math.Abs(expectedPercent)))
		if math.Abs(percent-expectedPercent) > tolerance {
			return req, fmt.Errorf("used_percent does not match pool usage units")
		}
		req.Alerts = append(req.Alerts, plusUsageAlert{
			Window: alert.Window, UsedPercent: percent, AccountCount: *alert.AccountCount,
			UsedUnits: used, CapacityUnits: capacity,
		})
	}
	return req, nil
}

func renderPlusUsageAlerts(alerts []plusUsageAlert) string {
	var body strings.Builder
	body.WriteString(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="UTF-8"></head><body><h2>Plus / Team号池用量告警</h2><p>以下 Plus、Team、Business 混合号池用量已达到或超过 95%，按套餐容量加权统计（Plus 每账号 100 单位，Team/Business 每账号 5h 为 100 × 70/15 单位、7d 为 500 单位）。5h 平均用量排除 7d 用量已达到或超过 100% 的账号；7d 整体利用率按号池统计。</p><table><thead><tr><th>统计口径</th><th>整体百分比</th><th>计入账号数</th><th>已用 / 总容量（单位）</th><th>剩余单位</th></tr></thead><tbody>`)
	for _, alert := range alerts {
		window := "5h平均用量"
		if alert.Window == "7d" {
			window = "7d整体利用率"
		}
		fmt.Fprintf(&body, "<tr><td>%s</td><td>%s%%</td><td>%d</td><td>%s / %s</td><td>%s</td></tr>",
			window, strconv.FormatFloat(alert.UsedPercent, 'f', -1, 64), alert.AccountCount,
			strconv.FormatFloat(alert.UsedUnits, 'f', -1, 64),
			strconv.FormatFloat(alert.CapacityUnits, 'f', -1, 64),
			strconv.FormatFloat(math.Max(0, alert.CapacityUnits-alert.UsedUnits), 'f', -1, 64))
	}
	body.WriteString("</tbody></table><p>此邮件由系统自动发送。</p></body></html>")
	return body.String()
}
