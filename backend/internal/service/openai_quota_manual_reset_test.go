package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

const (
	manualResetCreditsPath = "/backend-api/wham/rate-limit-reset-credits"
	manualResetConsumePath = "/backend-api/wham/rate-limit-reset-credits/consume"
)

type manualResetUpstream struct {
	paths       []string
	consumeBody map[string]string
}

func newManualResetTestService(accountID int64, factory PrivacyClientFactory) *OpenAIQuotaService {
	account := &Account{
		ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_id": "account-manual-reset"},
	}
	repo := &stubQuotaAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	tokenCache := &stubQuotaTokenCache{tokens: map[string]string{OpenAITokenCacheKey(account): "fake-token"}}
	return NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, tokenCache, nil), factory, nil)
}

// runManualReset serves creditsStatus/creditsBody on the credit list endpoint,
// accepts the consume call, and runs the admin (untargeted) ResetCredit.
func runManualReset(t *testing.T, accountID int64, creditsStatus int, creditsBody string) *manualResetUpstream {
	t.Helper()
	upstream := &manualResetUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.paths = append(upstream.paths, r.Method+" "+r.URL.Path)
		w.Header().Set("content-type", "application/json")
		switch r.URL.Path {
		case manualResetCreditsPath:
			w.WriteHeader(creditsStatus)
			_, _ = w.Write([]byte(creditsBody))
		case manualResetConsumePath:
			require.NoError(t, json.NewDecoder(r.Body).Decode(&upstream.consumeBody))
			_, _ = w.Write([]byte(`{"code":"ok","windows_reset":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc := newManualResetTestService(accountID, newQuotaRedirectingFactory(srv))
	result, err := svc.ResetCredit(context.Background(), accountID)
	require.NoError(t, err)
	require.Equal(t, "ok", result.Code)
	return upstream
}

func TestResetCreditConsumesEarliestExpiringCredit(t *testing.T) {
	// Listed out of order, with a spent credit that expires even earlier.
	upstream := runManualReset(t, 230, http.StatusOK, `{"available_count":3,"credits":[
		{"id":"credit-dec-26","expires_at":"2026-12-26T00:00:00Z","status":"available"},
		{"id":"credit-spent","expires_at":"2026-12-01T00:00:00Z","status":"used"},
		{"id":"credit-dec-03","expires_at":"2026-12-03T00:00:00Z","status":"available"},
		{"id":"credit-dec-13","expires_at":"2026-12-13T00:00:00Z","status":"available"}]}`)

	require.Equal(t, []string{"GET " + manualResetCreditsPath, "POST " + manualResetConsumePath}, upstream.paths)
	require.Equal(t, "credit-dec-03", upstream.consumeBody["credit_id"])
	require.NotEmpty(t, upstream.consumeBody["redeem_request_id"])
}

func TestResetCreditLetsUpstreamChooseWhenEarliestCreditIsUnknown(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"credit list unavailable", http.StatusInternalServerError, `{"error":"boom"}`},
		{"earliest credit has no id", http.StatusOK, `{"credits":[
			{"id":"credit-late","expires_at":"2026-12-26T00:00:00Z"},
			{"expires_at":"2026-12-03T00:00:00Z"}]}`},
		{"an available credit has no expiry", http.StatusOK, `{"credits":[
			{"id":"credit-late","expires_at":"2026-12-26T00:00:00Z"},
			{"id":"credit-unknown"}]}`},
		{"fewer credits listed than available", http.StatusOK, `{"available_count":2,"credits":[
			{"id":"credit-late","expires_at":"2026-12-26T00:00:00Z"}]}`},
		{"expiry does not parse", http.StatusOK, `{"credits":[
			{"id":"credit-late","expires_at":"2026-12-26T00:00:00Z"},
			{"id":"credit-odd","expires_at":"next week"}]}`},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := runManualReset(t, int64(240+i), tc.status, tc.body)

			require.Equal(t, []string{"GET " + manualResetCreditsPath, "POST " + manualResetConsumePath}, upstream.paths)
			require.NotContains(t, upstream.consumeBody, "credit_id")
			require.NotEmpty(t, upstream.consumeBody["redeem_request_id"])
		})
	}
}

func TestResetCreditSlowLookupFallsBackWithIndependentConsumeBudget(t *testing.T) {
	for _, parentBudget := range []time.Duration{0, 5 * time.Second} {
		t.Run(parentBudget.String(), func(t *testing.T) {
			ctx := context.Background()
			if parentBudget > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, parentBudget)
				defer cancel()
			}
			consumed := make(chan map[string]string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != manualResetConsumePath {
					t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode consume body: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				consumed <- body
				w.Header().Set("content-type", "application/json")
				_, _ = w.Write([]byte(`{"code":"ok","windows_reset":1}`))
			}))
			defer srv.Close()

			var paths []string
			var lookupCtx context.Context
			targetURL, err := url.Parse(srv.URL)
			require.NoError(t, err)
			svc := newManualResetTestService(260, func(_ string) (*req.Client, error) {
				return req.C().WrapRoundTripFunc(func(rt req.RoundTripper) req.RoundTripFunc {
					return func(r *req.Request) (*req.Response, error) {
						r.URL.Scheme, r.URL.Host = targetURL.Scheme, targetURL.Host
						paths = append(paths, r.Method+" "+r.URL.Path)
						deadline, ok := r.Context().Deadline()
						require.True(t, ok)
						if r.URL.Path == manualResetCreditsPath {
							lookupCtx = r.Context()
							require.LessOrEqual(t, time.Until(deadline), openaiManualResetCreditLookupTimeout)
							// Simulate a credit query that runs out its own budget.
							<-lookupCtx.Done()
							return nil, lookupCtx.Err()
						}
						require.Equal(t, manualResetConsumePath, r.URL.Path)
						require.NoError(t, r.Context().Err())
						require.ErrorIs(t, lookupCtx.Err(), context.DeadlineExceeded)
						if parentDeadline, ok := ctx.Deadline(); ok {
							require.Equal(t, parentDeadline, deadline, "consume must retain the parent's remaining deadline")
						} else {
							require.WithinDuration(t, time.Now().Add(openaiQuotaUpstreamTimeout), deadline, time.Second)
						}
						return rt.RoundTrip(r)
					}
				}), nil
			})

			result, err := svc.ResetCredit(ctx, 260)
			require.NoError(t, err)
			require.Equal(t, "ok", result.Code)
			require.NoError(t, ctx.Err())
			require.Equal(t, []string{"GET " + manualResetCreditsPath, "POST " + manualResetConsumePath}, paths)
			body := <-consumed
			require.NotContains(t, body, "credit_id")
			require.NotEmpty(t, body["redeem_request_id"])
		})
	}
}

func TestResetCreditParentCancellationStopsFurtherRequests(t *testing.T) {
	for _, stage := range []string{"before reset", "during lookup", "after lookup", "during consume"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if stage == "before reset" {
				cancel()
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("content-type", "application/json")
				if r.URL.Path == manualResetCreditsPath {
					_, _ = w.Write([]byte(`{"available_count":0,"credits":[]}`))
					return
				}
				t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}))
			defer srv.Close()

			var paths []string
			targetURL, err := url.Parse(srv.URL)
			require.NoError(t, err)
			svc := newManualResetTestService(261, func(_ string) (*req.Client, error) {
				return req.C().WrapRoundTripFunc(func(rt req.RoundTripper) req.RoundTripFunc {
					return func(r *req.Request) (*req.Response, error) {
						r.URL.Scheme, r.URL.Host = targetURL.Scheme, targetURL.Host
						paths = append(paths, r.Method+" "+r.URL.Path)
						if stage == "during lookup" || r.URL.Path == manualResetConsumePath {
							cancel()
							select {
							case <-r.Context().Done():
							case <-time.After(time.Second):
								t.Fatal("upstream context did not follow parent cancellation")
							}
							return nil, r.Context().Err()
						}
						resp, err := rt.RoundTrip(r)
						if stage == "after lookup" {
							cancel()
						}
						return resp, err
					}
				}), nil
			})

			result, err := svc.ResetCredit(ctx, 261)
			require.Error(t, err)
			require.Nil(t, result)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.Contains(t, err.Error(), context.Canceled.Error())
			switch stage {
			case "before reset":
				require.Empty(t, paths)
			case "during consume":
				require.Equal(t, []string{"GET " + manualResetCreditsPath, "POST " + manualResetConsumePath}, paths)
			default:
				require.Equal(t, []string{"GET " + manualResetCreditsPath}, paths)
			}
		})
	}
}
