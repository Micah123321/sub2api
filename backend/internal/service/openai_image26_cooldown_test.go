package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestImage26TransientCooldownMatchesForwardMapping(t *testing.T) {
	for _, tc := range []struct{ name, key, mapped, cooled, independent string }{
		{"default", "", "", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"},
		{"identity", "gpt-image-2.6", "gpt-image-2.6", "gpt-image-2.6", "gpt-image-2.6-flare"},
		{"explicit_sunburst", "gpt-image-2.6", "gpt-image-2.6-sunburst", "gpt-image-2.6-sunburst", "gpt-image-2.6-flare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
			account := image26Account(AccountTypeAPIKey)
			if tc.key != "" {
				account.Credentials["model_mapping"] = map[string]any{tc.key: tc.mapped}
			}
			canonical := resolveOpenAIImagesUpstreamModel(account, "gpt-image-2.6")
			require.Equal(t, tc.cooled, canonical)
			for range 2 {
				svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"temporary upstream failure"}}`), canonical)
			}
			require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-image-2.6"))
			require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, tc.independent))
			svc.ReportOpenAIAccountScheduleResult(account, canonical, true, nil)
			require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-image-2.6"))
		})
	}
}
