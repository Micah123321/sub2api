package dto

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"strconv"
	"testing"
	"time"
)

func TestOpenAIDotAccountEffectiveCooldownProjection(t *testing.T) {
	reset := time.Now().Add(24 * time.Hour).Truncate(time.Microsecond)
	a := &service.Account{ID: 5346, Platform: "openai", Type: "oauth", Status: "active", Schedulable: true, RateLimitResetAt: &reset, RateLimitedAt: &reset, Extra: map[string]any{"openai_dot_enabled": true, service.OpenAIDotFallbackNormalResetKey: strconv.FormatInt(reset.UnixMicro(), 10), "codex_7d_used_percent": 100.0}}
	out := AccountFromServiceShallow(a)
	require.Nil(t, out.RateLimitResetAt)
	require.Nil(t, AccountListItemFromAccount(out).RateLimitResetAt)
	require.Equal(t, &reset, a.RateLimitResetAt)
	require.Equal(t, 100.0, out.Extra["codex_7d_used_percent"])
	a.Extra["openai_dot_enabled"] = false
	require.Equal(t, &reset, AccountFromServiceShallow(a).RateLimitResetAt)
	a.Extra["openai_dot_enabled"] = true
	delete(a.Extra, service.OpenAIDotFallbackNormalResetKey)
	require.Equal(t, &reset, AccountFromServiceShallow(a).RateLimitResetAt)
}
