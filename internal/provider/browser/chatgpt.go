package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// chatgptSite drives ChatGPT's own conversations (chatgpt.com/c/<id>) in one of the composer's two modes, the
// header's 「聊天 / 工作」 (Chat / Work) switch: ChatGPT Work (SiteChatGPTWork) or plain chat (SiteChatGPTChat). It is
// the same signed-in ChatGPT as Dots (dots.go) and shares its tab (NewChatGPTGroup), so the three entries of one
// login never fight over a tab or reload each other's page. Reads go through the backend-api the page itself uses;
// sends and starts type into the page's composer.
//
// What the page answers (2026-12):
//   - /backend-api/conversations?offset&limit&order=updated&is_archived=false: {items: [{id, title, update_time,
//     conversation_origin, gizmo_id, …}], total}. It takes conversation_origin=<o> (only those) and
//     exclude_conversation_origin=<o>. A Work conversation has conversation_origin "tpp" (the page also treats
//     "flora" as Work); a plain chat has none. Dots are not conversations at all (their rooms, dots.go), so the
//     three entries never list one session twice. The list answers 429 to a read without the page's device id
//     (OAI-Device-Id, the oai-did cookie), and to reads too close together.
//   - /backend-api/conversation/<id>: {title, current_node, conversation_origin, default_model_slug, mapping: {<node>:
//     {parent, message: {id, author: {role}, content: {content_type, parts}, channel, recipient, status,
//     create_time, metadata: {model_slug, is_visually_hidden_from_conversation}}}}}. The thread is current_node and
//     its parents; Work threads hold tool calls, thoughts and commentary between the owner's message and the
//     answer, which is the assistant's text on channel "final".
//   - /backend-api/models (chat) and /backend-api/tpp/models/ (work): {models: [{slug, title, is_work_mode_model,
//     tags}], categories: [{human_category_short_name, default_model, …}]}: "6 Pro" is gpt-6-pro, "GPT-6.2 Sol"
//     is gpt-6.2-sol-wm.
//   - The model picker (button aria-haspopup=menu, aria-label 「选择 ChatGPT 模型」) carries the selected model's slug
//     as data-model-selection-label. In chat mode chatgpt.com/?model=<slug> selects a chat model (and the chat
//     mode); in Work mode the model is one of the picker's menuitemradio rows, by title.
//   - Since 2027-01 (told by an owner, its markup not read yet) chat mode's Pro is no model of its own: it is the 6th
//     stop of the effort slider in 6.3 Astra's picker, whose button then reads "6.3 Astra Pro". The home page may
//     stay in Codex mode (the header's 「当前模式」 button, chatgpt_codex.go), whose slider ends in Ultra, not Pro. The
//     first send with Pro opens a dialog (「Pro 的使用额度消耗速度更快」) and goes out only once 「知道了」 is clicked: that is
//     the owner's to click, never this entry's.
//   - Deep Research is not a model of the picker but a tool of the chat composer (its "+" menu, 深度研究 / Deep
//     research), shown as a pill in the composer once selected: chosen there, never by ?model=.
type chatgptSite struct {
	work bool
}

const (
	// chatgptListLimit is how many conversations one list reads.
	chatgptListLimit = 28
	// chatgptSendTimeout bounds a send's or a start's run: the page is loaded, the mode and model checked, the
	// message typed and then read back from the conversation.
	chatgptSendTimeout = 120 * time.Second
	// chatgptTitleRunes is the most runes of the first message a started conversation is titled with before ChatGPT
	// names it.
	chatgptTitleRunes = 40
)

// chatgptWorkOrigins are the conversation_origin values of a Work conversation, as the page tells them apart.
var chatgptWorkOrigins = map[string]bool{"tpp": true, "flora": true}

func (c chatgptSite) mode() string {
	if c.work {
		return "work"
	}
	return "chat"
}

func (c chatgptSite) provider() string {
	if c.work {
		return SiteChatGPTWork.Provider
	}
	return SiteChatGPTChat.Provider
}

func (c chatgptSite) label() string {
	if c.work {
		return "ChatGPT 工作"
	}
	return "ChatGPT 聊天"
}

// belongs says whether a conversation of origin is this entry's: Work's are tpp (or flora), chat's have none.
func (c chatgptSite) belongs(origin string) bool {
	origin = strings.TrimSpace(origin)
	if c.work {
		return chatgptWorkOrigins[origin]
	}
	return origin == ""
}

// chatgptConvIDRe is a ChatGPT conversation id (a UUID): never the page's own placeholder (/c/local-…) for a
// conversation the server has not named yet.
var chatgptConvIDRe = regexp.MustCompile(`^` + chatgptConvIDPattern + `$`)

const chatgptConvIDPattern = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

func chatgptConvURL(id string) string { return dotsOrigin + "/c/" + id }

