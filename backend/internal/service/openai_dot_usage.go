package service

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/tidwall/gjson"
)

type OpenAIDotUsageInfo struct {
	Source     string           `json:"source"`
	QuotaScope string           `json:"quota_scope"`
	FetchedAt  string           `json:"fetched_at"`
	Limits     []OpenAIDotLimit `json:"limits"`
	Error      string           `json:"error,omitempty"`
}
type OpenAIDotLimit struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	Primary                *UsageProgress `json:"primary,omitempty"`
	Secondary              *UsageProgress `json:"secondary,omitempty"`
	PrimaryWindowMinutes   int64          `json:"primary_window_minutes,omitempty"`
	SecondaryWindowMinutes int64          `json:"secondary_window_minutes,omitempty"`
}
type dotUsageCacheEntry struct {
	Info *OpenAIDotUsageInfo
	At   time.Time
}

func parseDotUsage(raw []byte, now time.Time) (*OpenAIDotUsageInfo, error) {
	if !gjson.ValidBytes(raw) {
		return nil, fmt.Errorf("Dot quota returned invalid JSON")
	}
	root := gjson.ParseBytes(raw)
	if root.Get("code").Exists() && root.Get("code").String() != "0" && root.Get("code").String() != "OK" {
		return nil, fmt.Errorf("Dot quota RPC failed (code %s)", root.Get("code").String())
	}
	if root.Get("error").Exists() && root.Get("error").Type != gjson.Null {
		return nil, fmt.Errorf("Dot quota RPC failed (code %s)", root.Get("error.code").String())
	}
	if root.Get("result").Exists() {
		root = root.Get("result")
	}
	info := &OpenAIDotUsageInfo{Source: "dot", QuotaScope: "unknown", FetchedAt: now.UTC().Format(time.RFC3339), Limits: []OpenAIDotLimit{}}
	limits := root.Get("rateLimitsByLimitId.values").Map()
	if limits == nil {
		limits = map[string]gjson.Result{}
	}
	if primary := root.Get("rateLimits"); primary.IsObject() && (primary.Get("limitId").String() != "" || len(limits) == 0) {
		id := primary.Get("limitId").String()
		if id == "" {
			id = "default"
		}
		if _, exists := limits[id]; !exists {
			limits[id] = primary
		}
	}
	ids := make([]string, 0, len(limits))
	for id := range limits {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rawLimit := limits[id]
		if !rawLimit.IsObject() {
			continue
		}
		entry := OpenAIDotLimit{ID: id, Name: rawLimit.Get("limitName").String(), Primary: parseDotUsageWindow(rawLimit.Get("primary"), now), Secondary: parseDotUsageWindow(rawLimit.Get("secondary"), now), PrimaryWindowMinutes: rawLimit.Get("primary.windowDurationMins").Int(), SecondaryWindowMinutes: rawLimit.Get("secondary.windowDurationMins").Int()}
		if entry.Name == "" {
			entry.Name = id
		}
		info.Limits = append(info.Limits, entry)
	}
	// Distinct IDs do not prove an independent billing pool. Only the canonical
	// Codex bucket is identified; other upstream buckets retain unknown scope.
	if len(info.Limits) == 1 && info.Limits[0].ID == "codex" {
		info.QuotaScope = "shared"
	}
	return info, nil
}
func parseDotUsageWindow(raw gjson.Result, now time.Time) *UsageProgress {
	if !raw.IsObject() || !raw.Get("usedPercent").Exists() {
		return nil
	}
	used, err := strconv.ParseFloat(raw.Get("usedPercent").String(), 64)
	if err != nil || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
		return nil
	}
	window := &UsageProgress{Utilization: used}
	if reset := raw.Get("resetsAt").Int(); reset > 0 {
		t := time.Unix(reset, 0)
		window.ResetsAt = &t
		window.RemainingSeconds = max(0, int(t.Sub(now).Seconds()))
	}
	return window
}
func (s *OpenAIQuotaService) queryDotUsage(ctx context.Context, accountID int64) (*OpenAIDotUsageInfo, error) {
	token, accountIDHeader, proxy, fedRAMP, err := s.prepareUpstreamCall(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("Dot account authentication is unavailable")
	}
	client, err := s.privacyClientFactory(proxy)
	if err != nil {
		return nil, fmt.Errorf("Dot quota client is unavailable")
	}
	callCtx, cancel := context.WithTimeout(ctx, openaiQuotaUpstreamTimeout)
	defer cancel()
	headers := map[string]string{"Authorization": "Bearer " + token, "ChatGPT-Account-Id": accountIDHeader, "Content-Type": "application/json", "Accept": "application/json", "X-OpenAI-Product-Sku": "codex", "originator": "Codex Desktop", "User-Agent": "Codex Desktop/26.1201.41126 (Windows; x86_64)"}
	if fedRAMP {
		headers["X-OpenAI-Fedramp"] = "true"
	}
	resp, err := client.R().SetContext(callCtx).SetHeaders(headers).SetBody(map[string]any{"method": dotDiscoveryService + "ReadAccountRateLimits", "request": map[string]any{}}).Post(openAIDotURL)
	if err != nil {
		return nil, fmt.Errorf("Dot quota request failed")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Dot quota returned HTTP %d", resp.StatusCode)
	}
	return parseDotUsage([]byte(resp.String()), time.Now())
}
func (s *AccountUsageService) getOpenAIDotUsage(ctx context.Context, account *Account, force bool) *UsageInfo {
	now := time.Now()
	key := fmt.Sprintf("%d:%s", account.ID, account.GetChatGPTAccountID())
	wrap := func(info *OpenAIDotUsageInfo) *UsageInfo {
		return &UsageInfo{Source: "active", UpdatedAt: &now, Dot: info}
	}
	if s.cache != nil && !force {
		if value, ok := s.cache.dotCache.Load(key); ok {
			entry := value.(dotUsageCacheEntry)
			if now.Sub(entry.At) < time.Minute {
				return wrap(entry.Info)
			}
		}
	}
	fetch := func() (any, error) {
		var info *OpenAIDotUsageInfo
		var err error
		if s.openAIQuotaService == nil {
			err = fmt.Errorf("Dot quota service is unavailable")
		} else {
			info, err = s.openAIQuotaService.queryDotUsage(ctx, account.ID)
		}
		if err != nil {
			info = &OpenAIDotUsageInfo{Source: "dot", QuotaScope: "unknown", FetchedAt: now.UTC().Format(time.RFC3339), Limits: []OpenAIDotLimit{}, Error: err.Error()}
		}
		if s.cache != nil {
			s.cache.dotCache.Range(func(k, v any) bool {
				if now.Sub(v.(dotUsageCacheEntry).At) > 10*time.Minute {
					s.cache.dotCache.Delete(k)
				}
				return true
			})
			s.cache.dotCache.Store(key, dotUsageCacheEntry{Info: info, At: now})
		}
		return info, nil
	}
	var value any
	if s.cache == nil {
		value, _ = fetch()
	} else {
		value, _, _ = s.cache.dotFlight.Do(key, fetch)
	}
	return wrap(value.(*OpenAIDotUsageInfo))
}
