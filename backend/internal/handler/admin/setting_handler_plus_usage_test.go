package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const plusUsageValidPayload = `{"scope":"pool","alerts":[{"window":"5h","used_percent":95,"account_count":2,"used_units":190,"capacity_units":200}]}`
const plusUsageValidBothPayload = `{"scope":"pool","alerts":[{"window":"5h","used_percent":95.125,"account_count":2,"used_units":190.25,"capacity_units":200},{"window":"7d","used_percent":101,"account_count":4,"used_units":404,"capacity_units":400}]}`

func TestPlusUsagePayloadValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, body := range []string{
		plusUsageValidPayload, plusUsageValidBothPayload,
		strings.Replace(plusUsageValidPayload, `"window":"5h"`, `"window":"7d"`, 1),
		strings.Replace(plusUsageValidPayload, `"used_percent":95`, `"used_percent":95.0000005`, 1),
		`{"scope":"pool","alerts":[{"window":"7d","used_percent":95,"account_count":1000000,"used_units":95000000,"capacity_units":100000000}]}`,
		`{"scope":"pool","alerts":[{"window":"5h","used_percent":100.5,"account_count":1,"used_units":100.5,"capacity_units":100}]}`,
	} {
		req, err := decodePlusUsageAlerts(strings.NewReader(body))
		require.NoError(t, err, "payload: %s", body)
		require.Equal(t, "pool", req.Scope)
		require.NotEmpty(t, req.Alerts)
	}
	req, err := decodePlusUsageAlerts(strings.NewReader(plusUsageValidBothPayload))
	require.NoError(t, err)
	require.Equal(t, []plusUsageAlert{
		{Window: "5h", UsedPercent: 95.125, AccountCount: 2, UsedUnits: 190.25, CapacityUnits: 200},
		{Window: "7d", UsedPercent: 101, AccountCount: 4, UsedUnits: 404, CapacityUnits: 400},
	}, req.Alerts)

	h := newPlusUsageHandler(&plusUsageUserRepo{user: plusUsageAdminUser()}, nil)
	assertInvalid := func(t *testing.T, body string) {
		t.Helper()
		_, err := decodePlusUsageAlerts(strings.NewReader(body))
		require.Error(t, err, "payload: %s", body)
		rec := doPlusUsageRequest(h, body, middleware.AuthSubject{UserID: 7})
		require.Equal(t, http.StatusBadRequest, rec.Code, "payload: %s", body)
		require.Contains(t, rec.Body.String(), "PLUS_USAGE_ALERT_INVALID_PAYLOAD")
	}
	valid := map[string]any{"window": "5h", "used_percent": 95, "account_count": 2, "used_units": 190, "capacity_units": 200}
	cases := []struct {
		name, field string
		value       any
	}{
		{"zero count", "account_count", 0}, {"negative count", "account_count", -1},
		{"fractional count", "account_count", 2.5}, {"excessive count", "account_count", 1000001},
		{"invalid window", "window", "24h"}, {"case sensitive window", "window", "5H"},
		{"empty window", "window", ""}, {"null window", "window", nil},
		{"below threshold", "used_percent", 94.999999999}, {"negative percent", "used_percent", -1},
		{"inconsistent ratio", "used_percent", 96}, {"outside tolerance", "used_percent", 95.000002},
		{"negative usage", "used_units", -1}, {"zero usage inconsistent", "used_units", 0},
		{"usage mismatch", "used_units", 191}, {"zero capacity", "capacity_units", 0},
		{"negative capacity", "capacity_units", -200}, {"capacity mismatch", "capacity_units", 201},
		{"excessive capacity", "capacity_units", 1001},
		{"legacy account ID", "account_id", 1}, {"legacy account name", "account_name", "account"},
		{"legacy reset", "reset_at", nil}, {"account email", "account_email", "account@example.test"},
		{"recipient override", "email", "other@example.test"}, {"body override", "body", "<script>custom</script>"},
		{"SMTP override", "smtp_host", "smtp.example.test"}, {"unknown field", "unexpected", true},
	}
	for _, field := range []string{"used_percent", "account_count", "used_units", "capacity_units"} {
		for _, value := range []any{nil, "95", "NaN", true} {
			cases = append(cases, struct {
				name, field string
				value       any
			}{fmt.Sprintf("%s rejects %v", field, value), field, value})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alert := make(map[string]any, len(valid)+1)
			for key, value := range valid {
				alert[key] = value
			}
			alert[tc.field] = tc.value
			body, err := json.Marshal(map[string]any{"scope": "pool", "alerts": []any{alert}})
			require.NoError(t, err)
			assertInvalid(t, string(body))
		})
	}
	for field := range valid {
		t.Run("missing "+field, func(t *testing.T) {
			alert := make(map[string]any)
			for key, value := range valid {
				if key != field {
					alert[key] = value
				}
			}
			body, err := json.Marshal(map[string]any{"scope": "pool", "alerts": []any{alert}})
			require.NoError(t, err)
			assertInvalid(t, string(body))
		})
	}
	for _, body := range []string{"", "null", "[]", "{}", `{"scope":"pool"}`,
		`{"scope":"pool","alerts":null}`, `{"scope":"pool","alerts":[]}`, `{"scope":"pool","alerts":[null]}`,
		`{"alerts":[{"account_id":1,"account_name":"Plus account","window":"5h","used_percent":95,"reset_at":null}]}`,
		strings.Replace(plusUsageValidPayload, `"scope":"pool",`, "", 1),
		strings.Replace(plusUsageValidPayload, `"scope":"pool"`, `"scope":null`, 1),
		strings.Replace(plusUsageValidPayload, `"scope":"pool"`, `"scope":"account"`, 1),
		strings.Replace(plusUsageValidPayload, `"scope":"pool"`, `"scope":"POOL"`, 1),
		plusUsageValidPayload + "{}", plusUsageValidPayload + " trailing", plusUsageValidPayload[:20],
		strings.Replace(plusUsageValidPayload, `"account_count":2`, `"account_count":9223372036854775808`, 1),
	} {
		assertInvalid(t, body)
	}
	for _, field := range []string{"email", "to", "recipient", "body", "subject", "smtp_host", "unexpected"} {
		assertInvalid(t, strings.Replace(plusUsageValidPayload, `"scope":`, fmt.Sprintf(`%q:"custom","scope":`, field), 1))
	}
	for _, field := range []string{"used_percent", "account_count", "used_units", "capacity_units"} {
		for _, value := range []string{"NaN", "Infinity", "-Infinity", "1e999"} {
			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(plusUsageValidPayload), &payload))
			var alerts []map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(payload["alerts"], &alerts))
			original := fmt.Sprintf(`%q:%s`, field, alerts[0][field])
			assertInvalid(t, strings.Replace(plusUsageValidPayload, original, fmt.Sprintf(`%q:%s`, field, value), 1))
		}
	}
	for _, window := range []string{"5h", "7d"} {
		alert := make(map[string]any)
		for key, value := range valid {
			alert[key] = value
		}
		alert["window"] = window
		body, err := json.Marshal(map[string]any{"scope": "pool", "alerts": []any{alert, alert}})
		require.NoError(t, err)
		assertInvalid(t, string(body))
	}
	body, err := json.Marshal(map[string]any{"scope": "pool", "alerts": []any{valid, valid, valid}})
	require.NoError(t, err)
	assertInvalid(t, string(body))
}

