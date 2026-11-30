package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTeamUsageAutoResetHTTP(t *testing.T) {
	for _, plan := range []string{"team", "business"} {
		for _, count := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/credits_%d", plan, count), func(t *testing.T) {
				svc, repo, _, _ := newPlusAutoResetFixture(t)
				a := repo.account
				a.Credentials["plan_type"] = plan
				a.Credentials["chatgpt_account_id"] = "fixture-account"
				var queries, details, posts atomic.Int32
				now := time.Now().UTC()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					available, used := count, 100
					if posts.Load() > 0 {
						available, used = 0, 3
					}
					switch r.Method + " " + r.URL.Path {
					case "GET /backend-api/wham/usage":
						queries.Add(1)
						fmt.Fprintf(w, `{"plan_type":%q,"rate_limit":{"secondary_window":{"used_percent":%d,"limit_window_seconds":604800,"reset_at":%d}},"rate_limit_reset_credits":{"available_count":%d}}`, plan, used, now.Add(48*time.Hour).Unix(), available)
					case "GET /backend-api/wham/rate-limit-reset-credits":
						details.Add(1)
						if available == 0 {
							fmt.Fprint(w, `{"available_count":0,"credits":[]}`)
							return
						}
						fmt.Fprintf(w, `{"available_count":1,"credits":[{"id":"fixture-credit","reset_type":"codex_rate_limits","status":"available","expires_at":%q}]}`, now.Add(72*time.Hour).Format(time.RFC3339))
					case "POST /backend-api/wham/rate-limit-reset-credits/consume":
						calls := posts.Add(1)
						var body map[string]string
						if calls != 1 || count != 1 || json.NewDecoder(r.Body).Decode(&body) != nil || body["credit_id"] != "fixture-credit" || body["redeem_request_id"] == "" {
							t.Errorf("unexpected consume request: %v", body)
							http.Error(w, "invalid consume", 400)
							return
						}
						fmt.Fprint(w, `{"code":"ok","windows_reset":1}`)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()
				tokens := &stubQuotaTokenCache{tokens: map[string]string{OpenAITokenCacheKey(a): "fixture-token"}}
				svc.quota = NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, tokens, nil), newQuotaRedirectingFactory(srv), nil)
				repo.accounts = []Account{*a}
				ctx := context.Background()
				svc.scanEnabledAccounts(ctx)
				require.Len(t, svc.queue, 1)
				require.NoError(t, svc.evaluateAccount(ctx, <-svc.queue))
				state := openAIAutoResetStateFromExtra(repo.account.Extra)
				require.NotNil(t, state)
				require.Zero(t, state.AvailableCount)
				if count == 0 {
					require.Equal(t, OpenAIAutoResetStatusNoCredit, state.Status)
					require.Equal(t, "NO_RESET_CREDIT", state.ErrorCode)
				} else {
					require.Equal(t, OpenAIAutoResetStatusSuccess, state.Status)
					require.EqualValues(t, 3, repo.account.Extra["codex_7d_used_percent"])
				}
				require.EqualValues(t, 1+count, queries.Load())
				require.Equal(t, queries.Load(), details.Load())
				require.EqualValues(t, count, posts.Load())
				require.NoError(t, svc.evaluateAccount(ctx, a.ID))
				require.EqualValues(t, count, posts.Load())
			})
		}
	}
}

func TestTeamUsageSessionOwnerWaits(t *testing.T) {
	for _, plan := range []string{"team", "business"} {
		t.Run(plan, func(t *testing.T) {
			plusUsageTestSettings(t, true)
			now := time.Now()
			owner := plusUsageTestAccount(1, now, 4*time.Hour, 40)
			owner.Priority = 100
			owner.Credentials["plan_type"] = plan
			other := plusUsageTestAccount(2, now, time.Hour, 0)
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:fixture": 1}}
			cfg := newSchedulerTestOpenAIWSV2Config()
			cfg.Gateway.OpenAIWS.LBTopK = 1
			cfg.Gateway.Scheduling.StickySessionWaitTimeout = 45 * time.Second
			cfg.Gateway.Scheduling.StickySessionMaxWaiting = 2
			svc := &OpenAIGatewayService{cfg: cfg, cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{owner, other}}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{1: false, 2: true}})}
			require.True(t, svc.ShouldWaitForOpenAIPlusUsageSession(context.Background(), &owner))
			scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
			result, decision, err := scheduler.Select(context.Background(), OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, SessionHash: "fixture", StickyAccountID: 1, StickyWeighted: true})
			require.NoError(t, err)
			require.NotNil(t, result)
			if result.ReleaseFunc != nil {
				defer result.ReleaseFunc()
			}
			require.Equal(t, owner.ID, result.Account.ID)
			require.True(t, decision.StickySessionHit)
			require.NotNil(t, result.WaitPlan)
			require.Equal(t, 45*time.Second, result.WaitPlan.Timeout)
		})
	}
}

func TestTeamUsageExpiryExplicitOnly(t *testing.T) {
	now := time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, plan := range []string{"team", "business"} {
		t.Run(plan, func(t *testing.T) {
			a := plusUsageTestAccount(1, now, time.Hour, 1)
			a.Credentials["plan_type"] = plan
			a.Name = "fixture 2028-01-31 plus"
			a.Credentials["expires_at"] = now.Format(time.RFC3339)
			for _, raw := range []string{"", "2028-02-30T00:00:00Z"} {
				a.Credentials["subscription_expires_at"] = raw
				_, ok := openAIPlusSchedulingExpiry(&a, now)
				require.False(t, ok)
			}
			for _, delta := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
				want := now.Add(delta)
				a.Credentials["subscription_expires_at"] = want.Format(time.RFC3339Nano)
				got, ok := openAIPlusSchedulingExpiry(&a, now)
				require.True(t, ok)
				require.True(t, got.Equal(want))
			}
		})
	}
}
