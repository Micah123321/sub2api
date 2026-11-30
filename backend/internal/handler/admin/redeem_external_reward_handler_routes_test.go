package admin_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestExternalRewardAndPlusUsageAdminRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		Redeem:  adminhandler.NewRedeemHandler(nil, nil),
		Setting: &adminhandler.SettingHandler{},
	}}
	adminAuth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		c.AbortWithStatus(http.StatusUnauthorized)
	})
	auditLog := middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() })
	stepUp := middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() })
	// Register the complete official route tree to catch duplicate registrations.
	routes.RegisterAdminRoutes(router.Group("/api/v1"), handlers, adminAuth, auditLog, stepUp, nil, nil)

	registered := make(map[string]bool)
	for _, route := range router.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	for _, tc := range []struct {
		method, pattern, path string
	}{
		{http.MethodPost, "/redeem-codes/external-rewards", "/redeem-codes/external-rewards"},
		{http.MethodGet, "/redeem-codes/external-rewards/:external_ref", "/redeem-codes/external-rewards/fixture:reward"},
		{http.MethodPost, "/redeem-codes/external-rewards/:external_ref/expire", "/redeem-codes/external-rewards/fixture:reward/expire"},
		{http.MethodPost, "/settings/plus-usage-alerts", "/settings/plus-usage-alerts"},
	} {
		t.Run(tc.method+tc.pattern, func(t *testing.T) {
			require.True(t, registered[tc.method+" /api/v1/admin"+tc.pattern])
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(tc.method, "/api/v1/admin"+tc.path, nil)
			router.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusUnauthorized, recorder.Code)
		})
	}
}
