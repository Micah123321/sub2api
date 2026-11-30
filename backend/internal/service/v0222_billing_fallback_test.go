//go:build unit

package service

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"testing"
	"testing/synctest"
)

type v0222SlowFirstFallbackRepo struct{ *laneTestRepo }

func (r *v0222SlowFirstFallbackRepo) Apply(ctx context.Context, cmd *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	if cmd.RequestID == "slow" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.laneTestRepo.Apply(ctx, cmd)
}

func TestV0222BillingFallbackSlowFirstKeepsLaterSettlementBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &v0222SlowFirstFallbackRepo{newLaneTestRepo()}
		repo.batchErr = errors.New("batch unavailable")
		combiner := newUsageBillingLaneCombiner(repo, 8)
		var batch []*usageBillingLaneRequest
		for _, id := range []string{"slow", "later", "last"} {
			batch = append(batch, &usageBillingLaneRequest{ctx: context.Background(), cmd: laneTestCommand(7, id, 1), done: make(chan UsageBillingBatchOutcome, 1)})
		}
		combiner.execute(batch)
		require.ErrorIs(t, (<-batch[0].done).Err, context.DeadlineExceeded)
		for _, req := range batch[1:] {
			out := <-req.done
			require.NoError(t, out.Err)
			require.True(t, out.Result.Applied)
		}
		require.Equal(t, -2.0, repo.balances[7])
	})
}
