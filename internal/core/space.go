package core

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/nwverse/ensemble/internal/names"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

const (
	messagePage       = 50
	maxMessagePage    = 100
	sessionsListed    = 500
	searchLimit       = 20
	maxQuery          = 200
	previewChars      = 200
	localEchoWindowMs = 10 * 60_000
	historyMessages   = 40
	sendTimeout       = 2 * time.Minute
	minCredential     = 8
	maxCredential     = 8192
	maxDisplayName    = 80
)

// Space is one isolated set of accounts, sessions and credentials (spaces/<space>).
type Space struct {
	name  string
	club  *Club
	store store.Store
	vault vault.Vault

	mu             sync.Mutex
	groupsMu       sync.Mutex
	addMu          sync.Mutex
	asyncSyncMu    sync.Mutex
	asyncSyncQueue []string
	asyncSyncBusy  bool
	asyncSyncing   map[string]bool // queued or running, until that sync ends
	sshMu          sync.Mutex
	taskMachineMu  sync.Mutex
	modelsMu       sync.Mutex
	syncing        map[string]*flight[struct{}]
	bgSyncing      map[string]bool
	pollFailures   map[string]pollFailure
	refreshing     map[string]*flight[string]
	historySends   map[string]*historySend
	fetchedAt      map[string]int64
	readAt         map[string]int64 // when a sync last read each session's messages (fetchedAt also counts failed reads)
	lazyAt         map[string]int64 // when RefreshSession last started a refresh of each session
	lazyRuns       int              // refreshes RefreshSession started (tests)
	lazyAcctAt     map[string]int64 // when RefreshStaleAccounts last started a sync of each account
	watching       map[string]context.CancelFunc
	live           map[string]*liveEntry
	logins         map[string]*login
	quota          map[string]*quotaState
	quotaCheckedAt map[string]int64

	burstWrites       map[string][]int64
	burstReqSeen      map[string]int64
	consumedReqLeases map[string]consumedLeaseEntry
	consumedReqAAL    map[string]consumedLeaseEntry
	audits            []AuditEntry

	unread unreadClears // guarded by mu
}

func newSpace(name string, c *Club, st store.Store, v vault.Vault) *Space {
	return &Space{name: name, club: c, store: st, vault: v, syncing: map[string]*flight[struct{}]{},
		bgSyncing: map[string]bool{}, refreshing: map[string]*flight[string]{}, historySends: map[string]*historySend{}, fetchedAt: map[string]int64{}, readAt: map[string]int64{}, lazyAt: map[string]int64{}, lazyAcctAt: map[string]int64{}, watching: map[string]context.CancelFunc{},
		live: map[string]*liveEntry{}, logins: map[string]*login{}, quota: map[string]*quotaState{},
		quotaCheckedAt: map[string]int64{}}
}

// flight is one call others may join.
type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// join runs f once per key at a time: a second caller waits for the running one and gets its answer.
func join[T any](mu *sync.Mutex, m map[string]*flight[T], key string, f func() (T, error)) (T, error) {
	v, _, err := joinCtx(context.Background(), mu, m, key, f)
	return v, err
}

// joinCtx is join with context cancellation while waiting on an already-running flight, and reports whether this
// caller joined an existing flight rather than starting a fresh one.
func joinCtx[T any](ctx context.Context, mu *sync.Mutex, m map[string]*flight[T], key string, f func() (T, error)) (T, bool, error) {
	mu.Lock()
	if running := m[key]; running != nil {
		mu.Unlock()
		select {
		case <-running.done:
			return running.val, true, running.err
		case <-ctx.Done():
			var zero T
			return zero, true, ctx.Err()
		}
	}
	fl := &flight[T]{done: make(chan struct{})}
	m[key] = fl
	mu.Unlock()
	fl.val, fl.err = f()
	mu.Lock()
	delete(m, key)
	mu.Unlock()
	close(fl.done)
	return fl.val, false, fl.err
}

// Name is the space's name.
func (s *Space) Name() string { return s.name }

// Store is the space's store (for tests and tools that read it directly).
func (s *Space) Store() store.Store { return s.store }

func (s *Space) now() int64 { return s.club.now() }

func (s *Space) notify(keys []string) { s.club.publish(Event{Space: s.name, SessionKeys: keys}) }

func (s *Space) log() interface {
	Warn(string, ...any)
	Debug(string, ...any)
} {
	return s.club.opts.Log
}

func badInput(msg string) *protocol.Error {
	return protocol.Invalid(msg).Because(protocol.ReasonInvalidInput)
}

func noSession() *protocol.Error {
	return protocol.NotFound("no such session").Because(protocol.ReasonSessionNotFound)
}

func noAccount() *protocol.Error {
	return protocol.NotFound("no such account").Because(protocol.ReasonAccountNotFound)
}

// Status is agentsrc.status.
func (s *Space) Status(ctx context.Context) (protocol.StatusResult, error) {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return protocol.StatusResult{}, err
	}
	out := protocol.StatusResult{Enabled: true, Providers: s.club.opts.Registry.List(), Accounts: []protocol.Account{}}
	backends := s.assistantBackends(ctx)
	titles := titlesOf(accounts)
	for _, a := range accounts {
		pa, err := s.accountViewWithBackends(ctx, a, backends, titles)
		if err != nil {
			return protocol.StatusResult{}, err
		}
		out.Accounts = append(out.Accounts, pa)
	}
	if len(out.Accounts) == 0 {
		out.Setup = protocol.SetupNoAccounts
	}
	return out, nil
}

func (s *Space) accountView(ctx context.Context, a store.Account) (protocol.Account, error) {
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return protocol.Account{}, err
	}
	if !slices.ContainsFunc(accounts, func(x store.Account) bool { return x.AccountID == a.AccountID }) {
		accounts = append(accounts, a)
	}
	return s.accountViewWithBackends(ctx, a, s.assistantBackends(ctx), titlesOf(accounts))
}

// accountTitles are each account's display names as Persona and the pages show them (names.Distinct), in Chinese
// (names.Default) and English: the owner's own name as typed, else the provider's brand and the account's alias,
// numbered where two would read the same.
type accountTitles struct{ zh, en map[string]string }

func titlesOf(accounts []store.Account) accountTitles {
	in := make([]names.Account, 0, len(accounts))
	for _, a := range accounts {
		in = append(in, names.Account{ID: a.AccountID, Provider: a.Provider, Stored: a.DisplayName, Source: a.NameSource,
			CreatedAt: a.CreatedAt})
	}
	return accountTitles{zh: names.Distinct(names.Default, in), en: names.Distinct("en", in)}
}

func (s *Space) accountViewWithBackends(ctx context.Context, a store.Account, backends map[string]bool, titles accountTitles) (protocol.Account, error) {
	sessions, err := s.store.AccountSessions(ctx, a.AccountID)
	if err != nil {
		return protocol.Account{}, err
	}
	control, _ := ParseControl(a.AssistantControl)
	now := s.now()
	curModel, availModels, modelsCheckedAt := s.AccountModelCatalog(ctx, a.AccountID)
	return protocol.Account{AccountID: a.AccountID, Provider: a.Provider, DisplayName: cmp.Or(titles.zh[a.AccountID], names.Title(names.Default, a.Provider, a.DisplayName, a.NameSource)),
		DisplayNameEn: cmp.Or(titles.en[a.AccountID], names.Title("en", a.Provider, a.DisplayName, a.NameSource)),
		OwnerName:     ownerName(a),
		Email:         accountEmail(a),
		Status:        a.Status, ExternalAccountID: a.ExternalAccountID, LastSyncedAt: a.LastSyncedAt, LastError: a.LastError,
		SessionCount: len(sessions), AssistantControl: string(control), AssistantBackend: backends[a.AccountID],
		AssistantChat: s.hasAssistantChat(a.Provider),
		InboxOff:      s.InboxAccountsOff(ctx)[a.AccountID], ShowQuota: a.ShowQuota, QuotaDisplay: a.QuotaDisplay, Quota: s.quotaView(a, now),
		Usage:           s.accountUsage(ctx, a.AccountID, now),
		AvatarURL:       ownAvatar(sessions),
		DefaultModel:    s.AccountDefaultModel(ctx, a.AccountID),
		CurrentModel:    curModel,
		AvailableModels: availModels,
		ModelsCheckedAt: modelsCheckedAt}, nil
}

