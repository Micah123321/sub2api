package service

import (
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGeminiGuardEmptyAndReplay(t *testing.T) {
	for _, payload := range []string{"", ": ping\n\n", "data: [DONE]\n\n", `data: {"candidates":[{"content":{"parts":[{"thought":true,"text":"thinking"}]}}]}` + "\n\n", `data: {"candidates":[{"finishReason":"STOP"}]}` + "\n\n", `data: {"candidates":[{"content":{"parts":[{}]},"finishReason":"MAX_TOKENS"}]}` + "\n\n"} {
		_, err := readGeminiContentPrefix(io.NopCloser(strings.NewReader(payload)), 0, time.Now())
		var fail *UpstreamFailoverError
		require.ErrorAs(t, err, &fail)
		require.Equal(t, 502, fail.StatusCode)
		require.True(t, fail.RequestScopedTransient)
	}
	for _, part := range []string{
		`{"text":"hello"}`, `{"functionCall":{"name":"lookup","args":{}}}`, `{"inlineData":{"data":"aGVsbG8="}}`,
	} {
		payload := ": ping\n\ndata: " + `{"response":{"candidates":[{"content":{"parts":[` + part + `]}}]}}` + "\n\ndata: [DONE]\n\n"
		body, err := readGeminiContentPrefix(io.NopCloser(strings.NewReader(payload)), 0, time.Now())
		require.NoError(t, err)
		replay, err := io.ReadAll(body)
		require.NoError(t, err)
		require.Equal(t, payload, string(replay))
	}
}

func TestGeminiGuardScopeCancellationAndBudget(t *testing.T) {
	service := &AntigravityGatewayService{}
	original := io.NopCloser(strings.NewReader(""))
	resp := &http.Response{Body: original}
	require.NoError(t, service.guardGeminiResponse(context.Background(), nil, resp, "claude-sonnet-4-5", 0))
	require.Equal(t, original, resp.Body)
	c, recorder := newAntigravityCompatContext("POST", "/v1/messages", nil)
	require.Error(t, service.guardGeminiResponse(context.Background(), c, resp, "gemini-4-neon", 0))
	require.False(t, c.Writer.Written())
	require.Empty(t, recorder.Body.String())
	require.Equal(t, 1, geminiEmptyContentError("", "", 0, 0, 400*1024, 0).SameAccountRetryMax)
	require.Zero(t, geminiEmptyContentError("MAX_TOKENS", "", 1, 100000, 0, 0).SameAccountRetryMax)
	require.Equal(t, NextAccountStop, geminiEmptyContentError("SAFETY", "", 1, 0, 0, 0).NextAccountAction)
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, service.guardGeminiResponse(ctx, nil, &http.Response{Body: reader}, "gemini-4-neon", 0), context.Canceled)
}
func TestGeminiGuardCommittedAndBufferLimit(t *testing.T) {
	svc := &AntigravityGatewayService{}
	c, _ := newAntigravityCompatContext("POST", "/v1/messages", nil)
	c.Writer.WriteHeaderNow()
	err := svc.guardGeminiResponse(context.Background(), c, &http.Response{Body: io.NopCloser(strings.NewReader(""))}, "gemini-4-neon", 0)
	require.Error(t, err)
	var fail *UpstreamFailoverError
	require.False(t, errors.As(err, &fail))
	_, err = readGeminiContentPrefixLimit(io.NopCloser(strings.NewReader(strings.Repeat("x", 65))), 0, time.Now(), 64)
	require.ErrorAs(t, err, &fail)
	reader, writer := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- svc.guardGeminiResponse(ctx, nil, &http.Response{Body: reader}, "gemini-4-neon", 0) }()
	_, err = writer.Write([]byte(": reading\n\n"))
	require.NoError(t, err)
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	_ = writer.Close()
}
