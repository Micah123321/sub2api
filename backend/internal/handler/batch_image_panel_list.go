package handler

import (
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// ListForUser serves the JWT-authenticated user panel, independently of API key authentication.
func (h *BatchImageHandler) ListForUser(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	page, err := batchImagePanelPositiveQuery(c, "page", 1)
	if err != nil {
		response.BadRequest(c, "Invalid page")
		return
	}
	pageSize, err := batchImagePanelPositiveQuery(c, "page_size", 20)
	if err != nil || pageSize > 100 {
		response.BadRequest(c, "Invalid page_size (expected 1-100)")
		return
	}
	var apiKeyID *int64
	if raw, exists := c.GetQuery("api_key_id"); exists {
		id, parseErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if parseErr != nil || id <= 0 {
			response.BadRequest(c, "Invalid api_key_id")
			return
		}
		apiKeyID = &id
	}
	got, err := h.service.ListForUser(c.Request.Context(), subject.UserID, service.BatchImagePanelJobsQuery{
		Page: page, PageSize: pageSize, APIKeyID: apiKeyID,
		BatchImageJobsQuery: service.BatchImageJobsQuery{
			Status: c.Query("status"), TaskName: c.Query("task_name"), Downloaded: c.Query("downloaded"),
			From: c.Query("from"), To: c.Query("to"),
		},
	})
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, got)
}

func batchImagePanelPositiveQuery(c *gin.Context, name string, fallback int) (int, error) {
	raw, exists := c.GetQuery(name)
	if !exists {
		return fallback, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0, service.ErrBatchImageInvalidItems
	}
	return value, nil
}