// googleAccountPrefix is, for the providers whose accounts are Google accounts of one browser (/u/<n>), the prefix of
// the ExternalAccountID before its e-mail.
var googleAccountPrefix = map[string]string{"gemini_tasks": "gemini:", "gemini_agent": "gemini_agent:", "aistudio": "aistudio:"}

// accountEmail is the account's email address when known: first from a shortened email alias (names.Email), and for
// Google accounts (Gemini, AI Studio) also from ExternalAccountID ("gemini:<email>", "aistudio:<email>") so legacy
// single-account rows, name+email titles and owner-renamed accounts still expose which Google account they belong to.
func accountEmail(a store.Account) string {
	if e := names.Email(a.Provider, a.DisplayName, a.NameSource); e != "" {
		return e
	}
	if prefix, ok := googleAccountPrefix[a.Provider]; ok {
		if e, ok := strings.CutPrefix(strings.TrimSpace(a.ExternalAccountID), prefix); ok {
			e = strings.ToLower(strings.TrimSpace(e))
			if strings.Contains(e, "@") && !strings.ContainsAny(e, " \t\n") {
				return e
			}
		}
	}
	return ""
}

// ownAvatar is the account's own picture as its service gave it: the one picture all its listed main conversations
// share (a Grok Bot account with one bot: that bot's avatar from the roster, kept on its sessions and refreshed by
// every successful sync). "" when they carry none or several different ones (bots of teammates, rooms): the account
// then shows its product's icon or its letters (names.Avatar).
func ownAvatar(sessions []store.Session) string {
	own := ""
	for _, r := range sessions {
		if r.IsHidden || r.Kind != protocol.KindMain || names.Avatar(names.Default, r.Provider, r.AvatarURL).Own == "" {
			continue
		}
		if own != "" && own != r.AvatarURL {
			return ""
		}
		own = r.AvatarURL
	}
	return own
}

// Sessions is agentsrc.sessions.
func (s *Space) Sessions(ctx context.Context) (protocol.SessionsResult, error) {
	rows, err := s.store.Sessions(ctx, sessionsListed)
	if err != nil {
		return protocol.SessionsResult{}, err
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return protocol.SessionsResult{}, err
	}
	quotas := map[string]*protocol.Quota{}
	now := s.now()
	for _, a := range accounts {
		quotas[a.AccountID] = s.quotaView(a, now)
	}
	out := protocol.SessionsResult{Sessions: make([]protocol.Session, 0, len(rows))}
	for _, r := range rows {
		v := sessionView(r)
		v.Quota = quotas[r.AccountID]
		out.Sessions = append(out.Sessions, v)
	}
	return out, nil
}

// Session is one session as Sessions lists it, looked up by its key with no listing limit: one of a listed account,
// not hidden. ok is false when there is no such session.
func (s *Space) Session(ctx context.Context, key string) (protocol.Session, bool, error) {
	r, ok, err := s.store.Session(ctx, key)
	if err != nil || !ok || r.IsHidden {
		return protocol.Session{}, false, err
	}
	v := sessionView(r)
	if a, ok, err := s.store.Account(ctx, r.AccountID); err == nil && ok {
		v.Quota = s.quotaView(a, s.now())
	}
	return v, true, nil
}

// NormalizeSessionStatus maps a provider's raw session status (such as Gemini MaZiqc's "running", "waiting", "ready")
// to the canonical protocol run status ("running", "waiting", "idle", or "" when unknown).
func NormalizeSessionStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running", "in_progress", "working":
		return protocol.SessionStatusRunning
	case "waiting", "waiting_for_user", "needs_attention", "pending_confirmation":
		return protocol.SessionStatusWaiting
	case "ready", "idle", "done", "completed":
		return protocol.SessionStatusIdle
	default:
		return ""
	}
}

func sessionView(r store.Session) protocol.Session {
	status := NormalizeSessionStatus(r.Ref["status"])
	var pendingSummary, pendingFP string
	if status == protocol.SessionStatusWaiting {
		pendingSummary = strings.TrimSpace(r.Ref["pending_action_summary"])
		pendingFP = strings.TrimSpace(r.Ref["pending_action_fingerprint"])
	}
	v := protocol.Session{SessionKey: r.SessionKey, AccountID: r.AccountID, Provider: r.Provider, Title: r.Title,
		Kind: r.Kind, ParentSessionKey: r.ParentSessionKey, CanSend: r.CanSend, UnreadCount: r.UnreadCount,
		RankTimeMs: r.RankTimeMs, AvatarURL: sessionAvatar(r), PreviewText: prefix16(r.PreviewText, previewChars),
		PreviewIsMine: r.PreviewIsMine, OnTopRankTimeMs: r.OnTopRankTimeMs, Model: strings.TrimSpace(r.Ref["model"]),
		Status: status, PendingActionSummary: pendingSummary, PendingActionFingerprint: pendingFP}
	if status != protocol.SessionStatusRunning && status != protocol.SessionStatusWaiting {
		v.LastTurnError = strings.TrimSpace(r.Ref["last_turn_error"])
	}
	for _, t := range SessionTasks(r.Ref) {
		v.BackgroundTasks = append(v.BackgroundTasks, protocol.BackgroundTask{ID: t.ID, Title: t.Title, Status: t.Status,
			Active: provider.TaskActive(t.Status), URL: t.URL})
	}
	if r.PlatformUnreadKnown {
		n := r.PlatformUnread
		v.PlatformUnreadCount, v.PlatformUnreadAtMs = &n, r.PlatformUnreadAt
	}
	return v
}

// sessionAvatar is a conversation's picture on Persona's Agents page (agentsrc.sessions avatarUrl, which the hub
// fetches or decodes and draws), in names.Avatar's order: the agent's own picture as its service listed it, else the
// official icon of its product (an https address or bundled mark PNG data URL, with nothing of the account in it).
// Without either it stays empty and Persona draws the title's first letter: a plain letter tile, as a data URL on every
// row, would weigh several kilobytes a row.
func sessionAvatar(r store.Session) string {
	p := names.Avatar(names.Default, r.Provider, r.AvatarURL)
	if p.Own != "" {
		return p.Own
	}
	return names.ProductAvatar(r.Provider)
}

