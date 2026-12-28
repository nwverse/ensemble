package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/ensemble/internal/protocol"
)

// Memory is a Store in memory.
type Memory struct {
	mu       sync.Mutex
	accounts map[string]Account
	sessions map[string]Session
	messages map[string]map[string]Message // by session key, then external id
	outbox   map[string]Outbox
	leases   map[string]FollowLease
	aals     map[string]AlwaysAllowLease
	settings map[string]string
}

// NewMemory is an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{accounts: map[string]Account{}, sessions: map[string]Session{},
		messages: map[string]map[string]Message{}, outbox: map[string]Outbox{}, leases: map[string]FollowLease{},
		settings: map[string]string{}}
}

var _ Store = (*Memory)(nil)

func (m *Memory) ListAccounts(context.Context) ([]Account, error) { return m.accountsBy(false) }

func (m *Memory) RemovedAccounts(context.Context) ([]Account, error) { return m.accountsBy(true) }

func (m *Memory) accountsBy(removed bool) ([]Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Account
	for _, a := range m.accounts {
		if (a.Status == AccountRemoved) == removed {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b Account) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), strings.Compare(a.AccountID, b.AccountID))
	})
	return out, nil
}

func (m *Memory) Account(_ context.Context, id string) (Account, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[id]
	if !ok || a.Status == AccountRemoved {
		return Account{}, false, nil
	}
	return a, true, nil
}

func (m *Memory) InsertAccount(_ context.Context, a Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[a.AccountID] = a
	return nil
}

// UpdateAccountIf applies p only while the row still has m's display name and name source.
func (m *Memory) UpdateAccountIf(_ context.Context, id string, match AccountMatch, p AccountPatch, now int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[id]
	if !ok || a.DisplayName != match.DisplayName || a.NameSource != match.NameSource {
		return false, nil
	}
	return true, m.updateLocked(id, p, now)
}

func (m *Memory) UpdateAccount(_ context.Context, id string, p AccountPatch, now int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.updateLocked(id, p, now)
}

func (m *Memory) updateLocked(id string, p AccountPatch, now int64) error {
	a, ok := m.accounts[id]
	if !ok {
		return ErrNotFound
	}
	if p.Status != nil && (!p.PreservePaused || a.Status != protocol.AccountPaused) {
		a.Status = *p.Status
	}
	if p.DisplayName != nil {
		a.DisplayName = *p.DisplayName
	}
	if p.NameSource != nil {
		a.NameSource = *p.NameSource
	}
	if p.LastSyncedAt != nil {
		a.LastSyncedAt = *p.LastSyncedAt
	}
	if p.LastError != nil {
		a.LastError = *p.LastError
	}
	if p.AssistantControl != nil {
		a.AssistantControl = *p.AssistantControl
	}
	if p.ShowQuota != nil {
		a.ShowQuota = *p.ShowQuota
	}
	if p.QuotaDisplay != nil {
		a.QuotaDisplay = *p.QuotaDisplay
	}
	a.UpdatedAt = now
	m.accounts[id] = a
	return nil
}

func (m *Memory) RemoveAccount(_ context.Context, id string, deleteData bool, now int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.accounts[id]
	if !ok {
		return ErrNotFound
	}
	if !deleteData {
		a.Status, a.UpdatedAt = AccountRemoved, now
		m.accounts[id] = a
		for lid, l := range m.leases {
			if l.AccountID == id && l.RevokedAt == 0 {
				l.RevokedAt, l.RevokeReason, l.UpdatedAt = now, "account_removed", now
				m.leases[lid] = l
			}
		}
		for lid, l := range m.aals {
			if l.AccountID == id && l.RevokedAt == 0 {
				l.RevokedAt, l.RevokeReason, l.UpdatedAt = now, "account_removed", now
				m.aals[lid] = l
			}
		}
		return nil
	}
	delete(m.accounts, id)
	for key, s := range m.sessions {
		if s.AccountID == id {
			delete(m.sessions, key)
			delete(m.messages, key)
		}
	}
	for cid, o := range m.outbox {
		if o.AccountID == id {
			delete(m.outbox, cid)
		}
	}
	for lid, l := range m.leases {
		if l.AccountID == id {
			delete(m.leases, lid)
		}
	}
	for lid, l := range m.aals {
		if l.AccountID == id {
			delete(m.aals, lid)
		}
	}
	return nil
}

