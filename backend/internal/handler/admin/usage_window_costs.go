package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type usageWindowCostsRequest struct {
	Windows []struct {
		Key       string `json:"key"`
		AccountID int64  `json:"account_id"`
		StartAt   string `json:"start_at"`
		EndAt     string `json:"end_at"`
	} `json:"windows"`
}

// WindowCosts handles POST /api/v1/admin/usage/window-costs.
func (h *UsageHandler) WindowCosts(c *gin.Context) {
	subject, authenticated := middleware.GetAuthSubjectFromContext(c)
	if !authenticated || subject.UserID <= 0 {
		response.Unauthorized(c, "Authentication required")
		return
	}
	role, _ := middleware.GetUserRoleFromContext(c)
	if role != service.RoleAdmin {
		response.Forbidden(c, "Admin access required")
		return
	}
	var request usageWindowCostsRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128*1024)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		response.BadRequest(c, "Invalid window cost request")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		response.BadRequest(c, "Request must contain a single JSON object")
		return
	}
	if len(request.Windows) == 0 || len(request.Windows) > service.MaxUsageCostWindows {
		response.BadRequest(c, "windows must contain between 1 and 200 entries")
		return
	}
	windows := make([]service.UsageCostWindow, 0, len(request.Windows))
	for _, window := range request.Windows {
		start, err := service.ParseUsageWindowTimestamp(window.StartAt)
		if err != nil {
			response.BadRequest(c, "Invalid start_at: "+err.Error())
			return
		}
		end, err := service.ParseUsageWindowTimestamp(window.EndAt)
		if err != nil {
			response.BadRequest(c, "Invalid end_at: "+err.Error())
			return
		}
		windows = append(windows, service.UsageCostWindow{Key: window.Key, AccountID: window.AccountID, StartAt: start, EndAt: end})
	}
	if err := service.ValidateUsageCostWindows(windows); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	costs, err := h.usageService.GetWindowCosts(c.Request.Context(), windows)
	if errors.Is(err, service.ErrUsageWindowCostsUnsupported) {
		response.Error(c, http.StatusNotImplemented, "Usage window cost aggregation is unavailable")
		return
	}
	if err != nil {
		response.Error(c, http.StatusInternalServerError, "Failed to aggregate usage window costs")
		return
	}
	response.Success(c, gin.H{"costs": costs})
}
