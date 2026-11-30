//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdminServiceBulkUpdateAccounts_LoadFactor(t *testing.T) {
	intPtr := func(value int) *int { return &value }
	tests := []struct {
		name       string
		loadFactor *int
		wantError  bool
	}{
		{name: "omitted"},
		{name: "zero_restores_auto", loadFactor: intPtr(0)},
		{name: "negative_restores_auto", loadFactor: intPtr(-1)},
		{name: "positive", loadFactor: intPtr(25)},
		{name: "maximum", loadFactor: intPtr(10000)},
		{name: "above_maximum", loadFactor: intPtr(10001), wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &accountRepoStubForBulkUpdate{}
			svc := &adminServiceImpl{accountRepo: repo}
			input := &BulkUpdateAccountsInput{
				AccountIDs: []int64{1, 2},
				Name:       "updated",
				LoadFactor: tt.loadFactor,
			}

			result, err := svc.BulkUpdateAccounts(context.Background(), input)

			if tt.wantError {
				require.EqualError(t, err, "load_factor must be <= 10000")
				require.Nil(t, result)
				require.Zero(t, repo.bulkUpdateCalls)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, repo.bulkUpdateCalls)
			require.Equal(t, input.AccountIDs, repo.bulkUpdateIDs)
			// Nil leaves the column unchanged; explicit nonpositive values request NULL.
			require.Equal(t, tt.loadFactor, repo.lastBulkUpdate.LoadFactor)
			require.Equal(t, 2, result.Success)
			require.Equal(t, input.AccountIDs, result.SuccessIDs)
		})
	}
}