func (m *Memory) UpsertSessions(_ context.Context, sessions []Session, now int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := 0
	for _, s := range sessions {
		old, ok := m.sessions[s.SessionKey]
		if !ok {
			s.ReadTimeMs = max(now, s.RankTimeMs)
			s.UpdatedAt = now
			s.Ref = cloneRef(s.Ref)
			newPlatformUnread(&s, now)
			m.sessions[s.SessionKey] = s
			changed++
			continue
		}
		next := old
		next.Title, next.Kind, next.ParentSessionKey, next.CanSend = s.Title, s.Kind, s.ParentSessionKey, s.CanSend
		next.AvatarURL, next.Ref = s.AvatarURL, cloneRef(s.Ref)
		next.RankTimeMs = max(old.RankTimeMs, s.RankTimeMs)
		keepPlatformUnread(&next, s, now)
		if sessionChanged(old, next) {
			next.UpdatedAt = now
			m.sessions[s.SessionKey] = next
			changed++
		}
	}
	return changed, nil
}

func cloneRef(r map[string]string) map[string]string {
	if r == nil {
		return map[string]string{}
	}
	return maps.Clone(r)
}

func sessionChanged(old, next Session) bool {
	return next.Title != old.Title || next.Kind != old.Kind || next.ParentSessionKey != old.ParentSessionKey ||
		next.CanSend != old.CanSend || next.AvatarURL != old.AvatarURL || !maps.Equal(next.Ref, old.Ref) ||
		next.RankTimeMs != old.RankTimeMs || next.PlatformUnread != old.PlatformUnread ||
		next.PlatformUnreadKnown != old.PlatformUnreadKnown
}

// newPlatformUnread settles the service's unread state of a session written for the first time: as listed when the
// list reported it (read now unless the list said when), else unknown.
func newPlatformUnread(x *Session, now int64) {
	if !x.PlatformUnreadKnown {
		x.PlatformUnread, x.PlatformUnreadAt = 0, 0
		return
	}
	x.PlatformUnread = max(x.PlatformUnread, 0)
	if x.PlatformUnreadAt <= 0 {
		x.PlatformUnreadAt = now
	}
}

// keepPlatformUnread takes the service's unread state of a listed session when its list reported it; otherwise the
// stored one stays (a list that could not tell this time says nothing about it). PlatformUnreadAt moves only when the
// state changes, so a list that finds it as it was does not rewrite the row: it says since when the service shows it.
func keepPlatformUnread(next *Session, in Session, now int64) {
	if !in.PlatformUnreadKnown {
		return
	}
	unread := max(in.PlatformUnread, 0)
	if next.PlatformUnreadKnown && next.PlatformUnread == unread {
		return
	}
	next.PlatformUnread, next.PlatformUnreadKnown, next.PlatformUnreadAt = unread, true, now
	if in.PlatformUnreadAt > 0 {
		next.PlatformUnreadAt = in.PlatformUnreadAt
	}
}

func (m *Memory) UpsertMessages(_ context.Context, key string, messages []Message, now int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := 0
	for _, msg := range messages {
		if m.putMessage(key, msg, now) {
			changed++
		}
	}
	m.refresh(key, now)
	return changed, nil
}

// putMessage upserts one message. m.mu is held.
func (m *Memory) putMessage(key string, msg Message, now int64) bool {
	byID := m.messages[key]
	if byID == nil {
		byID = map[string]Message{}
		m.messages[key] = byID
	}
	msg.SessionKey = key
	msg.Blocks = slices.Clone(msg.Blocks)
	old, ok := byID[msg.ExternalID]
	hint := msg.FirstSeenMs
	msg.FirstSeenMs = 0 // not stored: a message read back compares equal to the one written
	if msg.CreateTimeMs == 0 {
		msg.CreateTimeMs = firstSeen(hint, now)
		if ok {
			msg.CreateTimeMs = old.CreateTimeMs
		}
	}
	// A truncated re-read keeps the fuller stored blocks, but its other fields (position, role, time) still apply.
	if ok && keepStored(old.Blocks, msg.Blocks) {
		msg.Blocks = old.Blocks
	}
	if ok && sameMessage(old, msg) {
		return false
	}
	byID[msg.ExternalID] = msg
	return true
}

