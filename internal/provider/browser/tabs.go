package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/ensemble/internal/provider"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A space's tab is not reloaded for every read, and it is closed now and then (#46) — or once it sits idle or exceeds
// the computer's warm resident tab budget so idle SPA renderers do not stay pinned in RAM across accounts.

// TabRecycle configures when a space's tab is closed and reopened:
//   - Runs: after Runs reads in the tab;
//   - Age: once the tab has been open for Age;
//   - Idle: once the tab has sat unused for Idle (reclaimed either proactively by IdleTabCloser or on the next read);
//   - CloseAfterRead: the zero-resident mode (an idle setting of 0s): a healthy read closes the tab as soon as it has
//     its answer, and a tab a send left open is reclaimed by the next IdleTabCloser pass;
//   - MaxResident: maximum warm open tabs kept concurrently on the same (machine, backend) across sync waves.
//
// Zero turns each individual limit off. Closing a tab is always task.finish({ keep: [] }): the task space's tabs go,
// the browser profile's cookies and localStorage (the owner's sign-in) stay. A tab whose page is still writing an
// answer (busy) or that the owner brought up on Live Screen (userOpen) is never closed by Idle or CloseAfterRead.
type TabRecycle struct {
	Runs           int
	Age            time.Duration
	Idle           time.Duration
	CloseAfterRead bool
	MaxResident    int
}

// DefaultTabIdle is how long a tab may sit unused before it is closed (#102: zero resident tabs between uses).
const DefaultTabIdle = 30 * time.Second

// LegacyTabIdle is the warm-reuse idle time before #102, still selectable.
const LegacyTabIdle = 90 * time.Second

// DefaultTabRecycle bounds long-lived renderer heap growth (60 reads or 15 minutes), reclaims idle SPA tabs after 30s
// of inactivity, and keeps at most 1 warm tab per browser host across multi-account sync waves.
var DefaultTabRecycle = TabRecycle{
	Runs:        60,
	Age:         15 * time.Minute,
	Idle:        DefaultTabIdle,
	MaxResident: 1,
}

// EnvTabIdle and EnvTabMaxResident override the tab policy for every browser provider (ops / tests); set, they win
// over the extension's browser_tab_idle setting.
const (
	EnvTabIdle        = "PERSONAL_AGENT_CLUB_TAB_IDLE"
	EnvTabMaxResident = "PERSONAL_AGENT_CLUB_TAB_MAX_RESIDENT"
)

// WithIdle is p with its idle limit set to d: 0 is the zero-resident mode (CloseAfterRead), a positive d closes a tab
// once it sat unused for d (30s by default, 90s for the legacy warm reuse). A negative d leaves p as it is.
func (p TabRecycle) WithIdle(d time.Duration) TabRecycle {
	switch {
	case d < 0:
	case d == 0:
		p.Idle, p.CloseAfterRead = 0, true
	default:
		p.Idle, p.CloseAfterRead = d, false
	}
	return p
}

// ParseTabIdle reads an idle setting: a Go duration ("0s", "30s", "90s", "2m"); "" is DefaultTabIdle.
func ParseTabIdle(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultTabIdle, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid tab idle %q: want a non-negative duration such as 0s, 30s or 90s", raw)
	}
	return d, nil
}

// TabIdleFromEnv is the idle time EnvTabIdle asks for; ok is false when it is unset or invalid.
func TabIdleFromEnv() (time.Duration, bool) {
	raw := strings.TrimSpace(os.Getenv(EnvTabIdle))
	if raw == "" {
		return 0, false
	}
	d, err := ParseTabIdle(raw)
	return d, err == nil
}

func tabRecycleFromEnv() TabRecycle {
	p := DefaultTabRecycle
	if d, ok := TabIdleFromEnv(); ok {
		p = p.WithIdle(d)
	}
	if raw := strings.TrimSpace(os.Getenv(EnvTabMaxResident)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			p.MaxResident = n
		}
	}
	return p
}

// closeIdleTabScript closes the task space's tabs without navigating or touching profile cookies / localStorage.
const closeIdleTabScript = `
if (typeof task === "undefined" || !task || typeof task.finish !== "function") return { tabClosed: false };
try {
  const ack = await task.finish({ keep: [] });
  if (ack === false || ack?.tabClosed === false || ack?.ok === false) return { tabClosed: false };
  return { tabClosed: true };
} catch (e) { return { tabClosed: false }; }
`

