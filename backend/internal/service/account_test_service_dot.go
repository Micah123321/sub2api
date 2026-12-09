package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

func (s *AccountTestService) testOpenAIDotConnection(c *gin.Context, account *Account, model, prompt, mode string) error {
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	if mode == AccountTestModeCompact || isOpenAIImageModel(model) {
		return s.sendErrorAndEnd(c, "Dot supports text and client tools; compact and image generation are unavailable")
	}
	if s.httpUpstream == nil {
		return s.sendErrorAndEnd(c, "Dot HTTP upstream is unavailable")
	}
	token := account.GetCredential("access_token")
	if token == "" {
		return s.sendErrorAndEnd(c, "Dot requires a ChatGPT OAuth access token")
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = "Reply with OK."
	}
	proxy := ""
	if account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	body, _ := json.Marshal(map[string]any{"model": model, "input": prompt, "stream": true})
	client := dotRPCClient{upstream: s.httpUpstream, account: account, token: token, proxy: proxy}
	s.sendEvent(c, TestEvent{Type: "test_start", Model: model})
	resp, err := client.responses(c.Request.Context(), body, fmt.Sprintf("admin-test:%d", account.ID))
	if err != nil {
		return s.sendErrorAndEnd(c, err.Error())
	}
	defer resp.Body.Close()
	return s.processOpenAIStream(c, resp.Body)
}
