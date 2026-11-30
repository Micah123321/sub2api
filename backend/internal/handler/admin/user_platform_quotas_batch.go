package admin

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/quotaview"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Keep this aligned with response.ParsePagination's maximum user page size.
const maxPlatformQuotaBatchUserIDs = 1000

type userPlatformQuotaBatchReader interface {
	ListByUsers(context.Context, []int64) ([]service.UserPlatformQuotaRecord, error)
}

// GetUsersPlatformQuotasBatch handles POST /admin/users/platform-quotas/batch.
func (h *UserHandler) GetUsersPlatformQuotasBatch(c *gin.Context) {
	var req struct {
		UserIDs []int64 `json:"user_ids" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid user_ids")
		return
	}
	// Check the original length before deduplication to bound request work.
	if len(req.UserIDs) > maxPlatformQuotaBatchUserIDs {
		response.BadRequest(c, "user_ids must contain at most 1000 entries")
		return
	}
	ids := make([]int64, 0, len(req.UserIDs))
	out := make(map[int64][]map[string]any, len(req.UserIDs))
	for _, id := range req.UserIDs {
		if id <= 0 {
			response.BadRequest(c, "user_ids must contain positive integers")
			return
		}
		if _, exists := out[id]; !exists {
			ids = append(ids, id)
			out[id] = []map[string]any{}
		}
	}
	if len(ids) == 0 {
		response.Success(c, gin.H{"platform_quotas_by_user_id": out})
		return
	}
	repo, ok := h.userPlatformQuotaRepo.(userPlatformQuotaBatchReader)
	if !ok {
		response.InternalError(c, "batch platform quota reader unavailable")
		return
	}
	records, err := repo.ListByUsers(c.Request.Context(), ids)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	now := time.Now().UTC()
	for _, record := range records {
		if _, requested := out[record.UserID]; requested {
			out[record.UserID] = append(out[record.UserID], quotaview.LazyZeroQuotaForResponse(record, now, true))
		}
	}
	response.Success(c, gin.H{"platform_quotas_by_user_id": out})
}
