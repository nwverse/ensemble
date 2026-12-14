package provider

import (
	"strings"
	"testing"
	"time"
)

func TestQuotaLimitedText(t *testing.T) {
	for _, s := range []string{
		"You've reached your limit for 2.5 Pro until tomorrow.",
		"You’ve hit the daily usage limit.",
		"Usage limit reached. Try again later.",
		"RESOURCE_EXHAUSTED",
		"quota exceeded",
		"你已达到今日的使用上限，请稍后再试",
		"已经达到对话限额",
		"本周额度已用完",
		"error code=1037",
		"I'm sorry, but you've reached your limit.",
		"抱歉，你已达到对话上限。",
	} {
		if !QuotaLimitedText(s) {
			t.Errorf("%q not taken for a quota refusal", s)
		}
	}
	for _, s := range []string{
		"",
		"Here is how rate limiting works in your API gateway.",
		"限流是一种常见的保护手段。",
		"code=429 in the docs",
		// A long answer that only discusses limits is an answer.
		"You've reached your limit " + strings.Repeat("x", 700),
		// So is a short one that mentions a limit further in.
		"Gemini 的免费版每天有固定次数；当你看到提示时，说明已达到今日的使用上限。",
		"When a user asks about it: you've reached your usage limit means the plan's cap was hit.",
	} {
		if QuotaLimitedText(s) {
			t.Errorf("%q taken for a quota refusal", s)
		}
	}
}

func TestQuotaResetFromText(t *testing.T) {
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		in   string
		want time.Time
	}{
		{"Try again in 2 hours", now.Add(2 * time.Hour)},
		{"try again after 45 minutes", now.Add(45 * time.Minute)},
		{"请 3 小时后再试", now.Add(3 * time.Hour)},
		{"Resets at 5:30 PM", time.Date(2026, 12, 13, 17, 30, 0, 0, time.UTC)},
		{"Try again at 8:15", time.Date(2026, 12, 14, 8, 15, 0, 0, time.UTC)},
		{"Resets at 12:00 AM", time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)},
	} {
		if got := QuotaResetFromText(c.in, now); got != c.want.UnixMilli() {
			t.Errorf("%q = %v, want %v", c.in, time.UnixMilli(got).UTC(), c.want)
		}
	}
	for _, none := range []string{"Try again later", "You can send 100 prompts in 24 hours", "每 3 小时后台会同步一次"} {
		if got := QuotaResetFromText(none, now); got != 0 {
			t.Errorf("%q = %v", none, time.UnixMilli(got).UTC())
		}
	}
	if got := QuotaResetFromText("Try again later", now); got != 0 {
		t.Errorf("no time = %d", got)
	}
	if r := QuotaLimitedReading(0); !r.Exhausted || r.Limit <= 0 || r.Remaining != 0 {
		t.Errorf("reading %+v", r)
	}
}
