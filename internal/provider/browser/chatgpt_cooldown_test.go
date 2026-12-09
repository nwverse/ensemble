package browser

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// cooldownFixture is one ChatGPT login (Work and chat entries) on a fake page whose conversation list and single
// conversation reads answer what the test sets.
type cooldownFixture struct {
	t          *testing.T
	fd         *fakeDriver
	now        time.Time
	work, chat *Adapter
	cred       string
	list       map[string]any // the list script's answer
	convErr    string         // a conversation read's error ("" reads fine)
}

func newCooldownFixture(t *testing.T) *cooldownFixture {
	f := &cooldownFixture{t: t, now: time.Date(2026, 12, 9, 0, 25, 0, 0, time.UTC), cred: EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"}),
		list: map[string]any{"items": chatgptConversations}}
	f.fd = &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if strings.Contains(req.Script, "__cgptThread(j).slice") {
			if f.convErr != "" {
				return hubOutput(t, map[string]any{"error": f.convErr}), nil
			}
			return hubOutput(t, map[string]any{"origin": "", "messages": []any{}}), nil
		}
		return hubOutput(t, f.list), nil
	}}
	ads := NewChatGPTGroup(f.fd)
	ads[0].SetClock(func() time.Time { return f.now })
	f.work, f.chat = ads[1], ads[2]
	return f
}

// reads is how many conversation reads went out.
func (f *cooldownFixture) reads() int {
	n := 0
	for _, r := range f.fd.gotReqs {
		if strings.Contains(r.Script, "__cgptThread(j).slice") {
			n++
		}
	}
	return n
}

func (f *cooldownFixture) read(priority bool) error {
	_, err := f.chat.ListMessages(context.Background(), f.cred, provider.SessionRef{ExternalID: "c-chat-1"}, provider.ListOptions{Priority: priority})
	return err
}

func (f *cooldownFixture) lastLookups() string {
	for i := len(f.fd.gotReqs) - 1; i >= 0; i-- {
		s := f.fd.gotReqs[i].Script
		if j := strings.Index(s, `"lookups":`); j >= 0 {
			return s[j+len(`"lookups":`) : j+len(`"lookups":`)+1]
		}
	}
	return ""
}

func causeOf(err error) string {
	var pe *provider.Error
	if errors.As(err, &pe) {
		return pe.Cause
	}
	return ""
}

// 0.7.50: the conversation list answering 429 cooled every session's read of the login (and emptied its read budget),
// so a session just sent to went unread for minutes. The list keeps its own backoff; the sessions' reads go on.
func TestChatGPTListThrottleDoesNotCoolTheSessionsReads(t *testing.T) {
	f := newCooldownFixture(t)
	f.list = map[string]any{"items": []any{}, "listError": "http 429"}
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err == nil || !isReadLimitErr(err) {
		t.Fatalf("first list throttled: %v", err)
	}
	if err := f.read(false); err != nil || f.reads() != 1 {
		t.Fatalf("read after a list 429: %v (%d reads)", err, f.reads())
	}
	if left, strikes := f.chat.lists.coolLeft(chatgptCredKey(f.cred), f.now); left != 0 || strikes != 0 {
		t.Fatalf("list 429 cooled the reads: %v, %d strikes", left, strikes)
	}
}

// A sidebar lookup throttled holds only the lookups back (10 minutes, doubling): the sessions' reads go on and its
// throttle never doubles their cooldown.
func TestChatGPTLookupThrottleHoldsOnlyTheLookups(t *testing.T) {
	f := newCooldownFixture(t)
	f.list = map[string]any{"items": chatgptConversations, "lookupLimited": true, "tried": 1}
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err != nil {
		t.Fatal(err)
	}
	if err := f.read(false); err != nil {
		t.Fatalf("read after a lookup 429: %v", err)
	}
	f.list = map[string]any{"items": chatgptConversations}
	f.now = f.now.Add(chatgptLookupBackoff / 2)
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err != nil || f.lastLookups() != "0" {
		t.Fatalf("lookups within their backoff: %q, %v", f.lastLookups(), err)
	}
	f.now = f.now.Add(chatgptLookupBackoff)
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err != nil || f.lastLookups() == "0" {
		t.Fatalf("lookups after their backoff: %q, %v", f.lastLookups(), err)
	}
}

// Lookups only take what leaves chatgptLookupReserve reads in the budget, and wait chatgptLookupGrace after a read
// cooldown ends: the sessions' reads always go first.
func TestChatGPTLookupsNeverTakeTheSessionsReads(t *testing.T) {
	f := newCooldownFixture(t)
	for range chatgptReadBurst - chatgptLookupReserve {
		if err := f.read(false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err != nil || f.lastLookups() != "0" {
		t.Fatalf("lookups from the reserve: %q, %v", f.lastLookups(), err)
	}
	for range chatgptLookupReserve {
		if err := f.read(false); err != nil {
			t.Fatalf("reserve taken by lookups: %v", err)
		}
	}
	// A conversation read throttled: after its cooldown the reads go at once, the lookups only after the grace.
	f.now = f.now.Add(time.Hour)
	f.convErr = "http 429"
	_ = f.read(false)
	f.convErr = ""
	f.now = f.now.Add(chatgptReadCooldown + time.Second)
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err != nil || f.lastLookups() != "0" {
		t.Fatalf("lookups right after a cooldown: %q, %v", f.lastLookups(), err)
	}
	if err := f.read(false); err != nil {
		t.Fatalf("read right after a cooldown: %v", err)
	}
	f.now = f.now.Add(chatgptLookupGrace + chatgptListEvery)
	if _, err := f.chat.ListSessions(context.Background(), f.cred); err != nil || f.lastLookups() == "0" {
		t.Fatalf("lookups after the grace: %q, %v", f.lastLookups(), err)
	}
}

// A priority read (a session the owner waits on) tries through a cooldown once per chatgptPriorityEvery and goes past
// a spent budget; a background read waits, its cause saying how the cooldown stands.
func TestChatGPTPriorityReadsGoThroughCooldownAndPacing(t *testing.T) {
	f := newCooldownFixture(t)
	f.convErr = "http 429"
	_ = f.read(false)
	f.convErr = ""
	asked := f.reads()
	err := f.read(false)
	if c := causeOf(err); !isReadLimitErr(err) || !strings.HasPrefix(c, "cooling strikes=1 left=") || f.reads() != asked {
		t.Fatalf("background read while cooling: %v (%q)", err, c)
	}
	if err := f.read(true); err != nil || f.reads() != asked+1 {
		t.Fatalf("priority read while cooling: %v", err)
	}
	f.now = f.now.Add(chatgptPriorityEvery / 2)
	if err := f.read(true); !isReadLimitErr(err) || f.reads() != asked+1 {
		t.Fatalf("second priority read within %v: %v", chatgptPriorityEvery, err)
	}
	f.now = f.now.Add(chatgptPriorityEvery)
	if err := f.read(true); err != nil || f.reads() != asked+2 {
		t.Fatalf("priority read a while later: %v", err)
	}
	// After the cooldown, with the budget spent: background reads are paced, priority reads go.
	f.now = f.now.Add(time.Hour)
	for range chatgptReadBurst {
		_ = f.read(false)
	}
	if err := f.read(false); causeOf(err) != "paced" {
		t.Fatalf("background read past the budget: %v", err)
	}
	if err := f.read(true); err != nil {
		t.Fatalf("priority read past the budget: %v", err)
	}
}

func isReadLimitErr(err error) bool {
	var pe *provider.Error
	return errors.As(err, &pe) && pe.ReadLimit
}
