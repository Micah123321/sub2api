//go:build unit

package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestCalculateRecordUsageCost_GroupPerRequestContextTierUsesTokens(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		groupID := int64(906)
		model := "gemini-3-pro-image"
		resolver := newOpenAITokenImageChannelPricingResolverForTest(t, groupID, model)
		maxTokens := 1000
		group := &Group{ID: groupID, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, AllowImageGeneration: true, ImageCountBilling: enabled, ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModePerRequest, Intervals: []PricingInterval{{MinTokens: 0, MaxTokens: &maxTokens, PerRequestPrice: f64p(0.1)}, {MinTokens: 1000, PerRequestPrice: f64p(0.3)}}}}}
		key := &APIKey{ID: 6, GroupID: &groupID, Group: group}
		gateway := &GatewayService{billingService: resolver.billingService, resolver: resolver}
		cost := gateway.calculateRecordUsageCost(context.Background(), &ForwardResult{Model: model, ImageCount: 2, ImageSize: "1K", ImageEndpoint: true, Usage: ClaudeUsage{InputTokens: 5000, OutputTokens: 100}}, key, model, 1, 1, time.Time{})
		require.NotNil(t, cost)
		require.InDelta(t, 0.6, cost.TotalCost, 1e-12, "enabled=%v: group context tier must use actual input tokens", enabled)
	}
}
