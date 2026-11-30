package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var image26Models = []string{"gpt-image-2.6", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"}

const image26Usage = `{"input_tokens":100,"input_tokens_details":{"text_tokens":20,"image_tokens":80,"cached_tokens":50,"cached_tokens_details":{"text_tokens":10,"image_tokens":40}},"output_tokens":200}`

func image26Request(t *testing.T, model, kind string, stream bool) ([]byte, string, string) {
	t.Helper()
	endpoint := openAIImagesGenerationsEndpoint
	if kind != "generation" {
		endpoint = openAIImagesEditsEndpoint
	}
	if kind != "multipart" {
		extra := ""
		if kind == "json_edit" {
			extra = `,"images":[{"image_url":"data:image/png;base64,cG5nLWNvbnRlbnQ="}],"mask":{"image_url":"data:image/png;base64,cG5nLWNvbnRlbnQ="}`
		}
		return []byte(fmt.Sprintf(`{"model":%q,"prompt":" draw ","quality":"high","stream":%t%s}`, model, stream, extra)), "application/json", endpoint
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range map[string]string{"model": model, "prompt": "draw", "quality": "high", "stream": fmt.Sprint(stream)} {
		require.NoError(t, writer.WriteField(key, value))
	}
	for _, field := range []string{"image[]", "image[]", "mask"} {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename="input.png"`, field))
		header.Set("Content-Type", "image/png")
		part, err := writer.CreatePart(header)
		require.NoError(t, err)
		_, err = part.Write([]byte("png-content"))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return body.Bytes(), writer.FormDataContentType(), endpoint
}

func image26Account(kind string) *Account {
	account := directImagesTestAccount()
	account.Type = kind
	if kind == AccountTypeAPIKey {
		account.Credentials = map[string]any{"api_key": "test-api-key", "base_url": "https://image-upstream.example/v1"}
	}
	return account
}

func TestGPTImage26Forwarding(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, model := range image26Models {
			for _, format := range []string{"generation", "json_edit", "multipart"} {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/%s/stream=%t", kind, model, format, stream), func(t *testing.T) {
						target := model
						if model == "gpt-image-2.6" {
							target = "gpt-image-2.6-flare"
						}
						body, contentType, endpoint := image26Request(t, model, format, stream)
						c, rec := newOpenAIImagesTestContext(t, body)
						c.Request.URL.Path = endpoint
						c.Request.Header.Set("Content-Type", contentType)
						response := fmt.Sprintf(`{"model":%q,"data":[{"model":%q,"b64_json":"aGVsbG8="}],"usage":%s}`, target, target, image26Usage)
						responseType := "application/json"
						if stream {
							response = fmt.Sprintf("data: {\"type\":\"image_generation.completed\",\"model\":%q,\"b64_json\":\"aGVsbG8=\",\"usage\":%s}\n\n", target, image26Usage)
							responseType = "text/event-stream"
						}
						upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {responseType}}, Body: io.NopCloser(strings.NewReader(response))}}
						svc := newOpenAIImagesTestService(upstream)
						parsed, err := svc.ParseOpenAIImagesRequest(c, body)
						require.NoError(t, err)
						result, err := svc.ForwardImages(context.Background(), c, image26Account(kind), body, parsed, "")
						require.NoError(t, err)
						require.Equal(t, model, result.Model)
						require.Equal(t, model, parsed.Model)
						require.Equal(t, target, result.UpstreamModel)
						require.Equal(t, 1, result.ImageCount)
						require.Equal(t, 100, result.Usage.InputTokens)
						require.Equal(t, 80, result.Usage.ImageInputTokens)
						require.Equal(t, 50, result.Usage.CacheReadInputTokens)
						require.Equal(t, 40, result.Usage.ImageCacheReadTokens)
						require.Equal(t, 200, result.Usage.ImageOutputTokens)
						token := "test-token"
						path := "/backend-api/codex" + strings.TrimPrefix(endpoint, "/v1")
						if kind == AccountTypeAPIKey {
							token = "test-api-key"
							path = endpoint
						}
						require.Equal(t, path, upstream.lastReq.URL.Path)
						require.Equal(t, "Bearer "+token, upstream.lastReq.Header.Get("Authorization"))
						if kind == AccountTypeAPIKey && format == "multipart" {
							request := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(upstream.lastBody))
							request.Header.Set("Content-Type", upstream.lastReq.Header.Get("Content-Type"))
							require.NoError(t, request.ParseMultipartForm(1<<20))
							defer func() { require.NoError(t, request.MultipartForm.RemoveAll()) }()
							require.Equal(t, target, request.FormValue("model"))
							require.Len(t, request.MultipartForm.File["image[]"], 2)
							require.Len(t, request.MultipartForm.File["mask"], 1)
							file, err := request.MultipartForm.File["image[]"][0].Open()
							require.NoError(t, err)
							uploaded, err := io.ReadAll(file)
							require.NoError(t, err)
							require.NoError(t, file.Close())
							require.Equal(t, "png-content", string(uploaded))
						} else {
							require.Equal(t, target, gjson.GetBytes(upstream.lastBody, "model").String())
							require.False(t, gjson.GetBytes(upstream.lastBody, "tools").Exists())
							if format != "generation" {
								count := 1
								if format == "multipart" {
									count = 2
								}
								require.Len(t, gjson.GetBytes(upstream.lastBody, "images").Array(), count)
								require.Equal(t, "data:image/png;base64,cG5nLWNvbnRlbnQ=", gjson.GetBytes(upstream.lastBody, "mask.image_url").String())
							}
						}
						if stream {
							require.Contains(t, rec.Body.String(), fmt.Sprintf(`"model":%q`, model))
						} else {
							require.Equal(t, model, gjson.GetBytes(rec.Body.Bytes(), "model").String())
							require.Equal(t, model, gjson.GetBytes(rec.Body.Bytes(), "data.0.model").String())
						}
					})
				}
			}
		}
	}
}

func TestGPTImage26MappingPriority(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, test := range []struct{ name, model, channel, key, target string }{
			{"default", "gpt-image-2.6", "", "", "gpt-image-2.6-flare"},
			{"sunburst", "gpt-image-2.6-sunburst", "", "", "gpt-image-2.6-sunburst"},
			{"explicit", "gpt-image-2.6", "", "gpt-image-2.6", "gpt-image-2.6-sunburst"},
			{"identity", "gpt-image-2.6", "", "gpt-image-2.6", "gpt-image-2.6"},
			{"wildcard", "gpt-image-2.6", "", "gpt-image-*", "gpt-image-2.6-sunburst"},
			{"channel_then_account", "gpt-image-2.5-flare", "gpt-image-2.6", "gpt-image-2.6", "gpt-image-2.6-sunburst"},
		} {
			t.Run(kind+"/"+test.name, func(t *testing.T) {
				account := image26Account(kind)
				if test.key != "" {
					account.Credentials["model_mapping"] = map[string]any{test.key: test.target}
				}
				body, contentType, endpoint := image26Request(t, test.model, "generation", false)
				c, _ := newOpenAIImagesTestContext(t, body)
				c.Request.URL.Path = endpoint
				c.Request.Header.Set("Content-Type", contentType)
				response := `{"data":[{"b64_json":"aGVsbG8="}],"usage":` + image26Usage + "}"
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}}
				svc := newOpenAIImagesTestService(upstream)
				parsed, err := svc.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, err)
				result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, test.channel)
				require.NoError(t, err)
				require.Equal(t, test.target, result.UpstreamModel)
				require.Equal(t, test.target, gjson.GetBytes(upstream.lastBody, "model").String())
				require.Equal(t, test.model, parsed.Model)
				require.Equal(t, 40, result.Usage.ImageCacheReadTokens)
				require.Equal(t, 200, result.Usage.ImageOutputTokens)
			})
		}
	}
}

func TestGPTImage26RejectsUnknownSuffixesAndResponsesFallback(t *testing.T) {
	for _, model := range []string{"gpt-image-2.6-future", "gpt-image-2.6-flare-2026-11-05", "gpt-image-2.6-sunburst-20261105", "gpt-image-2.60"} {
		require.False(t, usesCodexDirectImages(model))
		require.Error(t, validateOpenAIImagesModel(model))
		require.Error(t, validateCompatibleImagesModel(model))
	}
	for _, model := range image26Models {
		for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
			t.Run(fmt.Sprintf("%s/%d", model, status), func(t *testing.T) {
				calls := 0
				upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
					calls++
					require.Equal(t, "/backend-api/codex/images/generations", req.URL.Path)
					require.LessOrEqual(t, calls, 1)
					return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"invalid_request_error","message":"image endpoint unavailable"}}`))}, nil
				}}
				body, _, _ := image26Request(t, model, "generation", false)
				c, _ := newOpenAIImagesTestContext(t, body)
				svc := newOpenAIImagesTestService(upstream)
				parsed, err := svc.ParseOpenAIImagesRequest(c, body)
				require.NoError(t, err)
				result, err := svc.ForwardImages(context.Background(), c, directImagesTestAccount(), body, parsed, "")
				require.Error(t, err)
				require.Nil(t, result)
				require.Equal(t, 1, calls)
			})
		}
	}
}

