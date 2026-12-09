package service

import (
 "log/slog"
 "net/http"
 "time"
)

// Only an error from the Dot inference path can establish its quota cooldown.
// Discovery may expose shared Codex counters even while Dot still accepts turns.
func (s *OpenAIGatewayService) handleOpenAIDotSchedulingError(account *Account, status int, headers http.Header, body []byte, model string) bool {
 if s == nil || !account.IsOpenAIDotEnabled() { return false }
 if status == http.StatusTooManyRequests {
  now := time.Now()
  until := now.Add(time.Minute)
  if reset := parseRetryAfterResetTime(headers, now); reset != nil && reset.After(now) {
   until = *reset
  } else if reset := parseOpenAIRateLimitResetTime(body); reset != nil && time.Unix(*reset,0).After(now) {
   until = time.Unix(*reset,0)
  }
  s.BlockAccountScheduling(account,until,"dot_quota_limited")
  return true
 }
 if shouldCooldownOpenAITransientUpstreamError(status,body) {
  decision := s.recordOpenAIAccountModelTransientFailure(account,model,time.Now())
  slog.Warn("dot_model_transient_state","account_id",account.ID,"model",model,"failure_streak",decision.FailureStreak,"cooldown_ms",decision.Cooldown.Milliseconds())
  return true
 }
 return false
}