func (c chatgptSite) verify(ctx context.Context, a *Adapter, credential string) (provider.RemoteAccount, error) {
	var r struct {
		Error     string `json:"error"`
		UserID    string `json:"userId"`
		AccountID string `json:"accountId"`
		Name      string `json:"name"`
		Email     string `json:"email"`
	}
	script := dotsScript(dotsOrigin+"/", nil, `
    const s = await __session();
    return { userId: s.user.id, accountId: (s.account && s.account.id) || "", name: s.user.name || "", email: s.user.email || "" };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemoteAccount{}, err
	}
	if err := dotsError(r.Error); err != nil {
		return provider.RemoteAccount{}, err
	}
	if r.UserID == "" {
		return provider.RemoteAccount{}, &provider.Error{Code: provider.CodeAuthFailed}
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = strings.TrimSpace(r.Email)
	}
	return provider.RemoteAccount{ExternalAccountID: chatgptExternalID(c.provider(), r.UserID, r.AccountID), Alias: name}, nil
}

// chatgptExternalID is an entry's account id: its provider, the ChatGPT user and the workspace, as Dots' is
// ("dots:<user>:<workspace>"), so the entries of one login are told apart by provider only.
func chatgptExternalID(providerName, userID, accountID string) string {
	id := providerName + ":" + userID
	if accountID != "" {
		id += ":" + accountID
	}
	return id
}

type chatgptConvItem struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Origin     string `json:"origin"`
	UpdateTime string `json:"update_time"`
	Temporary  bool   `json:"temporary"`
}

// ChatGPT throttles its conversation list (/backend-api/conversations) on its own, far below what the account may send:
// reads every few minutes from two entries kept it answering 429 for hours while /wham/usage showed the account
// allowed and a single conversation (/backend-api/conversation/<id>) still read fine. So an entry's sessions come from
// three sources, the throttled list the least often:
//   - the list itself, read at most every chatgptListEvery per entry, backed off after a 429 (chatgptListBackoff,
//     doubling to chatgptListBackoffMax); meanwhile the entry keeps the last list it read;
//   - the conversations the page's own sidebar links to (no request: the page has them), of which the ones not seen yet
//     are read one by one (at most chatgptLookups a sync, not throttled) to learn whose they are (their origin);
//   - the conversations Ensemble started (createSession), known at once.
//
// What is learned is kept per computer for all entries of the login (chatgptListGate.seen), each listing only its own.
const (
	chatgptListEvery      = 10 * time.Minute
	chatgptListBackoff    = 10 * time.Minute
	chatgptListBackoffMax = 60 * time.Minute
	// chatgptLookups is how many conversations not seen yet a sync reads to learn their origin, one every 1.5 s.
	chatgptLookups = 3
	// chatgptReadCooldown is how long the login's background reads ask nothing after one was throttled; each
	// throttle in a row doubles it, up to chatgptReadCooldownMax, and a read that goes through resets it.
	chatgptReadCooldown    = 2 * time.Minute
	chatgptReadCooldownMax = 30 * time.Minute
	// The login's background conversation reads (a session's messages, a sidebar conversation's origin), whichever
	// entry asks, are paced by a bucket of chatgptReadBurst reads refilled one every chatgptReadEvery: two entries
	// syncing many old conversations at once otherwise read them back to back and trip ChatGPT's throttle, which
	// then also refuses the owner's starts (their model list read).
	chatgptReadBurst = 4
	chatgptReadEvery = 15 * time.Second
	// chatgptLookupReserve is how many of the read budget the sidebar's lookups (who a conversation not seen yet
	// belongs to: background curiosity) always leave to the sessions' own reads; chatgptLookupGrace is how long after a
	// read cooldown they wait before asking again, so the reads that matter go first.
	chatgptLookupReserve = 2
	chatgptLookupGrace   = 2 * time.Minute
	// A lookup throttled waits chatgptLookupBackoff, doubling to chatgptLookupBackoffMax: on its own, without cooling
	// the sessions' reads.
	chatgptLookupBackoff    = 10 * time.Minute
	chatgptLookupBackoffMax = 60 * time.Minute
	// chatgptPriorityEvery is how often a priority read (a session the owner waits on: one just sent to, or synced on
	// demand) may still try while the login's background reads cool down.
	chatgptPriorityEvery = 20 * time.Second
	// chatgptSeenMax is how many conversations a computer's login keeps known, chatgptSessionsMax how many an entry
	// lists (the newest).
	chatgptSeenMax     = 200
	chatgptSessionsMax = 50
)

// chatgptListGate keeps, per entry and computer, the last list read and when the next may be, and per computer the
// conversations learned (any entry's).
type chatgptListGate struct {
	mu   sync.Mutex
	m    map[string]*chatgptListState
	seen map[string]map[string]chatgptConvItem
	// cool is when the login's reads may go again after one was throttled (chatgptReadCooldown): meanwhile its
	// background reads ask nothing, so the burst that tripped the throttle does not keep it tripped.
	cool map[string]time.Time
	// strikes is how many throttles in a row the login met (its cooldown doubles with each).
	strikes map[string]int
	// bucket is the login's background read budget (chatgptReadBurst, chatgptReadEvery).
	bucket map[string]*chatgptBucket
	// models is the last model list each entry read (listModels), per login and mode: a start resolves the model
	// asked for from it without reading the throttled model list again.
	models map[string][]provider.ModelOption
	// lookupUntil / lookupBackoff hold the sidebar lookups back after one was throttled, apart from the reads.
	lookupUntil   map[string]time.Time
	lookupBackoff map[string]time.Duration
	// priorityAt is when the login's last priority read went through a cooldown (chatgptPriorityEvery).
	priorityAt map[string]time.Time
	// log says what the throttles do (nil: slog.Default()).
	log *slog.Logger
}

type chatgptBucket struct {
	tokens float64
	at     time.Time
}

type chatgptListState struct {
	have    bool
	at      time.Time     // when the last list was read
	until   time.Time     // no list before this (a 429's backoff)
	backoff time.Duration // the last backoff, doubled at the next 429
}

func newChatGPTListGate() *chatgptListGate {
	return &chatgptListGate{m: map[string]*chatgptListState{}, seen: map[string]map[string]chatgptConvItem{}, cool: map[string]time.Time{},
		strikes: map[string]int{}, bucket: map[string]*chatgptBucket{}, models: map[string][]provider.ModelOption{},
		lookupUntil: map[string]time.Time{}, lookupBackoff: map[string]time.Duration{}, priorityAt: map[string]time.Time{}}
}

// credKey is the computer, browser and profile cred names: one login's conversations.
func chatgptCredKey(credential string) string {
	cred, _ := ParseCredential(credential)
	return cred.MachineID + "\x00" + cred.Backend + "\x00" + cred.ProfileID
}

// learn keeps items as known for the login at ck (the newer update of one id wins); the oldest go past chatgptSeenMax.
func (g *chatgptListGate) learn(ck string, items []chatgptConvItem) {
	g.mu.Lock()
	defer g.mu.Unlock()
	m := g.seen[ck]
	if m == nil {
		m = map[string]chatgptConvItem{}
		g.seen[ck] = m
	}
	batch := map[string]bool{}
	for _, it := range items {
		it.ID = strings.TrimSpace(it.ID)
		if it.ID == "" || batch[it.ID] {
			continue // a list naming one twice: its first row
		}
		batch[it.ID] = true
		if old, ok := m[it.ID]; ok {
			if parseTimeMs(it.UpdateTime) < parseTimeMs(old.UpdateTime) {
				continue // an older reading
			}
			if strings.TrimSpace(it.Title) == "" {
				it.Title = old.Title
			}
		}
		m[it.ID] = it
	}
	if len(m) > chatgptSeenMax {
		all := make([]chatgptConvItem, 0, len(m))
		for _, it := range m {
			all = append(all, it)
		}
		slices.SortFunc(all, func(x, y chatgptConvItem) int {
			return cmp.Compare(parseTimeMs(y.UpdateTime), parseTimeMs(x.UpdateTime))
		})
		for _, it := range all[chatgptSeenMax:] {
			delete(m, it.ID)
		}
	}
}

// cooling says the login's background reads wait (a read of it was throttled less than chatgptReadCooldown ago).
func (g *chatgptListGate) cooling(ck string, now time.Time) bool {
	left, _ := g.coolLeft(ck, now)
	return left > 0
}

// coolLeft is how long the login's read cooldown still runs (0 when none) and how many throttles in a row made it.
func (g *chatgptListGate) coolLeft(ck string, now time.Time) (time.Duration, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !now.Before(g.cool[ck]) {
		return 0, g.strikes[ck]
	}
	return g.cool[ck].Sub(now), g.strikes[ck]
}

// priorityPass says a priority read may try now despite the cooldown: one per chatgptPriorityEvery per login.
func (g *chatgptListGate) priorityPass(ck string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.priorityAt[ck].Add(chatgptPriorityEvery)) {
		return false
	}
	g.priorityAt[ck] = now
	return true
}

// lookupsAllowed says the sidebar's lookups may ask now: not while a lookup's own backoff runs, nor within
// chatgptLookupGrace of a read cooldown's end.
func (g *chatgptListGate) lookupsAllowed(ck string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !now.Before(g.lookupUntil[ck]) && !now.Before(g.cool[ck].Add(chatgptLookupGrace))
}

// lookupThrottled holds the login's lookups back (chatgptLookupBackoff, doubling): the sessions' reads go on.
func (g *chatgptListGate) lookupThrottled(ck string, now time.Time) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := min(max(2*g.lookupBackoff[ck], chatgptLookupBackoff), chatgptLookupBackoffMax)
	g.lookupBackoff[ck], g.lookupUntil[ck] = d, now.Add(d)
	return d
}

// takeSpare is take for what may wait: it grants only what leaves reserve reads in the budget.
func (g *chatgptListGate) takeSpare(ck string, now time.Time, n, reserve int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.refill(ck, now)
	got := max(0, min(n, int(b.tokens)-reserve))
	b.tokens -= float64(got)
	return got
}

func (g *chatgptListGate) logger() *slog.Logger {
	if g.log != nil {
		return g.log
	}
	return slog.Default()
}

// throttled starts the login's read cooldown, doubled for each throttle in a row (chatgptReadCooldownMax at most),
// and empties its read budget. Only a conversation's own read (/backend-api/conversation/<id>, a session's messages,
// a start's model list) cools the reads: the conversation list's throttle has its own backoff (chatgptListState) and a
// sidebar lookup's its own (lookupThrottled).
func (g *chatgptListGate) throttled(ck string, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.strikes[ck]++
	d := chatgptReadCooldown
	for i := 1; i < g.strikes[ck] && d < chatgptReadCooldownMax; i++ {
		d *= 2
	}
	g.cool[ck] = now.Add(min(d, chatgptReadCooldownMax))
	g.bucket[ck] = &chatgptBucket{tokens: 0, at: now}
}

// eased says a read of the login went through: the next throttle starts its cooldown afresh.
func (g *chatgptListGate) eased(ck string) {
	g.mu.Lock()
	delete(g.strikes, ck)
	g.mu.Unlock()
}

// take grants up to n of the login's background reads now (0 when its budget is spent).
func (g *chatgptListGate) take(ck string, now time.Time, n int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.refill(ck, now)
	got := max(0, min(n, int(b.tokens)))
	b.tokens -= float64(got)
	return got
}

// refill is the login's read budget as of now (made full the first time); g.mu is held.
func (g *chatgptListGate) refill(ck string, now time.Time) *chatgptBucket {
	b := g.bucket[ck]
	if b == nil {
		b = &chatgptBucket{tokens: chatgptReadBurst, at: now}
		g.bucket[ck] = b
	}
	if now.After(b.at) {
		b.tokens = min(float64(chatgptReadBurst), b.tokens+float64(now.Sub(b.at))/float64(chatgptReadEvery))
		b.at = now
	}
	return b
}

// refund gives back n reads granted but not made.
func (g *chatgptListGate) refund(ck string, n int) {
	if n <= 0 {
		return
	}
	g.mu.Lock()
	if b := g.bucket[ck]; b != nil {
		b.tokens = min(float64(chatgptReadBurst), b.tokens+float64(n))
	}
	g.mu.Unlock()
}

// keepModels remembers the models mode offers the login at ck.
func (g *chatgptListGate) keepModels(ck, mode string, models []provider.ModelOption) {
	g.mu.Lock()
	g.models[ck+"\x00"+mode] = slices.Clone(models)
	g.mu.Unlock()
}

// modelsOf is the models last read for the login at ck in mode (nil when none was read yet).
func (g *chatgptListGate) modelsOf(ck, mode string) []provider.ModelOption {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.models[ck+"\x00"+mode])
}

// known is the login's conversations at ck, newest first.
func (g *chatgptListGate) known(ck string) []chatgptConvItem {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]chatgptConvItem, 0, len(g.seen[ck]))
	for _, it := range g.seen[ck] {
		out = append(out, it)
	}
	slices.SortStableFunc(out, func(x, y chatgptConvItem) int {
		if c := cmp.Compare(parseTimeMs(y.UpdateTime), parseTimeMs(x.UpdateTime)); c != 0 {
			return c
		}
		return strings.Compare(x.ID, y.ID)
	})
	return out
}

// chatgptReadLimited is a list that could not be read for ChatGPT's list throttle: a read's limit, not the account's.
func chatgptReadLimited() error {
	return &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, Retryable: true, ReadLimit: true}
}

// chatgptReadDeferred is a read this adapter did not make (cause "cooling" after a throttle, "paced" past the read
// budget): no request went out, so no HTTP status, and like a throttle it is a read's limit, not the account's.
func chatgptReadDeferred(cause string) error {
	return &provider.Error{Code: provider.CodeRateLimited, Retryable: true, ReadLimit: true, Cause: cause}
}

// chatgptSidebarJS defines __cgptSidebar(): the conversations the page's own sidebar links to, as {id, title}.
const chatgptSidebarJS = `
const __cgptSidebar = () => {
  const out = [];
  const seen = new Set();
  for (const a of document.querySelectorAll('nav a[href], aside a[href]')) {
    const m = /^\/c\/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$/.exec(a.getAttribute("href") || "");
    if (!m || seen.has(m[1])) continue;
    seen.add(m[1]);
    out.push({ id: m[1], title: String(a.getAttribute("aria-label") || a.innerText || "").trim().split("\n")[0] });
    if (out.length >= 40) break;
  }
  return out;
};
// __cgptSidebarReady waits (at most 5 s) for a freshly loaded page to draw its sidebar's conversation links.
const __cgptSidebarReady = async () => {
  for (let i = 0; i < 20 && !document.querySelector('nav a[href^="/c/"], aside a[href^="/c/"]'); i++) await new Promise(r => setTimeout(r, 250));
};
`

func (c chatgptSite) listSessions(ctx context.Context, a *Adapter, credential string) ([]provider.RemoteSession, error) {
	ck := chatgptCredKey(credential)
	key := c.provider() + "\x00" + ck
	now := a.clock()
	a.lists.mu.Lock()
	st := a.lists.m[key]
	if st == nil {
		st = &chatgptListState{}
		a.lists.m[key] = st
	}
	next := st.until
	if st.have && st.at.Add(chatgptListEvery).After(next) {
		next = st.at.Add(chatgptListEvery)
	}
	doList := !now.Before(next)
	have := st.have
	a.lists.mu.Unlock()
	if a.lists.cooling(ck, now) {
		// A read of this login was just throttled: what is known, nothing asked.
		if out := c.sessionsOf(a.lists.known(ck)); len(out) > 0 || have {
			return out, nil
		}
		return nil, chatgptReadLimited()
	}
	lookups := 0
	if a.lists.lookupsAllowed(ck, now) {
		lookups = a.lists.takeSpare(ck, now, chatgptLookups, chatgptLookupReserve)
	}
	known := a.lists.known(ck)
	knownIDs := make([]string, 0, len(known))
	for _, it := range known {
		knownIDs = append(knownIDs, it.ID)
	}
	var r struct {
		Error     string            `json:"error"`
		ListError string            `json:"listError"`
		Items     []chatgptConvItem `json:"items"`
		Looked    []chatgptConvItem `json:"looked"`
		// LookupLimited says a sidebar conversation's read was throttled.
		LookupLimited bool `json:"lookupLimited"`
		// Tried is how many sidebar conversations were read (the rest of the granted reads are given back).
		Tried int `json:"tried"`
	}
	filter := "&exclude_conversation_origin=tpp"
	if c.work {
		filter = "&conversation_origin=tpp"
	}
	script := dotsScript(dotsOrigin+"/", map[string]any{"limit": chatgptListLimit, "filter": filter, "list": doList,
		"known": knownIDs, "lookups": lookups}, chatgptSidebarJS+`
    const s = await __session();
    const conv = i => ({ id: String(i.id || i.conversation_id || ""), title: String(i.title || ""), origin: String(i.conversation_origin || ""), update_time: String(i.update_time || ""), temporary: !!i.is_temporary_chat });
    let items = [], listError = "";
    if (ARGS.list) {
      try {
        const t = await __api(s, "/backend-api/conversations?offset=0&limit=" + ARGS.limit + "&order=updated&is_archived=false" + ARGS.filter);
        items = (t.items || []).map(conv);
      } catch (e) {
        listError = String((e && e.message) || e);
        if (listError === "auth" || listError === "human check") throw e;
      }
    }
    // The sidebar's conversations not known yet (nor just listed), read one by one: the page's own, not throttled.
    const have = new Set([...(ARGS.known || []), ...items.map(i => i.id)]);
    const looked = [];
    await __cgptSidebarReady();
    let lookupLimited = false, tried = 0;
    for (const b of __cgptSidebar()) {
      if (have.has(b.id) || tried >= ARGS.lookups) continue;
      if (tried) await new Promise(r => setTimeout(r, 1500));
      tried++;
      try {
        const j = await __api(s, "/backend-api/conversation/" + encodeURIComponent(b.id));
        const ut = typeof j.update_time === "number" ? new Date(j.update_time * 1000).toISOString() : String(j.update_time || "");
        looked.push({ ...conv({ ...j, id: b.id, update_time: ut }), title: String(j.title || b.title || "") });
      } catch (e) {
        const m = String((e && e.message) || e);
        if (m === "auth" || m === "human check") throw e;
        if (m === "http 429") { lookupLimited = true; break; }
      }
    }
    return { items, listError, looked, lookupLimited, tried };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		a.lists.refund(ck, lookups)
		return nil, err
	}
	a.lists.refund(ck, lookups-min(max(r.Tried, len(r.Looked)), lookups))
	if err := dotsReadError(r.Error); err != nil {
		return nil, err
	}
	a.lists.learn(ck, r.Looked)
	if len(r.Looked) > 0 && !r.LookupLimited {
		a.lists.eased(ck) // conversations read through: the reads' next throttle starts afresh
	}
	if r.LookupLimited {
		// A sidebar lookup throttled: the lookups wait on their own; the sessions' reads are not cooled for it.
		d := a.lists.lookupThrottled(ck, now)
		a.lists.logger().Warn("chatgpt read throttled", "provider", c.provider(), "read", "lookup_429", "backoff", d.String(), "looked", len(r.Looked))
	}
	if doList && r.ListError != "" {
		what := "list_failed"
		if r.ListError == "http 429" {
			what = "list_429"
		}
		a.lists.logger().Warn("chatgpt read throttled", "provider", c.provider(), "read", what, "error", r.ListError)
	}
	switch {
	case !doList:
	case r.ListError == "http 429":
		// The list's own backoff only (10 … 60 min): ChatGPT throttles this list on its own, far more than a single
		// conversation's read, which goes on meanwhile.
		a.lists.mu.Lock()
		st.backoff = min(max(2*st.backoff, chatgptListBackoff), chatgptListBackoffMax)
		st.until = now.Add(st.backoff)
		a.lists.mu.Unlock()
	case r.ListError != "":
		if !have && len(a.lists.known(ck)) == 0 {
			return nil, dotsReadError(r.ListError)
		}
	default:
		a.lists.learn(ck, r.Items)
		a.lists.mu.Lock()
		st.have, st.at, st.until, st.backoff = true, now, time.Time{}, 0
		a.lists.mu.Unlock()
	}
	out := c.sessionsOf(a.lists.known(ck))
	if len(out) == 0 && !have && doList && r.ListError == "http 429" {
		// Nothing known of this entry yet and its list throttled: a read's limit, not the account's.
		return nil, chatgptReadLimited()
	}
	return out, nil
}

