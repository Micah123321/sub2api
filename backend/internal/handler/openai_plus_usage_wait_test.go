package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type plusUsageWaitConcurrencyStub struct {
	*helperConcurrencyCacheStub
	allowWait  bool
	increments int
	decrements int
}

func (s *plusUsageWaitConcurrencyStub) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	s.increments++
	return s.allowWait, nil
}

func (s *plusUsageWaitConcurrencyStub) DecrementAccountWaitCount(context.Context, int64) error {
	s.decrements++
	return nil
}

func newPlusUsageWaitHelper(t *testing.T, cache *plusUsageWaitConcurrencyStub) (*ConcurrencyHelper, *gin.Context) {
	t.Helper()
	concurrency := service.NewConcurrencyService(cache)
	helper := NewConcurrencyHelper(concurrency, SSEPingFormatNone, 5*time.Millisecond)
	c, _ := newHelperTestContext(http.MethodGet, "/v1/responses")
	return helper, c
}

func TestWaitForOpenAIPlusUsageSessionSlotSuccessReleasesWaitCount(t *testing.T) {
	cache := &plusUsageWaitConcurrencyStub{
		helperConcurrencyCacheStub: &helperConcurrencyCacheStub{accountSeq: []bool{false, true}},
		allowWait:                  true,
	}
	helper, c := newPlusUsageWaitHelper(t, cache)
	release, err := waitForOpenAIPlusUsageSessionSlot(c, helper, &service.Account{ID: 41}, &service.AccountWaitPlan{
		MaxConcurrency: 1,
		Timeout:        time.Second,
		MaxWaiting:     3,
	})
	require.NoError(t, err)
	require.NotNil(t, release)
	release()
	require.Equal(t, 1, cache.increments)
	require.Equal(t, 1, cache.decrements)
	require.Equal(t, 1, cache.accountReleaseCalls)
	require.False(t, c.Writer.Written())
}

func TestWaitForOpenAIPlusUsageSessionSlotQueueFullDoesNotAcquire(t *testing.T) {
	cache := &plusUsageWaitConcurrencyStub{
		helperConcurrencyCacheStub: &helperConcurrencyCacheStub{accountSeq: []bool{true}},
		allowWait:                  false,
	}
	helper, c := newPlusUsageWaitHelper(t, cache)
	release, err := waitForOpenAIPlusUsageSessionSlot(c, helper, &service.Account{ID: 42}, &service.AccountWaitPlan{
		MaxConcurrency: 1,
		Timeout:        time.Second,
		MaxWaiting:     1,
	})
	var queueFull *WaitQueueFullError
	require.ErrorAs(t, err, &queueFull)
	require.Nil(t, release)
	require.Equal(t, 1, cache.increments)
	require.Zero(t, cache.decrements)
	require.Zero(t, cache.accountAcquireCalls)
	require.False(t, c.Writer.Written())
}

func TestWaitForOpenAIPlusUsageSessionSlotTimeoutReleasesWaitCount(t *testing.T) {
	cache := &plusUsageWaitConcurrencyStub{
		helperConcurrencyCacheStub: &helperConcurrencyCacheStub{accountSeq: []bool{false}},
		allowWait:                  true,
	}
	helper, c := newPlusUsageWaitHelper(t, cache)
	release, err := waitForOpenAIPlusUsageSessionSlot(c, helper, &service.Account{ID: 43}, &service.AccountWaitPlan{
		MaxConcurrency: 1,
		Timeout:        10 * time.Millisecond,
		MaxWaiting:     1,
	})
	var concurrencyErr *ConcurrencyError
	require.ErrorAs(t, err, &concurrencyErr)
	require.True(t, concurrencyErr.IsTimeout)
	require.Nil(t, release)
	require.Equal(t, 1, cache.increments)
	require.Equal(t, 1, cache.decrements)
	require.False(t, c.Writer.Written())
}

func TestWaitForOpenAIPlusUsageSessionSlotCanceledReleasesWaitCount(t *testing.T) {
	cache := &plusUsageWaitConcurrencyStub{
		helperConcurrencyCacheStub: &helperConcurrencyCacheStub{accountSeq: []bool{false}},
		allowWait:                  true,
	}
	helper, c := newPlusUsageWaitHelper(t, cache)
	ctx, cancel := context.WithCancel(c.Request.Context())
	cancel()
	c.Request = c.Request.WithContext(ctx)

	release, err := waitForOpenAIPlusUsageSessionSlot(c, helper, &service.Account{ID: 44}, &service.AccountWaitPlan{
		MaxConcurrency: 1,
		Timeout:        time.Second,
		MaxWaiting:     1,
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, release)
	require.Equal(t, 1, cache.increments)
	require.Equal(t, 1, cache.decrements)
	require.False(t, c.Writer.Written())
}