func TestGPTImage26OfflinePricingAndCacheBreakdown(t *testing.T) {
	for _, model := range image26Models {
		prices := &PricingService{pricingData: map[string]*LiteLLMModelPricing{"gpt-image-2": {InputCostPerToken: 1, OutputCostPerImageToken: 1}}}
		for _, name := range []string{model, "openai/" + model} {
			price := prices.GetModelPricing(name)
			require.NotNil(t, price)
			require.Equal(t, 5e-6, price.InputCostPerToken)
			require.Equal(t, 1.25e-6, price.CacheReadInputTokenCost)
			require.Equal(t, 8e-6, price.InputCostPerImageToken)
			require.Equal(t, 2e-6, price.CacheReadInputImageTokenCost)
			require.Equal(t, 30e-6, price.OutputCostPerImageToken)
			require.Zero(t, price.OutputCostPerToken)
		}
		billing := &BillingService{pricingService: prices}
		usage, ok := codexDirectImagesUsage([]byte(`{"usage":` + image26Usage + "}"))
		require.True(t, ok)
		cost, err := billing.CalculateCost(model, UsageTokens{InputTokens: usage.InputTokens - usage.CacheReadInputTokens, ImageInputTokens: usage.ImageInputTokens - usage.ImageCacheReadTokens, CacheReadTokens: usage.CacheReadInputTokens, ImageCacheReadTokens: usage.ImageCacheReadTokens, OutputTokens: usage.OutputTokens, ImageOutputTokens: usage.ImageOutputTokens}, 1)
		require.NoError(t, err)
		require.InDelta(t, 10*5e-6, cost.InputCost, 1e-12)
		require.InDelta(t, 40*8e-6, cost.ImageInputCost, 1e-12)
		require.InDelta(t, 10*1.25e-6+40*2e-6, cost.CacheReadCost, 1e-12)
		require.InDelta(t, 200*30e-6, cost.ImageOutputCost, 1e-12)
		explicit := &LiteLLMModelPricing{InputCostPerToken: 9e-6}
		prices.pricingData[model] = explicit
		require.Same(t, explicit, prices.GetModelPricing(model))
	}
	flare := &LiteLLMModelPricing{InputCostPerToken: 7e-6}
	prices := &PricingService{pricingData: map[string]*LiteLLMModelPricing{"gpt-image-2.6-flare": flare, "gpt-image-2": {InputCostPerToken: 1}}}
	require.Same(t, flare, prices.GetModelPricing("gpt-image-2.6"))
	require.Equal(t, 5e-6, prices.GetModelPricing("gpt-image-2.6-sunburst").InputCostPerToken)
	require.Nil(t, prices.GetModelPricing("gpt-image-2.6-flare-20261105"))
	require.Nil(t, prices.GetModelPricing("gpt-image-2.6-future"))
	usage, _ := codexDirectImagesUsage([]byte(`{"usage":{"input_tokens":100,"input_tokens_details":{"image_tokens":80,"cached_tokens":50},"output_tokens":200}}`))
	require.Zero(t, usage.ImageCacheReadTokens)
}