func openJS(gotoURL, stay string) string {
	u, _ := json.Marshal(gotoURL)
	if stay == "" {
		return fmt.Sprintf(`
await page.goto(%s);
await page.waitForLoadState("domcontentloaded").catch(() => {});
`, u)
	}
	s, _ := json.Marshal(stay)
	return fmt.Sprintf(`
const __stay = new RegExp(%s);
const __look = () => page.evaluate(() => ({ href: String(location.href), state: String(document.readyState) })).catch(() => null);
let __here = false;
if (!(typeof __pacReload !== "undefined" && __pacReload)) {
  let at = await __look();
  if (!at || at.state === "loading") {
    await page.waitForLoadState("domcontentloaded").catch(() => {});
    at = await __look();
  }
  __here = at ? at.state !== "loading" && __stay.test(at.href) :
    __stay.test(String(await Promise.resolve().then(() => page.url()).catch(() => "")));
}
if (!__here) {
  await page.goto(%s);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
}
`, s, u)
}

// reloadScript makes script load its page whatever it finds there (openJS).
func reloadScript(script string) string {
	return "const __pacReload = true;\n" + script
}

// recycleScript runs script and then, when it answered without an error or busy turn, closes the task space's tabs.
func recycleScript(script string) string {
	return `
const __v = await (async () => {
` + script + `
})();
if (__v && (__v.card || __v.pendingAction || __v.needsApproval || __v.signedOut || __v.signedIn === false || __v.live || __v.status === "waiting")) __v.busy = true;
if (__v && typeof __v === "object" && (!__v.error || __v.error === "http 429") && !__v.busy && !__v.tabUntouched && !__v.tabRecycled && !__v.tabCloseFailed) {
  if (typeof task === "undefined" || !task || typeof task.finish !== "function") {
    __v.tabCloseFailed = true;
  } else {
    try {
      const ack = await task.finish({ keep: [] });
      if (ack === false || ack?.tabClosed === false || ack?.ok === false) __v.tabCloseFailed = true;
      else __v.tabRecycled = true;
    } catch (e) { __v.tabCloseFailed = true; }
  }
}
return __v;
`
}

type tabs struct {
	mu     sync.Mutex
	policy TabRecycle
	now    func() time.Time
	use    map[string]*tabUse
}

type tabUse struct {
	// A queued cleanup is valid only until the next binding or lease. Pointer
	// identity also separates re-pairings when the slot and clock are unchanged.
	idleToken        *byte
	runs             int       // reads since the tab was opened
	since            time.Time // when the first of them ran
	lastUsed         time.Time // when the last run finished in the tab
	open             bool      // whether the tab is currently open in the task space
	reload           bool      // the next read loads its page again (the last answer in the tab failed)
	busy             bool      // the page is still writing an answer (e.g. Gemini) — never close under it
	closeUnconfirmed bool
	checkpoint       *provider.BrowserCheckpoint // until Core persists the outcome of this operation
	userOpen         bool                        // owner-opened Live Screen is never recycled automatically
	userOpenAt       time.Time                   // when the owner last opened it
	ownerWait        bool                        // the last answer showed an approval card or a live conversation
	cred             Credential                  // bound computer + account metadata for proactive idle close
	baseSlot         string                      // base task space slot name
	inflight         int                         // runs in the tab now
	closing          chan struct{}               // closed when the run that closes the tab ends; nil when none does
	sending          chan struct{}               // closed when the send running in the tab ends; nil when none runs
}

func newTabs(policy TabRecycle) *tabs {
	return &tabs{policy: policy, now: time.Now, use: map[string]*tabUse{}}
}

func (t *tabs) setPolicy(p TabRecycle) {
	t.mu.Lock()
	t.policy = p
	t.mu.Unlock()
}

func (t *tabs) bind(key string, cred Credential, baseSlot string) {
	t.mu.Lock()
	u := t.use[key]
	if u == nil {
		u = &tabUse{since: t.now()}
		t.use[key] = u
	}
	u.idleToken = nil
	u.cred = cred
	u.baseSlot = baseSlot
	t.mu.Unlock()
}

func (t *tabs) forget(key string) {
	t.mu.Lock()
	if u := t.use[key]; u != nil && u.inflight == 0 && u.closing == nil && u.sending == nil {
		delete(t.use, key)
	}
	t.mu.Unlock()
}

type tabLease struct {
	key     string
	read    bool
	reload  bool
	recycle bool
	// mainProbe is a read that may navigate the space's own tab (a browser without temporary pages): it holds the
	// tab like a recycling read, so no send starts in it meanwhile.
	mainProbe bool
	// safeToHeal is true when this read acquired exclusive ownership of an otherwise idle tab (inflight == 1,
	// not busy, not userOpen) with closing held so a degraded slot can be safely closed and rotated without
	// racing with concurrent reads or sends.
	safeToHeal bool
	wasOpen    bool
}

