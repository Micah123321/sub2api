//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestV0221TTLWithTerraSubscriptionPolicy(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, tier := range []string{"", "priority"} {
			t.Run(kind+"/"+tier, func(t *testing.T) {
				repo := &openAIRecordUsageLogRepoStub{inserted: true}
				debit := &openAIRecordUsageUserRepoStub{}
				svc := newOpenAIRecordUsageServiceForTest(repo, debit, &openAIRecordUsageSubRepoStub{}, nil)
				err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
					Result: &OpenAIForwardResult{RequestID: "terra-ttl", Model: "gpt-6.1-terra", UpstreamModel: "gpt-6.1-terra", ServiceTier: &tier, Duration: time.Second,
						Usage: OpenAIUsage{InputTokens: 300000, OutputTokens: 1000, CacheCreationInputTokens: 10000, CacheCreation30mInputTokens: 4000, CacheCreation12hInputTokens: 6000}},
					APIKey: openAIRecordUsageAPIKeyWithGroup(svc, 1, true), User: &User{ID: 2},
					Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: kind, Extra: map[string]any{openAILongContextBillingEnabledKey: true}},
				})
				require.NoError(t, err)
				log := repo.lastLog
				require.NotNil(t, log)
				scale := 1.0
				if tier == "priority" {
					scale = 2
				}
				inputScale, outputScale := 1.0, 1.0
				if kind == AccountTypeAPIKey {
					inputScale, outputScale = 2, 1.5
				}
				require.InDelta(t, 290000*1e-6*scale*inputScale, log.InputCost, 1e-12)
				require.InDelta(t, (4000*1.25e-6+6000*2.5e-6)*scale*inputScale, log.CacheCreationCost, 1e-12)
				require.InDelta(t, 1000*5e-6*scale*outputScale, log.OutputCost, 1e-12)
				require.Equal(t, 4000, log.CacheCreation30mTokens)
				require.Equal(t, 6000, log.CacheCreation12hTokens)
				require.Equal(t, kind == AccountTypeAPIKey, log.LongContextBillingApplied)
				require.InDelta(t, log.ActualCost, debit.lastAmount, 1e-12)
			})
		}
	}
}

func TestV0221ImagePricesAndTTLDoNotOverlap(t *testing.T) {
	svc := &BillingService{}
	for _, model := range image26Models {
		for _, longPrice := range []*float64{nil, float64Ptr(0), float64Ptr(9e-6)} {
			t.Run(fmt.Sprintf("%s/12h=%v", model, longPrice), func(t *testing.T) {
				price, err := svc.GetModelPricing(model)
				require.NoError(t, err)
				p := *price
				applyChannelTokenPriceOverrides(&p, &ChannelModelPricing{CacheWritePrice: float64Ptr(3e-6), CacheWrite12hPrice: longPrice})
				tokens := UsageTokens{InputTokens: 50, ImageInputTokens: 40, CacheReadTokens: 50, ImageCacheReadTokens: 40, CacheCreationTokens: 12, CacheCreation30mTokens: 5, CacheCreation12hTokens: 7, OutputTokens: 200, ImageOutputTokens: 200}
				cost := svc.computeTokenBreakdown(&p, tokens, 0.5, "", false)
				long := 3e-6
				if longPrice != nil {
					long = *longPrice
				}
				require.InDelta(t, 10*5e-6, cost.InputCost, 1e-12)
				require.InDelta(t, 40*8e-6, cost.ImageInputCost, 1e-12)
				require.InDelta(t, 10*1.25e-6+40*2e-6, cost.CacheReadCost, 1e-12)
				require.InDelta(t, 5*3e-6+7*long, cost.CacheCreationCost, 1e-12)
				require.InDelta(t, 200*30e-6, cost.ImageOutputCost, 1e-12)
				require.InDelta(t, (cost.InputCost+cost.ImageInputCost+cost.CacheReadCost+cost.CacheCreationCost+cost.ImageOutputCost)*0.5, cost.ActualCost, 1e-12)
			})
		}
	}
}

func TestV0221ImageAliasOverloadCooldownScope(t *testing.T) {
	for _, target := range []string{"gpt-image-2.6-flare", "gpt-image-2.6", "gpt-image-2.6-sunburst"} {
		t.Run(target, func(t *testing.T) {
			account := openAICapacityShedModelRuleAccount(AccountTypeAPIKey)
			account.Credentials["model_mapping"] = map[string]any{"gpt-image-2.6": target}
			repo := &modelNotFoundAccountRepoStub{}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
			payload := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)
			canonical := canonicalOpenAIAccountSchedulingModel(account, "gpt-image-2.6")
			require.Equal(t, target, canonical)
			svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, http.Header{}, payload, canonical)
			require.Len(t, repo.modelRateLimitCalls, 1)
			require.Equal(t, target, repo.modelRateLimitCalls[0].scope)
			require.Zero(t, repo.tempCalls)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		})
	}
}

func TestV0221ResponsesToolLoopKeepsPlusOwner(t *testing.T) {
	first := []byte(`{"model":"gpt-6.1-terra","input":[{"role":"system","content":"Be helpful."},{"role":"user","content":"Look up the weather"}]}`)
	next := []byte(`{"model":"gpt-6.1-terra","input":[{"role":"system","content":"Be helpful."},{"role":"user","content":"Look up the weather"},{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"Sunny"},{"role":"developer","content":"Use the result"},{"role":"user","content":"Tomorrow?"}]}`)
	for _, advanced := range []bool{false, true} {
		for _, state := range []string{"healthy", "busy", "exhausted"} {
			t.Run(fmt.Sprintf("advanced=%t/%s", advanced, state), func(t *testing.T) {
				plusUsageTestSettings(t, true)
				openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting).enabled = advanced
				now := time.Now()
				owner := plusUsageTestAccount(1, now, 4*time.Hour, 80)
				other := plusUsageTestAccount(2, now, time.Hour, 0)
				owner.Priority = 100
				owner.GroupIDs = []int64{10}
				other.GroupIDs = []int64{10}
				if state == "exhausted" {
					owner.Extra["codex_7d_used_percent"] = 100
				}
				concurrency := schedulerTestConcurrencyCache{}
				if state == "busy" {
					concurrency.acquireResults = map[int64]bool{1: false, 2: true}
				}
				cfg := newSchedulerTestOpenAIWSV2Config()
				cfg.Gateway.OpenAIWS.LBTopK = 1
				cfg.Gateway.Scheduling.LoadBatchEnabled = true
				svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{owner, other}}, concurrencyService: NewConcurrencyService(concurrency)}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				hash := svc.GenerateSessionHash(c, first)
				require.NotEmpty(t, hash)
				require.Equal(t, hash, svc.GenerateSessionHash(c, next))
				cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + hash: 1}}
				svc.cache = cache
				groupID := int64(10)
				selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", svc.GenerateSessionHash(c, next), "gpt-6.1-terra", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				if selection.ReleaseFunc != nil {
					defer selection.ReleaseFunc()
				}
				want := int64(1)
				if state == "exhausted" || (state == "busy" && !advanced) {
					want = 2
				}
				require.Equal(t, want, selection.Account.ID)
				if state == "healthy" {
					require.Equal(t, int64(1), cache.sessionBindings["openai:"+hash])
				}
			})
		}
	}
}
