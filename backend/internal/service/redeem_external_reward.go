package service

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const ExternalRewardMaxCents int64 = 100000000 // USD 1,000,000; fixed cents avoid float comparisons.
var externalRewardRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$`)
var externalRewardAmountPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$`)
var ErrExternalRewardConflict = infraerrors.Conflict("EXTERNAL_REWARD_CONFLICT", "external_ref already has a different amount")
var ErrExternalRewardNotExpirable = infraerrors.Conflict("EXTERNAL_REWARD_CONFLICT", "external reward is not unused or expired")

// ExternalReward is deliberately limited to the issuance and redemption contract.
type ExternalReward struct {
	ExternalRef string     `json:"external_ref"`
	ID          int64      `json:"id"`
	Code        string     `json:"code"`
	Type        string     `json:"type"`
	Value       float64    `json:"value"`
	Status      string     `json:"status"`
	ExpiresAt   *time.Time `json:"expires_at"`
	UsedAt      *time.Time `json:"used_at"`
	AmountCents int64      `json:"-"`
}

// An optional repository capability preserves existing redeem consumers and mocks.
type ExternalRewardRepository interface {
	IssueExternalReward(context.Context, string, int64) (*ExternalReward, error)
	GetExternalReward(context.Context, string) (*ExternalReward, error)
}

// Expiration is independent of issuance so existing repository mocks remain compatible.
type ExternalRewardExpirer interface {
	ExpireExternalReward(context.Context, string) (*ExternalReward, error)
}

func ValidateExternalRewardRef(ref string) error {
	if !externalRewardRefPattern.MatchString(ref) {
		return infraerrors.BadRequest("EXTERNAL_REF_INVALID", "external_ref must be 1-200 ASCII letters, digits, dots, underscores, colons or hyphens")
	}
	return nil
}

func ParseExternalRewardAmount(amount string) (int64, error) {
	invalid := infraerrors.BadRequest("AMOUNT_USD_INVALID", "amount_usd must be a positive decimal string with at most 2 decimal places and at most 1000000 USD")
	if !externalRewardAmountPattern.MatchString(amount) {
		return 0, invalid
	}
	parts := strings.SplitN(amount, ".", 2)
	whole, _ := strconv.ParseInt(parts[0], 10, 64)
	var fraction int64
	if len(parts) == 2 {
		fraction, _ = strconv.ParseInt((parts[1] + "0")[:2], 10, 64)
	}
	cents := whole*100 + fraction
	if cents <= 0 || cents > ExternalRewardMaxCents {
		return 0, invalid
	}
	return cents, nil
}

func (s *RedeemService) IssueExternalReward(ctx context.Context, ref, amount string) (*ExternalReward, error) {
	if err := ValidateExternalRewardRef(ref); err != nil {
		return nil, err
	}
	cents, err := ParseExternalRewardAmount(amount)
	if err != nil {
		return nil, err
	}
	repo, ok := s.redeemRepo.(ExternalRewardRepository)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("EXTERNAL_REWARDS_UNAVAILABLE", "external rewards repository not configured")
	}
	return repo.IssueExternalReward(ctx, ref, cents)
}

func (s *RedeemService) GetExternalReward(ctx context.Context, ref string) (*ExternalReward, error) {
	if err := ValidateExternalRewardRef(ref); err != nil {
		return nil, err
	}
	repo, ok := s.redeemRepo.(ExternalRewardRepository)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("EXTERNAL_REWARDS_UNAVAILABLE", "external rewards repository not configured")
	}
	return repo.GetExternalReward(ctx, ref)
}

func (s *RedeemService) ExpireExternalReward(ctx context.Context, ref string) (*ExternalReward, error) {
	if err := ValidateExternalRewardRef(ref); err != nil {
		return nil, err
	}
	repo, ok := s.redeemRepo.(ExternalRewardExpirer)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("EXTERNAL_REWARDS_UNAVAILABLE", "external rewards expiration not configured")
	}
	return repo.ExpireExternalReward(ctx, ref)
}
