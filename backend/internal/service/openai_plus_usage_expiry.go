package service

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var openAIPlusNameDate = regexp.MustCompile(`^(?:([0-9]{4})年([0-9]{1,2})月([0-9]{1,2})日|([0-9]{4})-([0-9]{1,2})-([0-9]{1,2}))$`)
var openAIPlusExpiryLocation = time.FixedZone("Asia/Shanghai", 8*60*60)

// A name date is a scheduling estimate, never evidence to disable an account.
// Keep elapsed dates while the account is still Plus so grace-period capacity
// is consumed before subscriptions with more time remaining.
func openAIPlusSchedulingExpiry(a *Account, now time.Time) (time.Time, bool) {
	if !isOpenAIPlusUsageAccount(a) {
		return time.Time{}, false
	}
	if raw := strings.TrimSpace(a.GetCredential("subscription_expires_at")); raw != "" {
		if expires, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return expires, true
		}
	}
	// Only legacy monthly Plus names encode a subscription start date.
	if openAIUsageAccountPlan(a) != "plus" {
		return time.Time{}, false
	}
	var date []string
	for _, token := range strings.Fields(a.Name) {
		if match := openAIPlusNameDate.FindStringSubmatch(token); match != nil {
			if date != nil {
				return time.Time{}, false
			}
			date = match[1:4]
			if date[0] == "" {
				date = match[4:7]
			}
		}
	}
	if date == nil {
		return time.Time{}, false
	}
	year, _ := strconv.Atoi(date[0])
	month, _ := strconv.Atoi(date[1])
	day, _ := strconv.Atoi(date[2])
	start := time.Date(year, time.Month(month), day, 0, 0, 0, 0, openAIPlusExpiryLocation)
	if year < 2000 || start.Year() != year || int(start.Month()) != month || start.Day() != day || start.After(now) {
		return time.Time{}, false
	}
	next := time.Date(year, time.Month(month)+1, 1, 0, 0, 0, 0, openAIPlusExpiryLocation)
	lastDay := next.AddDate(0, 1, -1).Day()
	if day > lastDay {
		day = lastDay
	}
	expires := time.Date(next.Year(), next.Month(), day, 0, 0, 0, 0, openAIPlusExpiryLocation)
	return expires, true
}
