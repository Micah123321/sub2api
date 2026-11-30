//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPT62BillingBoundariesAndTTL(t *testing.T) {
	raw, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	catalog := &PricingService{}
	catalog.pricingData, err = catalog.parsePricingData(raw)
	require.NoError(t, err)
	for source, svc := range map[string]*BillingService{
		"fallback":        NewBillingService(&config.Config{}, nil),
		"missing dynamic": NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{}}),
		"catalog":         NewBillingService(&config.Config{}, catalog),
	} {
		for model, inputPrice := range map[string]float64{"gpt-6.2-astra": 8e-6, "gpt-6.2-sol": 2e-6} {
			for _, n := range []int{271999, 272000, 272001} {
				for _, at := range []time.Time{time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), gpt62UltrafastPromotionEnd.Add(-time.Nanosecond), gpt62UltrafastPromotionEnd, gpt62UltrafastPromotionEnd.Add(time.Nanosecond)} {
					for _, tier := range []string{"", "fast", "priority", "ultrafast"} {
						t.Run(source+"/"+model+"/"+tier+"/"+at.Format(time.RFC3339Nano), func(t *testing.T) {
							mult := 1.0
							if tier == "fast" || tier == "priority" {
								mult = 2
							}
							if tier == "ultrafast" {
								mult = 6
								if at.Before(gpt62UltrafastPromotionEnd) {
									mult = 3
								}
							}
							im, om := 1.0, 1.0
							if n > 272000 {
								im = 2
								om = 1.5
							}
							tokens := UsageTokens{InputTokens: n - 3000, ImageInputTokens: 100, CacheReadTokens: 2000, CacheCreationTokens: 1000, CacheCreation30mTokens: 400, CacheCreation12hTokens: 600, OutputTokens: 500}
							cost, err := svc.CalculateCostUnified(CostInput{Model: "openai/" + model + "-max", Tokens: tokens, RateMultiplier: 1, ServiceTier: tier, PricingAt: at})
							require.NoError(t, err)
							require.InDelta(t, float64(tokens.InputTokens-100)*inputPrice*im*mult, cost.InputCost, 1e-10)
							require.InDelta(t, 100*inputPrice*im*mult, cost.ImageInputCost, 1e-10)
							require.InDelta(t, 2000*inputPrice*.05*im*mult, cost.CacheReadCost, 1e-10)
							require.InDelta(t, (400*inputPrice*1.25+600*inputPrice*2.5)*im*mult, cost.CacheCreationCost, 1e-10)
							require.InDelta(t, 500*inputPrice*5*om*mult, cost.OutputCost, 1e-10)
							require.Equal(t, n > 272000, cost.LongContextBillingApplied)
							exempt, err := svc.CalculateCostUnified(CostInput{Model: model, Tokens: tokens, RateMultiplier: 1, ServiceTier: tier, PricingAt: at, DisableModelLongContextPricing: true})
							require.NoError(t, err)
							require.False(t, exempt.LongContextBillingApplied)
							require.InDelta(t, 500*inputPrice*5*mult, exempt.OutputCost, 1e-10)
						})
					}
				}
			}
		}
	}
}

func TestGPT62UnknownNamesAndCatalog(t *testing.T) {
	svc := newTestBillingService()
	pricing := &PricingService{pricingData: map[string]*LiteLLMModelPricing{"gpt-5.4": {InputCostPerToken: 99}, "gpt-6.2-astra": gpt62LiteLLMFallbackPricing("gpt-6.2-astra")}}
	for _, model := range []string{"gpt-6.2-astra-preview", "gpt-6.2-sol-codex", "gpt-6.2-astra-gpt-5.5", "gpt-6.2-astra-20261118", "gpt-6.20-sol"} {
		require.Empty(t, normalizeKnownOpenAICodexModel(model))
		require.Equal(t, model, normalizeCodexModel(model))
		require.Nil(t, svc.getFallbackPricing(model))
		require.Nil(t, pricing.GetModelPricing(model))
		require.False(t, openAIModelSupportsUltrafast(model))
	}
	for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		require.Equal(t, model, NormalizeOpenAICompatRequestedModel("openai/"+model+"-max"))
		require.Equal(t, model, normalizeCodexModel(model+"-openai-compact"))
		require.True(t, openAIModelSupportsUltrafast(model))
		d := newConfiguredCodexModelDescriptor(model)
		require.EqualValues(t, 1050000, d.ContextWindow)
		require.Equal(t, []string{"text", "image"}, d.InputModalities)
		require.Empty(t, d.ModelMessages.InstructionsTemplate)
		require.Len(t, d.SupportedReasoningLevels, 5)
		require.Len(t, d.ServiceTiers, 2)
		for _, effort := range []string{"none", "minimal"} {
			require.Error(t, validateGPT61RawEffort([]byte("{\"reasoning\":{\"effort\":\""+effort+"\"}}"), model))
			result := applyCodexOAuthTransform(map[string]any{"model": model, "reasoning": map[string]any{"effort": effort}}, false, false)
			require.Error(t, result.Error)
		}
	}
	require.Equal(t, 6.0, openAIUltrafastMultiplierAt("gpt-6.1-sol", gpt62UltrafastPromotionEnd.Add(-time.Hour)))
	require.False(t, openAIModelSupportsUltrafast("gpt-6.1-terra"))
}

