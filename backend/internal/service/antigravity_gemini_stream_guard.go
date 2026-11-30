package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const geminiPreContentBufferLimit = defaultMaxLineSize

type geminiReplayBody struct {
	io.Reader
	io.Closer
}
type geminiActivityBody struct {
	io.ReadCloser
	activity chan<- struct{}
}

func (b *geminiActivityBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		select {
		case b.activity <- struct{}{}:
		default:
		}
	}
	return n, err
}

type geminiPreContentResult struct {
	body io.ReadCloser
	err  error
}

// Validate before any protocol adapter can emit headers or terminal-only events.
// Replay the exact prefix and buffered remainder once actual content arrives.
func (s *AntigravityGatewayService) guardGeminiResponse(ctx context.Context, c *gin.Context, resp *http.Response, model string, requestBytes int) error {
	if !isAntigravityGeminiModel(model) {
		return nil
	}
	wait := time.Duration(0)
	if s.settingService != nil && s.settingService.cfg != nil && s.settingService.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		wait = time.Duration(s.settingService.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	maxBytes := geminiPreContentBufferLimit
	if s.settingService != nil && s.settingService.cfg != nil && s.settingService.cfg.Gateway.MaxLineSize > 0 {
		maxBytes = s.settingService.cfg.Gateway.MaxLineSize
	}
	original := resp.Body
	started := time.Now()
	activity := make(chan struct{}, 1)
	result := make(chan geminiPreContentResult, 1)
	go func() {
		body, err := readGeminiContentPrefixLimit(&geminiActivityBody{ReadCloser: original, activity: activity}, requestBytes, started, maxBytes)
		result <- geminiPreContentResult{body: body, err: err}
	}()
	var timer *time.Timer
	var timerCh <-chan time.Time
	if wait > 0 {
		timer = time.NewTimer(wait)
		timerCh = timer.C
		defer timer.Stop()
	}
	var err error
waiting:
	for {
		select {
		case r := <-result:
			if ctx.Err() != nil {
				_ = original.Close()
				return ctx.Err()
			}
			if r.err == nil {
				resp.Body = r.body
				return nil
			}
			err = r.err
			break waiting
		case <-activity:
			if timer != nil {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(wait)
			}
		case <-ctx.Done():
			_ = original.Close()
			return ctx.Err()
		case <-timerCh:
			_ = original.Close()
			err = geminiEmptyContentError("", "", 0, 0, requestBytes, time.Since(started))
			break waiting
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A handler may already have sent a queue keepalive. Never retry a committed response.
	if c != nil && c.Writer.Written() {
		return errors.New("gemini upstream returned no content after response commit")
	}
	return err
}

func readGeminiContentPrefix(body io.ReadCloser, requestBytes int, started time.Time) (io.ReadCloser, error) {
	return readGeminiContentPrefixLimit(body, requestBytes, started, geminiPreContentBufferLimit)
}

func readGeminiContentPrefixLimit(body io.ReadCloser, requestBytes int, started time.Time, maxBytes int) (io.ReadCloser, error) {
	reader := bufio.NewReaderSize(body, 64*1024)
	var prefix bytes.Buffer
	lineStart := 0
	var finish, block string
	var lines int
	var promptTokens int64
	for {
		fragment, err := reader.ReadSlice('\n')
		if prefix.Len()+len(fragment) > maxBytes {
			return nil, geminiEmptyContentError(finish, block, lines, promptTokens, requestBytes, time.Since(started))
		}
		_, _ = prefix.Write(fragment)
		if err == bufio.ErrBufferFull {
			continue
		}
		text := strings.TrimSpace(string(prefix.Bytes()[lineStart:]))
		lineStart = prefix.Len()
		if strings.HasPrefix(text, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(text, "data:"))
			if payload != "[DONE]" && gjson.Valid(payload) {
				root := gjson.Parse(payload)
				if wrapped := root.Get("response"); wrapped.IsObject() {
					root = wrapped
				}
				lines++
				if value := root.Get("promptFeedback.blockReason").String(); value != "" {
					block = value
				}
				if value := root.Get("usageMetadata.promptTokenCount").Int(); value > 0 {
					promptTokens = value
				}
				meaningful := false
				for _, candidate := range root.Get("candidates").Array() {
					if value := candidate.Get("finishReason").String(); value != "" {
						finish = value
					}
					for _, part := range candidate.Get("content.parts").Array() {
						if (part.Get("text").String() != "" && !part.Get("thought").Bool()) || part.Get("functionCall.name").String() != "" || part.Get("inlineData.data").String() != "" || part.Get("fileData.fileUri").String() != "" {
							meaningful = true
						}
					}
				}
				if meaningful {
					return &geminiReplayBody{Reader: io.MultiReader(bytes.NewReader(prefix.Bytes()), reader), Closer: body}, nil
				}
			}
			if payload == "[DONE]" {
				return nil, geminiEmptyContentError(finish, block, lines, promptTokens, requestBytes, time.Since(started))
			}
		}
		if err != nil {
			return nil, geminiEmptyContentError(finish, block, lines, promptTokens, requestBytes, time.Since(started))
		}
	}
}

func geminiEmptyContentError(finish, block string, lines int, promptTokens int64, requestBytes int, elapsed time.Duration) *UpstreamFailoverError {
	err := &UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: []byte(`{"error":{"message":"Gemini upstream returned no content","type":"upstream_error"}}`), RetryableOnSameAccount: true, RequestScopedTransient: true}
	if block != "" || finish == "SAFETY" || finish == "RECITATION" || finish == "PROHIBITED_CONTENT" || finish == "BLOCKLIST" || finish == "SPII" {
		err.RetryableOnSameAccount = false
		err.NextAccountAction = NextAccountStop
	} else if finish == "" && lines <= 1 && (promptTokens >= 100000 || requestBytes >= 400*1024 || elapsed >= 15*time.Second) {
		err.SameAccountRetryMax = 1
	}
	return err
}
