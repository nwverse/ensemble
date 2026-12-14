package provider

import (
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
)

// QuotaLimitedSource is the SourceNote of a reading QuotaLimitedReading makes.
const QuotaLimitedSource = "answer:quota_limited"

// quotaLimitedAnswerMax is the longest answer QuotaLimitedText considers, and quotaLimitedLead how far into it the
// refusal must start: a service's own refusal is a sentence or two that opens with it, and an answer that only
// discusses limits (a user asking about them) must not hold the account's sends back.
const (
	quotaLimitedAnswerMax = 300
	quotaLimitedLead      = 20
)

// quotaLimitedPatterns are how a chat service words its own refusal for an exhausted allowance in place of an answer
// (Gemini's "You've reached your limit…", its Chinese wording, Google's RESOURCE_EXHAUSTED and the agx bridge's
// quota error codes 1037/1087 when a bridge reports them as text).
var quotaLimitedPatterns = regexp.MustCompile(`(?i)` +
	`you(?:'|’)?ve (?:reached|hit) (?:your|the) (?:\w+ )?(?:usage |request |message |prompt )?limit` +
	`|(?:usage|rate|message|prompt) limit (?:reached|exceeded)` +
	`|\bRESOURCE_EXHAUSTED\b` +
	`|\bquota (?:exceeded|exhausted)\b` +
	`|已(?:经)?达到.{0,16}(?:使用|用量|对话|请求|消息)?(?:上限|限额|限制)` +
	`|(?:额度|配额|用量)已(?:经)?用(?:完|尽)` +
	`|(?:\bcode\s*[=:]\s*(?:1037|1087)\b)`)

// QuotaLimitedText says whether text, a service's answer or its error, is the service refusing for an exhausted
// allowance (agx's quota_limited). Only a short text is taken for one.
func QuotaLimitedText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || len([]rune(t)) > quotaLimitedAnswerMax {
		return false
	}
	loc := quotaLimitedPatterns.FindStringIndex(t)
	return loc != nil && len([]rune(t[:loc[0]])) <= quotaLimitedLead
}

// QuotaLimitedReading is the reading a send reports when its answer was the service's own quota refusal: the
// account is exhausted until resetsAt (Unix ms, 0 when the service did not say), so the club holds further sends
// back and shows why instead of sending into the same refusal again. It is a whole allowance with nothing left
// (Limit 1, Remaining 0): the club draws only readings with a limit.
func QuotaLimitedReading(resetsAt int64) QuotaReading {
	return QuotaReading{Kind: protocol.QuotaKindWindow, Limit: 1, Remaining: 0, Exhausted: true, ResetsAt: resetsAt,
		SourceNote: QuotaLimitedSource}
}

// quotaResetPatterns find when a refusal says the allowance comes back.
var (
	quotaResetAtClock = regexp.MustCompile(`(?i)(?:try again|resets?|available again)[^0-9]{0,24}(?:at\s+)?(\d{1,2}):(\d{2})\s*(AM|PM)?`)
	quotaResetIn      = regexp.MustCompile(`(?i)(?:try again|resets?|available again|come back)\s+(?:in|after)\s+(\d{1,3})\s*(hours?|hrs?|minutes?|mins?)`)
	quotaResetInZh    = regexp.MustCompile(`(\d{1,3})\s*(小时|分钟)\s*(?:后|以后)\s*(?:再试|重试|恢复|重置|可用)`)
)

// QuotaResetFromText is when a quota refusal says its allowance comes back (Unix ms), 0 when it does not say.
func QuotaResetFromText(text string, now time.Time) int64 {
	if m := quotaResetIn.FindStringSubmatch(text); m != nil {
		return now.Add(resetUnit(m[1], m[2])).UnixMilli()
	}
	if m := quotaResetInZh.FindStringSubmatch(text); m != nil {
		return now.Add(resetUnit(m[1], m[2])).UnixMilli()
	}
	if m := quotaResetAtClock.FindStringSubmatch(text); m != nil {
		h, min := atoi(m[1]), atoi(m[2])
		switch strings.ToUpper(m[3]) {
		case "PM":
			if h < 12 {
				h += 12
			}
		case "AM":
			if h == 12 {
				h = 0
			}
		}
		if h > 23 || min > 59 {
			return 0
		}
		at := time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, now.Location())
		if !at.After(now) {
			at = at.Add(24 * time.Hour)
		}
		return at.UnixMilli()
	}
	return 0
}

func resetUnit(n, unit string) time.Duration {
	d := time.Duration(atoi(n))
	switch u := strings.ToLower(unit); {
	case strings.HasPrefix(u, "h"), u == "小时":
		return d * time.Hour
	default:
		return d * time.Minute
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}