func sameBlocks(a, b []protocol.Block) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if len(x.Raw) > 0 || len(y.Raw) > 0 {
			return blocksJSON(a) == blocksJSON(b)
		}
		if x.Type != y.Type || x.Text != y.Text || x.Name != y.Name || x.Status != y.Status ||
			x.Summary != y.Summary || x.Kind != y.Kind || x.URL != y.URL || string(x.Input) != string(y.Input) ||
			x.Truncated != y.Truncated || x.FullChars != y.FullChars {
			return false
		}
	}
	return true
}

func sameMessage(a, b Message) bool {
	return a.Role == b.Role && a.CreateTimeMs == b.CreateTimeMs && a.Position == b.Position &&
		sameBlocks(a.Blocks, b.Blocks)
}

// refresh recomputes a session's rank, preview and unread count. m.mu is held.
func (m *Memory) refresh(key string, now int64) {
	s, ok := m.sessions[key]
	if !ok {
		return
	}
	var latest *Message
	var lastUser int64
	for _, msg := range m.messages[key] {
		if msg.Role == protocol.RoleUser {
			lastUser = max(lastUser, msg.CreateTimeMs)
		}
		if (msg.Role == protocol.RoleUser || msg.Role == protocol.RoleAssistant) && msg.Text() != "" {
			if latest == nil || comparePreview(msg, *latest) > 0 {
				x := msg
				latest = &x
			}
		}
	}
	next := s
	if latest != nil {
		next.RankTimeMs = max(s.RankTimeMs, latest.CreateTimeMs)
		next.PreviewText = latest.Text()
		next.PreviewIsMine = latest.Role == protocol.RoleUser
	}
	since := max(s.ReadTimeMs, lastUser)
	next.UnreadCount = 0
	for _, msg := range m.messages[key] {
		if msg.Role == protocol.RoleAssistant && msg.CreateTimeMs > since {
			next.UnreadCount++
		}
	}
	if next.RankTimeMs != s.RankTimeMs || next.PreviewText != s.PreviewText || next.PreviewIsMine != s.PreviewIsMine ||
		next.UnreadCount != s.UnreadCount {
		next.UpdatedAt = now
		m.sessions[key] = next
	}
}

func compareMessages(a, b Message) int {
	return cmp.Or(cmp.Compare(a.CreateTimeMs, b.CreateTimeMs), cmp.Compare(a.Position, b.Position),
		strings.Compare(a.ExternalID, b.ExternalID))
}

// comparePreview orders preview candidates as the SQLite store does: time, position, then external id.
func comparePreview(a, b Message) int { return compareMessages(a, b) }

func (m *Memory) listedSession(s Session) bool {
	a, ok := m.accounts[s.AccountID]
	return ok && listed(a.Status)
}

func (m *Memory) Session(_ context.Context, key string) (Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok || !m.listedSession(s) {
		return Session{}, false, nil
	}
	return s, true, nil
}

// compareFeed is the feed order: pinned first (most recently pinned first), then rank time, then key, newest
// first.
func compareFeed(a, b Session) int {
	pinned := func(s Session) int {
		if s.OnTopRankTimeMs != 0 {
			return 1
		}
		return 0
	}
	rank := func(s Session) int64 {
		if s.OnTopRankTimeMs == 0 {
			return s.RankTimeMs
		}
		return 0
	}
	return cmp.Or(cmp.Compare(pinned(b), pinned(a)), cmp.Compare(b.OnTopRankTimeMs, a.OnTopRankTimeMs),
		cmp.Compare(rank(b), rank(a)), strings.Compare(b.SessionKey, a.SessionKey))
}

func (m *Memory) Sessions(_ context.Context, limit int) ([]Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Session
	for _, s := range m.sessions {
		if m.listedSession(s) && !s.IsHidden {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, compareFeed)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *Memory) AccountSessions(_ context.Context, id string) ([]Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Session
	for _, s := range m.sessions {
		if s.AccountID == id {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b Session) int {
		return cmp.Or(cmp.Compare(b.RankTimeMs, a.RankTimeMs), strings.Compare(b.SessionKey, a.SessionKey))
	})
	return out, nil
}

func (m *Memory) ActiveSessionKeys(_ context.Context, id string, since int64) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	active := map[string]bool{}
	for key, s := range m.sessions {
		if s.AccountID != id {
			continue
		}
		for _, msg := range m.messages[key] {
			if msg.CreateTimeMs >= since {
				active[key] = true
				break
			}
		}
	}
	for _, o := range m.outbox {
		if s, ok := m.sessions[o.SessionKey]; ok && s.AccountID == id && o.CreatedAt >= since {
			active[o.SessionKey] = true
		}
	}
	return slices.Sorted(maps.Keys(active)), nil
}