func TestPlusUsageWeightedCapacity(t *testing.T) {
	for _, tc := range []struct {
		window   string
		count    int
		capacity float64
		valid    bool
	}{
		{"5h", 1, 100 * (70.0 / 15.0), true},
		{"5h", 3, 100 + 2*100*(70.0/15.0), true},
		{"7d", 1, 500, true},
		{"7d", 3, 1100, true},
		{"5h", 1, 500, false},
		{"7d", 1, 501, false},
		{"7d", 2, 199, false},
	} {
		body := fmt.Sprintf(`{"scope":"pool","alerts":[{"window":%q,"used_percent":96,"account_count":%d,"used_units":%.15g,"capacity_units":%.15g}]}`, tc.window, tc.count, tc.capacity*0.96, tc.capacity)
		_, err := decodePlusUsageAlerts(strings.NewReader(body))
		if tc.valid {
			require.NoError(t, err, body)
		} else {
			require.Error(t, err, body)
		}
	}
}

func TestPlusUsageRenderPoolSummary(t *testing.T) {
	req, err := decodePlusUsageAlerts(strings.NewReader(plusUsageValidBothPayload))
	require.NoError(t, err)
	body := renderPlusUsageAlerts(req.Alerts)
	for _, want := range []string{
		"Plus / Team号池用量告警", "整体百分比", "计入账号数", "已用 / 总容量（单位）", "剩余单位",
		"5h 平均用量排除 7d 用量已达到或超过 100% 的账号", "7d 整体利用率按号池统计",
		"<tr><td>5h平均用量</td><td>95.125%</td><td>2</td><td>190.25 / 200</td><td>9.75</td></tr>",
		"<tr><td>7d整体利用率</td><td>101%</td><td>4</td><td>404 / 400</td><td>0</td></tr>",
	} {
		require.Contains(t, body, want)
	}
	for _, unwanted := range []string{"ID:", "account_id", "account_name", "@", "reset_at", "重置时间", "未知"} {
		require.NotContains(t, body, unwanted)
	}
}

