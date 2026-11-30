//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPlusUsageSchedulerPreviousOwnershipSurvivesThresholdBlock(t *testing.T) {
	plusUsageTestSettings(t, true)
	accountSchedulingThresholdsSF.Forget(SettingKeyAccountSchedulingThresholds)
	accountSchedulingThresholdsCache.Store(&cachedAccountSchedulingThresholds{})
	t.Cleanup(func() {
		accountSchedulingThresholdsSF.Forget(SettingKeyAccountSchedulingThresholds)
		accountSchedulingThresholdsCache.Store(&cachedAccountSchedulingThresholds{})
	})
	settingsRepo := newMockSettingRepo()
	settingsRepo.data[SettingKeyAccountSchedulingThresholds] = "{\"openai\":80}"
	cfg := newSchedulerTestOpenAIWSV2Config()
	limits := NewRateLimitService(&rateLimitAccountRepoStub{}, nil, cfg, nil, nil)
	limits.SetSettingService(NewSettingService(settingsRepo, cfg))
	owner := plusUsageTestAccount(1, time.Now(), time.Hour, 90)
	svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{owner}}, rateLimitService: limits}
	require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), 0, "resp_threshold_plus", 1, time.Hour))
	result, handled, err := svc.selectProtectedOpenAIPlusPrevious(context.Background(), OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, PreviousResponseID: "resp_threshold_plus"})
	require.True(t, handled, "temporary thresholds must not erase ownership before the migration decision")
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
}

func TestPlusUsageSchedulerPreviousRespectsUpstreamRestriction(t *testing.T) {
	for _, movable := range []bool{false, true} {
		t.Run(map[bool]string{false: "immovable", true: "movable"}[movable], func(t *testing.T) {
			plusUsageTestSettings(t, true)
			now := time.Now()
			owner := plusUsageTestAccount(1, now, time.Hour, 20)
			owner.GroupIDs = []int64{10}
			owner.Credentials["model_mapping"] = map[string]any{"gpt-4.1": "gpt-4o"}
			channels := newTestChannelService(makeStandardRepo(Channel{
				ID: 1, Status: StatusActive, GroupIDs: []int64{10}, RestrictModels: true,
				BillingModelSource: BillingModelSourceUpstream,
				ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"o3-mini"}}},
			}, map[int64]string{10: PlatformOpenAI}))
			var acquired, released []int64
			svc := &OpenAIGatewayService{
				cfg:                newSchedulerTestOpenAIWSV2Config(),
				accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{owner}},
				channelService:     channels,
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released}),
			}
			groupID := int64(10)
			require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), groupID, "resp_channel_plus", 1, time.Hour))
			result, handled, err := svc.selectProtectedOpenAIPlusPrevious(context.Background(), OpenAIAccountScheduleRequest{
				GroupID: &groupID, Platform: PlatformOpenAI, PreviousResponseID: "resp_channel_plus",
				PreviousResponseCanMove: movable, RequestedModel: "gpt-4.1",
			})
			require.True(t, handled)
			require.Nil(t, result)
			if movable {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrNoAvailableAccounts)
			}
			require.Equal(t, acquired, released, "vetoed previous ownership must release any acquired slot")
			require.Equal(t, []int64{1}, acquired)
		})
	}
}

func TestPlusUsageSchedulerPreservesGuardianNonPlusAffinity(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			plusUsageTestSettings(t, enabled)
			now := time.Now()
			parent := plusUsageTestAccount(1, now, 4*time.Hour, 10)
			parent.Credentials["plan_type"] = "team"
			parent.Priority = 100
			other := plusUsageTestAccount(2, now, time.Hour, 20)
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:plus_guardian": 1}}
			svc := &OpenAIGatewayService{
				cfg: newSchedulerTestOpenAIWSV2Config(), cache: cache,
				accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{parent, other}},
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			}
			scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
			selection, decision, err := scheduler.Select(context.Background(), OpenAIAccountScheduleRequest{
				Platform: PlatformOpenAI, SessionHash: "plus_guardian", GuardianParentAccountID: 1, StickyWeighted: true,
			})
			require.NoError(t, err)
			require.NotNil(t, selection)
			if selection.ReleaseFunc != nil {
				defer selection.ReleaseFunc()
			}
			require.Equal(t, parent.ID, selection.Account.ID)
			require.Equal(t, openAIAccountScheduleLayerGuardianParent, decision.Layer)
			require.True(t, decision.StickySessionHit)
		})
	}
}

func TestPlusUsageSchedulerPreviousPreservesProductionGates(t *testing.T) {
	for _, gate := range []string{"privacy", "profit"} {
		for _, movable := range []bool{false, true} {
			name := gate + map[bool]string{false: "/immovable", true: "/movable"}[movable]
			t.Run(name, func(t *testing.T) {
				plusUsageTestSettings(t, true)
				owner := plusUsageTestAccount(1, time.Now(), time.Hour, 20)
				groupID := int64(10)
				owner.GroupIDs = []int64{groupID}
				var acquired, released []int64
				svc := &OpenAIGatewayService{
					cfg:                newSchedulerTestOpenAIWSV2Config(),
					concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquiredIDs: &acquired, releasedIDs: &released}),
				}
				ctx := context.Background()
				if gate == "profit" {
					profitControlTestAccountWithRate(&owner, 0.8)
					ctx = svc.withOpenAIProfitControlGate(profitControlTestCtx(profitControlTestGroup(groupID, 0.5, 0)), &groupID)
				}
				svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{owner}}
				store := svc.getOpenAIWSStateStore()
				require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_production_gate", owner.ID, time.Hour))
				selection, handled, err := svc.selectProtectedOpenAIPlusPrevious(ctx, OpenAIAccountScheduleRequest{
					GroupID: &groupID, Platform: PlatformOpenAI, PreviousResponseID: "resp_production_gate",
					PreviousResponseCanMove: movable, RequirePrivacySet: gate == "privacy",
				})
				require.True(t, handled)
				require.Nil(t, selection)
				if movable {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, ErrNoAvailableAccounts)
				}
				require.Equal(t, acquired, released)
				if gate == "privacy" {
					require.Equal(t, []int64{owner.ID}, acquired)
				} else {
					require.Empty(t, acquired)
				}
				boundID, bindErr := store.GetResponseAccount(ctx, groupID, "resp_production_gate")
				require.NoError(t, bindErr)
				require.Equal(t, owner.ID, boundID)
			})
		}
	}
}
