package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPlusUsageSchedulerExpiryDates(t *testing.T) {
	for _, tc := range []struct{ name, now, title, subscription, want string }{
		{name: "chinese", now: "2026-11-14T12:00:00+08:00", title: "sample@example.test 2026年10月25日 plus", want: "2026-11-25T00:00:00+08:00"},
		{name: "iso", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-10-25 plus", want: "2026-11-25T00:00:00+08:00"},
		{name: "month_end", now: "2026-11-14T12:00:00+08:00", title: "sample 2026年10月31日 plus", want: "2026-11-30T00:00:00+08:00"},
		{name: "february", now: "2026-02-01T12:00:00+08:00", title: "sample 2026-01-31 plus", want: "2026-02-28T00:00:00+08:00"},
		{name: "leap_year", now: "2028-02-01T12:00:00+08:00", title: "sample 2028-01-31 plus", want: "2028-02-29T00:00:00+08:00"},
		{name: "new_year", now: "2027-01-01T12:00:00+08:00", title: "sample 2026-12-31 plus", want: "2027-01-31T00:00:00+08:00"},
		{name: "subscription_wins", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-10-25 plus", subscription: "2026-12-25T08:00:00Z", want: "2026-12-25T08:00:00Z"},
		{name: "invalid_subscription_fallback", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-10-25 plus", subscription: "2026-02-30T00:00:00Z", want: "2026-11-25T00:00:00+08:00"},
		{name: "past_subscription_not_replaced", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-10-25 plus", subscription: "2026-11-01T00:00:00Z", want: "2026-11-01T00:00:00Z"},
		{name: "invalid_date", now: "2026-11-14T12:00:00+08:00", title: "sample 2026年10月32日 plus"},
		{name: "invalid_month", now: "2026-11-14T12:00:00+08:00", title: "sample 2026年13月1日 plus"},
		{name: "future_start", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-11-15 plus"},
		{name: "past_estimate", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-10-01 plus", want: "2026-11-01T00:00:00+08:00"},
		{name: "expiry_boundary", now: "2026-11-25T00:00:00+08:00", title: "sample 2026-10-25 plus", want: "2026-11-25T00:00:00+08:00"},
		{name: "missing", now: "2026-11-14T12:00:00+08:00", title: "sample plus"},
		{name: "ambiguous", now: "2026-11-14T12:00:00+08:00", title: "sample 2026-10-25 2026-10-30 plus"},
		{name: "embedded_email", now: "2026-11-14T12:00:00+08:00", title: "2026-10-25@example.test plus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			require.NoError(t, err)
			account := plusUsageTestAccount(1, now, time.Hour, 10)
			account.Name = tc.title
			account.Credentials["subscription_expires_at"] = tc.subscription
			account.Credentials["expires_at"] = "2026-11-14T13:00:00+08:00"
			expires, known := openAIPlusSchedulingExpiry(&account, now)
			require.Equal(t, tc.want != "", known)
			if tc.want != "" {
				want, err := time.Parse(time.RFC3339, tc.want)
				require.NoError(t, err)
				require.True(t, want.Equal(expires), "got %s", expires)
			}
		})
	}
}

func TestPlusUsageSchedulerExpirySameShanghaiDay(t *testing.T) {
	now := time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC)
	early := plusUsageTestAccount(1, now, time.Hour, 6)
	zero := plusUsageTestAccount(2, now, 6*time.Hour, 0)
	early.Credentials["subscription_expires_at"] = "2026-11-24T17:00:00Z"
	zero.Credentials["subscription_expires_at"] = "2026-11-25T12:00:00+08:00"
	items := []*Account{&early, &zero}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	require.Equal(t, int64(2), items[0].ID, "same Shanghai date keeps zero-usage priority")
	early.Credentials["subscription_expires_at"] = "2026-11-23T24:00:00Z"
	early.Name = "sample 2026-10-25 plus"
	expiry, known := openAIPlusSchedulingExpiry(&early, now)
	require.True(t, known)
	require.Equal(t, 25, expiry.In(openAIPlusExpiryLocation).Day())
}

func TestPlusUsageSchedulerExpiryOrdering(t *testing.T) {
	now := time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC)
	var items []*Account
	for i, date := range []string{"2026-10-30", "2026-10-25", "2026-11-12", "2026-11-01", "2026-10-23", "2026-10-29", "2026-10-31"} {
		a := plusUsageTestAccount(int64(i+1), now, time.Hour, 5)
		a.Name = "sample " + date + " plus"
		items = append(items, &a)
	}
	// A fresh zero-use account still yields to an older subscription's expiry.
	items[2].Extra["codex_7d_used_percent"] = 0
	unknown := plusUsageTestAccount(8, now, 30*time.Minute, 0)
	items = append(items, &unknown)
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	var ids []int64
	for _, a := range items {
		ids = append(ids, a.ID)
	}
	require.Equal(t, []int64{5, 2, 6, 1, 7, 4, 3, 8}, ids)
}

func TestPlusUsageSchedulerExpirySelection(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		for _, sticky := range []bool{false, true} {
			t.Run(fmt.Sprintf("advanced=%v/sticky=%v", advanced, sticky), func(t *testing.T) {
				plusUsageTestSettings(t, true)
				cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
				require.True(t, ok)
				require.NotNil(t, cached)
				cached.enabled = advanced
				now := time.Now()
				older := plusUsageTestAccount(1, now, 6*time.Hour, 50)
				newer := plusUsageTestAccount(2, now, time.Hour, 0)
				older.Credentials["subscription_expires_at"] = now.Add(-24 * time.Hour).Format(time.RFC3339Nano)
				newer.Credentials["subscription_expires_at"] = now.Add(10 * 24 * time.Hour).Format(time.RFC3339Nano)
				cfg := newSchedulerTestOpenAIWSV2Config()
				cfg.Gateway.OpenAIWS.LBTopK = 1
				cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{}}
				session := ""
				want := int64(1)
				if sticky {
					session = "expiry_owner"
					cache.sessionBindings["openai:"+session] = 2
					want = 2
				}
				svc := &OpenAIGatewayService{cfg: cfg, cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{newer, older}}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{1: {LoadRate: 80}, 2: {LoadRate: 0}}})}
				result, _, err := svc.selectAccountWithSchedulerOnce(context.Background(), nil, "", session, "", nil, OpenAIUpstreamTransportAny, "", "", false, PlatformOpenAI, false, false)
				require.NoError(t, err)
				require.NotNil(t, result)
				if result.ReleaseFunc != nil {
					defer result.ReleaseFunc()
				}
				require.Equal(t, want, result.Account.ID)
			})
		}
	}
}

