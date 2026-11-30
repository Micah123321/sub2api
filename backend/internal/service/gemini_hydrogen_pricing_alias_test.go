//go:build unit

package service

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestHydrogenDiscoveredAliasesPricing(t *testing.T) {
	aliases := []string{"gemini-4-hydrogen-sonar", "gemini-4-hydrogen-tiered-high", "gemini-4-hydrogen-tiered-xhigh"}
	for _, alias := range aliases {
		for _, prefix := range []string{"", "models/", "projects/p/locations/global/publishers/google/models/"} {
			t.Run(prefix+alias, func(t *testing.T) {
				model := prefix + alias
				billing := NewBillingService(&config.Config{}, nil)
				price, err := billing.GetModelPricing(model)
				require.NoError(t, err)
				require.InDelta(t, 1.5e-6, price.InputPricePerToken, 1e-15)
				require.InDelta(t, 7.5e-6, price.OutputPricePerToken, 1e-15)
				require.InDelta(t, 0.075e-6, price.CacheReadPricePerToken, 1e-15)
				base := &LiteLLMModelPricing{InputCostPerToken: 2e-6, OutputCostPerToken: 8e-6, CacheReadInputTokenCost: 0.2e-6}
				exact := &LiteLLMModelPricing{InputCostPerToken: 4e-6, OutputCostPerToken: 12e-6, CacheReadInputTokenCost: 0.4e-6}
				catalog := &PricingService{pricingData: map[string]*LiteLLMModelPricing{"gemini-4-hydrogen": base}}
				require.Same(t, base, catalog.GetModelPricing(model))
				catalog.pricingData[alias] = exact
				require.Same(t, exact, catalog.GetModelPricing(model))
				billing = NewBillingService(&config.Config{}, catalog)
				price, err = billing.GetModelPricing(model)
				require.NoError(t, err)
				require.InDelta(t, 4e-6, price.InputPricePerToken, 1e-15)
				custom := 9e-6
				price, err = billing.GetModelPricingWithChannel(model, &ChannelModelPricing{InputPrice: &custom})
				require.NoError(t, err)
				require.Equal(t, custom, price.InputPricePerToken)
				require.Equal(t, 4e-6, exact.InputCostPerToken)
				require.Equal(t, 2e-6, base.InputCostPerToken)
			})
		}
	}
}

func TestHydrogenDiscoveredAliasesRejectUnknownNames(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	catalog := &PricingService{pricingData: map[string]*LiteLLMModelPricing{"gemini-4-hydrogen": {InputCostPerToken: 1.5e-6}}}
	for _, model := range []string{"gemini-4-hydrogen-sonar-other", "gemini-4-hydrogen-tiered-medium", "gemini-4-hydrogen-tiered-xhigh-other", "gemini-4-neon-sonar"} {
		t.Run(model, func(t *testing.T) {
			require.Equal(t, model, normalizeGeminiThinkingTierAlias(model))
			require.Nil(t, catalog.GetModelPricing(model))
			_, err := billing.GetModelPricing(model)
			require.Error(t, err)
		})
	}
}

func TestHydrogenDiscoveredAliasesChannelLookup(t *testing.T) {
	for _, alias := range []string{"gemini-4-hydrogen-sonar", "gemini-4-hydrogen-tiered-high", "gemini-4-hydrogen-tiered-xhigh"} {
		t.Run(alias, func(t *testing.T) {
			custom := 9e-6
			repo := &mockChannelRepository{
				listAllFn: func(context.Context) ([]Channel, error) {
					return []Channel{{ID: 1, Status: StatusActive, GroupIDs: []int64{100}, ModelPricing: []ChannelModelPricing{{Platform: PlatformAntigravity, Models: []string{alias}, InputPrice: &custom}}}}, nil
				},
				getGroupPlatformsFn: func(context.Context, []int64) (map[int64]string, error) {
					return map[int64]string{100: PlatformAntigravity}, nil
				},
			}
			catalog := &PricingService{pricingData: map[string]*LiteLLMModelPricing{alias: {InputCostPerToken: 4e-6}, "gemini-4-hydrogen": {InputCostPerToken: 1.5e-6}}}
			resolver := NewModelPricingResolver(NewChannelService(repo, nil, nil, nil, nil), NewBillingService(&config.Config{}, catalog))
			id := int64(100)
			result := resolver.Resolve(context.Background(), PricingInput{Model: alias, GroupID: &id})
			require.Equal(t, PricingSourceChannel, result.Source)
			require.NotNil(t, result.BasePricing)
			require.Equal(t, custom, result.BasePricing.InputPricePerToken)
		})
	}
}
