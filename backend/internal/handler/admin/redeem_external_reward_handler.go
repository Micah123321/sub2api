package admin

import (
	"encoding/json"
	"io"
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

func externalRewardError(c *gin.Context, err error) {
	status, _ := infraerrors.ToHTTP(err)
	if status >= 500 {
		// Driver errors may embed issued values; do not send them to generic error logging.
		response.Error(c, status, "External reward service unavailable")
		return
	}
	response.ErrorFrom(c, err)
}

// IssueExternalReward issues only a redeemable code; no user balance is changed.
func (h *RedeemHandler) IssueExternalReward(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var req struct {
		ExternalRef string `json:"external_ref"`
		AmountUSD   string `json:"amount_usd"`
	}
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		response.BadRequest(c, "Invalid reward request")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		response.BadRequest(c, "Invalid reward request")
		return
	}
	if h.redeemService == nil {
		response.Error(c, http.StatusServiceUnavailable, "External rewards not configured")
		return
	}
	out, err := h.redeemService.IssueExternalReward(c.Request.Context(), req.ExternalRef, req.AmountUSD)
	if err != nil {
		externalRewardError(c, err)
		return
	}
	response.Success(c, out)
}

func (h *RedeemHandler) ExpireExternalReward(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if c.Request.URL.RawQuery != "" {
		response.BadRequest(c, "Reward expiration accepts no parameters or body")
		return
	}
	if c.Request.Body != nil {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1))
		if err != nil || len(body) != 0 {
			response.BadRequest(c, "Reward expiration accepts no parameters or body")
			return
		}
	}
	if h.redeemService == nil {
		response.Error(c, http.StatusServiceUnavailable, "External rewards not configured")
		return
	}
	out, err := h.redeemService.ExpireExternalReward(c.Request.Context(), c.Param("external_ref"))
	if err != nil {
		externalRewardError(c, err)
		return
	}
	response.Success(c, out)
}

func (h *RedeemHandler) GetExternalReward(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if h.redeemService == nil {
		response.Error(c, http.StatusServiceUnavailable, "External rewards not configured")
		return
	}
	out, err := h.redeemService.GetExternalReward(c.Request.Context(), c.Param("external_ref"))
	if err != nil {
		externalRewardError(c, err)
		return
	}
	response.Success(c, out)
}