func TestPlusUsageSchedulerExpiryRespectsTiersAndEligibility(t *testing.T) {
	now := time.Now()
	older := plusUsageTestAccount(1, now, 6*time.Hour, 50)
	newer := plusUsageTestAccount(2, now, time.Hour, 0)
	older.Credentials["subscription_expires_at"] = now.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	newer.Credentials["subscription_expires_at"] = now.Add(10 * 24 * time.Hour).Format(time.RFC3339Nano)
	older.Priority = 10
	items := []*Account{&newer, &older}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	require.Equal(t, int64(2), items[0].ID)
	older.Priority = 0
	older.Extra["codex_5h_used_percent"] = 100
	older.Extra["codex_5h_reset_at"] = now.Add(time.Hour).Format(time.RFC3339Nano)
	_, valid := openAIPlusUsageRanking(&older, now)
	require.False(t, valid)
	delete(older.Extra, "codex_5h_used_percent")
	older.Extra["codex_usage_updated_at"] = now.Add(-9 * time.Hour).Format(time.RFC3339Nano)
	_, valid = openAIPlusUsageRanking(&older, now)
	require.False(t, valid)
}

func TestPlusUsageSchedulerElapsedExpiryPriority(t *testing.T) {
	now := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	elapsed := plusUsageTestAccount(1, now, 6*time.Hour, 70)
	elapsed.Name = "sample 2026-10-20 plus"
	soon := plusUsageTestAccount(2, now, time.Hour, 0)
	soon.Name = "sample 2026-10-23 plus"
	later := plusUsageTestAccount(3, now, time.Hour, 0)
	later.Name = "sample 2026-11-01 plus"
	items := []*Account{&later, &soon, &elapsed}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	require.Equal(t, []int64{1, 2, 3}, []int64{items[0].ID, items[1].ID, items[2].ID})
	elapsed.Credentials["plan_type"] = "free"
	_, known := openAIPlusSchedulingExpiry(&elapsed, now)
	require.False(t, known)
	_, eligible := openAIPlusUsageRanking(&elapsed, now)
	require.False(t, eligible)
}