// prefix16 is the first n UTF-16 code units of s, as the gateway's JavaScript cuts a preview.
func prefix16(s string, n int) string {
	if len(s) <= n {
		return s
	}
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

func (s *Space) requireSession(ctx context.Context, key string) (store.Session, error) {
	if key == "" {
		return store.Session{}, badInput("session_key is required")
	}
	sess, ok, err := s.store.Session(ctx, key)
	if err != nil {
		return store.Session{}, err
	}
	if !ok {
		return store.Session{}, noSession()
	}
	return sess, nil
}

func (s *Space) requireAccount(ctx context.Context, id string) (store.Account, error) {
	if id == "" {
		return store.Account{}, badInput("account_id is required")
	}
	a, ok, err := s.store.Account(ctx, id)
	if err != nil {
		return store.Account{}, err
	}
	if !ok {
		return store.Account{}, noAccount()
	}
	return a, nil
}

// Messages is agentsrc.messages.
func (s *Space) Messages(ctx context.Context, p protocol.MessagesParams) (protocol.MessagePage, error) {
	sess, err := s.requireSession(ctx, p.SessionKey)
	if err != nil {
		return protocol.MessagePage{}, err
	}
	var before *store.Cursor
	if p.Cursor != "" {
		c, ok := decodeCursor(p.Cursor)
		if !ok {
			return protocol.MessagePage{}, protocol.Invalid("invalid cursor").Because(protocol.ReasonInvalidCursor)
		}
		before = &c
	}
	if p.Limit < 0 {
		return protocol.MessagePage{}, badInput("limit must not be negative")
	}
	limit := p.Limit
	if limit == 0 {
		limit = messagePage
	}
	limit = min(limit, maxMessagePage)
	rows, hasMore, err := s.store.Messages(ctx, sess.SessionKey, limit, before)
	if err != nil {
		return protocol.MessagePage{}, err
	}
	view := sessionView(sess)
	page := protocol.MessagePage{Session: &view, Messages: make([]protocol.Message, 0, len(rows)), HasMore: hasMore}
	for _, r := range rows {
		page.Messages = append(page.Messages, protocol.Message{ExternalID: r.ExternalID, SessionKey: r.SessionKey,
			Role: r.Role, Blocks: nonNil(r.Blocks), CreateTimeMs: r.CreateTimeMs, Position: r.Position})
	}
	if hasMore && len(rows) > 0 {
		page.NextCursor = encodeCursor(rows[0])
	}
	local, err := s.store.LocalMessages(ctx, sess.SessionKey, s.now()-localEchoWindowMs)
	if err != nil {
		return protocol.MessagePage{}, err
	}
	page.Messages = mergeLocal(page.Messages, pageLocal(local, rows, hasMore, before))
	return page, nil
}

// pageLocal is the part of the sends not echoed yet (oldest first) that belongs to a page of stored rows (oldest
// first): those from the page's oldest row's time on (or from the start, on the last page) and, on a page asked
// for before a cursor, before the cursor's time. Each send so shows on exactly one page, in time with the stored
// messages around it, however old it is: a failed send of last week is not the newest message. A send the owner
// cancelled (agentsrc.delete_message) is not shown at all.
func pageLocal(local []store.Outbox, rows []store.Message, hasMore bool, before *store.Cursor) []store.Outbox {
	var out []store.Outbox
	for _, o := range local {
		switch {
		case o.Status == protocol.LocalFailed && o.LastError == CodeCancelled:
		case hasMore && len(rows) > 0 && o.CreatedAt < rows[0].CreateTimeMs:
		case before != nil && o.CreatedAt >= before.CreateTimeMs:
		default:
			out = append(out, o)
		}
	}
	return out
}

// mergeLocal puts the sends (oldest first) among msgs (oldest first) by time; a send goes after the stored messages
// of its own millisecond.
func mergeLocal(msgs []protocol.Message, local []store.Outbox) []protocol.Message {
	if len(local) == 0 {
		return msgs
	}
	out := make([]protocol.Message, 0, len(msgs)+len(local))
	i := 0
	for _, o := range local {
		for i < len(msgs) && msgs[i].CreateTimeMs <= o.CreatedAt {
			out = append(out, msgs[i])
			i++
		}
		out = append(out, listedLocalMessage(o))
	}
	return append(out, msgs[i:]...)
}

// CodeCancelled is the error code of a send the owner cancelled before it went out (agentsrc.delete_message).
const CodeCancelled = "CANCELLED"

// listedLocalMessage is a send as agentsrc.messages lists it. A failed one carries, besides local.status "failed",
// a second text block that says so: an app that does not read local.status yet (or a hub that drops local.error)
// still shows it as not sent rather than as a message waiting for its answer.
func listedLocalMessage(o store.Outbox) protocol.Message {
	m := localMessage(o)
	if o.Status == protocol.LocalFailed {
		m.Blocks = append(m.Blocks, protocol.Block{Type: "text", Kind: SendFailedNoticeKind, Text: SendFailedNotice(o.LastError)})
	}
	return m
}

// SendFailedNoticeKind is the Kind of the block listedLocalMessage adds to a failed send.
const SendFailedNoticeKind = "send_failed"

// SendFailedNotice is the words of a failed send's notice block.
func SendFailedNotice(code string) string {
	why := failedSendWhy(code)
	if why != "" {
		why = "（" + why + "）"
	}
	return "⚠️ 发送失败：这条消息没有发出去，对方没有收到" + why + "。可以重新发送，或删除这条。"
}

// failedSendWhy is a failed send's error code in a few words, with the code itself.
func failedSendWhy(code string) string {
	words := map[string]string{
		provider.CodeNotFound:      "当时找不到这个会话",
		"NOT_PAIRED":               "账号没有连接",
		provider.CodeAuthFailed:    "账号登录失效",
		provider.CodeHumanCheck:    "网站要求人工验证",
		provider.CodeDriveAccess:   "Google AI Studio 还没获准访问 Google Drive",
		provider.CodeRateLimited:   "发送太频繁或额度用完",
		provider.CodeUpstreamError: "对方服务出错",
		provider.CodeBrowserBusy:   "浏览器正忙",
		"HISTORY_UNAVAILABLE":      "读不到会话历史",
		CodeUnconfirmedSettled:     "发出后一直没能确认送达，会话里也没有它",
	}[code]
	switch {
	case code == "":
		return ""
	case words == "":
		return "错误码 " + code
	default:
		return words + "，错误码 " + code
	}
}

func nonNil(b []protocol.Block) []protocol.Block {
	if b == nil {
		return []protocol.Block{}
	}
	return b
}

func encodeCursor(m store.Message) string {
	b, _ := json.Marshal([]any{m.CreateTimeMs, m.Position, m.ExternalID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(v string) (store.Cursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(v, "="))
	if err != nil {
		return store.Cursor{}, false
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) != 3 {
		return store.Cursor{}, false
	}
	var c store.Cursor
	if json.Unmarshal(parts[0], &c.CreateTimeMs) != nil || json.Unmarshal(parts[1], &c.Position) != nil ||
		json.Unmarshal(parts[2], &c.ExternalID) != nil {
		return store.Cursor{}, false
	}
	return c, true
}

func localMessage(o store.Outbox) protocol.Message {
	return protocol.Message{ExternalID: "local:" + o.ClientID, SessionKey: o.SessionKey, Role: protocol.RoleUser,
		Blocks: []protocol.Block{protocol.TextBlock(o.Text)}, CreateTimeMs: o.CreatedAt,
		Local: &protocol.Local{ClientID: o.ClientID, Status: o.Status, Error: o.LastError}}
}

// Send is agentsrc.send: it writes the outbox row, then hands it to the provider once. The same client_id again
// answers the row as it is and sends nothing. A send whose outcome is unknown stays unconfirmed and is never sent
// again on its own.
func (s *Space) Send(ctx context.Context, p protocol.SendParams) (protocol.Message, error) {
	text := strings.TrimSpace(p.Text)
	switch {
	case p.SessionKey == "":
		return protocol.Message{}, badInput("session_key is required")
	case !ValidClientID(p.ClientID):
		return protocol.Message{}, badInput("client_id must be a UUID")
	case text == "":
		return protocol.Message{}, badInput("text is required")
	case len(utf16.Encode([]rune(text))) > protocol.MaxText:
		return protocol.Message{}, badInput(fmt.Sprintf("text is longer than %d characters", protocol.MaxText))
	}
	explicitModel, err := ValidateModelName(p.Model)
	if err != nil {
		return protocol.Message{}, err
	}
	sess, err := s.requireSession(ctx, p.SessionKey)
	if err != nil {
		return protocol.Message{}, err
	}
	if !sess.CanSend {
		return protocol.Message{}, protocol.Conflict("this session is read-only").Because(protocol.ReasonSessionReadOnly)
	}
	acct, err := s.requireAccount(ctx, sess.AccountID)
	if err != nil {
		return protocol.Message{}, err
	}
	if acct.Status == protocol.AccountPaused {
		return protocol.Message{}, protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	now := s.now()
	// Check idempotency before the model-capability and quota guards so retrying an already-enqueued client_id returns
	// the existing row (or CLIENT_ID_IN_USE) even if provider settings or allowance changed since then.
	if existing, ok, err := s.store.Outbox(ctx, p.ClientID); err != nil {
		return protocol.Message{}, err
	} else if ok {
		if existing.SessionKey != sess.SessionKey {
			return protocol.Message{}, protocol.Conflict("client_id is in use in another session").Because(protocol.ReasonClientIDInUse)
		}
		return localMessage(existing), nil
	}
	effectiveModel := explicitModel
	if effectiveModel == "" {
		effectiveModel = s.AccountDefaultModel(ctx, sess.AccountID)
	}
	if effectiveModel != "" {
		adapter, ok := s.club.opts.Registry.Get(sess.Provider)
		if !ok || !provider.SupportsModels(adapter) {
			return protocol.Message{}, protocol.Unsupported("this provider does not support selecting a model").
				Because(provider.CodeModelUnavailable)
		}
	}
	if q := s.quotaView(acct, now); quotaBlocksSend(q, now) {
		return protocol.Message{}, protocol.Conflict(exhaustedSendMessage(acct, q, now)).Because(protocol.ReasonQuotaExhausted)
	}
	row, inserted, err := s.store.EnqueueOutbox(ctx, store.Outbox{ClientID: p.ClientID, SessionKey: sess.SessionKey,
		AccountID: sess.AccountID, Text: text, CreatedAt: now})
	if err != nil {
		return protocol.Message{}, err
	}
	if !inserted {
		if row.SessionKey != sess.SessionKey {
			return protocol.Message{}, protocol.Conflict("client_id is in use in another session").Because(protocol.ReasonClientIDInUse)
		}
		return localMessage(row), nil
	}
	if err := s.store.MarkRead(ctx, sess.SessionKey, now); err != nil {
		return protocol.Message{}, err
	}
	s.noteEnsembleRead(ctx, sess, now)
	settled := s.dispatchWithModel(ctx, row, sess, effectiveModel)
	s.notify([]string{sess.SessionKey})
	adapter, _ := s.club.opts.Registry.Get(sess.Provider)
	switch settled.Status {
	case protocol.LocalSent:
		if !wantsHistory(adapter) {
			s.followUp(sess)
			s.watchReply(sess)
		}
	case protocol.LocalUnconfirmed:
		s.confirmLater(settled, sess)
	}
	return localMessage(settled), nil
}

func wantsHistory(a provider.Adapter) bool {
	h, ok := provider.As[provider.HistoryWanter](a, provider.CapHistory)
	return ok && h.WantsHistory()
}

type historySend struct {
	mu    sync.Mutex
	users int // holders and waiters, guarded by Space.mu
}

// lockHistorySend keeps a stateless session's history read, send and store in one sequence.
// Keep the same lock until all waiters are done, then release the map entry.
func (s *Space) lockHistorySend(key string) func() {
	s.mu.Lock()
	active := s.historySends[key]
	if active == nil {
		active = &historySend{}
		s.historySends[key] = active
	}
	active.users++
	s.mu.Unlock()

	active.mu.Lock()
	return func() {
		active.mu.Unlock()
		s.mu.Lock()
		active.users--
		if active.users == 0 {
			delete(s.historySends, key)
		}
		s.mu.Unlock()
	}
}

// dispatch claims a pending row and hands it to the provider once.
func (s *Space) dispatch(ctx context.Context, row store.Outbox, sess store.Session) store.Outbox {
	return s.dispatchWithModel(ctx, row, sess, "")
}

func (s *Space) dispatchWithModel(ctx context.Context, row store.Outbox, sess store.Session, model string) store.Outbox {
	adapter, _ := s.club.opts.Registry.Get(sess.Provider)
	if wantsHistory(adapter) {
		unlock := s.lockHistorySend(sess.SessionKey)
		defer unlock()
	}

	// The send outlives a caller that hangs up: its outcome must still be recorded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
	defer cancel()
	claimed, ok, err := s.store.ClaimOutbox(ctx, row.ClientID, s.now())
	if err != nil || !ok {
		if cur, found, _ := s.store.Outbox(ctx, row.ClientID); found {
			return cur
		}
		return row
	}
	ctx = provider.WithBrowserCheckpoint(ctx)
	status, code := s.attempt(ctx, claimed, sess, model)
	if err := s.store.SettleOutbox(ctx, claimed.ClientID, status, code, s.now()); err != nil {
		s.log().Warn("settle outbox failed", "space", s.name, "err", err)
	} else if status == protocol.LocalSent && strings.TrimSpace(sess.ExternalID) != "" && sess.SessionKey == claimed.SessionKey {
		s.closeBrowserAfterCheckpoint(ctx, adapter, sess.AccountID)
	}
	claimed.Status, claimed.LastError = status, code
	return claimed
}

func (s *Space) closeBrowserAfterCheckpoint(ctx context.Context, adapter provider.Adapter, account string) {
	b, ok := adapter.(interface{ CloseAfterCheckpoint(context.Context, string) })
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if cred, found, err := s.vault.Get(ctx, account); found && err == nil {
		_ = s.withBrowserOp(ctx, adapter, cred, account, true, func() error { b.CloseAfterCheckpoint(ctx, cred); return nil })
	}
}

// attempt is one send at the provider: sent, unconfirmed or failed, and an error code.
func (s *Space) attempt(ctx context.Context, row store.Outbox, sess store.Session, model string) (string, string) {
	adapter, ok := s.club.opts.Registry.Get(sess.Provider)
	cred, found, err := s.vault.Get(ctx, sess.AccountID)
	if !ok || err != nil || !found {
		return protocol.LocalFailed, "NOT_PAIRED"
	}
	var sc provider.SendContext
	if wantsHistory(adapter) {
		if sc.History, err = s.history(ctx, sess.SessionKey); err != nil {
			return protocol.LocalFailed, "HISTORY_UNAVAILABLE"
		}
	}
	if model == "" && provider.SupportsModels(adapter) {
		model = s.AccountDefaultModel(ctx, sess.AccountID)
	}
	ref := provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref}
	msg := provider.Outgoing{ClientID: row.ClientID, Text: row.Text, Model: model}
	checkGroup := func() error {
		if ctx.Value(groupAnswerKey{}) == nil {
			return nil
		}
		if check, ok := ctx.Value(groupAuthorizationKey{}).(func(context.Context) error); ok {
			if err := check(ctx); err != nil {
				return &provider.Error{Code: "GROUP_AUTH_REVOKED"}
			}
		}
		if !s.groupMemberOK(ctx, GroupMember{Account: row.AccountID, Session: row.SessionKey}) {
			return &provider.Error{Code: "GROUP_RECIPIENT_UNAVAILABLE"}
		}
		return nil
	}
	var res provider.SendResult
	err = s.withBrowserOp(ctx, adapter, cred, sess.AccountID, true, func() error {
		var serr error
		if err := checkGroup(); err != nil {
			return err
		}
		res, serr = adapter.Send(ctx, cred, ref, msg, sc)
		return serr
	})
	if provider.CodeOf(err) == provider.CodeAuthFailed {
		// A refused credential never reached the agent: one retry with a fresh one, same client id.
		if fresh := s.refresh(ctx, sess.AccountID, adapter, cred); fresh != "" {
			err = s.withBrowserOp(ctx, adapter, fresh, sess.AccountID, true, func() error {
				var serr error
				if err := checkGroup(); err != nil {
					return err
				}
				res, serr = adapter.Send(ctx, fresh, ref, msg, sc)
				return serr
			})
		}
	}
	s.observe(sess.AccountID, err)
	if err != nil {
		if !provider.IsRefusal(err) {
			return protocol.LocalUnconfirmed, "SEND_UNCONFIRMED"
		}
		code := provider.CodeOf(err)
		if code == provider.CodeAuthFailed || code == provider.CodeHumanCheck || code == provider.CodeDriveAccess {
			st := protocol.AccountError
			_ = s.store.UpdateAccount(ctx, sess.AccountID, store.AccountPatch{Status: &st, PreservePaused: true, LastError: &code}, s.now())
		}
		return protocol.LocalFailed, code
	}
	s.noteQuota(sess.AccountID, res.Quota)
	if usedModel := sanitizeModelText(res.Model, maxModelName); usedModel != "" {
		s.noteCurrentModel(ctx, sess.AccountID, usedModel)
		if cur, ok, err := s.store.Session(ctx, sess.SessionKey); err == nil && ok && cur.Ref["model"] != usedModel {
			ref := make(map[string]string, len(cur.Ref)+1)
			for k, v := range cur.Ref {
				ref[k] = v
			}
			ref["model"] = usedModel
			cur.Ref = ref
			_, _ = s.store.UpsertSessions(ctx, []store.Session{cur}, s.now())
		}
	}
	switch res.Status {
	case provider.Sent:
		groupAnswer(ctx, res, row.Text)
		if ctx.Value(groupAnswerKey{}) != nil && sess.Provider == "gemini_tasks" && res.ExternalID != "" {
			if err := s.bindGroupTurn(ctx, row, res.ExternalID); err != nil {
				s.log().Warn("group turn unavailable")
			}
		}
		if len(res.Messages) > 0 {
			if _, err := s.store.UpsertMessages(ctx, sess.SessionKey, storeMessages(sess.SessionKey, res.Messages, 0), s.now()); err != nil {
				s.log().Warn("store answered messages failed", "space", s.name, "err", err)
			}
		}
		return protocol.LocalSent, ""
	case provider.Unconfirmed:
		return protocol.LocalUnconfirmed, cmpOr(res.Error, "SEND_UNCONFIRMED")
	}
	return protocol.LocalUnconfirmed, "SEND_UNCONFIRMED"
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// refresh swaps a refused credential once, shared by every caller that hit it: when another caller already stored
// a fresh one that is answered; a refused refresh answers "".
func (s *Space) refresh(ctx context.Context, accountID string, adapter provider.Adapter, used string) string {
	r, ok := provider.As[provider.CredentialRefresher](adapter, provider.CapCredentialRefresh)
	if !ok {
		return ""
	}
	fresh, _ := join(&s.mu, s.refreshing, accountID, func() (string, error) {
		if stored, found, err := s.vault.Get(ctx, accountID); err == nil && found && stored != used {
			return stored, nil
		}
		fresh, err := r.RefreshCredential(ctx, used)
		s.observe(accountID, err)
		if err != nil || fresh == "" {
			return "", err
		}
		if err := s.vault.Put(ctx, accountID, fresh); err != nil {
			return "", err
		}
		return fresh, nil
	})
	return fresh
}

// history is the stored turns a provider without its own transcript is sent: text blocks only.
func (s *Space) history(ctx context.Context, key string) ([]provider.Turn, error) {
	rows, _, err := s.store.Messages(ctx, key, historyMessages, nil)
	if err != nil {
		return nil, err
	}
	var out []provider.Turn
	for _, m := range rows {
		if m.Role != protocol.RoleUser && m.Role != protocol.RoleAssistant {
			continue
		}
		parts := make([]string, len(m.Blocks))
		for i, b := range m.Blocks {
			if b.Type == "text" {
				parts[i] = b.Text
			}
		}
		if t := strings.TrimSpace(strings.Join(parts, "\n")); t != "" {
			out = append(out, provider.Turn{Role: m.Role, Text: t})
		}
	}
	return out, nil
}

// storeMessages are a provider's messages as stored; one without a time takes fallbackMs (the session's activity
// time), else the store keeps its first-seen time.
// storeMessages are a page's messages for the store. A message without a time of its own is recorded, the first time
// the store sees it, at firstSeenMs (the session's activity as its list gave it; 0: the time of the write), and keeps
// that time afterwards: the estimate is never written over a time already recorded.
func storeMessages(key string, in []provider.RemoteMessage, firstSeenMs int64) []store.Message {
	out := make([]store.Message, len(in))
	for i, m := range in {
		out[i] = store.Message{SessionKey: key, ExternalID: m.ExternalID, Role: m.Role, Blocks: m.Blocks,
			CreateTimeMs: m.CreateTimeMs, Position: m.Position, FirstSeenMs: firstSeenMs}
	}
	return out
}

// followUp reads the session again at the follow-up delays, to pick up the agent's answer.
func (s *Space) followUp(sess store.Session) {
	for _, d := range s.club.opts.FollowUps {
		if sess.Provider != "gemini_tasks" && sess.Provider != "gemini_agent" {
			s.club.after(d, func() { s.sync(s.club.ctx, sess.AccountID, sess.SessionKey) })
			continue
		}
		delay := d
		// Deterministic, bounded spread avoids a burst of Gemini tab opens without changing short test/operator timers.
		if d >= 4*time.Second {
			var key uint32 = 2166136261
			for i := range len(sess.SessionKey) {
				key = (key ^ uint32(sess.SessionKey[i])) * 16777619
			}
			delay += time.Duration(key%751) * time.Millisecond
		}
		s.club.after(delay, func() {
			ctx, cancel := context.WithTimeout(s.club.ctx, 60*time.Second)
			defer cancel()
			s.sync(ctx, sess.AccountID, sess.SessionKey)
		})
	}
}

// watchReply, while a reply is awaited, reads the session as soon as a provider that can push (Grok Bot's
// transcript watch) says it changed, instead of at the next follow-up. One watch per session, closed when the agent
// goes idle after a change, after the watch limit, or when the club closes; the follow-ups stay as the fallback.
func (s *Space) watchReply(sess store.Session) {
	adapter, _ := s.club.opts.Registry.Get(sess.Provider)
	w, ok := provider.As[provider.Watcher](adapter, provider.CapWatch)
	if !ok || s.club.opts.WatchLimit < 0 {
		return
	}
	s.mu.Lock()
	if _, running := s.watching[sess.SessionKey]; running {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(s.club.ctx, s.club.opts.WatchLimit)
	s.watching[sess.SessionKey] = cancel
	s.mu.Unlock()
	s.club.goTracked(func() {
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.watching, sess.SessionKey)
			s.mu.Unlock()
		}()
		cred, found, err := s.vault.Get(ctx, sess.AccountID)
		if err != nil || !found {
			return
		}
		changed := false
		err = w.Watch(ctx, cred, provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref}, func(e provider.WatchEvent) bool {
			if ctx.Err() != nil {
				return false
			}
			if e == provider.WatchChanged {
				changed = true
				s.sync(context.WithoutCancel(ctx), sess.AccountID, sess.SessionKey)
				return true
			}
			return !changed
		})
		if err != nil && ctx.Err() == nil {
			s.observe(sess.AccountID, err)
			s.log().Warn("watch failed", "space", s.name, "provider", sess.Provider, "code", provider.CodeOf(err))
		}
	})
}

// confirmLater asks the provider, read-only, whether an unconfirmed send arrived. The message itself is never sent
// again.
func (s *Space) confirmLater(row store.Outbox, sess store.Session) {
	adapter, _ := s.club.opts.Registry.Get(sess.Provider)
	if _, ok := provider.As[provider.SendConfirmer](adapter, provider.CapConfirmSend); !ok {
		return
	}
	for _, d := range s.club.opts.FollowUps {
		s.club.after(d, func() { s.confirm(s.club.ctx, row.ClientID, sess) })
	}
}

func (s *Space) confirm(ctx context.Context, clientID string, sess store.Session) {
	row, ok, err := s.store.Outbox(ctx, clientID)
	if err != nil || !ok || row.Status != protocol.LocalUnconfirmed {
		return
	}
	adapter, _ := s.club.opts.Registry.Get(sess.Provider)
	c, isConfirmer := provider.As[provider.SendConfirmer](adapter, provider.CapConfirmSend)
	cred, found, err := s.vault.Get(ctx, sess.AccountID)
	if !isConfirmer || err != nil || !found {
		return
	}
	answer, err := c.ConfirmSend(ctx, cred, provider.SessionRef{ExternalID: sess.ExternalID, Ref: sess.Ref}, clientID)
	s.observe(sess.AccountID, err)
	if err != nil {
		s.log().Warn("send confirmation failed", "space", s.name, "provider", sess.Provider, "code", provider.CodeOf(err))
		return
	}
	if answer.Status == provider.ConfirmUnknown {
		return
	}
	status, code := protocol.LocalSent, ""
	if answer.Status == provider.ConfirmFailed {
		status, code = protocol.LocalFailed, answer.Error
	}
	if changed, _ := s.store.ConfirmOutbox(ctx, clientID, status, code, s.now()); changed {
		s.notify([]string{sess.SessionKey})
		if status == protocol.LocalFailed {
			row.Status, row.LastError = status, code
			s.sendFailed(row)
		}
		if status == protocol.LocalSent {
			s.sync(ctx, sess.AccountID, sess.SessionKey)
		}
	}
}

// recover runs when a space opens: claimed sends become unconfirmed (asked about later, never resent); pending ones,
// which never reached a provider, go out.
func (s *Space) recover(ctx context.Context) error {
	abandoned, err := s.store.AbandonClaimedOutbox(ctx, s.now())
	if err != nil {
		return err
	}
	var keys []string
	for _, row := range abandoned {
		if sess, ok, _ := s.store.Session(ctx, row.SessionKey); ok {
			s.confirmLater(row, sess)
		}
		keys = append(keys, row.SessionKey)
	}
	pending, err := s.store.PendingOutbox(ctx)
	if err != nil {
		return err
	}
	for _, row := range pending {
		// A group approval is one-shot. Crashing before claim never authorizes replay.
		if _, group, err := s.store.Setting(ctx, groupTaskKey+row.ClientID); err != nil {
			return err
		} else if group {
			if _, err := s.store.CancelOutbox(ctx, row.ClientID, row.SessionKey, s.now()); err != nil {
				return err
			}
			continue
		}
		if sess, ok, _ := s.store.Session(ctx, row.SessionKey); ok {
			if settled := s.dispatch(ctx, row, sess); settled.Status == protocol.LocalFailed {
				s.sendFailed(settled)
			}
			keys = append(keys, row.SessionKey)
		}
	}
	if len(keys) > 0 {
		s.notify(keys)
	}
	return nil
}

// sendFailed tells Options.SendFailed of row, a send that failed with nobody waiting for its answer.
func (s *Space) sendFailed(row store.Outbox) {
	s.log().Warn("send failed after its answer", "space", s.name, "session", row.SessionKey, "code", row.LastError)
	if f := s.club.sendFailed.Load(); f != nil {
		(*f)(s.name, row)
	}
}

// Recover reruns outbox recovery (what opening a space does after a restart).
func (s *Space) Recover(ctx context.Context) error { return s.recover(ctx) }

// DeleteMessage is agentsrc.delete_message: it cancels a send that has not gone out yet, and removes one that failed
// (what club.outbox.dismiss does), so the app's Delete on a failed message takes it out of the chat. A send already
// cancelled, sent or still unconfirmed is refused.
func (s *Space) DeleteMessage(ctx context.Context, p protocol.DeleteMessageParams) error {
	if p.ClientID == "" {
		return badInput("client_id is required")
	}
	sess, err := s.requireSession(ctx, p.SessionKey)
	if err != nil {
		return err
	}
	ok, err := s.store.CancelOutbox(ctx, p.ClientID, sess.SessionKey, s.now())
	if err != nil {
		return err
	}
	if !ok {
		if row, found, err := s.store.Outbox(ctx, p.ClientID); err != nil {
			return err
		} else if found && row.SessionKey == sess.SessionKey && row.Status == protocol.LocalFailed && row.LastError != CodeCancelled {
			if ok, err = s.store.DismissOutbox(ctx, p.ClientID, sess.SessionKey); err != nil {
				return err
			}
		}
	}
	if !ok {
		return protocol.Conflict("no pending send with that client_id").Because(protocol.ReasonNotPending)
	}
	s.notify([]string{sess.SessionKey})
	return nil
}

// DismissOutbox is club.outbox.dismiss: it removes a failed send, releasing its client id.
func (s *Space) DismissOutbox(ctx context.Context, p protocol.OutboxParams) error {
	if p.ClientID == "" {
		return badInput("client_id is required")
	}
	sess, err := s.requireSession(ctx, p.SessionKey)
	if err != nil {
		return err
	}
	ok, err := s.store.DismissOutbox(ctx, p.ClientID, sess.SessionKey)
	if err != nil {
		return err
	}
	if !ok {
		return protocol.Conflict("no failed send with that client_id").Because(protocol.ReasonNotPending)
	}
	s.notify([]string{sess.SessionKey})
	return nil
}

// MarkRead is agentsrc.mark_read.
func (s *Space) MarkRead(ctx context.Context, p protocol.MarkReadParams) error {
	sess, err := s.requireSession(ctx, p.SessionKey)
	if err != nil {
		return err
	}
	now := s.now()
	if err := s.store.MarkRead(ctx, sess.SessionKey, now); err != nil {
		return err
	}
	s.noteEnsembleRead(ctx, sess, now)
	s.notify([]string{sess.SessionKey})
	return nil
}

// Search is agentsrc.search.
func (s *Space) Search(ctx context.Context, p protocol.SearchParams) (protocol.SearchResult, error) {
	q := strings.TrimSpace(p.Q)
	if r := []rune(q); len(r) > maxQuery {
		q = string(r[:maxQuery])
	}
	hits, err := s.store.Search(ctx, q, searchLimit)
	if err != nil {
		return protocol.SearchResult{}, err
	}
	if hits == nil {
		hits = []protocol.SearchHit{}
	}
	return protocol.SearchResult{Hits: hits}, nil
}

func (s *Space) adapter(name string) (provider.Adapter, error) {
	adapter, ok := s.club.opts.Registry.Get(name)
	if ok {
		return adapter, nil
	}
	if s.club.opts.Registry.IsKnown(name) {
		return nil, protocol.Unsupported(fmt.Sprintf("provider %s is not available in this build", name)).
			Because(protocol.ReasonProviderUnavailable)
	}
	return nil, badInput(fmt.Sprintf("unknown provider %q", name))
}

func verifyError(err error) error {
	if provider.IsRefusal(err) {
		code := provider.CodeOf(err)
		if code == provider.CodeHumanCheck {
			return protocol.Invalid("the site asks for a human verification before it lets the browser in: " + code).Because(code)
		}
		return protocol.Invalid("the provider refused the credential: " + code).Because(code)
	}
	if code := provider.CodeOf(err); code == provider.CodeBrowserBusy {
		return protocol.Failure(code, "browser is busy or timed out").Because(code)
	}
	return protocol.Failure("SYNC_FAILED", "verify failed")
}

func checkCredential(cred string) error {
	if len(cred) < minCredential || len(cred) > maxCredential {
		return badInput("credential must be 8 to 8192 characters")
	}
	return nil
}

// pairingAliaser is an adapter that names an account better than Verify's own answer does, with requests Verify
// leaves out (an import verifies with one request per account): Grok Bot's only bot.
type pairingAliaser interface {
	PairingAlias(ctx context.Context, credential string) string
}

// aliasOf is who a verified account is, without its brand: the adapter's pairing alias, else Verify's, else the
// alias in Verify's older whole name; "" when that is only the brand's or site's own words.
func aliasOf(ctx context.Context, prov string, adapter provider.Adapter, cred string, remote provider.RemoteAccount) string {
	alias := remote.Alias
	if alias == "" && remote.DisplayName != "" {
		alias, _ = names.Split(prov, remote.DisplayName, names.SourceLegacy)
	}
	if n, ok := adapter.(pairingAliaser); ok {
		alias = cmp.Or(strings.TrimSpace(n.PairingAlias(ctx, cred)), alias)
	}
	return names.Alias(prov, alias)
}

// ownerName is the account's name when the owner chose it (names.Split), else "".
func ownerName(a store.Account) string {
	if name, owner := names.Split(a.Provider, a.DisplayName, a.NameSource); owner {
		return name
	}
	return ""
}

func nameSource(ownerName string) string {
	if ownerName != "" {
		return names.SourceOwner
	}
	return names.SourceAuto
}

// settleName works out, once, who named an account stored before club kept that (names.SourceLegacy), after a sync
// that succeeded: the owner's name is kept exactly and marked theirs; a bare brand, raw id or tab title an early
// version saved is replaced by the brand and the alias Verify reads now; a "<Brand> · x" is club's (and rewritten in
// today's form) only while x is the alias Verify reports, else the owner's. A failed Verify leaves it for the next
// sync.
func (s *Space) settleName(ctx context.Context, id string, high bool) {
	a, ok, err := s.store.Account(ctx, id)
	if err != nil || !ok || a.NameSource != names.SourceLegacy || a.Status != protocol.AccountActive || a.LastError != "" {
		return
	}
	var patch store.AccountPatch
	if names.OwnerChose(a.Provider, a.DisplayName) {
		owner := names.SourceOwner
		patch.NameSource = &owner
	} else {
		adapter, ok := s.club.opts.Registry.Get(a.Provider)
		cred, found, err := s.vault.Get(ctx, id)
		if !ok || err != nil || !found {
			return
		}
		var remote provider.RemoteAccount
		err = s.withBrowserOp(ctx, adapter, cred, id, high, func() error {
			var verr error
			remote, verr = adapter.Verify(ctx, cred)
			return verr
		})
		if err != nil {
			return
		}
		alias := aliasOf(ctx, a.Provider, adapter, cred, remote)
		if x, ok := names.LegacyAlias(a.Provider, a.DisplayName); ok && x != alias && !strings.EqualFold(names.Short(a.Provider, x), alias) {
			// "<Brand> · x" with an x the provider does not report: the owner edited it. Kept exactly.
			owner := names.SourceOwner
			patch.NameSource = &owner
		} else {
			stored, auto := names.Stored(a.Provider, alias), names.SourceAuto
			patch.DisplayName, patch.NameSource = &stored, &auto
		}
	}
	// Only onto the row as it was read: a rename (or another settle) while Verify ran wins.
	if ok, err := s.store.UpdateAccountIf(ctx, id, store.AccountMatch{DisplayName: a.DisplayName, NameSource: names.SourceLegacy}, patch, s.now()); err == nil && ok {
		s.notify(nil)
	}
}

// AddAccount pairs an account: the provider checks the credential, which then goes into the vault and never comes
// back out. The account starts with assistant control off and is synced once. The same remote account twice in a
// space is a conflict.
func (s *Space) AddAccount(ctx context.Context, p protocol.AddAccountParams) (protocol.Account, error) {
	return s.addAccount(ctx, p, nil)
}
func (s *Space) addAccount(ctx context.Context, p protocol.AddAccountParams, allowed func() bool) (protocol.Account, error) {
	cred := strings.TrimSpace(p.Credential)
	name := strings.TrimSpace(p.DisplayName)
	if p.Provider == "" {
		return protocol.Account{}, badInput("provider is required")
	}
	if err := checkCredential(cred); err != nil {
		return protocol.Account{}, err
	}
	if len(utf16.Encode([]rune(name))) > maxDisplayName {
		return protocol.Account{}, badInput("display_name is longer than 80 characters")
	}
	adapter, err := s.adapter(p.Provider)
	if err != nil {
		return protocol.Account{}, err
	}
	var remote provider.RemoteAccount
	err = s.withBrowserOp(ctx, adapter, cred, "add", true, func() error {
		var verr error
		remote, verr = adapter.Verify(ctx, cred)
		return verr
	})
	s.observe("", err)
	if err != nil {
		return protocol.Account{}, verifyError(err)
	}
	alias := ""
	if name == "" {
		alias = aliasOf(ctx, p.Provider, adapter, cred, remote)
	}
	s.addMu.Lock()
	existing, err := s.store.ListAccounts(ctx)
	if err != nil {
		s.addMu.Unlock()
		return protocol.Account{}, err
	}
	for _, a := range existing {
		if a.Provider == p.Provider && remote.ExternalAccountID != "" && a.ExternalAccountID == remote.ExternalAccountID {
			s.addMu.Unlock()
			paired := protocol.Conflict("this account is already paired as " + a.AccountID).Because(protocol.ReasonAlreadyPaired)
			paired.AccountID = a.AccountID
			return protocol.Account{}, paired
		}
	}
	if allowed != nil && !allowed() {
		s.addMu.Unlock()
		return protocol.Account{}, protocol.Unsupported("owner grant expired")
	}
	if err := ctx.Err(); err != nil { // nobody waits for the answer any more: nothing is saved
		s.addMu.Unlock()
		return protocol.Account{}, err
	}
	// From here the save runs to its end within its own short time: a caller that gives up between the credential and
	// the account must not leave one without the other.
	saveCtx, saved := context.WithTimeout(context.WithoutCancel(ctx), pairSaveTimeout)
	defer saved()
	id := NewAccountID()
	if err := s.vault.Put(saveCtx, id, cred); err != nil {
		s.dropCredential(ctx, id) // it may have been stored without its answer
		s.addMu.Unlock()
		return protocol.Account{}, err
	}
	now := s.now()
	if err := s.store.InsertAccount(saveCtx, store.Account{AccountID: id, Provider: p.Provider, DisplayName: cmpOr(name, names.Stored(p.Provider, alias)),
		NameSource: nameSource(name), ExternalAccountID: remote.ExternalAccountID, Status: protocol.AccountActive,
		AssistantControl: string(DefaultControl), CreatedAt: now, UpdatedAt: now}); err != nil {
		// The write may have gone through without its answer: only reading tells. It is never written again.
		readCtx, done := context.WithTimeout(context.WithoutCancel(ctx), pairReadTimeout)
		_, there, rerr := s.store.Account(readCtx, id)
		done()
		switch {
		case rerr != nil:
			s.addMu.Unlock()
			return protocol.Account{}, protocol.Failure(protocol.ReasonSaveUnconfirmed, "whether the account was saved is unknown").
				Because(protocol.ReasonSaveUnconfirmed)
		case !there:
			s.dropCredential(ctx, id)
			s.addMu.Unlock()
			return protocol.Account{}, err
		}
	}
	s.noteCloudAccount(ctx, id, p.Provider)
	s.addMu.Unlock()
	s.noteQuota(id, remote.Quota)
	if p.AsyncSync {
		s.enqueueAsyncSync(id)
	} else {
		_, _ = s.syncAccount(ctx, id, "", false, true)
	}
	s.notify(nil)
	// Read back the newly persisted account using a fresh short timeout so an expired caller ctx after InsertAccount
	// (e.g. a slow synchronous initial sync) never returns a false pairing failure when the account is already saved.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return s.Account(readCtx, id)
}

const (
	pairSaveTimeout = 3 * time.Second
	pairReadTimeout = time.Second
)

// dropCredential removes the credential of an account that was not saved.
func (s *Space) dropCredential(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pairReadTimeout)
	defer cancel()
	_ = s.vault.Delete(ctx, id)
}

// SyncInBackground starts a sync nobody waits for, or leaves the one already queued or running. Its outcome is kept
// on the account.
func (s *Space) SyncInBackground(ctx context.Context, id string) error {
	acct, err := s.requireAccount(ctx, id)
	if err != nil {
		return err
	}
	if acct.Status == protocol.AccountPaused {
		return protocol.Conflict("the account is paused").Because(protocol.ReasonAccountPaused)
	}
	if !s.SyncingInBackground(id) {
		s.enqueueAsyncSync(id)
	}
	return nil
}

// SyncingInBackground says whether such a sync is queued or running.
func (s *Space) SyncingInBackground(id string) bool {
	s.asyncSyncMu.Lock()
	defer s.asyncSyncMu.Unlock()
	return s.asyncSyncing[id]
}

// enqueueAsyncSync queues an account's initial background sync and drains queued accounts sequentially (one at a time
// per space, plus per-machine browser staggering in browserGates) after AsyncInitialSyncDelay so multi-account batch
// pairing never launches a concurrent sync storm.
func (s *Space) enqueueAsyncSync(id string) {
	s.asyncSyncMu.Lock()
	if s.asyncSyncing[id] {
		s.asyncSyncMu.Unlock()
		return
	}
	if s.asyncSyncing == nil {
		s.asyncSyncing = map[string]bool{}
	}
	s.asyncSyncing[id] = true
	s.asyncSyncQueue = append(s.asyncSyncQueue, id)
	if s.asyncSyncBusy {
		s.asyncSyncMu.Unlock()
		return
	}
	s.asyncSyncBusy = true
	s.asyncSyncMu.Unlock()
	s.club.after(s.club.asyncInitialSyncDelay(), func() {
		for {
			s.asyncSyncMu.Lock()
			if len(s.asyncSyncQueue) == 0 || s.club.ctx.Err() != nil {
				s.asyncSyncQueue, s.asyncSyncing = nil, nil
				s.asyncSyncBusy = false
				s.asyncSyncMu.Unlock()
				return
			}
			nextID := s.asyncSyncQueue[0]
			s.asyncSyncQueue = s.asyncSyncQueue[1:]
			s.asyncSyncMu.Unlock()
			s.sync(s.club.ctx, nextID, "")
			s.asyncSyncMu.Lock()
			delete(s.asyncSyncing, nextID)
			s.asyncSyncMu.Unlock()
			s.notify(nil)
		}
	})
}

// Account is one account's view.
func (s *Space) Account(ctx context.Context, id string) (protocol.Account, error) {
	a, err := s.requireAccount(ctx, id)
	if err != nil {
		return protocol.Account{}, err
	}
	return s.accountView(ctx, a)
}

// AssistantControl is an account's assistant control level.
func (s *Space) AssistantControl(ctx context.Context, id string) (Control, error) {
	a, err := s.requireAccount(ctx, id)
	if err != nil {
		return "", err
	}
	return ParseControl(a.AssistantControl)
}

// RemoveAccount unpairs an account: its credential is deleted; with deleteData its sessions and messages too,
// otherwise they are kept, unlisted.
func (s *Space) RemoveAccount(ctx context.Context, p protocol.RemoveAccountParams) error {
	_, err := s.removeAccount(ctx, p)
	return err
}

func (s *Space) removeAccount(ctx context.Context, p protocol.RemoveAccountParams) (res protocol.RemoveAccountResult, err error) {
	acct, err := s.requireAccount(ctx, p.AccountID)
	if err != nil {
		return res, err
	}
	// Before the credential goes: nothing can be stopped without it. An account whose run cannot be stopped is removed all
	// the same, and that is said.
	removed := false
	stopped, done := s.turnOff(ctx, acct)
	res.CloudRunning = !stopped
	defer func() { done(removed, p.DeleteData) }()
	oldCred, _, _ := s.vault.Get(ctx, p.AccountID)
	acctSessions, _ := s.store.AccountSessions(ctx, p.AccountID)
	now := s.now()
	_, _ = s.store.RevokeAccountFollowLeases(ctx, p.AccountID, "account_removed", now)
	if err := s.vault.Delete(ctx, p.AccountID); err != nil {
		return res, err
	}
	if err := s.store.RemoveAccount(ctx, p.AccountID, p.DeleteData, now); err != nil {
		return res, err
	}
	if oldCred != "" && s.club != nil && s.club.opts.Registry != nil {
		if adapter, ok := s.club.opts.Registry.Get(acct.Provider); ok {
			if fg, ok := provider.As[provider.CredentialForgetter](adapter, provider.CapCredentialForget); ok {
				fg.ForgetCredential(oldCred)
			}
		}
	}
	removed = true
	_ = s.setAssistantBackend(ctx, p.AccountID, false)
	_ = s.setAccountFlag(ctx, settingAssistantConsents, p.AccountID, false)
	_ = s.SetInboxAccount(ctx, p.AccountID, true) // forget the switch: an account id is never reused
	_ = s.clearSSHTarget(ctx, p.AccountID)
	_ = s.store.PutSetting(ctx, cloudChatKey(p.AccountID), "")
	// Only once the account is gone: a removal that fails before keeps its bindings. A failure here does not undo the
	// removal, which could not be asked for again. The bindings left name an account that is never paired again, and
	// SetTaskMachine drops them when another account binds the computer.
	if _, err := s.ClearTaskMachines(ctx, p.AccountID); err != nil {
		s.log().Warn("clear machine bindings of a removed account failed", "space", s.name, "err", err)
	}
	s.clearAccountModels(ctx, p.AccountID)
	var cancels []context.CancelFunc
	s.mu.Lock()
	delete(s.quota, p.AccountID)
	delete(s.quotaCheckedAt, p.AccountID)
	delete(s.burstWrites, p.AccountID)
	delete(s.lazyAcctAt, p.AccountID)
	for _, sess := range acctSessions {
		delete(s.fetchedAt, sess.SessionKey)
		delete(s.readAt, sess.SessionKey)
		delete(s.lazyAt, sess.SessionKey)
		delete(s.live, sess.SessionKey)
		if cancel, ok := s.watching[sess.SessionKey]; ok {
			cancels = append(cancels, cancel)
			delete(s.watching, sess.SessionKey)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	s.RecordAudit(AuditEntry{
		TimeMs:    now,
		AccountID: p.AccountID,
		Tool:      protocol.MethodClubAccountsRemove,
		Operation: OpManage,
		Verdict:   Allow,
		Reason:    "account_removed",
	})
	s.notify(nil)
	return res, nil
}

// errorIsProtocol says whether err is one of the four protocol refusals.
func errorIsProtocol(err error) bool {
	var e *protocol.Error
	return errors.As(err, &e) && e.Code != ""
}