func TestGPT62MappedClientModelEcho(t *testing.T) {
	for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		body := []byte("{\"model\":\"public\",\"reasoning_effort\":\"max\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}")
		response := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"model\":\"" + model + "\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n"
		upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response))}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://models.example", "model_mapping": map[string]any{"public": model}}}
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, model, gjson.GetBytes(upstream.lastBody, "model").String())
		require.Equal(t, "max", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())
		require.Equal(t, "public", gjson.GetBytes(recorder.Body.Bytes(), "model").String())
	}
}

func TestGPT62SubscriptionAndCustomTTLPolicies(t *testing.T) {
	svc := newTestBillingService()
	for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		result := &OpenAIForwardResult{Model: "public", UpstreamModel: model}
		require.True(t, openAISubscriptionLongContextExempt(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, result))
		require.False(t, openAISubscriptionLongContextExempt(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, result))
		result.UpstreamModel = "gpt-6.2-sol-preview"
		require.False(t, openAISubscriptionLongContextExempt(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, result))
		p, err := svc.GetModelPricing(model)
		require.NoError(t, err)
		applyChannelTokenPriceOverrides(p, &ChannelModelPricing{CacheWritePrice: float64Ptr(1e-6), CacheWrite12hPrice: float64Ptr(0)})
		p = svc.applyModelSpecificPricingPolicyEx(model, p, false, gpt62UltrafastPromotionEnd.Add(-time.Second))
		cost := svc.computeTokenBreakdown(p, UsageTokens{CacheCreationTokens: 100, CacheCreation30mTokens: 40, CacheCreation12hTokens: 60}, 1, "ultrafast", false)
		require.InDelta(t, 40e-6*3, cost.CacheCreationCost, 1e-12)
	}
	for _, model := range []string{"gpt-6.1-terra", "gpt-6.1-sol"} {
		require.True(t, openAISubscriptionLongContextExempt(&Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, &OpenAIForwardResult{Model: model}))
	}
	image, err := svc.GetModelPricing("gpt-image-2.6-flare")
	require.NoError(t, err)
	require.InDelta(t, 8e-6, image.ImageInputPricePerToken, 1e-12)
	require.InDelta(t, 30e-6, image.ImageOutputPricePerToken, 1e-12)
}

func TestGPT62DirectResponsesRejectBeforeNoneFilter(t *testing.T) {
	for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		for _, effort := range []string{"none", "minimal"} {
			body := []byte("{\"model\":\"public\",\"reasoning\":{\"effort\":\"" + effort + "\"},\"input\":\"hello\"}")
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://models.example", "model_mapping": map[string]any{"public": model}}}
			_, err := (&OpenAIGatewayService{}).Forward(context.Background(), c, account, body)
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
		}
	}
}

func TestGPT62ResolverRepricesPromotionAtRequestTime(t *testing.T) {
	svc := newTestBillingService()
	resolver := NewModelPricingResolver(&ChannelService{}, svc)
	for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		resolved := resolver.Resolve(context.Background(), PricingInput{Model: model})
		for _, at := range []time.Time{gpt62UltrafastPromotionEnd.Add(-time.Second), gpt62UltrafastPromotionEnd} {
			multiplier := 3.0
			if !at.Before(gpt62UltrafastPromotionEnd) {
				multiplier = 6
			}
			cost, err := svc.CalculateCostUnified(CostInput{Ctx: context.Background(), Model: model, Resolver: resolver, Resolved: resolved, Tokens: UsageTokens{InputTokens: 1000}, RateMultiplier: 1, ServiceTier: "ultrafast", PricingAt: at})
			require.NoError(t, err)
			require.InDelta(t, 1000*gpt62FallbackPricing(model).InputPricePerToken*multiplier, cost.TotalCost, 1e-12)
		}
		for _, effort := range []string{"none", "minimal"} {
			payload := []byte("{\"type\":\"response.create\",\"model\":\"" + model + "\",\"reasoning\":{\"effort\":\"" + effort + "\"}}")
			_, err := prepareOpenAIWSHTTPBridgeBody(&Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, payload)
			require.Error(t, err)
		}
	}
}

func TestGPT62RecordUsageWithoutResolverKeepsRequestPricingTime(t *testing.T) {
	gateway := &OpenAIGatewayService{billingService: newTestBillingService()}
	for _, at := range []time.Time{gpt62UltrafastPromotionEnd.Add(-time.Second), gpt62UltrafastPromotionEnd} {
		want := .024
		if !at.Before(gpt62UltrafastPromotionEnd) {
			want = .048
		}
		cost, err := gateway.calculateOpenAIRecordUsageTokenCost(context.Background(), &APIKey{}, "gpt-6.2-astra", 1, at, UsageTokens{InputTokens: 1000}, "ultrafast", "max", nil, false)
		require.NoError(t, err)
		require.InDelta(t, want, cost.ActualCost, 1e-12)
	}
}

func TestGPT62WebSocketSessionModelEffortValidation(t *testing.T) {
	for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		for _, effort := range []string{"none", "minimal"} {
			frame := []byte("{\"type\":\"response.create\",\"reasoning\":{\"effort\":\"" + effort + "\"}}")
			_, _, err := (&OpenAIGatewayService{}).applyOpenAIFastPolicyToWSResponseCreate(context.Background(), &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, model, frame)
			require.Error(t, err)
		}
	}
}