type plusUsageUserRepo struct {
	service.UserRepository
	user        *service.User
	err         error
	requestedID int64
}

func (r *plusUsageUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	r.requestedID = id
	return r.user, r.err
}

func (r *plusUsageUserRepo) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

func plusUsageAdminUser() *service.User {
	return &service.User{ID: 7, Email: "latest@example.test", Role: service.RoleAdmin, Status: service.StatusActive}
}

func newPlusUsageHandler(repo *plusUsageUserRepo, settings service.SettingRepository) *SettingHandler {
	h := &SettingHandler{}
	h.SetStepUpDeps(nil, service.NewUserService(repo, nil, nil, nil))
	if settings != nil {
		h.emailService = service.NewEmailService(settings, nil)
	}
	return h
}

func doPlusUsageRequest(h *SettingHandler, body string, subject any) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/settings/plus-usage-alerts", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if subject != nil {
		c.Set(string(middleware.ContextKeyUser), subject)
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
	}
	h.SendPlusUsageAlerts(c)
	return rec
}

func TestPlusUsageAuthenticationAndDependencies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, subject := range []any{nil, "invalid", middleware.AuthSubject{}, middleware.AuthSubject{UserID: -1}} {
		rec := doPlusUsageRequest(nil, plusUsageValidPayload, subject)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		require.Contains(t, rec.Body.String(), "PLUS_USAGE_ALERT_AUTH_REQUIRED")
	}
	subject := middleware.AuthSubject{UserID: 7}
	for _, h := range []*SettingHandler{nil, {}} {
		rec := doPlusUsageRequest(h, plusUsageValidPayload, subject)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	}
	for _, state := range []string{"member", "disabled", "deleted", "missing", "not found", "lookup failure", "wrong ID", "bad email", "no email service", "no SMTP settings", "invalid SMTP port"} {
		t.Run(state, func(t *testing.T) {
			user := plusUsageAdminUser()
			repo := &plusUsageUserRepo{user: user}
			settings := &settingHandlerRepoStub{values: map[string]string{}}
			wantCode, wantReason := http.StatusForbidden, "PLUS_USAGE_ALERT_FORBIDDEN"
			switch state {
			case "member":
				user.Role = "user"
			case "disabled":
				user.Status = "disabled"
			case "deleted":
				now := time.Now()
				user.DeletedAt = &now
			case "wrong ID":
				user.ID = 8
			case "missing":
				repo.user = nil
				wantCode, wantReason = http.StatusUnauthorized, "PLUS_USAGE_ALERT_AUTH_REQUIRED"
			case "not found":
				repo.err = service.ErrUserNotFound
				wantCode, wantReason = http.StatusUnauthorized, "PLUS_USAGE_ALERT_AUTH_REQUIRED"
			case "lookup failure":
				repo.err = errors.New("private-database-details")
				wantCode, wantReason = http.StatusInternalServerError, "PLUS_USAGE_ALERT_USER_LOOKUP_FAILED"
			case "bad email":
				user.Email = "admin@example.test\r\nBcc: other@example.test"
				wantCode, wantReason = http.StatusUnprocessableEntity, "PLUS_USAGE_ALERT_RECIPIENT_INVALID"
			default:
				wantCode, wantReason = http.StatusServiceUnavailable, "EMAIL_NOT_CONFIGURED"
			}
			h := newPlusUsageHandler(repo, settings)
			if state == "no email service" {
				h.emailService = nil
			}
			if state == "invalid SMTP port" {
				settings.values[service.SettingKeySMTPHost] = "127.0.0.1"
				settings.values[service.SettingKeySMTPPort] = "70000"
			}
			rec := doPlusUsageRequest(h, plusUsageValidPayload, subject)
			require.Equal(t, wantCode, rec.Code)
			require.Contains(t, rec.Body.String(), wantReason)
			require.NotContains(t, rec.Body.String(), "private-database-details")
			require.Equal(t, int64(7), repo.requestedID)
		})
	}
}

func TestPlusUsageHandlerRejectsMalformedAndOversizedPayload(t *testing.T) {
	h := newPlusUsageHandler(&plusUsageUserRepo{user: plusUsageAdminUser()}, nil)
	for _, body := range []string{
		"{", plusUsageValidPayload + "{}",
		plusUsageValidPayload + strings.Repeat(" ", plusUsageAlertMaxBody),
		strings.Replace(plusUsageValidPayload, `"scope":`, `"smtp_password":"private","scope":`, 1),
	} {
		rec := doPlusUsageRequest(h, body, middleware.AuthSubject{UserID: 7})
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "PLUS_USAGE_ALERT_INVALID_PAYLOAD")
	}
}

