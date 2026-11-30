package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExternalRewardAmount(t *testing.T) {
	for amount, cents := range map[string]int64{"0.01": 1, "1": 100, "1.0": 100, "1.00": 100, "12.34": 1234, "1000000.00": 100000000} {
		t.Run(amount, func(t *testing.T) {
			got, err := ParseExternalRewardAmount(amount)
			require.NoError(t, err)
			require.Equal(t, cents, got)
		})
	}
	for _, amount := range []string{"", "0", "0.00", "-1", "+1", ".1", "1.", "01", "1.001", "1e2", "NaN", "Infinity", "1a2", "1,2", " 1", "1 ", "1000000.01", "99999999999999999999999999"} {
		t.Run("invalid-"+amount, func(t *testing.T) { _, err := ParseExternalRewardAmount(amount); require.Error(t, err) })
	}
}

func TestExternalRewardRef(t *testing.T) {
	require.NoError(t, ValidateExternalRewardRef("11111111-1111-4111-8111-111111111111:22222222-2222-4222-8222-222222222222"))
	for _, ref := range []string{"", "../x", "a/b", "a b", "\u4e2d\u6587"} {
		require.Error(t, ValidateExternalRewardRef(ref))
	}
}

type externalRewardRepoStub struct {
	RedeemCodeRepository
	calls int
	cents int64
	ref   string
}

func (r *externalRewardRepoStub) IssueExternalReward(_ context.Context, ref string, cents int64) (*ExternalReward, error) {
	r.calls++
	r.ref = ref
	r.cents = cents
	return &ExternalReward{ExternalRef: ref, ID: 1, Code: "TEST-FIXTURE", Type: RedeemTypeBalance, Value: float64(cents) / 100, Status: StatusUnused}, nil
}
func (r *externalRewardRepoStub) GetExternalReward(_ context.Context, ref string) (*ExternalReward, error) {
	r.ref = ref
	return nil, ErrRedeemCodeNotFound
}

func TestExternalRewardService(t *testing.T) {
	repo := &externalRewardRepoStub{}
	s := &RedeemService{redeemRepo: repo}
	out, err := s.IssueExternalReward(context.Background(), "instance:qualification", "1.00")
	require.NoError(t, err)
	require.Equal(t, int64(100), repo.cents)
	require.Equal(t, "instance:qualification", out.ExternalRef)
	_, err = s.IssueExternalReward(context.Background(), "instance:qualification", "1a2")
	require.Error(t, err)
	require.Equal(t, 1, repo.calls)
	_, err = s.GetExternalReward(context.Background(), "instance:qualification")
	require.ErrorIs(t, err, ErrRedeemCodeNotFound)
	_, err = (&RedeemService{}).IssueExternalReward(context.Background(), "x", "1")
	require.Error(t, err)
}

type externalRewardExpirerStub struct {
	RedeemCodeRepository
	calls int
	ref   string
	err   error
}

func (r *externalRewardExpirerStub) ExpireExternalReward(_ context.Context, ref string) (*ExternalReward, error) {
	r.calls++
	r.ref = ref
	if r.err != nil {
		return nil, r.err
	}
	return &ExternalReward{ExternalRef: ref, Status: StatusExpired}, nil
}
func TestExternalRewardServiceExpiration(t *testing.T) {
	repo := &externalRewardExpirerStub{}
	s := &RedeemService{redeemRepo: repo}
	out, err := s.ExpireExternalReward(context.Background(), "instance:qualification")
	require.NoError(t, err)
	require.Equal(t, StatusExpired, out.Status)
	require.Equal(t, "instance:qualification", repo.ref)
	_, err = s.ExpireExternalReward(context.Background(), "../x")
	require.Error(t, err)
	require.Equal(t, 1, repo.calls)
	for _, expected := range []error{ErrRedeemCodeUsed, ErrRedeemCodeNotFound} {
		repo.err = expected
		_, err = s.ExpireExternalReward(context.Background(), "instance:qualification")
		require.ErrorIs(t, err, expected)
	}
	// Issuance-only implementations do not implicitly gain expiration support.
	_, err = (&RedeemService{redeemRepo: &externalRewardRepoStub{}}).ExpireExternalReward(context.Background(), "valid:ref")
	require.Error(t, err)
	_, err = (&RedeemService{}).ExpireExternalReward(context.Background(), "valid:ref")
	require.Error(t, err)
}