// beginMainProbe leases the space's tab for a read that navigates it and closes it afterwards, only when nothing is
// using it: no run in flight, no send, no answer still being written (busy) and not brought up for the owner
// (userOpen). ok is false otherwise, and the tab is left alone.
func (t *tabs) beginMainProbe(key string) (tabLease, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	u := t.use[key]
	if u == nil {
		u = &tabUse{since: now}
		t.use[key] = u
	}
	if u.inflight > 0 || u.closing != nil || u.sending != nil || u.busy || u.userOpen || u.checkpoint != nil {
		return tabLease{}, false
	}
	u.idleToken = nil
	u.inflight++
	u.runs++
	u.closing = make(chan struct{})
	return tabLease{key: key, read: true, mainProbe: true}, true
}

func (t *tabs) begin(ctx context.Context, key string, read bool) (tabLease, error) {
	return t.beginWithHeal(ctx, key, read, false)
}

func (t *tabs) beginWithHeal(ctx context.Context, key string, read, wantHeal bool) (tabLease, error) {
	for {
		t.mu.Lock()
		now := t.now()
		u := t.use[key]
		if u == nil {
			u = &tabUse{since: now}
			t.use[key] = u
		} else if !u.open && u.runs == 0 {
			u.since = now
		}
		ch := u.closing
		if ch == nil && !read {
			ch = u.sending
		}
		if ch != nil {
			t.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return tabLease{}, ctx.Err()
			}
		}
		if u.closeUnconfirmed && t.policy.CloseAfterRead {
			t.mu.Unlock()
			return tabLease{}, fmt.Errorf("waiting for close acknowledgement")
		}
		u.idleToken = nil
		u.inflight++
		l := tabLease{key: key, read: read}
		if !read {
			u.sending = make(chan struct{})
		}
		if read {
			u.runs++
			l.reload = u.reload && u.inflight == 1
			if wantHeal && u.inflight == 1 && !u.busy && !u.userOpen && u.checkpoint == nil {
				l.safeToHeal = true
				l.wasOpen = u.open
				u.closing = make(chan struct{})
			}
			if u.inflight == 1 && (t.dueLocked(u, now) || t.closeAfterReadLocked(u)) {
				l.recycle = true
				if u.closing == nil {
					u.closing = make(chan struct{})
				}
			}
		}
		t.mu.Unlock()
		return l, nil
	}
}

func (t *tabs) dueLocked(u *tabUse, now time.Time) bool {
	if u.busy || u.userOpen || u.checkpoint != nil {
		// Never recycle under an answer still being written, nor a tab the owner brought up on Live Screen (#102):
		// busy is read again from the page by each successful read.
		return false
	}
	if t.policy.Runs > 0 && u.runs >= t.policy.Runs {
		return true
	}
	if t.policy.Age > 0 && now.Sub(u.since) >= t.policy.Age {
		return true
	}
	if t.policy.Idle > 0 && u.open && !u.lastUsed.IsZero() && now.Sub(u.lastUsed) >= t.policy.Idle {
		return true
	}
	return false
}

// closeAfterReadLocked says whether a read starting now closes the tab once it has its answer (CloseAfterRead): never
// under an answer still being written (busy) nor a tab the owner brought up on Live Screen (userOpen). The read's own
// script checks busy again in the page before closing (recycleScript).
func (t *tabs) closeAfterReadLocked(u *tabUse) bool {
	return t.policy.CloseAfterRead && !u.busy && !u.userOpen && u.checkpoint == nil
}

// endUntouched ends a run that did not use the space's tab (it read in a temporary page, or did nothing): what is
// known about the tab (open, busy, userOpen, reload, when it was last used) stays as it was.
func (t *tabs) endUntouched(l tabLease) {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[l.key]
	if u == nil {
		return
	}
	u.inflight--
	if !l.read && u.sending != nil {
		close(u.sending)
		u.sending = nil
	}
	if (l.recycle || l.mainProbe || l.safeToHeal) && u.closing != nil {
		close(u.closing)
		u.closing = nil
	}
}

func (t *tabs) end(l tabLease, failed, recycled bool) {
	t.endWithState(l, failed, recycled, false, false)
}

func (t *tabs) endWithState(l tabLease, failed, recycled, busy, userOpened bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[l.key]
	if u == nil {
		return
	}
	now := t.now()
	u.inflight--
	u.lastUsed = now
	if !l.read && u.sending != nil {
		close(u.sending)
		u.sending = nil
	}
	if (l.recycle || l.mainProbe || l.safeToHeal) && u.closing != nil {
		close(u.closing)
		u.closing = nil
	}
	if recycled {
		u.runs, u.since, u.reload, u.open, u.busy, u.userOpen = 0, now, false, false, false, false
		return
	}
	u.open = true
	if busy || !failed {
		u.busy = busy
	}
	if userOpened {
		u.userOpen, u.userOpenAt = true, now
	}
	u.reload = failed && !u.closeUnconfirmed
}