func (m *Memory) Messages(_ context.Context, key string, limit int, before *Cursor) ([]Message, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []Message
	for _, msg := range m.messages[key] {
		if before != nil && compareMessages(msg, Message{CreateTimeMs: before.CreateTimeMs, Position: before.Position,
			ExternalID: before.ExternalID}) >= 0 {
			continue
		}
		all = append(all, msg)
	}
	slices.SortFunc(all, compareMessages)
	hasMore := limit > 0 && len(all) > limit
	if hasMore {
		all = all[len(all)-limit:]
	}
	return all, hasMore, nil
}

func (m *Memory) MarkRead(_ context.Context, key string, now int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok {
		return ErrNotFound
	}
	s.ReadTimeMs = max(s.ReadTimeMs, now, s.RankTimeMs)
	s.UnreadCount = 0
	s.UpdatedAt = now
	m.sessions[key] = s
	return nil
}

func (m *Memory) MarkReadThrough(_ context.Context, key string, through, now int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok {
		return false, ErrNotFound
	}
	if through <= s.ReadTimeMs {
		return false, nil
	}
	s.ReadTimeMs = through
	m.sessions[key] = s
	m.refresh(key, now)
	return m.sessions[key].UnreadCount < s.UnreadCount, nil
}

func (m *Memory) SetPlatformUnread(_ context.Context, key string, unread int, at int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[key]
	if !ok {
		return ErrNotFound
	}
	if s.PlatformUnreadKnown && s.PlatformUnread == max(unread, 0) && s.PlatformUnreadAt >= at {
		return nil
	}
	s.PlatformUnread, s.PlatformUnreadKnown, s.PlatformUnreadAt = max(unread, 0), true, max(s.PlatformUnreadAt, at)
	s.UpdatedAt = max(s.UpdatedAt, at)
	m.sessions[key] = s
	return nil
}

func (m *Memory) Counts(_ context.Context, id string) (Counts, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var c Counts
	for key, s := range m.sessions {
		if s.AccountID != id {
			continue
		}
		c.Sessions++
		for _, msg := range m.messages[key] {
			c.Messages++
			c.LatestMessageMs = max(c.LatestMessageMs, msg.CreateTimeMs)
		}
	}
	return c, nil
}

func (m *Memory) CountUserMessagesSince(_ context.Context, id string, since int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msgCount := 0
	for key, s := range m.sessions {
		if s.AccountID != id {
			continue
		}
		for _, msg := range m.messages[key] {
			if msg.Role == protocol.RoleUser && msg.CreateTimeMs >= since {
				msgCount++
			}
		}
	}
	outboxCount := 0
	for _, o := range m.outbox {
		if o.AccountID == id && o.Status == protocol.LocalSent && o.CreatedAt >= since {
			outboxCount++
		}
	}
	return max(msgCount, outboxCount), nil
}

func (m *Memory) EnqueueOutbox(_ context.Context, o Outbox) (Outbox, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.outbox[o.ClientID]; ok {
		return old, false, nil
	}
	o.Status, o.LastError, o.AttemptCount = protocol.LocalPending, "", 0
	o.UpdatedAt = o.CreatedAt
	m.outbox[o.ClientID] = o
	return o, true, nil
}

func (m *Memory) Outbox(_ context.Context, clientID string) (Outbox, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outbox[clientID]
	return o, ok, nil
}

func (m *Memory) ClaimOutbox(_ context.Context, clientID string, now int64) (Outbox, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outbox[clientID]
	if !ok || o.Status != protocol.LocalPending {
		return Outbox{}, false, nil
	}
	o.Status, o.AttemptCount, o.UpdatedAt = protocol.LocalClaimed, o.AttemptCount+1, now
	m.outbox[clientID] = o
	return o, true, nil
}

