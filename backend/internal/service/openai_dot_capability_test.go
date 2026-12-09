package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIDotCapabilitiesOverrideLegacySettings(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{
		"openai_dot_enabled":                           true,
		"openai_passthrough":                           true,
		"openai_oauth_responses_websockets_v2_enabled": true,
		"openai_oauth_responses_websockets_v2_mode":    OpenAIWSIngressModePassthrough,
		"openai_compact_mode":                          OpenAICompactModeForceOn,
		"openai_compact_supported":                     true,
	}}
	require.True(t, account.IsOpenAIDotEnabled())
	require.False(t, account.IsOpenAIPassthroughEnabled())
	require.False(t, account.IsOpenAIResponsesWebSocketV2Enabled())
	require.Equal(t, OpenAIWSIngressModeOff, account.ResolveOpenAIResponsesWebSocketV2Mode(OpenAIWSIngressModeCtxPool))
	require.False(t, account.AllowsOpenAICompact())
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityResponses))
	require.True(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityChatCompletions))
	require.False(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityLive))
	require.False(t, account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch))
	require.False(t, account.SupportsOpenAIImageCapability(OpenAIImagesCapabilityNative))
	require.True(t, account.SupportsOpenAIImageCapability(""))

	// Disabling Dot restores the saved settings without mutating account extras.
	account.Extra["openai_dot_enabled"] = false
	require.True(t, account.IsOpenAIPassthroughEnabled())
	require.True(t, account.IsOpenAIResponsesWebSocketV2Enabled())
	require.Equal(t, OpenAIWSIngressModePassthrough, account.ResolveOpenAIResponsesWebSocketV2Mode(OpenAIWSIngressModeCtxPool))
	require.True(t, account.AllowsOpenAICompact())
	require.True(t, account.SupportsOpenAIImageCapability(OpenAIImagesCapabilityNative))
}
