package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	// chatgptReadCooldown is how long the login's background reads ask nothing after one was throttled.
	chatgptReadCooldown = 2 * time.Minute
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
}

type chatgptListState struct {
	have    bool
	at      time.Time     // when the last list was read
	until   time.Time     // no list before this (a 429's backoff)
	backoff time.Duration // the last backoff, doubled at the next 429
}

func newChatGPTListGate() *chatgptListGate {
	return &chatgptListGate{m: map[string]*chatgptListState{}, seen: map[string]map[string]chatgptConvItem{}, cool: map[string]time.Time{}}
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
	g.mu.Lock()
	defer g.mu.Unlock()
	return now.Before(g.cool[ck])
}

// throttled starts the login's read cooldown.
func (g *chatgptListGate) throttled(ck string, now time.Time) {
	g.mu.Lock()
	g.cool[ck] = now.Add(chatgptReadCooldown)
	g.mu.Unlock()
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
	}
	filter := "&exclude_conversation_origin=tpp"
	if c.work {
		filter = "&conversation_origin=tpp"
	}
	script := dotsScript(dotsOrigin+"/", map[string]any{"limit": chatgptListLimit, "filter": filter, "list": doList,
		"known": knownIDs, "lookups": chatgptLookups}, chatgptSidebarJS+`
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
    let lookupLimited = false;
    for (const b of __cgptSidebar()) {
      if (have.has(b.id) || looked.length >= ARGS.lookups) continue;
      if (looked.length) await new Promise(r => setTimeout(r, 1500));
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
    return { items, listError, looked, lookupLimited };
`)
	if err := a.run(ctx, credential, script, &r); err != nil {
		return nil, err
	}
	if err := dotsReadError(r.Error); err != nil {
		return nil, err
	}
	a.lists.learn(ck, r.Looked)
	if r.LookupLimited || r.ListError == "http 429" {
		a.lists.throttled(ck, now)
	}
	switch {
	case !doList:
	case r.ListError == "http 429":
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
	if a.lists.cooling(ck, a.clock()) {
		return provider.RemotePage{}, chatgptReadLimited()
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

// chatgptPageJS defines, in the script (not the page), what a send and a start do on chatgpt.com:
//   - __cgptState(): the composer's mode ("work", "chat", or "" where the page shows no switch, as in a
//     conversation), and the slug the model picker names (data-model-selection-label), "" when it names none.
//   - __cgptSetMode(want): clicks the header's switch to want and waits for it; false when it does not take.
//   - __cgptResolve(work, wanted): the slug and title of the model wanted ("6 Pro", "GPT-6.2 Sol", or a slug)
//     among the page's own models of that mode, matched by slug, title or category name; null when it has none.
//   - __cgptPickWork(title): opens the picker and clicks the Work model titled title; false when no row is.
//   - __cgptPickerLabel(): the picker's slug, opening the picker to read it when its button does not say it.
//   - __cgptType(text): types text into the composer and sends it (the send button, else Enter).
const chatgptPageJS = `
const __cgptState = () => page.evaluate(() => {
  const groups = Array.from(document.querySelectorAll('[role="group"]'));
  const grp = groups.find(g => {
    const t = Array.from(g.querySelectorAll("button")).map(b => (b.innerText || "").trim());
    return t.some(x => /^(聊天|Chat)$/i.test(x)) && t.some(x => /^(工作|Work)$/i.test(x));
  });
  const btn = re => grp ? Array.from(grp.querySelectorAll("button")).find(b => re.test((b.innerText || "").trim())) : null;
  const chatB = btn(/^(聊天|Chat)$/i), workB = btn(/^(工作|Work)$/i);
  const mode = workB && workB.getAttribute("aria-pressed") === "true" ? "work" : (chatB && chatB.getAttribute("aria-pressed") === "true" ? "chat" : "");
  const picker = Array.from(document.querySelectorAll('button[aria-haspopup="menu"]')).find(b => /模型|model/i.test(b.getAttribute("aria-label") || ""));
  const lab = picker && picker.querySelector("[data-model-selection-label]");
  return { mode, hasSwitch: !!grp, label: lab ? String(lab.getAttribute("data-model-selection-label") || "") : "", picker: !!picker, href: String(location.href) };
}).catch(() => ({ mode: "", hasSwitch: false, label: "", picker: false, href: "" }));
const __cgptSetMode = async (want) => {
  let st = await __cgptState();
  if (st.mode === want) return true;
  if (!st.hasSwitch) return false;
  await page.evaluate((want) => {
    const re = want === "work" ? /^(工作|Work)$/i : /^(聊天|Chat)$/i;
    const grp = Array.from(document.querySelectorAll('[role="group"]')).find(g => Array.from(g.querySelectorAll("button")).some(b => /^(工作|Work)$/i.test((b.innerText || "").trim())) && Array.from(g.querySelectorAll("button")).some(b => /^(聊天|Chat)$/i.test((b.innerText || "").trim())));
    const b = grp && Array.from(grp.querySelectorAll("button")).find(b => re.test((b.innerText || "").trim()));
    if (b) b.click();
  }, want).catch(() => {});
  for (let i = 0; i < 10; i++) {
    await new Promise(r => setTimeout(r, 500));
    st = await __cgptState();
    if (st.mode === want) return true;
  }
  return false;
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
    const b = Array.from(document.querySelectorAll('button[aria-haspopup="menu"]')).find(b => /模型|model/i.test(b.getAttribute("aria-label") || ""));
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
    const m = Array.from(document.querySelectorAll('[role="menu"]')).find(m => m.querySelector("[data-model-selection-label]"));
    const l = m && m.querySelector("[data-model-selection-label]");
    return l ? String(l.getAttribute("data-model-selection-label") || "") : "";
  }).catch(() => "");
  await __cgptClosePicker();
  return label;
};
const __cgptPickWork = async (title) => {
  if (!(await __cgptOpenPicker())) return "no picker";
  const res = await page.evaluate((title) => {
    const norm = x => String(x || "").toLowerCase().replace(/[^a-z0-9一-鿿]+/g, "");
    const clean = t => String(t || "").replace(/\s+/g, " ").replace(/\s*(将于|Retir|Deprecat|Sunset).*$/i, "").trim();
    const rows = Array.from(document.querySelectorAll('[role="menu"] [role="menuitemradio"]'));
    const row = rows.find(r => norm(clean(r.innerText)) === norm(title));
    if (!row) return "missing";
    if (row.getAttribute("aria-disabled") === "true" || row.hasAttribute("data-disabled")) return "disabled";
    row.click();
    return "clicked";
  }, title).catch(() => "missing");
  await new Promise(r => setTimeout(r, 900));
  await __cgptClosePicker();
  return res;
};
const __cgptComposerSel = async () => page.evaluate(() => {
  const vis = e => !!(e && (e.offsetWidth || e.offsetHeight || e.getClientRects().length));
  for (const sel of ['#prompt-textarea', 'form div.ProseMirror[contenteditable="true"]', 'div.ProseMirror[contenteditable="true"]']) {
    const all = Array.from(document.querySelectorAll(sel)).filter(vis);
    if (all.length === 1) return sel;
  }
  return "";
}).catch(() => "");
const __cgptType = async (text) => {
  let sel = "";
  for (let i = 0; i < 20 && !sel; i++) {
    sel = await __cgptComposerSel();
    if (!sel) await new Promise(r => setTimeout(r, 1000));
  }
  if (!sel) return { error: "not sent", cause: "no composer" };
  await page.fill("loc=css:" + sel, text);
  await new Promise(r => setTimeout(r, 400));
  const typed = await page.evaluate((sel) => { const e = document.querySelector(sel); return e ? String(e.innerText || e.value || "") : ""; }, sel).catch(() => "");
  const norm = t => String(t || "").replace(/\s+/g, " ").trim();
  if (norm(typed) !== norm(text)) return { error: "not sent", cause: "text not typed" };
  const sendSel = await page.evaluate(() => {
    for (const sel of ['button[data-testid="send-button"]', '#composer-submit-button', 'button[aria-label="发送提示"]', 'button[aria-label="发送"]', 'button[aria-label="Send prompt" i]', 'button[aria-label="Send" i]']) {
      const all = Array.from(document.querySelectorAll(sel)).filter(b => !b.disabled && b.getAttribute("aria-disabled") !== "true");
      if (all.length === 1) return sel;
    }
    return "";
  }).catch(() => "");
  const clicked = sendSel ? await page.click("loc=css:" + sendSel, { timeout: 3000 }).then(() => true).catch(() => false) : false;
  if (!clicked) await page.press("loc=css:" + sel, "Enter").catch(() => {});
  return { clicked };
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
    const hit = __cgptThread(j).filter(m => m.owner && norm(m.text) === norm(a.text) && m.at >= a.since - 60000).pop();
    return hit ? { id: hit.id, origin: String(j.conversation_origin || ""), model: String(j.default_model_slug || hit.model || "") } : null;
  } catch (e) {
    const msg = String((e && e.message) || e);
    return msg === "auth" || msg === "human check" ? { error: msg } : null;
  }
}, { conv, text, since }).catch(() => null);
`

// chatgptSendScript is a send (conv set) or a start (conv "") in mode, with model (a name or slug, "" for the page's
// current one): the page is loaded, the mode and model checked before anything is typed, the text sent and then read
// back from the conversation.
func chatgptSendScript(mode, conv, model, text string, at int64) string {
	args, _ := json.Marshal(map[string]any{"mode": mode, "conv": conv, "model": model, "text": text, "at": at})
	return fmt.Sprintf(`
const ARGS0 = %s;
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
let slug = "";
if (ARGS0.model) {
  const m = await __cgptResolve(work, ARGS0.model);
  if (!m) return { error: "model unavailable", cause: "unknown model" };
  if (m.error) return { error: m.error === "auth" || m.error === "human check" ? m.error : "not sent", cause: m.error };
  slug = m.slug;
  if (!work) {
    // Chat models are chosen by address; the page switches to chat mode for them.
    await __open(base + (base.includes("?") ? "&" : "?") + "model=" + encodeURIComponent(slug));
  } else {
    if (!ARGS0.conv && !(await __cgptSetMode("work"))) return { error: "mode" };
    // A model the picker already shows is left as it is (the owner's 默认 / Default set stays selected).
    if ((await __cgptState()).label !== slug) {
      const picked = await __cgptPickWork(m.title);
      if (picked !== "clicked") return { error: "model unavailable", cause: picked };
    }
  }
}
if (!ARGS0.conv && !(await __cgptSetMode(ARGS0.mode))) return { error: "mode" };
const label = await __cgptPickerLabel();
if (slug && label !== slug) return { error: "model unavailable", cause: "picker shows " + (label || "nothing") };
// The new conversation's id, wherever the page shows it first: its address (/c/<id>), the conversation_id the send's
// own answer streams back, or a link to it the sidebar did not have before the send. Work mode may keep its address
// for a while, so the address alone is not waited for.
const sidebarBefore = ARGS0.conv ? [] : await __cgptSidebarIDs();
if (!ARGS0.conv) await __cgptHookSends();
const startedAt = Date.now();
const typed = await __cgptType(ARGS0.text);
if (typed.error) return typed;
let conv = ARGS0.conv;
let via = conv ? "known" : "";
for (let i = 0; i < 40 && !conv; i++) {
  await new Promise(r => setTimeout(r, 1000));
  const seen = await __cgptNewConv(sidebarBefore);
  if (seen.id) { conv = seen.id; via = seen.via; }
}
if (!conv) return { sent: false, unknown: true, clicked: typed.clicked, cause: "no conversation" };
let found = null;
for (let i = 0; i < (ARGS0.conv ? 20 : 10) && !found; i++) {
  await new Promise(r => setTimeout(r, 1500));
  found = await __cgptFind(conv, ARGS0.text, startedAt);
  if (found && found.error) return { error: found.error, conversation: conv };
}
if (!found) {
  // A new conversation the page made for this send: sent, even before the message reads back.
  if (!ARGS0.conv) return { sent: true, clicked: typed.clicked, conversation: conv, via, model: label };
  return { sent: false, clicked: typed.clicked, conversation: conv, model: label };
}
return { sent: true, clicked: typed.clicked, conversation: conv, via, id: found.id, origin: found.origin, originKnown: true, model: found.model || label };
`, args, chatgptPageJS, dotsOrigin, challengeJS)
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
}

// chatgptError maps a send's or a start's error to the provider's.
func chatgptError(msg string) error {
	switch msg {
	case "model unavailable":
		return &provider.Error{Code: provider.CodeModelUnavailable}
	case "mode":
		return &provider.Error{Code: provider.CodeTaskMode}
	case "not sent":
		return &provider.Error{Code: provider.CodeUpstreamError, Retryable: true}
	}
	return dotsError(msg)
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
	if err := a.runSend(ctx, credential, chatgptSendScript(c.mode(), conv, strings.TrimSpace(msg.Model), text, time.Now().UnixMilli()), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.SendResult{}, err
		}
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(err)}, nil
	}
	switch r.Error {
	case "":
	case "auth", "human check", "model unavailable", "mode", "http 429", "not sent":
		// Refused before anything was typed (or nothing was typed): nothing went out.
		return provider.SendResult{}, chatgptError(r.Error)
	default:
		return provider.SendResult{Status: provider.Unconfirmed, Error: provider.CodeOf(chatgptError(r.Error))}, nil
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
	if err := a.runSend(ctx, credential, chatgptSendScript(c.mode(), "", strings.TrimSpace(opts.Model), text, started), &r); err != nil {
		var pe *provider.Error
		if errors.As(err, &pe) && pe.Code == provider.CodeAuthFailed || didNotRun(err) {
			return provider.RemoteSession{}, provider.SendResult{}, err
		}
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeStartUnconfirmed}
	}
	switch r.Error {
	case "":
	case "auth", "human check", "model unavailable", "mode", "http 429", "not sent":
		return provider.RemoteSession{}, provider.SendResult{}, chatgptError(r.Error)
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
		return provider.RemoteSession{}, provider.SendResult{}, &provider.Error{Code: provider.CodeTaskMode}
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
	return cat, nil
}

// readQuota is ChatGPT's own rate-limit windows, the same for every entry of the login (dots.go).
func (chatgptSite) readQuota(ctx context.Context, a *Adapter, credential string) ([]provider.QuotaReading, error) {
	return dotsSite{}.readQuota(ctx, a, credential)
}

var _ provider.EntrySiblings = (*Adapter)(nil)

// Siblings are the other entries of a Dots account's ChatGPT login (provider.EntrySiblings): ChatGPT Work and chat.
func (a *Adapter) Siblings() []string {
	if a.site.Provider == SiteDots.Provider {
		return []string{SiteChatGPTWork.Provider, SiteChatGPTChat.Provider}
	}
	return nil
}