func (m *Memory) SettleOutbox(_ context.Context, clientID, status, lastError string, now int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outbox[clientID]
	if !ok {
		return ErrNotFound
	}
	o.Status, o.LastError, o.UpdatedAt = status, lastError, now
	m.outbox[clientID] = o
	return nil
}

func (m *Memory) CancelOutbox(_ context.Context, clientID, key string, now int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outbox[clientID]
	if !ok || o.SessionKey != key || o.Status != protocol.LocalPending {
		return false, nil
	}
	o.Status, o.LastError, o.UpdatedAt = protocol.LocalFailed, "CANCELLED", now
	m.outbox[clientID] = o
	return true, nil
}

func (m *Memory) DismissOutbox(_ context.Context, clientID, key string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outbox[clientID]
	if !ok || o.SessionKey != key || o.Status != protocol.LocalFailed {
		return false, nil
	}
	delete(m.outbox, clientID)
	return true, nil
}

func (m *Memory) AbandonClaimedOutbox(_ context.Context, now int64) ([]Outbox, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Outbox
	for id, o := range m.outbox {
		if o.Status == protocol.LocalClaimed {
			o.Status, o.LastError, o.UpdatedAt = protocol.LocalUnconfirmed, "SEND_UNCONFIRMED", now
			m.outbox[id] = o
			out = append(out, o)
		}
	}
	sortOutbox(out)
	return out, nil
}

func (m *Memory) ConfirmOutbox(_ context.Context, clientID, status, lastError string, now int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.outbox[clientID]
	if !ok || o.Status != protocol.LocalUnconfirmed {
		return false, nil
	}
	o.Status, o.LastError, o.UpdatedAt = status, lastError, now
	m.outbox[clientID] = o
	return true, nil
}

func (m *Memory) PendingOutbox(context.Context) ([]Outbox, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Outbox
	for _, o := range m.outbox {
		if o.Status == protocol.LocalPending {
			out = append(out, o)
		}
	}
	sortOutbox(out)
	return out, nil
}

func (m *Memory) LocalMessages(_ context.Context, key string, since int64) ([]Outbox, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Outbox
	for _, o := range m.outbox {
		if o.SessionKey != key || (o.Status == protocol.LocalSent && o.UpdatedAt < since) {
			continue
		}
		echoed := false
		for _, msg := range m.messages[key] {
			if msg.Role == protocol.RoleUser && msg.CreateTimeMs >= o.CreatedAt-echoWindowMs &&
				echoText(msg.Text()) == echoText(o.Text) {
				echoed = true
				break
			}
		}
		if !echoed {
			out = append(out, o)
		}
	}
	sortOutbox(out)
	return out, nil
}

func sortOutbox(out []Outbox) {
	slices.SortFunc(out, func(a, b Outbox) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), strings.Compare(a.ClientID, b.ClientID))
	})
}

func (m *Memory) Search(_ context.Context, q string, limit int) ([]protocol.SearchHit, error) {
	query := parseQuery(q)
	if query.text == "" {
		return []protocol.SearchHit{}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []Message
	for _, byID := range m.messages {
		for _, msg := range byID {
			all = append(all, msg)
		}
	}
	slices.SortFunc(all, func(a, b Message) int {
		return cmp.Or(cmp.Compare(b.CreateTimeMs, a.CreateTimeMs), strings.Compare(a.SessionKey, b.SessionKey),
			strings.Compare(a.ExternalID, b.ExternalID))
	})
	hit := func(msg Message) (protocol.SearchHit, bool) {
		s, ok := m.sessions[msg.SessionKey]
		if !ok || !m.listedSession(s) {
			return protocol.SearchHit{}, false
		}
		return protocol.SearchHit{SessionKey: msg.SessionKey, ExternalID: msg.ExternalID, Text: msg.Text(), Role: msg.Role,
			CreateTimeMs: msg.CreateTimeMs, Title: s.Title, Provider: s.Provider}, true
	}
	hits := []protocol.SearchHit{}
	for _, msg := range all {
		if len(hits) == limit {
			break
		}
		if query.matches(msg.Text()) {
			if h, ok := hit(msg); ok {
				hits = append(hits, h)
			}
		}
	}
	for _, msg := range all[:min(len(all), substringScan)] {
		if len(hits) >= limit {
			break
		}
		if query.matches(msg.Text()) || !query.containsText(msg.Text()) {
			continue
		}
		if h, ok := hit(msg); ok {
			hits = append(hits, h)
		}
	}
	sortHits(hits)
	return hits, nil
}

func sortHits(hits []protocol.SearchHit) {
	slices.SortStableFunc(hits, func(a, b protocol.SearchHit) int { return cmp.Compare(b.CreateTimeMs, a.CreateTimeMs) })
}

func (m *Memory) Setting(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.settings[key]
	return v, ok, nil
}

func (m *Memory) PutSetting(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings[key] = value
	return nil
}

// CompareSetting is SQLite's: old "" claims a key that has no value yet.
func (m *Memory) CompareSetting(_ context.Context, key, old, next string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.settings[key]; ok != (old != "") || v != old {
		return false, nil
	}
	m.settings[key] = next
	return true, nil
}

func compareFollowLeasesDesc(a, b FollowLease) int {
	return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), strings.Compare(b.LeaseID, a.LeaseID))
}

