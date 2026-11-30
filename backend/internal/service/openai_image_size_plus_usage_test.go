package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestImageSizeRoutingPreservesPlusSessionAndTier(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		for _, size := range []string{"", "3840x2160"} {
			t.Run(fmt.Sprintf("advanced=%t/size=%s", advanced, size), func(t *testing.T) {
				plusUsageTestSettings(t, true)
				cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
				require.True(t, ok)
				require.NotNil(t, cached)
				cached.enabled = advanced
				now := time.Now()
				owner := plusUsageTestAccount(1, now, 4*time.Hour, 10)
				other := plusUsageTestAccount(2, now, time.Hour, 20)
				owner.Extra[AccountExtraOpenAIImageSizeTiers] = []any{"1K"}
				other.Extra[AccountExtraOpenAIImageSizeTiers] = []any{"4K"}
				owner.GroupIDs, other.GroupIDs = []int64{93099}, []int64{93099}
				cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:plus_image_session": 1}}
				cfg := newSchedulerTestOpenAIWSV2Config()
				cfg.Gateway.Scheduling.LoadBatchEnabled = true
				svc := &OpenAIGatewayService{cfg: cfg, cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{owner, other}}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
				groupID := int64(93099)
				selection, _, err := svc.SelectAccountWithSchedulerForImages(WithOpenAIImageSizeRouting(context.Background(), size), &groupID, "plus_image_session", "gpt-image-2.6", nil, OpenAIImagesCapabilityNative)
				require.NoError(t, err)
				require.NotNil(t, selection)
				if selection.ReleaseFunc != nil {
					defer selection.ReleaseFunc()
				}
				want := int64(1)
				if size != "" {
					want = 2
				}
				require.Equal(t, want, selection.Account.ID)
				if size == "" {
					require.Equal(t, int64(1), cache.sessionBindings["openai:plus_image_session"])
				}
			})
		}
	}
}
