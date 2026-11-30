package handler

import (
	"context"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// waitForOpenAIPlusUsageSessionSlot preserves a selected Plus account while a
// sticky WS session waits for its existing concurrency slot. WS admission must
// remain silent until the slot is acquired, so this always disables stream ping.
func waitForOpenAIPlusUsageSessionSlot(
	c *gin.Context,
	helper *ConcurrencyHelper,
	account *service.Account,
	plan *service.AccountWaitPlan,
) (func(), error) {
	if c == nil || helper == nil || account == nil || plan == nil {
		return nil, errors.New("invalid OpenAI Plus usage wait arguments")
	}

	waitCounted := false
	canWait, err := helper.IncrementAccountWaitCount(c.Request.Context(), account.ID, plan.MaxWaiting)
	if err != nil {
		return nil, err
	}
	if !canWait {
		return nil, &WaitQueueFullError{SlotType: "account"}
	}
	waitCounted = true
	decrementWait := func() {
		if waitCounted {
			helper.DecrementAccountWaitCount(c.Request.Context(), account.ID)
			waitCounted = false
		}
	}
	defer decrementWait()

	var streamStarted bool
	release, err := helper.AcquireAccountSlotWithWaitTimeout(
		c,
		account.ID,
		plan.MaxConcurrency,
		plan.Timeout,
		false,
		&streamStarted,
	)
	if err != nil {
		return nil, err
	}
	return release, nil
}

func openAIPlusUsageWaitShouldApply(
	gateway *service.OpenAIGatewayService,
	ctx context.Context,
	account *service.Account,
	decision service.OpenAIAccountScheduleDecision,
) bool {
	return gateway != nil && (decision.StickyPreviousHit || decision.StickySessionHit) &&
		gateway.ShouldWaitForOpenAIPlusUsageSession(ctx, account)
}
