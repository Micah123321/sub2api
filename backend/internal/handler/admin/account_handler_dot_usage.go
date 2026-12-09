package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

type dotUsageBatchRequest struct {
	AccountIDs []int64 `json:"account_ids" binding:"required,max=200,dive,gt=0"`
}

// GetDotUsageBatch returns rolling local usage, not the upstream quota snapshot.
// history_complete stays false: only new records with /grpc can be identified.
func (h *AccountHandler) GetDotUsageBatch(c *gin.Context) {
	var req dotUsageBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	usage, err := h.accountUsageService.GetOpenAIDotUsageBatch(c.Request.Context(), req.AccountIDs)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{
		"accounts":         usage,
		"history_complete": false,
	})
}