// sessionsOf are the listed conversations that are this entry's: Work's as tasks, chat's with the newest as main.
func (c chatgptSite) sessionsOf(items []chatgptConvItem) []provider.RemoteSession {
	out := make([]provider.RemoteSession, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		id := strings.TrimSpace(it.ID)
		if id == "" || seen[id] || it.Temporary || !c.belongs(it.Origin) {
			continue
		}
		seen[id] = true
		if len(out) >= chatgptSessionsMax {
			break
		}
		kind := protocol.KindTask
		if !c.work {
			kind = protocol.KindSide
			if len(out) == 0 {
				kind = protocol.KindMain
			}
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = c.label()
		}
		out = append(out, provider.RemoteSession{
			ExternalID:     id,
			Title:          title,
			Kind:           kind,
			LastActivityMs: parseTimeMs(it.UpdateTime),
			CanSend:        true,
			Ref:            map[string]string{"url": chatgptConvURL(id), "mode": c.mode()},
		})
	}
	return out
}

// chatgptThreadJS defines, inside the page, __cgptThread(j): the conversation j's thread (current_node and its
// parents, oldest first) as the messages a person reads there: the owner's text and the assistant's answers (its text
// on channel "final", or on none), never tool calls, thoughts, commentary or hidden system turns, as {id, owner, text,
// at (ms), status, model}.
const chatgptThreadJS = `
const __cgptText = (m) => {
  const c = m.content || {};
  if (c.content_type !== "text" && c.content_type !== "multimodal_text") return "";
  return (c.parts || []).map(p => typeof p === "string" ? p : (p && typeof p.text === "string" ? p.text : "")).filter(Boolean).join("\n");
};
const __cgptThread = (j) => {
  const chain = [];
  const seen = new Set();
  let n = j && j.current_node;
  while (n && j.mapping && j.mapping[n] && !seen.has(n)) { seen.add(n); chain.push(j.mapping[n]); n = j.mapping[n].parent; }
  chain.reverse();
  const out = [];
  for (const x of chain) {
    const m = x && x.message;
    if (!m || !m.author || !m.id) continue;
    const md = m.metadata || {};
    if (md.is_visually_hidden_from_conversation) continue;
    const role = m.author.role;
    if (role === "assistant") {
      if (m.recipient && m.recipient !== "all") continue;
      if (m.channel && m.channel !== "final") continue;
    } else if (role !== "user") {
      continue;
    }
    const text = __cgptText(m);
    if (!text.trim()) continue;
    out.push({ id: String(m.id), owner: role === "user", text, at: Math.round((Number(m.create_time) || 0) * 1000), status: String(m.status || ""), model: String(md.model_slug || "") });
  }
  return out;
};
`

type chatgptMessage struct {
	ID        string `json:"id"`
	Owner     bool   `json:"owner"`
	Text      string `json:"text"`
	At        int64  `json:"at"`
	Truncated bool   `json:"truncated"`
	FullChars int    `json:"full_chars"`
}