type idleSlotSnapshot struct {
	token      *byte
	key        string
	cred       Credential
	baseSlot   string
	lastUsed   time.Time
	idleExpiry time.Time
	maxKeep    int
}

func (t *tabs) idleSnapshots(now time.Time) []idleSlotSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []idleSlotSnapshot
	for k, u := range t.use {
		if !u.open && u.inflight == 0 && u.closing == nil && u.sending == nil && !u.reload &&
			!u.lastUsed.IsZero() && now.Sub(u.lastUsed) > 30*time.Minute {
			delete(t.use, k)
			continue
		}
		if !u.open || u.inflight > 0 || u.closing != nil || u.sending != nil || u.reload || u.busy || u.userOpen || u.checkpoint != nil {
			continue
		}
		if u.cred.MachineID == "" || u.baseSlot == "" {
			continue
		}
		if u.idleToken == nil {
			u.idleToken = new(byte)
		}
		snap := idleSlotSnapshot{
			token:    u.idleToken,
			key:      k,
			cred:     u.cred,
			baseSlot: u.baseSlot,
			lastUsed: u.lastUsed,
			maxKeep:  t.policy.MaxResident,
		}
		if t.policy.Idle > 0 && !u.lastUsed.IsZero() {
			snap.idleExpiry = u.lastUsed.Add(t.policy.Idle)
		} else if t.policy.CloseAfterRead && !u.lastUsed.IsZero() {
			// Zero-resident: a tab left open (by a send, a busy answer that has since finished) is due at once.
			snap.idleExpiry = u.lastUsed
		}
		out = append(out, snap)
	}
	return out
}

func (t *tabs) holdCheckpoint(key string, token *provider.BrowserCheckpoint) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if u := t.use[key]; u != nil {
		if u.checkpoint != nil && u.checkpoint != token {
			// A later acknowledgement cannot settle an earlier ambiguous send.
			u.userOpen = true
		}
		u.checkpoint = token
	}
}
func (t *tabs) releaseCheckpoint(key string, token *provider.BrowserCheckpoint) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[key]
	if token == nil || u == nil || u.checkpoint != token || u.sending != nil {
		return false
	}
	u.checkpoint = nil
	return true
}

// userOpenHold is how long after the owner opened a tab a background check keeps away from it. The tab itself stays
// open for as long as before (userOpen); without an end here the account would never be checked again.
const userOpenHold = 30 * time.Minute

// setOwnerWait records whether the page a run left shows something that waits for the owner.
func (t *tabs) setOwnerWait(key string, waits bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if u := t.use[key]; u != nil {
		u.ownerWait = waits
	}
}

// hold says why a background check must not touch the tab: "sending", "open" (for the owner) or "approval"; "" when it
// may. A turn being written is no reason: only reading it says when it is done.
func (t *tabs) hold(key string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[key]
	switch {
	case u == nil:
		return ""
	case u.sending != nil:
		return "sending"
	case u.open && u.userOpen && !u.userOpenAt.IsZero() && t.now().Sub(u.userOpenAt) < userOpenHold:
		return "open"
	case u.open && u.ownerWait:
		return "approval"
	}
	return ""
}

func (t *tabs) closePending(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[key]
	return u != nil && u.closeUnconfirmed
}

func (t *tabs) markClosePending(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if u := t.use[key]; u != nil {
		u.closeUnconfirmed = true
		u.reload = false
	}
}

func (t *tabs) beginIdleClose(key string, expected *byte) (Credential, string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[key]
	if u == nil || (expected != nil && expected != u.idleToken) || !u.open || u.inflight > 0 || u.closing != nil || u.sending != nil || u.reload || u.busy || u.userOpen || u.checkpoint != nil {
		return Credential{}, "", false
	}
	if u.cred.MachineID == "" || u.baseSlot == "" {
		return Credential{}, "", false
	}
	u.idleToken = nil
	u.inflight = 1
	u.closing = make(chan struct{})
	return u.cred, u.baseSlot, true
}

func (t *tabs) endIdleClose(key string, closed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	u := t.use[key]
	if u == nil {
		return
	}
	u.inflight--
	if u.closing != nil {
		close(u.closing)
		u.closing = nil
	}
	if !closed && t.policy.CloseAfterRead {
		u.closeUnconfirmed = true
	}
	if closed {
		u.closeUnconfirmed = false
		now := t.now()
		u.open = false
		u.runs = 0
		u.since = now
		u.lastUsed = now
	}
}

func (t *tabs) currentPolicy() TabRecycle {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.policy
}
