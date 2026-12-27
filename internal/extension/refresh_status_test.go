package extension

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

// The accounts page says what the adaptive checks do: here, that the other computer's memory cannot be read, never
// that it is normal. With the fixed policy there is no such section.
func TestAccountsPageShowsAdaptiveChecks(t *testing.T) {
	g := startGeminiHub(t)
	g.pair(t)
	page := func() string {
		b, _ := json.Marshal(render(t, g.h, pageState{}))
		return string(b)
	}
	if got := page(); strings.Contains(got, "后台检查") {
		t.Fatalf("a section with the fixed policy: %s", got)
	}
	g.club.SetRefreshPolicy(core.RefreshPolicy{Adaptive: true, Min: 5 * time.Minute, Max: 2 * time.Hour, Concurrency: 3})
	got := page()
	for _, want := range []string{"mac-7f3a", "读不到那台电脑的内存压力，按固定间隔、一次一个", "内存压力：未知", "每 30 分钟", "最大并发设为 3，压力允许 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if strings.Contains(got, "内存压力：正常") {
		t.Errorf("an unreadable computer is shown as normal: %s", got)
	}
}

func TestRefreshSectionWords(t *testing.T) {
	st := protocol.BrowserRefresh{Status: &protocol.BrowserRefreshStatus{Computers: []protocol.BrowserComputer{{ID: core.ThisComputer,
		Pressure: "critical", Readable: true, Reason: "macOS memory pressure level 4", Interval: "20m", Paused: true, MaxConcurrency: 2, Backends: 1,
		Accounts: []protocol.AccountRefresh{{AccountID: "a", State: "queued", WaitingFor: "memory"}, {AccountID: "b", State: "queued", WaitingFor: "approval"}, {AccountID: "c", State: "running"}}}}}}
	for l, words := range map[lang][]string{
		"zh": {"很紧张", "已暂停", "等内存松下来", "先不碰", "正在查", "还没同步过"},
		"en": {"critical", "paused until memory is back", "waiting for memory", "left alone", "checking now", "never"},
	} {
		sec, ok := refreshSection(l, clock{}, st, []protocol.Account{{AccountID: "a", DisplayName: "A"}})
		b, _ := json.Marshal(sec)
		for _, w := range words {
			if !ok || !strings.Contains(string(b), w) {
				t.Errorf("%s: no %q in %s", l, w, b)
			}
		}
	}
}