func (m *Memory) PutFollowLease(_ context.Context, l FollowLease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l.UpdatedAt == 0 {
		l.UpdatedAt = l.CreatedAt
	}
	for id, old := range m.leases {
		if old.SessionKey == l.SessionKey && id != l.LeaseID && old.RevokedAt == 0 {
			old.RevokedAt, old.RevokeReason, old.UpdatedAt = l.CreatedAt, "replaced", l.CreatedAt
			m.leases[id] = old
		}
	}
	m.leases[l.LeaseID] = l
	return nil
}

func (m *Memory) FollowLease(_ context.Context, leaseID string) (FollowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.leases[leaseID]
	return l, ok, nil
}

func (m *Memory) ActiveFollowLease(_ context.Context, sessionKey string, now int64) (FollowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best FollowLease
	found := false
	for _, l := range m.leases {
		if l.SessionKey != sessionKey || !l.IsActive(now) {
			continue
		}
		if !found || compareFollowLeasesDesc(l, best) < 0 {
			best = l
			found = true
		}
	}
	return best, found, nil
}

func (m *Memory) AccountFollowLeases(_ context.Context, accountID string) ([]FollowLease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []FollowLease
	for _, l := range m.leases {
		if l.AccountID == accountID {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, compareFollowLeasesDesc)
	return out, nil
}

func (m *Memory) ConsumeFollowLease(_ context.Context, sessionKey string, unattended bool, now int64) (FollowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best FollowLease
	found := false
	for _, l := range m.leases {
		if l.SessionKey != sessionKey || !l.IsActive(now) || (unattended && !l.AllowBackground) {
			continue
		}
		if !found || compareFollowLeasesDesc(l, best) < 0 {
			best = l
			found = true
		}
	}
	if !found {
		return FollowLease{}, false, nil
	}
	best.UsedTurns++
	best.UpdatedAt = now
	m.leases[best.LeaseID] = best
	return best, true, nil
}

func (m *Memory) RevokeFollowLease(_ context.Context, leaseID, reason string, now int64) (FollowLease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.leases[leaseID]
	if !ok || l.RevokedAt != 0 {
		return FollowLease{}, false, nil
	}
	if reason == "" {
		reason = "manual"
	}
	l.RevokedAt, l.RevokeReason, l.UpdatedAt = now, reason, now
	m.leases[leaseID] = l
	return l, true, nil
}

func (m *Memory) RevokeAccountFollowLeases(_ context.Context, accountID, reason string, now int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if reason == "" {
		reason = "revoked"
	}
	n := 0
	for id, l := range m.leases {
		if l.AccountID == accountID && l.RevokedAt == 0 {
			l.RevokedAt, l.RevokeReason, l.UpdatedAt = now, reason, now
			m.leases[id] = l
			n++
		}
	}
	return n, nil
}

func (m *Memory) Import(_ context.Context, rows Import) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range rows.Accounts {
		m.accounts[a.AccountID] = a
	}
	for _, s := range rows.Sessions {
		s.Ref = cloneRef(s.Ref)
		m.sessions[s.SessionKey] = s
	}
	for _, msg := range rows.Messages {
		m.putMessage(msg.SessionKey, msg, msg.CreateTimeMs)
	}
	for _, o := range rows.Outbox {
		if _, taken := m.outbox[o.ClientID]; !taken {
			m.outbox[o.ClientID] = o
		}
	}
	return nil
}
