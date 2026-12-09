//go:build unit

package repository

import (
 "encoding/json"
 "testing"
 "github.com/Wei-Shaw/sub2api/internal/service"
 "github.com/stretchr/testify/require"
)

func TestSchedulerMetadataPayloadKeepsDotEligibility(t *testing.T) {
 for _, enabled := range []bool{false,true} {
  account := service.Account{ID:5329,Platform:service.PlatformOpenAI,Type:service.AccountTypeOAuth,Extra:map[string]any{"openai_dot_enabled":enabled,"codex_7d_used_percent":100.0},Credentials:map[string]any{"plan_type":"plus","access_token":"fixture-secret"}}
  _, payload, err := marshalSchedulerCacheAccount(account)
  require.NoError(t,err)
  var restored service.Account
  require.NoError(t,json.Unmarshal(payload,&restored))
  require.Equal(t,enabled,restored.IsOpenAIDotEnabled())
  require.NotContains(t,string(payload),"fixture-secret")
  require.Equal(t,100.0,restored.Extra["codex_7d_used_percent"])
 }
}