type plusUsageSMTPMessage struct{ recipient, data string }

// The service's SMTP helper is package-private; this fixture accepts only loopback mail.
func startPlusUsageSMTP(t *testing.T, finalReply string, acknowledge <-chan struct{}) (int, <-chan plusUsageSMTPMessage) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	messages := make(chan plusUsageSMTPMessage, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		protocol := textproto.NewConn(conn)
		if protocol.PrintfLine("220 localhost ESMTP") != nil {
			return
		}
		var recipient string
		for {
			line, err := protocol.ReadLine()
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "EHLO"):
				err = protocol.PrintfLine("250-localhost\r\n250 AUTH PLAIN")
			case strings.HasPrefix(line, "AUTH"):
				err = protocol.PrintfLine("235 authenticated")
			case strings.HasPrefix(line, "MAIL FROM:"):
				err = protocol.PrintfLine("250 OK")
			case strings.HasPrefix(line, "RCPT TO:"):
				recipient = line
				err = protocol.PrintfLine("250 OK")
			case line == "DATA":
				if protocol.PrintfLine("354 send data") != nil {
					return
				}
				data, readErr := protocol.ReadDotBytes()
				if readErr != nil {
					return
				}
				messages <- plusUsageSMTPMessage{recipient, string(data)}
				select {
				case <-acknowledge:
				case <-time.After(5 * time.Second):
					return
				}
				err = protocol.PrintfLine("%s", finalReply)
			case line == "QUIT":
				_ = protocol.PrintfLine("221 bye")
				return
			default:
				err = protocol.PrintfLine("500 unexpected command")
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	return listener.Addr().(*net.TCPAddr).Port, messages
}

func TestPlusUsageSMTPConfirmationAndRedactedFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, success := range []bool{true, false} {
		t.Run(fmt.Sprintf("accepted=%v", success), func(t *testing.T) {
			ack := make(chan struct{})
			reply := "250 accepted"
			if !success {
				reply = "550 smtp-private-details test-password"
			}
			port, messages := startPlusUsageSMTP(t, reply, ack)
			settings := &settingHandlerRepoStub{values: map[string]string{
				service.SettingKeySMTPHost: "127.0.0.1", service.SettingKeySMTPPort: strconv.Itoa(port),
				service.SettingKeySMTPUsername: "sender@example.test", service.SettingKeySMTPPassword: "test-password",
				service.SettingKeySMTPFrom: "sender@example.test",
			}}
			repo := &plusUsageUserRepo{user: plusUsageAdminUser()}
			h := newPlusUsageHandler(repo, settings)
			repo.user.Email = "updated@example.test"
			completed := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				completed <- doPlusUsageRequest(h, plusUsageValidBothPayload, middleware.AuthSubject{UserID: 7})
			}()
			select {
			case message := <-messages:
				require.Equal(t, "RCPT TO:<updated@example.test>", message.recipient)
				parsed, err := mail.ReadMessage(strings.NewReader(message.data))
				require.NoError(t, err)
				subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
				require.NoError(t, err)
				require.Equal(t, "Plus / Team号池用量告警", subject)
				recipients, err := parsed.Header.AddressList("To")
				require.NoError(t, err)
				require.Len(t, recipients, 1)
				require.Equal(t, "updated@example.test", recipients[0].Address)
				require.Equal(t, "quoted-printable", parsed.Header.Get("Content-Transfer-Encoding"))
				body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
				require.NoError(t, err)
				req, err := decodePlusUsageAlerts(strings.NewReader(plusUsageValidBothPayload))
				require.NoError(t, err)
				require.Equal(t, renderPlusUsageAlerts(req.Alerts)+"\n", string(body))
			case rec := <-completed:
				t.Fatalf("handler returned before DATA: %d %s", rec.Code, rec.Body.String())
			case <-time.After(5 * time.Second):
				t.Fatal("SMTP DATA was not received")
			}
			select {
			case <-completed:
				t.Fatal("handler returned before SMTP confirmation")
			default:
			}
			close(ack)
			select {
			case rec := <-completed:
				var result response.Response
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
				if success {
					require.Equal(t, http.StatusOK, rec.Code)
					require.Equal(t, float64(0), float64(result.Code))
					require.Contains(t, rec.Body.String(), "用量告警邮件已发送")
				} else {
					require.Equal(t, http.StatusBadGateway, rec.Code)
					require.Equal(t, "PLUS_USAGE_ALERT_SEND_FAILED", result.Reason)
				}
				require.NotContains(t, rec.Body.String(), "smtp-private-details")
				require.NotContains(t, rec.Body.String(), "test-password")
			case <-time.After(5 * time.Second):
				t.Fatal("handler did not finish after SMTP confirmation")
			}
		})
	}
}