func TestGPTImage26NativeOptionsWithMappingAndBilling(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, mapping := range []struct{ name, key, target string }{
			{"default", "", "gpt-image-2.6-flare"},
			{"identity", "gpt-image-2.6", "gpt-image-2.6"},
			{"wildcard", "gpt-image-*", "gpt-image-2.6-sunburst"},
		} {
			for _, format := range []string{"gif", "svg"} {
				t.Run(kind+"/"+mapping.name+"/"+format, func(t *testing.T) {
					body := []byte(fmt.Sprintf(`{"model":"gpt-image-2.6","prompt":"edit","complexity":"high","images":[{"image_url":"data:image/png;base64,AA=="}],"markup":{"image_url":"data:image/png;base64,AQ=="},"output_format":%q,"frame_count":2,"frame_duration_ms":100,"svg":{"model":"gpt-6-astra","reasoning":{"effort":"high"}}}`, format))
					c, rec := newOpenAIImagesTestContext(t, body)
					c.Request.URL.Path = openAIImagesEditsEndpoint
					account := image26Account(kind)
					if mapping.key != "" {
						account.Credentials["model_mapping"] = map[string]any{mapping.key: mapping.target}
					}
					response := fmt.Sprintf(`{"model":%q,"output_format":%q,"data":[{"model":%q,"b64_json":"AA=="}],"usage":%s}`, mapping.target, format, mapping.target, image26Usage)
					upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}}
					svc := newOpenAIImagesTestService(upstream)
					parsed, err := svc.ParseOpenAIImagesRequest(c, body)
					require.NoError(t, err)
					result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")
					require.NoError(t, err)
					require.Equal(t, mapping.target, result.UpstreamModel)
					require.Equal(t, mapping.target, gjson.GetBytes(upstream.lastBody, "model").String())
					require.Equal(t, "high", gjson.GetBytes(upstream.lastBody, "complexity").String())
					require.Equal(t, "data:image/png;base64,AQ==", gjson.GetBytes(upstream.lastBody, "markup.image_url").String())
					require.EqualValues(t, 2, gjson.GetBytes(upstream.lastBody, "frame_count").Int())
					require.Equal(t, "high", gjson.GetBytes(upstream.lastBody, "svg.reasoning.effort").String())
					require.Equal(t, "gpt-image-2.6", gjson.GetBytes(rec.Body.Bytes(), "data.0.model").String())
					cost, err := (&BillingService{}).CalculateCost("gpt-image-2.6", UsageTokens{InputTokens: result.Usage.InputTokens - result.Usage.CacheReadInputTokens, ImageInputTokens: result.Usage.ImageInputTokens - result.Usage.ImageCacheReadTokens, CacheReadTokens: result.Usage.CacheReadInputTokens, ImageCacheReadTokens: result.Usage.ImageCacheReadTokens, OutputTokens: result.Usage.OutputTokens, ImageOutputTokens: result.Usage.ImageOutputTokens}, 1)
					require.NoError(t, err)
					require.InDelta(t, 10*5e-6, cost.InputCost, 1e-12)
					require.InDelta(t, 40*8e-6, cost.ImageInputCost, 1e-12)
					require.InDelta(t, 10*1.25e-6+40*2e-6, cost.CacheReadCost, 1e-12)
					require.InDelta(t, 200*30e-6, cost.ImageOutputCost, 1e-12)
				})
			}
		}
	}
}

func TestGPTImage26AccountImageTest(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		for _, model := range image26Models {
			t.Run(kind+"/"+model, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
				svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: upstream}
				c, rec := newOpenAIImagesTestContext(t, nil)
				account := image26Account(kind)
				var err error
				if kind == AccountTypeAPIKey {
					err = svc.testOpenAIImageAPIKey(c, context.Background(), account, model, "draw")
				} else {
					err = svc.testOpenAIImageOAuth(c, context.Background(), account, model, "draw")
				}
				require.NoError(t, err)
				target := model
				if model == "gpt-image-2.6" {
					target = "gpt-image-2.6-flare"
				}
				require.Equal(t, target, gjson.GetBytes(upstream.lastBody, "model").String())
				require.Contains(t, rec.Body.String(), `"success":true`)
			})
		}
	}
}
