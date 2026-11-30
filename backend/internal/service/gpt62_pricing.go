package service

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"time"
)

// March 1, 2027 00:00 America/Los_Angeles is 08:00 UTC (before DST).
var gpt62UltrafastPromotionEnd = time.Date(2027, time.March, 1, 8, 0, 0, 0, time.UTC)

func openAIUltrafastMultiplierAt(model string, at time.Time) float64 {
	if at.IsZero() {
		at = time.Now()
	}
	if openai.IsGPT62ModelSpelling(model) && at.Before(gpt62UltrafastPromotionEnd) {
		return 3
	}
	return 6
}

func gpt62FallbackPricing(model string) *ModelPricing {
	input := 2e-6
	if openai.GPT62ModelBase(model) == "gpt-6.2-astra" {
		input = 8e-6
	}
	write12h := input * 2.5
	return &ModelPricing{
		InputPricePerToken: input, OutputPricePerToken: input * 5,
		CacheReadPricePerToken: input * 0.05, CacheCreationPricePerToken: input * 1.25,
		CacheCreation12hPricePerToken: &write12h,
		LongContextInputThreshold:     272_000, LongContextInputMultiplier: 2, LongContextOutputMultiplier: 1.5,
	}
}

func gpt62LiteLLMFallbackPricing(model string) *LiteLLMModelPricing {
	p := gpt62FallbackPricing(model)
	return &LiteLLMModelPricing{
		InputCostPerToken: p.InputPricePerToken, OutputCostPerToken: p.OutputPricePerToken,
		CacheReadInputTokenCost: p.CacheReadPricePerToken, CacheCreationInputTokenCost: p.CacheCreationPricePerToken,
		InputCostPerTokenPriority: p.InputPricePerToken * 2, OutputCostPerTokenPriority: p.OutputPricePerToken * 2,
		CacheReadInputTokenCostPriority: p.CacheReadPricePerToken * 2, CacheCreationInputTokenCostPriority: p.CacheCreationPricePerToken * 2,
		LongContextInputTokenThreshold: 272_000, LongContextInputCostMultiplier: 2, LongContextOutputCostMultiplier: 1.5,
		LiteLLMProvider: "openai", Mode: "chat", SupportsPromptCaching: true, SupportsServiceTier: true,
	}
}
