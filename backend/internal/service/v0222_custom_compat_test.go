//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV0222ForcedTierKeepsTerraTTLAndSubscriptionPolicy(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, forceFast := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: "/ultra-only", true: "/both"}[forceFast], func(t *testing.T) {
				group := &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIFast: forceFast, ForceOpenAIUltrafast: true}
				ctx := context.WithValue(context.Background(), ctxkey.Group, group)
				account := &Account{ID: 3, Platform: PlatformOpenAI, Type: kind, Extra: map[string]any{openAILongContextBillingEnabledKey: true}}
				gateway := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
				body, err := gateway.applyOpenAIFastPolicyToBody(ctx, account, "gpt-6.1-terra", []byte(`{"model":"gpt-6.1-terra","input":"hello"}`))
				require.NoError(t, err)
				tier := gjson.GetBytes(body, "service_tier").String()
				scale := 1.0
				if forceFast {
					require.Equal(t, "priority", tier)
					scale = 2
				} else {
					require.Empty(t, tier)
				}
				repo := &openAIRecordUsageLogRepoStub{inserted: true}
				debit := &openAIRecordUsageUserRepoStub{}
				svc := newOpenAIRecordUsageServiceForTest(repo, debit, &openAIRecordUsageSubRepoStub{}, nil)
				require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
					Result: &OpenAIForwardResult{RequestID: "terra-forced-ttl", Model: "gpt-6.1-terra", UpstreamModel: "gpt-6.1-terra", ServiceTier: &tier, Duration: time.Second, Usage: OpenAIUsage{InputTokens: 300000, OutputTokens: 1000, CacheCreationInputTokens: 10000, CacheCreation30mInputTokens: 4000, CacheCreation12hInputTokens: 6000}},
					APIKey: openAIRecordUsageAPIKeyWithGroup(svc, 1, true), User: &User{ID: 2}, Account: account,
				}))
				log := repo.lastLog
				require.NotNil(t, log)
				inputScale, outputScale := 1.0, 1.0
				if kind == AccountTypeAPIKey {
					inputScale, outputScale = 2, 1.5
				}
				require.InDelta(t, 290000*1e-6*scale*inputScale, log.InputCost, 1e-12)
				require.InDelta(t, (4000*1.25e-6+6000*2.5e-6)*scale*inputScale, log.CacheCreationCost, 1e-12)
				require.InDelta(t, 1000*5e-6*scale*outputScale, log.OutputCost, 1e-12)
				require.Equal(t, kind == AccountTypeAPIKey, log.LongContextBillingApplied)
				require.InDelta(t, log.ActualCost, debit.lastAmount, 1e-12)
			})
		}
	}
}

func TestV0222UltraOnlyLeavesImageAliasesAndPricingUnchanged(t *testing.T) {
	group := &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIUltrafast: true}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	gateway := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
	for _, model := range image26Models {
		t.Run(model, func(t *testing.T) {
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			body, err := gateway.applyOpenAIFastPolicyToBody(ctx, account, model, []byte(`{"model":"`+model+`","input":"hello"}`))
			require.NoError(t, err)
			require.False(t, gjson.GetBytes(body, "service_tier").Exists())
			require.Equal(t, model, gjson.GetBytes(body, "model").String())
			price, err := (&BillingService{}).GetModelPricing(model)
			require.NoError(t, err)
			require.InDelta(t, 5e-6, price.InputPricePerToken, 1e-12)
			require.InDelta(t, 30e-6, price.ImageOutputPricePerToken, 1e-12)
		})
	}
}