func (c chatgptSite) listMessages(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, opts provider.ListOptions) (provider.RemotePage, error) {
	id := strings.TrimSpace(session.ExternalID)
	if id == "" || id == "main" {
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	limit := opts.Limit
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	ck := chatgptCredKey(credential)
	now := a.clock()
	if left, strikes := a.lists.coolLeft(ck, now); left > 0 {
		// The login's reads cool down after a throttle: a background read waits; a priority read (a session the owner
		// waits on) still tries, once per chatgptPriorityEvery.
		if !opts.Priority || !a.lists.priorityPass(ck, now) {
			return provider.RemotePage{}, chatgptReadDeferred(fmt.Sprintf("cooling strikes=%d left=%s", strikes, left.Round(time.Second)))
		}
	} else if a.lists.take(ck, now, 1) == 0 && !opts.Priority {
		// The login's read budget is spent for now (both entries' syncs share it): a background session waits its next
		// turn rather than add to a burst that trips ChatGPT's throttle. A priority read goes past it.
		return provider.RemotePage{}, chatgptReadDeferred("paced")
	}
	var r struct {
		Error    string           `json:"error"`
		Origin   string           `json:"origin"`
		Messages []chatgptMessage `json:"messages"`
	}
	script := dotsScript(dotsOrigin+"/", map[string]any{"id": id, "limit": limit}, fitJS+chatgptThreadJS+`
    const s = await __session();
    const j = await __api(s, "/backend-api/conversation/" + encodeURIComponent(ARGS.id));
    const all = __cgptThread(j).slice(-ARGS.limit);
    const { messages } = __fitBudget(all, 40000);
    return { origin: String(j.conversation_origin || ""), messages };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.RemotePage{}, err
	}
	if r.Error == "http 429" {
		a.lists.throttled(ck, a.clock())
		left, strikes := a.lists.coolLeft(ck, a.clock())
		a.lists.logger().Warn("chatgpt read throttled", "provider", c.provider(), "read", "conversation_429", "priority", opts.Priority,
			"strikes", strikes, "cooldown", left.Round(time.Second).String())
	} else if r.Error == "" {
		a.lists.eased(ck)
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.RemotePage{}, err
	}
	if !c.belongs(r.Origin) {
		// Another entry's conversation (a chat read as Work, or the other way round): not this entry's to read.
		return provider.RemotePage{}, &provider.Error{Code: provider.CodeNotFound}
	}
	return provider.RemotePage{Messages: chatgptMessages(r.Messages)}, nil
}

func chatgptMessages(in []chatgptMessage) []provider.RemoteMessage {
	out := make([]provider.RemoteMessage, 0, len(in))
	for _, m := range in {
		if m.ID == "" || strings.TrimSpace(m.Text) == "" {
			continue
		}
		role := protocol.RoleAssistant
		if m.Owner {
			role = protocol.RoleUser
		}
		out = append(out, provider.RemoteMessage{
			ExternalID:   m.ID,
			Role:         role,
			Blocks:       []protocol.Block{{Type: "text", Text: m.Text, Truncated: m.Truncated, FullChars: m.FullChars}},
			CreateTimeMs: m.At,
			Position:     m.At,
		})
	}
	return out
}

// chatgptVisJS defines, inside the page, __vis(e) (e is shown: laid out, not display:none, visibility:hidden or
// opacity 0, nor inside such) and __shownMenuRows(sel) (the rows sel of the menus shown, never the sidebar's hidden
// menus the page keeps mounted).
const chatgptVisJS = `
    const __vis = (e) => {
      if (!e || !(e.offsetWidth || e.offsetHeight || (e.getClientRects && e.getClientRects().length))) return false;
      if (typeof getComputedStyle === "function") {
        for (let p = e; p && p.nodeType === 1; p = p.parentElement) {
          const cs = getComputedStyle(p);
          if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.opacity === "0")) return false;
        }
      }
      return true;
    };
    const __shownMenuRows = (sel) => Array.from(document.querySelectorAll('[role="menu"]')).filter(__vis)
      .flatMap(m => Array.from(m.querySelectorAll(sel))).filter(__vis);
`

// chatgptPageJS defines, in the script (not the page), what a send and a start do on chatgpt.com:
//   - __cgptState(): the composer's mode ("work", "chat", or "" where the page shows no switch, as in a
//     conversation), and the slug the model picker names (data-model-selection-label), "" when it names none.
//   - __cgptLeaveCodex(back): switches a page in Codex mode to ChatGPT and opens back; "" when it is not in Codex
//     mode (any more), else "codex mode: …".
//   - __cgptSetMode(want): clicks the header's switch to want and waits for it; "" when it took, else why not.
//   - __cgptResolve(work, wanted): the slug and title of the model wanted ("6 Pro", "GPT-6.2 Sol", or a slug)
//     among the page's own models of that mode, matched by slug, title or category name; null when it has none.
//   - __cgptPick(slug, names): opens the picker and clicks the model's row (by data-testid or name, submenus too).
//   - __cgptPickPro(base): selects base in the picker and the Pro stop of its effort slider, and reads the button
//     back; "" when it reads "<base> Pro", else why not.
//   - __cgptUseTool(src, hint): selects a composer tool (Deep research) from the "+" menu, else by the address hint.
//   - __cgptPickerLabel(): the picker's slug, opening the picker to read it when its button does not say it.
//   - __cgptType(text): types text into the composer and sends it (the send button, else Enter).
//   - __cgptHeld(text): after a send, the answer when a dialog of the page holds the message back, else null.
const chatgptPageJS = `
const __cxSleep = ms => new Promise(r => setTimeout(r, ms));
/*@MODE@*/
const __cgptState = () => page.evaluate(() => {
  // The header's 「聊天 / 工作」 switch: a group of two controls (buttons, radios or tabs), whichever markup the page
  // uses this week, the selected one told by aria-pressed, aria-checked, aria-selected or data-state.
  const txt = e => String((e && (e.innerText || e.getAttribute("aria-label"))) || "").trim();
  const isChat = e => /^(聊天|Chat)$/i.test(txt(e)), isWork = e => /^(工作|Work)$/i.test(txt(e));
  const CTL = 'button, [role="radio"], [role="tab"], [role="option"]';
  const vis = e => !!(e && (e.offsetWidth || e.offsetHeight || e.getClientRects().length));
  let grp = null;
  for (const g of document.querySelectorAll('[role="group"], [role="radiogroup"], [role="tablist"], [role="toolbar"]')) {
    const cs = Array.from(g.querySelectorAll(CTL));
    if (cs.some(isChat) && cs.some(isWork)) { grp = g; break; }
  }
  if (!grp) {
    // A bare pair: the nearest parent (at most 4 levels up) of a visible Work control that also holds a Chat one.
    const w = Array.from(document.querySelectorAll(CTL)).filter(vis).find(isWork);
    for (let p = w && w.parentElement, i = 0; p && i < 4 && !grp; p = p.parentElement, i++) {
      if (Array.from(p.querySelectorAll(CTL)).some(isChat)) grp = p;
    }
  }
  const pick = f => grp ? Array.from(grp.querySelectorAll(CTL)).find(f) : null;
  const on = e => !!e && (["aria-pressed", "aria-checked", "aria-selected"].some(a => e.getAttribute(a) === "true") || /^(on|active|checked)$/.test(e.getAttribute("data-state") || ""));
  const chatB = pick(isChat), workB = pick(isWork);
  const mode = on(workB) ? "work" : (on(chatB) ? "chat" : "");
` + chatgptPickerJS + `
  const picker = __picker();
  const lab = picker && picker.querySelector("[data-model-selection-label]");
  return { mode, hasSwitch: !!(chatB && workB), label: lab ? String(lab.getAttribute("data-model-selection-label") || "") : "", picker: !!picker, href: String(location.href) };
}).catch(() => ({ mode: "", hasSwitch: false, label: "", picker: false, href: "" }));
// __cgptWaitSwitch(n) waits at most n half-seconds for the header's switch (or for the page to say a mode).
const __cgptWaitSwitch = async (n) => {
  let st = await __cgptState();
  for (let i = 0; i < n && !st.hasSwitch && !st.mode; i++) {
    await new Promise(r => setTimeout(r, 500));
    st = await __cgptState();
  }
  return st;
};
// In Codex mode the home page offers Codex's models only. Opening back again after the switch also shows whether the
// page stays out of Codex mode when it is loaded.
const __cgptLeaveCodex = async (back) => {
  if (!(await __cxModeState()).codex) return "";
  let why = "";
  for (let i = 0; i < 2; i++) {
    why = await __cxSwitchMode(false, 2);
    await __open(back);
    if (!(await __cxModeState()).codex) return "";
  }
  return "codex mode: " + (why || "came back");
};
// __cgptSetMode(want, reopen) switches the header's switch (div[role=group][aria-label=撰写器模式], 聊天 / 工作) to want:
// "" when it is (or now is) want, else why not ("no switch", "did not take"). The bare home page
// (https://chatgpt.com/) draws no switch at all (2026-12, its default -wm view), while the same page opened with a query
// (?model=auto, ?hints=research) draws it at once: so when reopen is given (a new conversation) and no switch shows
// within 3 s, reopen is opened and the switch waited for again. It is clicked with a real pointer (the page's toggle
// reacts to pointer events, not to a script's click()), then, failing that, with the events dispatched.
const __cgptSetMode = async (want, reopen) => {
  const stuck = await __cgptLeaveCodex(reopen || base);
  if (stuck) return stuck;
  let st = await __cgptWaitSwitch(6);
  if (!st.hasSwitch && reopen) {
    await __open(reopen);
    st = await __cgptWaitSwitch(12);
  }
  if (st.mode === want) return "";
  if (!st.hasSwitch) return (await __cxModeState()).codex ? "codex mode: no switch" : "no switch";
  for (const how of ["pointer", "events"]) {
    const sel = await page.evaluate((a) => {
      const re = a.want === "work" ? /^(工作|Work)$/i : /^(聊天|Chat)$/i;
      const txt = e => String((e && (e.innerText || e.getAttribute("aria-label"))) || "").trim();
      const vis = e => !!(e && (e.offsetWidth || e.offsetHeight || e.getClientRects().length));
      const other = a.want === "work" ? /^(聊天|Chat)$/i : /^(工作|Work)$/i;
      const CTL = 'button, [role="radio"], [role="tab"], [role="option"]';
      const b = Array.from(document.querySelectorAll(CTL)).filter(vis).find(e => {
        if (!re.test(txt(e))) return false;
        for (let p = e.parentElement, i = 0; p && i < 4; p = p.parentElement, i++) if (Array.from(p.querySelectorAll(CTL)).some(o => other.test(txt(o)))) return true;
        return false;
      });
      if (!b) return "";
      if (a.how === "events") {
        for (const t of ["pointerdown", "mousedown", "pointerup", "mouseup"]) b.dispatchEvent(new (t.startsWith("pointer") ? PointerEvent : MouseEvent)(t, { bubbles: true, cancelable: true, button: 0 }));
        b.click();
        return "clicked";
      }
      b.setAttribute("data-ensemble-mode", a.want);
      return '[data-ensemble-mode="' + a.want + '"]';
    }, { want, how }).catch(() => "");
    if (sel && sel !== "clicked") await page.click("loc=css:" + sel, { timeout: 4000 }).catch(() => {});
    for (let i = 0; i < 10; i++) {
      await new Promise(r => setTimeout(r, 500));
      st = await __cgptState();
      if (st.mode === want) return "";
    }
  }
  return "did not take";
};
const __cgptResolve = (work, wanted) => page.evaluate(async (a) => {
` + dotsPrelude + `
  const norm = x => String(x || "").toLowerCase().replace(/[^a-z0-9一-鿿]+/g, "");
  const s = await __session();
  const path = a.work ? "/backend-api/tpp/models/?iim=false&include_icons=false" : "/backend-api/models?iim=false&include_icons=false&is_gizmo=false";
  let j;
  try {
    j = await __api(s, path);
  } catch (e) {
    if (String((e && e.message) || e) !== "http 429") throw e;
    // The owner asked for this start: one more try a moment later, after a background read's burst.
    await new Promise(r => setTimeout(r, 3000));
    j = await __api(s, path);
  }
  const usable = m => m && m.slug && !(m.tags || []).includes("hidden") && !m.disabled_by_admin && (!!m.is_work_mode_model === !!a.work);
  const models = (j.models || []).filter(usable).map(m => ({ slug: String(m.slug), title: String(m.title || "") }));
  const bySlug = new Map(models.map(m => [m.slug, m]));
  const w = norm(a.wanted);
  if (!w) return null;
  let hit = models.find(m => norm(m.slug) === w);
  if (!hit) {
    for (const c of (j.categories || [])) {
      const names = [c.human_category_short_name, c.human_category_name && c.human_category_short_name ? c.human_category_short_name + " " + c.human_category_name : ""];
      if (names.some(n => n && norm(n) === w) && bySlug.has(c.default_model)) { hit = bySlug.get(c.default_model); break; }
    }
  }
  if (!hit) {
    const byTitle = models.filter(m => norm(m.title) === w);
    hit = byTitle.length === 1 ? byTitle[0] : byTitle.find(m => norm(m.slug) === w || norm(m.slug) === norm("gpt" + w));
    if (!hit && byTitle.length > 1) hit = byTitle.find(m => norm(m.slug) === norm(m.title));
  }
  return hit || null;
}, { work, wanted }).catch(e => ({ error: String((e && e.message) || e) }));
const __cgptOpenPicker = async () => {
  const sel = await page.evaluate(() => {
` + chatgptPickerJS + `
    const b = __picker();
    if (!b) return "";
    b.setAttribute("data-ensemble-picker", "1");
    return 'button[data-ensemble-picker="1"]';
  }).catch(() => "");
  if (!sel) return false;
  const ok = await page.click("loc=css:" + sel, { timeout: 4000 }).then(() => true).catch(() => false);
  await new Promise(r => setTimeout(r, 900));
  return ok;
};
const __cgptClosePicker = async () => {
  await page.keyboard.press("Escape").catch(() => {});
  await new Promise(r => setTimeout(r, 400));
};
const __cgptPickerLabel = async () => {
  const st = await __cgptState();
  if (st.label) return st.label;
  if (!(await __cgptOpenPicker())) return "";
  const label = await page.evaluate(() => {
` + chatgptVisJS + `
    const m = Array.from(document.querySelectorAll('[role="menu"]')).filter(__vis).find(m => m.querySelector("[data-model-selection-label]"));
    const l = m && m.querySelector("[data-model-selection-label]");
    return l ? String(l.getAttribute("data-model-selection-label") || "") : "";
  }).catch(() => "");
  await __cgptClosePicker();
  return label;
};
// __cgptPick(slug, names) opens the model picker and clicks the row of slug (its data-testid) or named one of names,
// opening the picker's submenus (more / legacy models) when the first level has none: "clicked", "missing",
// "disabled" or "no picker". Only menus shown count: the page keeps the sidebar's own hidden menus (整理侧边栏, 排序方式 …)
// mounted. What the picker then shows is checked by the caller.
const __cgptPick = async (slug, names) => {
  if (!(await __cgptOpenPicker())) return "no picker";
  const find = () => page.evaluate((a) => {
` + chatgptVisJS + `
    const norm = x => String(x || "").toLowerCase().replace(/[^a-z0-9一-鿿]+/g, "");
    const clean = t => String(t || "").replace(/\s*(将于|Retir|Deprecat|Sunset).*$/is, "").trim();
    const want = new Set((a.names || []).map(norm).filter(Boolean));
    const rows = __shownMenuRows('[role="menuitemradio"], [role="menuitem"]');
    const row = rows.find(r => a.slug && (r.getAttribute("data-testid") || "") === "model-switcher-" + a.slug) ||
      rows.find(r => { const t = clean(r.innerText); return want.has(norm(t)) || want.has(norm(t.split("\n")[0])); });
    if (!row) {
      const sub = rows.find(r => r.getAttribute("aria-haspopup") === "menu" && r.getAttribute("data-ensemble-opened") !== "1");
      if (!sub) return "missing";
      sub.setAttribute("data-ensemble-opened", "1");
      sub.click();
      return "submenu";
    }
    if (row.getAttribute("aria-disabled") === "true" || row.hasAttribute("data-disabled")) return "disabled";
    row.click();
    return "clicked";
  }, { slug, names }).catch(() => "missing");
  let res = await find();
  for (let i = 0; i < 3 && res === "submenu"; i++) {
    await new Promise(r => setTimeout(r, 700));
    res = await find();
  }
  if (res === "submenu") res = "missing";
  await new Promise(r => setTimeout(r, 900));
  await __cgptClosePicker();
  return res;
};
// __cgptPickerText() is what the picker's button reads ("6.3 Astra Pro"): its text, else its label; "" without one.
const __cgptPickerText = () => page.evaluate(() => {
` + chatgptPickerJS + `
  const b = __picker();
  return b ? (String(b.innerText || "").trim() || String(b.getAttribute("aria-label") || "")).replace(/\s+/g, " ").trim() : "";
}).catch(() => "");
// __cgptModelNorm is a model's name as compared: no case, spaces or punctuation, nor the GPT before it.
const __cgptModelNorm = t => String(t || "").toLowerCase().replace(/[^a-z0-9一-鿿]+/g, "").replace(/^(chat)?gpt(?=\d)/, "");
// __cgptEffort() is the effort slider shown in the open picker, stamped for its keys: {min, max, now}, null for none.
const __cgptEffort = () => page.evaluate(() => {
` + chatgptVisJS + `
  const SL = '[role="slider"], input[type="range"]';
  const boxes = Array.from(document.querySelectorAll('[role="menu"], [role="dialog"], [role="listbox"], [data-radix-popper-content-wrapper]')).filter(__vis);
  const e = boxes.flatMap(b => Array.from(b.querySelectorAll(SL))).concat(Array.from(document.querySelectorAll(SL))).find(__vis);
  if (!e) return null;
  document.querySelectorAll("[data-ensemble-effort]").forEach(o => o.removeAttribute("data-ensemble-effort"));
  e.setAttribute("data-ensemble-effort", "1");
  const num = (aria, own, none) => { const v = e.getAttribute(aria) || e[own] || e.getAttribute(own); return v === null || v === undefined || v === "" ? none : Number(v); };
  return { min: num("aria-valuemin", "min", 0), max: num("aria-valuemax", "max", -1), now: num("aria-valuenow", "value", -1) };
}).catch(() => null);
// __cgptMoveEffort(s, stop) moves the slider read as s to stop with the arrow keys and answers how it then reads.
const __cgptMoveEffort = async (s, stop) => {
  for (let i = 0; i < 12 && s && s.now !== stop; i++) {
    await page.press('loc=css:[data-ensemble-effort="1"]', s.now < stop ? "ArrowRight" : "ArrowLeft").catch(() => {});
    await __cxSleep(250);
    s = await __cgptEffort();
  }
  return s;
};
// __cgptEffortWas is the stop the slider stood at before __cgptPickPro moved it (-1: not moved). __cgptRestoreEffort
// puts it back, best effort: else the owner's own messages, and those sent without a model, would go on with Pro.
let __cgptEffortWas = -1;
const __cgptRestoreEffort = async () => {
  if (__cgptEffortWas < 0 || await __cgptDialog() || !(await __cgptOpenPicker())) return;
  await __cgptMoveEffort(await __cgptEffort(), __cgptEffortWas);
  await __cgptClosePicker();
};
// Pro is the slider's 6th stop; a slider with fewer has none. What counts in the end is the button: it must read the
// model and Pro.
const __cgptPickPro = async (base) => {
  const want = __cgptModelNorm(base + " Pro");
  let seen = await __cgptPickerText();
  for (let i = 0; i < 10 && !seen; i++) {
    await __cxSleep(500);
    seen = await __cgptPickerText();
  }
  if (__cgptModelNorm(seen) === want) return "";
  if (!__cgptModelNorm(seen).startsWith(__cgptModelNorm(base))) {
    const picked = await __cgptPick("", [base, "GPT-" + base]);
    if (picked !== "clicked") return picked === "missing" ? "no " + base : picked;
  }
  if (!(await __cgptOpenPicker())) return "no picker";
  const s = await __cgptEffort();
  const stop = s ? s.min + 5 : 0;
  const why = !s ? "no effort slider" : (s.max >= 0 && s.max < stop ? "no pro stop" : "");
  if (!why) {
    __cgptEffortWas = s.now;
    await __cgptMoveEffort(s, stop);
  }
  await __cgptClosePicker();
  if (why) return why;
  for (let i = 0; i < 6; i++) {
    seen = await __cgptPickerText();
    if (__cgptModelNorm(seen) === want) return "";
    await __cxSleep(500);
  }
  return "picker shows " + (seen || "nothing");
};
// __cgptToolOn(tool) says the composer shows the tool ({re, id}) selected: anything in the composer (a pill, a chip,
// its close button's label, a placeholder), not only a button, naming it (re, from the start of its text) or carrying
// its plugin id.
const __cgptToolOn = (tool) => page.evaluate((tool) => {
  if (!tool || !tool.re) return false;
` + chatgptVisJS + `
  const re = new RegExp(tool.re, "i");
  const c = document.querySelector('#prompt-textarea, div.ProseMirror[contenteditable="true"]');
  const form = c && (c.closest("form") || c.closest('[data-type="unified-composer"]'));
  if (!form) return false;
  const said = e => [String(e.innerText || "").trim().split("\n")[0], e.getAttribute("aria-label"), e.getAttribute("title"),
    e.getAttribute("placeholder"), e.getAttribute("data-placeholder"), e.getAttribute("aria-placeholder")].map(x => String(x || "").trim());
  return Array.from(form.querySelectorAll("*")).filter(e => e !== c && __vis(e)).some(e =>
    (tool.id && Array.from(e.attributes || []).some(at => /^data-/.test(at.name) && String(at.value).includes(tool.id))) ||
    said(e).some(t => t && t.length < 60 && re.test(t)));
}, tool).catch(() => false);
// __cgptUseTool(tool, hintURL) selects the composer tool ({re, id}: Deep research / 深度研究) from the composer's "+"
// menu: a role=menu on older pages, since 2026-12 a floating overlay of plain buttons ([data-composer-overlay-floating-ui]
// … [data-mention-section-items] > button, data-plugin-impression-id connector_openai_deep_research) reading the
// tool's name then a subtitle. Its row is clicked with a real pointer (else by script). "" when the composer then
// shows it; when the row was clicked and the overlay closed but the page shows no mark of it, "" too, with
// __cgptToolUnverified set (the page's selected look changes; the start says so rather than fail). Else why not.
let __cgptToolUnverified = false;
const __cgptUseTool = async (tool, hintURL) => {
  if (await __cgptToolOn(tool)) return "";
  const plus = await page.evaluate(() => {
` + chatgptVisJS + `
    const c = document.querySelector('#prompt-textarea, div.ProseMirror[contenteditable="true"]');
    const form = c && (c.closest("form") || c.closest('[data-type="unified-composer"]'));
    const find = scope => Array.from(scope.querySelectorAll('[data-testid="composer-plus-btn"]')).find(__vis) ||
      Array.from(scope.querySelectorAll("button")).filter(__vis).find(b => /添加文件|添加|更多|工具|Add files|Add|More|Tools|Attach/i.test(b.getAttribute("aria-label") || ""));
    const b = (form && find(form)) || find(document);
    if (!b) return "";
    b.setAttribute("data-ensemble-plus", "1");
    return '[data-ensemble-plus="1"]';
  }).catch(() => "");
  if (plus && await page.click("loc=css:" + plus, { timeout: 4000 }).then(() => true).catch(() => false)) {
    await new Promise(r => setTimeout(r, 800));
    let res = "missing";
    for (let i = 0; i < 3; i++) {
      res = await page.evaluate((tool) => {
` + chatgptVisJS + `
        const re = new RegExp(tool.re, "i");
        const rows = [...__shownMenuRows('[role="menuitem"], [role="menuitemradio"], [role="menuitemcheckbox"]'),
          ...Array.from(document.querySelectorAll('[data-composer-overlay-floating-ui] button, .composer-home-top-menu button, [data-mention-section-items] button, [data-mention-section-items] [role="option"]')).filter(__vis)];
        const names = r => { const t = String(r.innerText || "").trim(); return [t.split("\n")[0].trim(), String(r.getAttribute("aria-label") || "").trim(), t.replace(/\s+/g, " ")]; };
        const row = rows.find(r => tool.id && String(r.getAttribute("data-plugin-impression-id") || "").includes(tool.id)) ||
          rows.find(r => names(r).some(n => n && re.test(n)));
        if (row) {
          document.querySelectorAll('[data-ensemble-tool]').forEach(e => e.removeAttribute("data-ensemble-tool"));
          row.setAttribute("data-ensemble-tool", "1");
          return "found";
        }
        const more = rows.find(r => r.getAttribute("aria-haspopup") === "menu" && r.getAttribute("data-ensemble-opened") !== "1");
        if (!more) return "missing";
        more.setAttribute("data-ensemble-opened", "1");
        more.click();
        return "submenu";
      }, tool).catch(() => "missing");
      if (res !== "submenu") break;
      await new Promise(r => setTimeout(r, 700));
    }
    if (res === "found") {
      const clicked = await page.click('loc=css:[data-ensemble-tool="1"]', { timeout: 4000 }).then(() => true).catch(() => false) ||
        await page.evaluate(() => { const e = document.querySelector('[data-ensemble-tool="1"]'); if (!e) return false; e.click(); return true; }).catch(() => false);
      for (let i = 0; i < 6; i++) {
        await new Promise(r => setTimeout(r, 500));
        if (await __cgptToolOn(tool)) return "";
      }
      const gone = await page.evaluate(() => {
` + chatgptVisJS + `
        const e = document.querySelector('[data-ensemble-tool="1"]');
        return !e || !__vis(e);
      }).catch(() => false);
      if (clicked && gone) { __cgptToolUnverified = true; return ""; }
    }
    await __cgptClosePicker();
  }
  if (hintURL) {
    await __open(hintURL);
    if (await __cgptToolOn(tool)) return "";
  }
  return plus ? "tool not offered" : "no tool menu";
};
const __cgptComposerSel = async () => page.evaluate(() => {
  const vis = e => !!(e && (e.offsetWidth || e.offsetHeight || e.getClientRects().length));
  for (const sel of ['#prompt-textarea', 'form div.ProseMirror[contenteditable="true"]', 'div.ProseMirror[contenteditable="true"]']) {
    const all = Array.from(document.querySelectorAll(sel)).filter(vis);
    if (all.length === 1) return sel;
  }
  return "";
}).catch(() => "");
// __cgptMention(sel, id) says whether the composer at sel holds a tool's inline mention: choosing Deep Research
// from the "+" overlay (2026-12) puts <span data-appearance="inline-mention" data-prompt-link-href="app://connector_
// openai_deep_research" contenteditable="false">深度研究</span> into the editor itself, and that mention is what
// makes the message go to the tool. With id, only that tool's mention counts.
const __cgptMention = (sel, id) => page.evaluate((a) => {
  const c = document.querySelector(a.sel);
  if (!c) return false;
  return Array.from(c.querySelectorAll('[data-appearance="inline-mention"], [data-prompt-link-href], [app-mention-path]')).some(e =>
    !a.id || [e.getAttribute("data-prompt-link-href"), e.getAttribute("app-mention-path")].some(v => String(v || "").includes(a.id)));
}, { sel, id: id || "" }).catch(() => false);
// __cgptType(text, tool) types text into the composer and sends it (the send button, else Enter). An empty composer is
// filled (page.fill); a composer holding an inline mention (a tool chosen, tool set) is never: fill would wipe the
// mention and send to the plain model. Then the caret goes to the end, after the mention, and the text is inserted
// (keyboard.insertText, Shift+Enter between lines). With tool, its mention must still be there right before the
// send: else nothing is sent ("model unavailable", "tool mention lost"), never the plain model in its place.
const __cgptType = async (text, tool) => {
  let sel = "";
  for (let i = 0; i < 20 && !sel; i++) {
    sel = await __cgptComposerSel();
    if (!sel) await new Promise(r => setTimeout(r, 1000));
  }
  if (!sel) return { error: "not sent", cause: "no composer" };
  const toolID = (tool && tool.id) || "";
  const keep = !!toolID || await __cgptMention(sel, "");
  if (toolID && !(await __cgptMention(sel, toolID))) return { error: "model unavailable", cause: "tool mention missing" };
  if (!keep) {
    await page.fill("loc=css:" + sel, text);
  } else {
    await page.evaluate((sel) => {
      const c = document.querySelector(sel);
      if (!c) return;
      c.focus();
      const r = document.createRange();
      r.selectNodeContents(c);
      r.collapse(false);
      const s = getSelection();
      s.removeAllRanges();
      s.addRange(r);
    }, sel).catch(() => {});
    const before = await page.evaluate((sel) => { const e = document.querySelector(sel); return e ? String(e.innerText || "") : ""; }, sel).catch(() => "");
    // The mention is followed by a space of its own; one is added when it is not.
    const lines = String(text).split("\n");
    if (before && !/\s$/.test(before)) lines[0] = " " + lines[0];
    for (let i = 0; i < lines.length; i++) {
      if (i) await page.keyboard.press("Shift+Enter").catch(() => {});
      if (lines[i]) await page.keyboard.insertText(lines[i]);
    }
  }
  await new Promise(r => setTimeout(r, 400));
  const typed = await page.evaluate((sel) => { const e = document.querySelector(sel); return e ? String(e.innerText || e.value || "") : ""; }, sel).catch(() => "");
  const norm = t => String(t || "").replace(/\s+/g, " ").trim();
  // With a mention kept, the composer reads its label first ("app ", "深度研究 "): the text must end it.
  if (keep ? !norm(typed).endsWith(norm(text)) : norm(typed) !== norm(text)) return { error: "not sent", cause: "text not typed" };
  if (toolID && !(await __cgptMention(sel, toolID))) return { error: "model unavailable", cause: "tool mention lost" };
  // A dialog already up would take the send's keys: nothing is sent into it.
  if ((await __cgptDialog()) === "pro") {
    await page.fill("loc=css:" + sel, "").catch(() => {});
    return { error: "page confirm", cause: "pro usage dialog before the send" };
  }
  const sendSel = await page.evaluate(() => {
    for (const sel of ['button[data-testid="send-button"]', '#composer-submit-button', 'button[aria-label="发送提示"]', 'button[aria-label="发送"]', 'button[aria-label="Send prompt" i]', 'button[aria-label="Send" i]']) {
      const all = Array.from(document.querySelectorAll(sel)).filter(b => !b.disabled && b.getAttribute("aria-disabled") !== "true");
      if (all.length === 1) return sel;
    }
    return "";
  }).catch(() => "");
  const clicked = sendSel ? await page.click("loc=css:" + sendSel, { timeout: 3000 }).then(() => true).catch(() => false) : false;
  // Never Enter with a dialog up: it may hold the focus, and Enter would answer it for the owner.
  if (!clicked && !(await __cgptDialog())) await page.press("loc=css:" + sel, "Enter").catch(() => {});
  return { clicked };
};
// __cgptDialog() is the dialog the page shows: "pro" for the one that says Pro uses the allowance faster, "other" for
// another, "" for none.
const __cgptDialog = () => page.evaluate(() => {
` + chatgptVisJS + `
  const shown = Array.from(document.querySelectorAll('[role="dialog"], [role="alertdialog"], [aria-modal="true"], dialog')).filter(__vis);
  const pro = t => /\bPro\b/i.test(t) && /额度|用量|allowance|usage|limit/i.test(t) && /更快|较快|加快|faster|quick/i.test(t);
  return shown.some(d => pro(String(d.innerText || ""))) ? "pro" : (shown.length ? "other" : "");
}).catch(() => "");
// A dialog over the composer with the text still in it: the page waits for the owner's answer, nothing went out. The
// dialog is theirs to answer, so it is not clicked. The text is cleared and the page opened afresh: neither a later
// click in that dialog nor the page's own draft can then send the message besides a retry. A composer already empty
// does not tell whether the message went: "page confirm unknown", and the page is left as it is. A dialog of other
// words counts once the text still sits there on the third look (late).
const __cgptHeld = async (text, late) => {
  const d = await __cgptDialog();
  if (!d || (d === "other" && !late)) return null;
  const norm = t => String(t || "").replace(/\s+/g, " ").trim();
  const ours = async () => {
    const sel = await __cgptComposerSel();
    const has = sel ? await page.evaluate((sel) => { const e = document.querySelector(sel); return e ? String(e.innerText || e.value || "") : ""; }, sel).catch(() => "") : "";
    return norm(has).endsWith(norm(text)) ? sel : "";
  };
  const cause = d === "pro" ? "pro usage dialog" : "dialog";
  let sel = await ours();
  if (!sel) return d === "pro" ? { error: "page confirm unknown", cause } : null;
  await page.fill("loc=css:" + sel, "").catch(() => {});
  await __open(base);
  sel = await ours();
  if (sel) await page.fill("loc=css:" + sel, "").catch(() => {});
  return { error: "page confirm", cause };
};
// __cgptSidebarIDs is the ids of the conversations the page's sidebar links to.
const __cgptSidebarIDs = () => page.evaluate(async () => {
` + chatgptSidebarJS + `
  await __cgptSidebarReady();
  return __cgptSidebar().map(x => x.id);
}).catch(() => []);
// __cgptHookSends watches the page's own POSTs to the backend-api for the conversation_id their answer streams back
// (at most the first 64 KB of each), into window.__ensembleConvIds.
const __cgptHookSends = () => page.evaluate(() => {
  window.__ensembleConvIds = [];
  if (window.__ensembleHooked) return;
  window.__ensembleHooked = true;
  const orig = window.fetch;
  window.fetch = async function (input, init) {
    const r = await orig.apply(this, arguments);
    try {
      const url = String((input && input.url) || input || "");
      const method = String((init && init.method) || (input && input.method) || "GET").toUpperCase();
      if (method === "POST" && /\/backend-api\//.test(url) && /conversation/.test(url) && r.body) {
        const rd = r.clone().body.getReader();
        const dec = new TextDecoder();
        (async () => {
          let got = "";
          while (got.length < 65536) {
            const { done, value } = await rd.read();
            if (done) break;
            got += dec.decode(value, { stream: true });
            const m = /"conversation_id"\s*:\s*"([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})"/.exec(got);
            if (m) { (window.__ensembleConvIds = window.__ensembleConvIds || []).push(m[1]); break; }
          }
          rd.cancel().catch(() => {});
        })().catch(() => {});
      }
    } catch (e) {}
    return r;
  };
}).catch(() => {});
// __cgptNewConv is the new conversation's id, {id, via}, from the address, the send's answer or a new sidebar link.
const __cgptNewConv = (before) => page.evaluate((before) => {
` + chatgptSidebarJS + `
  const at = /\/c\/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:[/?#]|$)/.exec(String(location.pathname || ""));
  if (at) return { id: at[1], via: "address" };
  const ids = window.__ensembleConvIds || [];
  if (ids.length) return { id: ids[0], via: "answer" };
  const had = new Set(before || []);
  const fresh = __cgptSidebar().map(x => x.id).filter(id => !had.has(id));
  if ((before || []).length && fresh.length === 1) return { id: fresh[0], via: "sidebar" };
  return {};
}, before).catch(() => ({}));
// __cgptFind reads conversation conv until the owner's message with text, sent at or after since, shows up there.
const __cgptFind = (conv, text, since) => page.evaluate(async (a) => {
` + dotsPrelude + chatgptThreadJS + `
  try {
    const s = await __session();
    const j = await __api(s, "/backend-api/conversation/" + encodeURIComponent(a.conv));
    const norm = t => String(t || "").replace(/\s+/g, " ").trim();
    // A message sent with a tool's inline mention reads back with the mention's label before it ("$app 回复 OK",
    // "深度研究 回复 OK"), so the text is matched as the end of what was sent.
    const same = t => norm(t) === norm(a.text) || norm(t).endsWith(" " + norm(a.text));
    const hit = __cgptThread(j).filter(m => m.owner && same(m.text) && m.at >= a.since - 60000).pop();
    return hit ? { id: hit.id, origin: String(j.conversation_origin || ""), model: String(j.default_model_slug || hit.model || "") } : null;
  } catch (e) {
    const msg = String((e && e.message) || e);
    return msg === "auth" || msg === "human check" ? { error: msg } : null;
  }
}, { conv, text, since }).catch(() => null);
`

// chatgptPickerJS defines, inside the page, __picker(): the model picker's button, by its label, else one that opens
// something and reads as a model ("6.3 Astra Pro") or carries the model's slug.
const chatgptPickerJS = `
    const __picker = () => {
      const labelled = Array.from(document.querySelectorAll('button[aria-haspopup="menu"]')).find(b => /模型|model/i.test(b.getAttribute("aria-label") || ""));
      return labelled || Array.from(document.querySelectorAll("button[aria-haspopup]")).find(b => !b.closest('nav, aside, [role="menu"]') &&
        (b.offsetWidth || b.offsetHeight) && (b.querySelector("[data-model-selection-label]") || /^(gpt-?\s*)?\d+(\.\d+)?\s+[a-z]/i.test(String(b.innerText || "").trim())));
    };
`

// chatgptProBase is the model whose effort slider ends in Pro: together they are chat mode's Pro, chatgptProName.
const (
	chatgptProBase = "6.3 Astra"
	chatgptProName = chatgptProBase + " Pro"
)

// chatgptProOf says whether model names chat mode's Pro, and whether by a name from before it became a stop of
// 6.3 Astra's slider ("6 Pro", "GPT-6 Pro", the slug gpt-6-pro). An old name means today's Pro: ChatGPT replaced the
// one by the other, 6.3 Astra is still a GPT-6 model, accounts keep the old name as their default, and the answer
// names what it went to. A Pro of another version ("7 Pro") is not taken for it.
func chatgptProOf(work bool, model string) (pro, old bool) {
	if work {
		return false, false
	}
	n := strings.TrimPrefix(strings.TrimPrefix(chatgptModelNorm(model), "chat"), "gpt")
	old = n == "6pro"
	return old || n == chatgptModelNorm(chatgptProName), old
}

// chatgptOffered is the chat model list as offered: an old name of Pro gives way to today's.
func chatgptOffered(models []provider.ModelOption) []provider.ModelOption {
	out := make([]provider.ModelOption, 0, len(models))
	for _, m := range models {
		if _, old := chatgptProOf(false, m.Name); old {
			m.Name = chatgptProName
		}
		if !slices.ContainsFunc(out, func(o provider.ModelOption) bool { return o.Name == m.Name }) {
			out = append(out, m)
		}
	}
	return out
}

// chatgptPick is the model a send or a start asks for: as asked (Model, "" for the page's current one), and what it
// was resolved to before the page is opened: the slug and the names its picker row may carry (from the entry's last
// model list, chatgptListGate.models; empty to resolve it on the page), or the composer tool it is (Tool, "research"
// for Deep Research, which chatgpt.com offers in the composer's tools, not in the model picker).
type chatgptPick struct {
	Model string
	Slug  string
	Names []string
	Tool  string
}

// chatgptToolResearch is Deep Research: a composer tool, never a picker model.
const chatgptToolResearch = "research"

// chatgptToolPatterns are the composer tools' names as the page shows them (its row in the "+" menu, its pill).
// Each starts the control's text: the "+" menu's button reads the tool's name and then a subtitle, its pill may add
// a "remove" word to its label.
var chatgptToolPatterns = map[string]string{chatgptToolResearch: `^(deep ?research|深度研究)(?![a-z])`}

// chatgptToolIDs are the tools' plugin ids as the "+" overlay's buttons carry them (data-plugin-impression-id
// connector_openai_deep_research), matched as a part.
var chatgptToolIDs = map[string]string{chatgptToolResearch: "deep_research"}

// chatgptModelNorm is a model's name or slug as matched: lower case, letters, digits and CJK only.
func chatgptModelNorm(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r >= 0x4e00 && r <= 0x9fff {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// chatgptToolOf is the composer tool model names in chat mode ("research" for Deep Research), "" for a model.
func chatgptToolOf(work bool, model string) string {
	if work {
		return ""
	}
	switch n := chatgptModelNorm(model); {
	case n == "deepresearch", n == "research", n == "深度研究", strings.HasSuffix(n, "deepresearch"):
		return chatgptToolResearch
	}
	return ""
}

// chatgptResolve is the pick for model in this mode from the entry's last model list (models): its slug and every
// name it is listed by, or just Model (the page resolves it) when the list does not name it once.
func chatgptResolve(work bool, model string, models []provider.ModelOption) chatgptPick {
	model = strings.TrimSpace(model)
	p := chatgptPick{Model: model}
	if model == "" {
		return p
	}
	if p.Tool = chatgptToolOf(work, model); p.Tool != "" {
		return p
	}
	w := chatgptModelNorm(model)
	slugs := map[string]bool{}
	for _, m := range models {
		if w != "" && (chatgptModelNorm(m.ID) == w || chatgptModelNorm(m.Name) == w) && m.ID != "" && !m.Disabled {
			slugs[m.ID] = true
		}
	}
	if len(slugs) != 1 {
		return p
	}
	for id := range slugs {
		p.Slug = id
	}
	if chatgptToolOf(work, p.Slug) != "" {
		// The list names Deep Research as a model of its own: it is still the composer's tool.
		return chatgptPick{Model: model, Tool: chatgptToolResearch}
	}
	p.Names = []string{model}
	for _, m := range models {
		if m.ID == p.Slug && !slices.Contains(p.Names, m.Name) {
			p.Names = append(p.Names, m.Name)
		}
	}
	return p
}

// chatgptSendScript is a send (conv set) or a start (conv "") in mode, with the model pick (pick.Model "" for the
// page's current one): the page is loaded, the mode and model (or tool) checked before anything is typed, the text
// sent and then read back from the conversation.
func chatgptSendScript(mode, conv string, pick chatgptPick, text string, at int64) string {
	pro, proOld := chatgptProOf(mode == "work", pick.Model)
	proArg := map[string]any{"base": "", "old": proOld}
	if pro {
		proArg["base"] = chatgptProBase
	}
	args, _ := json.Marshal(map[string]any{"mode": mode, "conv": conv, "model": pick.Model, "slug": pick.Slug, "names": pick.Names, "pro": proArg,
		"tool": pick.Tool, "toolSpec": map[string]string{"re": chatgptToolPatterns[pick.Tool], "id": chatgptToolIDs[pick.Tool]}, "text": text, "at": at})
	return fmt.Sprintf(`
const ARGS0 = %s;
const __cgptT0 = Date.now();
%s
const __open = async (u) => {
  await page.goto(u);
  await page.waitForLoadState("domcontentloaded").catch(() => {});
  await new Promise(r => setTimeout(r, 2500));
};
const base = %q + (ARGS0.conv ? "/c/" + encodeURIComponent(ARGS0.conv) : "/");
await __open(base);
const signedIn = await page.evaluate(async () => {
%s
  const r = await fetch("/api/auth/session", { credentials: "include" }).catch(() => null);
  const s = r && r.ok ? await r.json().catch(() => ({})) : {};
  if (s && s.user) return true;
  return __challenged() ? "human check" : false;
}).catch(() => false);
if (signedIn === "human check") return { error: "human check" };
if (!signedIn) return { error: "auth" };
const work = ARGS0.mode === "work";
// A new conversation's page reopened with a query when the bare home page draws no 聊天 / 工作 switch (__cgptSetMode).
const reopen = ARGS0.conv ? "" : %q + "/?model=auto";
const __flow = async () => {
let slug = "";
let toolModel = "";
let proModel = "";
if (ARGS0.model && !ARGS0.tool) {
  // In Codex mode the picker holds Codex's models: back to ChatGPT before anything is chosen.
  const why = await __cgptLeaveCodex(reopen || base);
  if (why) return { error: "mode", cause: why };
}
// A page from before the slider selects an old name by its address: nothing to open there.
let byAddress = false;
if (ARGS0.pro.old && ARGS0.slug && (await __cgptState()).label) {
  await __open(base + "?model=" + encodeURIComponent(ARGS0.slug));
  byAddress = (await __cgptState()).label === ARGS0.slug;
}
if (ARGS0.pro.base && !byAddress) {
  if (!ARGS0.conv) {
    const why = await __cgptSetMode("chat", reopen);
    if (why) return { error: "mode", cause: why };
  }
  const why = await __cgptPickPro(ARGS0.pro.base);
  if (!why) proModel = ARGS0.pro.base + " Pro";
  // A picker without the slider's model is the one from before: there the old name is a model of its own.
  else if (!ARGS0.pro.old || !["no " + ARGS0.pro.base, "no effort slider"].includes(why)) return { error: "model unavailable", cause: why };
}
if (proModel) {
  // Selected by the slider, read back below.
} else if (ARGS0.tool) {
  // A composer tool (Deep Research), chat mode's only: the page's own model stays as it is, the tool's pill is checked.
  if (work) return { error: "model unavailable", cause: "tool in work mode" };
  const hint = base + (base.includes("?") ? "&" : "?") + "hints=" + encodeURIComponent(ARGS0.tool);
  if (!ARGS0.conv) {
    // The address's hint draws the mode switch (the bare home page does not) and may select the tool already.
    await __open(hint);
    const why = await __cgptSetMode("chat", reopen);
    if (why) return { error: "mode", cause: why };
  }
  const why = await __cgptUseTool(ARGS0.toolSpec, hint);
  if (why) return { error: "model unavailable", cause: why };
  toolModel = ARGS0.model;
} else if (ARGS0.model) {
  slug = ARGS0.slug || "";
  let names = ARGS0.names || [];
  if (!slug) {
    const m = await __cgptResolve(work, ARGS0.model);
    if (!m) return { error: "model unavailable", cause: "unknown model" };
    // A throttled model list is a 429 (it passes, the owner may try again), never "not sent" (an upstream error).
    if (m.error) return { error: ["auth", "human check", "http 429"].includes(m.error) ? m.error : "not sent", cause: "models: " + m.error };
    slug = m.slug;
    names = [m.title, ARGS0.model];
  }
  if (!work) {
    // Chat models are chosen by address (the page switches to chat mode for them); a model the address does not
    // select (Pro, legacy models) is then picked from the picker.
    await __open(base + (base.includes("?") ? "&" : "?") + "model=" + encodeURIComponent(slug));
    if ((await __cgptPickerLabel()) !== slug) {
      const picked = await __cgptPick(slug, names);
      if (picked !== "clicked" && picked !== "missing") return { error: "model unavailable", cause: picked };
    }
  } else {
    if (!ARGS0.conv) {
      const why = await __cgptSetMode("work", reopen);
      if (why) return { error: "mode", cause: why };
    }
    // A model the picker already shows is left as it is (the owner's 默认 / Default set stays selected).
    if ((await __cgptState()).label !== slug) {
      const picked = await __cgptPick(slug, names);
      if (picked !== "clicked") return { error: "model unavailable", cause: picked };
    }
  }
}
if (!ARGS0.conv) {
  const why = await __cgptSetMode(ARGS0.mode, reopen);
  if (why) return { error: "mode", cause: why };
}
const label = toolModel || proModel || await __cgptPickerLabel();
// The picker's button once more, right before the typing: Pro when it was asked for, and never Pro (it uses the
// allowance faster) when another model was.
const reads = ARGS0.model && !toolModel ? await __cgptPickerText() : "";
if (proModel && __cgptModelNorm(reads) !== __cgptModelNorm(proModel)) return { error: "model unavailable", cause: "picker shows " + (reads || "nothing") };
if (!work && !proModel && /\bpro$/i.test(reads) && ![slug, ARGS0.model].some(n => /pro$/i.test(n))) return { error: "model unavailable", cause: "picker shows " + reads };
if (slug && label !== slug) return { error: "model unavailable", cause: "picker shows " + (label || "nothing") };
// The new conversation's id, wherever the page shows it first: its address (/c/<id>), the conversation_id the send's
// own answer streams back, or a link to it the sidebar did not have before the send. Work mode may keep its address
// for a while, so the address alone is not waited for.
const sidebarBefore = ARGS0.conv ? [] : await __cgptSidebarIDs();
if (!ARGS0.conv) await __cgptHookSends();
const startedAt = Date.now();
const typed = await __cgptType(ARGS0.text, ARGS0.tool ? ARGS0.toolSpec : null);
if (typed.error) return typed;
let conv = ARGS0.conv;
let via = conv ? "known" : "";
for (let i = 0; i < 40 && !conv; i++) {
  await new Promise(r => setTimeout(r, 1000));
  const seen = await __cgptNewConv(sidebarBefore);
  if (seen.id) { conv = seen.id; via = seen.via; }
  const held = conv ? null : await __cgptHeld(ARGS0.text, i >= 2);
  if (held) return held;
}
if (!conv) return { sent: false, unknown: true, clicked: typed.clicked, cause: "no conversation" };
let found = null;
for (let i = 0; i < (ARGS0.conv ? 20 : 10) && !found; i++) {
  await new Promise(r => setTimeout(r, 1500));
  found = await __cgptFind(conv, ARGS0.text, startedAt);
  if (found && found.error) return { error: found.error, conversation: conv };
  const held = found || !ARGS0.conv ? null : await __cgptHeld(ARGS0.text, i >= 2);
  if (held) return held;
}
if (!found) {
  // A new conversation the page made for this send: sent, even before the message reads back.
  if (!ARGS0.conv) return { sent: true, clicked: typed.clicked, conversation: conv, via, model: label, toolUnverified: __cgptToolUnverified };
  return { sent: false, clicked: typed.clicked, conversation: conv, model: label };
}
return { sent: true, clicked: typed.clicked, conversation: conv, via, id: found.id, origin: found.origin, originKnown: true, model: (toolModel || proModel || found.model || label), toolUnverified: __cgptToolUnverified };
};
const out = await __flow();
// Within the run's time (chatgptSendTimeout): the answer matters more than the slider.
if (Date.now() - __cgptT0 < 100000) await __cgptRestoreEffort().catch(() => {});
return out;
`, args, strings.Replace(chatgptPageJS, "/*@MODE@*/", codexInject.Replace(codexModeJS), 1), dotsOrigin, challengeJS, dotsOrigin)
}

type chatgptSendAnswer struct {
	Error        string `json:"error"`
	Cause        string `json:"cause"`
	Sent         bool   `json:"sent"`
	OriginKnown  bool   `json:"originKnown"`
	Via          string `json:"via"`
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Origin       string `json:"origin"`
	Model        string `json:"model"`
	// ToolUnverified says the composer tool's row was clicked (and its menu closed) but the page showed no mark of
	// it being selected.
	ToolUnverified bool `json:"toolUnverified"`
}

// chatgptError maps a send's or a start's error to the provider's, with the page's cause for the logs. A 429 there is
// the model list's (or a conversation read's) throttle, met before anything was typed: a read's limit, never the
// account's quota, and never an upstream error.
func chatgptError(msg, cause string) error {
	var pe *provider.Error
	switch msg {
	case "model unavailable":
		pe = &provider.Error{Code: provider.CodeModelUnavailable}
		if cause == "no pro stop" {
			pe.Code = provider.CodeProNotOffered
		}
	case "mode":
		pe = &provider.Error{Code: provider.CodeTaskMode}
		if strings.HasPrefix(cause, "codex mode") {
			pe.Code = provider.CodeCodexMode
		}
	case "page confirm", "page confirm unknown":
		pe = &provider.Error{Code: provider.CodePageConfirm}
	case "not sent":
		pe = &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	case "http 429":
		pe = &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: 429, Retryable: true, ReadLimit: true}
	default:
		if err := dotsError(msg); !errors.As(err, &pe) {
			return err
		}
	}
	if pe != nil && pe.Cause == "" {
		pe.Cause = cause
	}
	return pe
}

// pick is the model pick for model in this entry's mode, from the entry's last model list.
func (c chatgptSite) pick(a *Adapter, credential, model string) chatgptPick {
	return chatgptResolve(c.work, model, a.lists.modelsOf(chatgptCredKey(credential), c.mode()))
}

// sendRefused notes what a refused send or start says of the login: a throttled read cools its background reads, so
// the owner's next try is not met by the same burst.
func (c chatgptSite) sendRefused(a *Adapter, credential string, r chatgptSendAnswer) {
	if r.Error == "http 429" {
		a.lists.throttled(chatgptCredKey(credential), a.clock())
	}
}

func (c chatgptSite) send(ctx context.Context, a *Adapter, credential string, session provider.SessionRef, msg provider.Outgoing) (provider.SendResult, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return provider.SendResult{}, errors.New("empty message")
	}
	conv := strings.TrimSpace(session.ExternalID)
	if conv == "" || conv == "main" {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeNotFound}
	}
	var r chatgptSendAnswer
	if err := a.runSend(ctx, credential, chatgptSendScript(c.mode(), conv, c.pick(a, credential, msg.Model), text, time.Now().UnixMilli()), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	switch r.Error {
	case "":
	case "auth", "human check", "model unavailable", "mode", "http 429", "not sent", "page confirm":
		// Refused before anything was typed (or nothing was typed, or the page held it back): nothing went out.
		c.sendRefused(a, credential, r)
		return provider.SendResult{}, chatgptError(r.Error, r.Cause)
	default:
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(chatgptError(r.Error, r.Cause))}, nil
	}
	if !r.Sent {
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeUpstreamError}, nil
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: r.ID, Model: strings.TrimSpace(r.Model)}, nil
}

// chatgptStartTitle is a started conversation's title before ChatGPT names it: the one asked for, or the first
// message's first line, cut short.
func chatgptStartTitle(title, text, fallback string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0])
	if utf8.RuneCountInString(line) > chatgptTitleRunes {
		line = string([]rune(line)[:chatgptTitleRunes]) + "…"
	}
	if line == "" {
		return fallback
	}
	return line
}

// createSession opens a new conversation in this entry's mode (Work or chat) with text as its first message, on
// opts.Model when one is asked for: a model the mode does not offer, or that the picker does not then show, refuses
// the start before anything is typed. It never falls back to the other mode or another model.
func (c chatgptSite) createSession(ctx context.Context, a *Adapter, credential, text string, opts provider.StartOptions) (provider.RemoteSession, provider.SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return provider.RemoteSession{}, provider.SendResult{}, errors.New("empty message")
	}
	started := time.Now().UnixMilli()
	var r chatgptSendAnswer
	pick := c.pick(a, credential, opts.Model)
	if err := a.runSend(ctx, credential, chatgptSendScript(c.mode(), "", pick, text, started), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	switch r.Error {
	case "":
	case "auth", "human check", "model unavailable", "mode", "http 429", "not sent", "page confirm":
		c.sendRefused(a, credential, r)
		return provider.RemoteSession{}, provider.SendResult{}, chatgptError(r.Error, r.Cause)
	default:
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	conv := strings.TrimSpace(r.Conversation)
	if !r.Sent || !chatgptConvIDRe.MatchString(conv) {
		// No real conversation id (none seen, or the page's placeholder /c/local-… before ChatGPT assigns one): the
		// message may have gone, but which conversation it is is not known. Never a made-up session.
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	if r.OriginKnown && !c.belongs(r.Origin) {
		// Sent, but ChatGPT filed it in the other mode: say so rather than list it under the wrong entry.
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode, Cause: "filed in the other mode"}
	}
	origin := strings.TrimSpace(r.Origin)
	if !r.OriginKnown && c.work {
		origin = "tpp" // started in Work mode; its first read checks it
	}
	// Known to its entry at once, whatever the throttled list says.
	a.lists.learn(chatgptCredKey(credential), []chatgptConvItem{{ID: conv, Title: chatgptStartTitle(opts.Title, text, c.label()),
		Origin: origin, UpdateTime: time.UnixMilli(started).UTC().Format(time.RFC3339Nano)}})
	model := strings.TrimSpace(r.Model)
	ref := map[string]string{"url": chatgptConvURL(conv), "mode": c.mode()}
	if model != "" {
		ref["model"] = model
	}
	if pick.Tool != "" {
		ref["tool"] = pick.Tool
		// The tool's inline mention was checked in the composer right before the send (__cgptType): a start without
		// it is refused, so one that went out went with the tool.
		ref["tool_verified"] = "true"
	}
	kind := protocol.KindTask
	if !c.work {
		kind = protocol.KindSide
	}
	sess := provider.RemoteSession{
		ExternalID:     conv,
		Title:          chatgptStartTitle(opts.Title, text, c.label()),
		Kind:           kind,
		LastActivityMs: started,
		CanSend:        true,
		Ref:            ref,
	}
	res := provider.SendResult{Status: provider.Sent, Model: model}
	if id := strings.TrimSpace(r.ID); id != "" {
		res.ExternalID = id
		res.Messages = []provider.RemoteMessage{{
			ExternalID:   id,
			Role:         protocol.RoleUser,
			Blocks:       []protocol.Block{{Type: "text", Text: text}},
			CreateTimeMs: started,
			Position:     started,
		}}
	}
	return sess, res, nil
}

// listModels reads the models this mode offers from the page's own model list (no menu is opened): Work's by title
// ("GPT-6.2 Sol"), chat's by the picker's names ("6 Pro", "6.2 Thinking"), each with its slug as id.
func (c chatgptSite) listModels(ctx context.Context, a *Adapter, credential string) (provider.ModelCatalog, error) {
	path := "/backend-api/models?iim=false&include_icons=false&is_gizmo=false"
	if c.work {
		path = "/backend-api/tpp/models/?iim=false&include_icons=false"
	}
	var r struct {
		Error  string `json:"error"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	script := dotsScript(dotsOrigin+"/", map[string]any{"path": path, "work": c.work}, `
    const s = await __session();
    const j = await __api(s, ARGS.path);
    const usable = m => m && m.slug && !(m.tags || []).includes("hidden") && !m.disabled_by_admin && (!!m.is_work_mode_model === !!ARGS.work);
    const models = (j.models || []).filter(usable);
    const bySlug = new Map(models.map(m => [m.slug, m]));
    const out = [];
    const seen = new Set();
    const add = (id, name) => { if (!id || !name || seen.has(name)) return; seen.add(name); out.push({ id, name }); };
    if (!ARGS.work) {
      for (const c of (j.categories || [])) if (bySlug.has(c.default_model) && !c.is_soft_deprecated) add(c.default_model, String(c.human_category_short_name || ""));
    }
    for (const m of models) add(m.slug, String(m.title || ""));
    return { models: out };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return provider.ModelCatalog{}, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return provider.ModelCatalog{}, err
	}
	var cat provider.ModelCatalog
	for _, m := range r.Models {
		name := clipModelLabel(m.Name)
		if name == "" {
			continue
		}
		cat.Models = append(cat.Models, provider.ModelOption{ID: strings.TrimSpace(m.ID), Name: name})
	}
	// Kept for starts and sends: they resolve the model asked for from it, without reading the throttled list again.
	a.lists.keepModels(chatgptCredKey(credential), c.mode(), cat.Models)
	if !c.work {
		cat.Models = chatgptOffered(cat.Models)
	}
	return cat, nil
}

// readQuota is ChatGPT's own rate-limit windows, the same for every entry of the login (dots.go).
func (chatgptSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	return dotsSite{}.readQuota(ctx, a, credential)
}

var _ provider.EntrySiblings = (*Adapter)(nil)

// Siblings are the other entries of an account's login (provider.EntrySiblings): a Dots account's ChatGPT Work, chat
// and Codex, and a Claude Duet account's claude.ai chat, Cowork and Claude Code.
func (a *Adapter) Siblings() []string {
	switch a.site.Provider {
	case SiteDots.Provider:
		return []string{SiteChatGPTWork.Provider, SiteChatGPTChat.Provider, SiteChatGPTCodex.Provider}
	case SiteClaudeDuet.Provider:
		return []string{SiteClaudeChat.Provider, SiteClaudeWork.Provider, SiteClaudeCode.Provider}
	}
	return nil
}
