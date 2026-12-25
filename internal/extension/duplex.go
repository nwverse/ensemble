package extension

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/safearchive"
	"github.com/nwverse/persona/sdk/go/ext"
)

type duplexHost struct {
	root      context.Context
	space     *core.Space
	config    func() *Config
	journal   *companion.ConsentStore
	decisions companion.OwnerDecisions
	epoch     string
	mu        sync.Mutex
	jobs      map[string]companion.Task
}

func openDuplex(ctx context.Context, init *ext.Init, club *core.Club, config func() *Config) *duplexHost {
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return nil
	}
	h := &duplexHost{root: ctx, space: space, config: config, epoch: uuid.NewString(), jobs: map[string]companion.Task{}}
	if !config().CompanionSend || !slices.Contains(init.Hub.Scopes, "decisions.raise") || init.Hub.Token == "" || init.Hub.URL == "" {
		return h
	}
	client, err := ext.NewHubHTTPClient(init.Hub.URL, init.Hub.Token, ext.WithHTTPClient(&http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}))
	if err != nil {
		return h
	}
	dir := filepath.Join(init.Info().DataDir, "companion-approvals")
	if !filepath.IsAbs(dir) || os.MkdirAll(dir, 0700) != nil {
		return h
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
		return h
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "consent.sqlite"))
	if err != nil {
		return h
	}
	db.SetMaxOpenConns(1)
	journal, err := companion.OpenConsentStore(db)
	if err != nil {
		db.Close()
		return h
	}
	h.journal, h.decisions = journal, client
	go func() { <-ctx.Done(); db.Close() }()
	return h
}
func (h *duplexHost) canWrite(a protocol.Account) bool {
	return h.journal != nil && h.config().CompanionSend && slices.Contains([]string{"confirm", "follow", "auto"}, a.AssistantControl)
}
func (h *duplexHost) resolve(ctx context.Context, account, sid string, write bool) (companion.Target, error) {
	cfg := h.config()
	if !cfg.CompanionContent || !slices.Contains(cfg.CompanionAccountIDs, account) {
		return companion.Target{}, companion.ErrDenied
	}
	// Read before the control level: a grant that ends in between must not pass for the current one.
	epoch := h.epoch + "-" + strconv.FormatUint(h.space.WriteGrantGeneration(account), 10)
	st, err := h.space.Status(ctx)
	if err != nil || !st.Enabled {
		return companion.Target{}, companion.ErrDenied
	}
	for _, a := range st.Accounts {
		if a.AccountID != account || a.Status != protocol.AccountActive || !slices.Contains([]string{"read", "confirm", "follow", "auto"}, a.AssistantControl) || write && !h.canWrite(a) {
			continue
		}
		target := companion.Target{AccountID: account, SessionID: sid, GrantEpoch: epoch}
		if sid == "new" && write && h.space.CanStart(a.Provider) {
			target.SessionKey = "new"
			target.Label = "New task · " + a.Provider
			return target, nil
		}
		list, e := h.space.Sessions(ctx)
		if e != nil {
			return companion.Target{}, e
		}
		for _, s := range list.Sessions {
			if s.AccountID == account && companionSessionID(account, s.SessionKey) == sid && (!write || s.CanSend) {
				target.SessionKey = s.SessionKey
				target.Label = "Reply · " + a.Provider + " · " + clipRunes(strings.Join(strings.Fields(s.Title), " "), 22)
				target.Label = strings.TrimSpace(target.Label)
				return target, nil
			}
		}
	}
	return companion.Target{}, companion.ErrDenied
}
func (h *duplexHost) authorize(ctx context.Context, _ string, a, s string) (companion.Target, error) {
	return h.resolve(ctx, a, s, true)
}
func (h *duplexHost) handle(ctx context.Context, r companion.Request, out *companion.Reply) int {
	switch r.Op {
	case "thread":
		t, err := h.resolve(ctx, r.AccountID, r.SessionID, false)
		if err != nil {
			return 403
		}
		if r.Cursor == "" {
			h.space.RefreshSessionWait(ctx, t.SessionKey, 900*time.Millisecond)
		}
		p, err := h.space.Messages(ctx, protocol.MessagesParams{SessionKey: t.SessionKey, Cursor: r.Cursor, Limit: 12})
		if err != nil || p.Session == nil || p.Session.AccountID != r.AccountID || p.Session.SessionKey != t.SessionKey {
			return 403
		}
		for _, m := range p.Messages {
			if m.SessionKey != t.SessionKey || (m.Role != "user" && m.Role != "assistant") {
				continue
			}
			var parts []string
			for _, b := range m.Blocks {
				if b.Type == "text" {
					parts = append(parts, b.Text)
				}
			}
			text := strings.Join(parts, "\n")
			if text == "" {
				continue
			}
			if len(safearchive.FindSecrets([]byte(text))) > 0 {
				text = "[敏感内容已隐藏]"
			}
			if len([]rune(text)) > 12000 {
				text = clipRunes(text, 12000) + " … [已截断]"
			}
			out.Turns = append(out.Turns, companion.Turn{Role: m.Role, Text: text, Time: m.CreateTimeMs})
		}
		out.NextCursor = p.NextCursor
		return 200
	case "task":
		h.mu.Lock()
		j, ok := h.jobs[r.TaskID]
		h.mu.Unlock()
		if !ok {
			return 404
		}
		out.Task = &j
		return 200
	case "submit":
		if h.journal == nil || !h.config().CompanionSend {
			return 403
		}
		c, err := h.journal.Request(ctx, h.authorize, h.decisions, "default", r)
		if errors.Is(err, companion.ErrInvalid) {
			return 400
		}
		if errors.Is(err, companion.ErrDenied) {
			return 403
		}
		if errors.Is(err, companion.ErrConflict) {
			return 409
		}
		if err != nil {
			return 503
		}
		h.mu.Lock()
		j, exists := h.jobs[c.TaskID]
		if !exists && !c.Claimed {
			j = companion.Task{ID: c.TaskID, DecisionID: c.DecisionID, State: "pending_approval"}
			h.jobs[j.ID] = j
			go h.wait(j, r)
		}
		h.mu.Unlock()
		if j.ID == "" {
			return 409
		}
		j.Duplicate = exists
		out.Task = &j
		return 200
	default:
		return 403
	}
}
func (h *duplexHost) wait(j companion.Task, r companion.Request) {
	ctx, cancel := context.WithTimeout(h.root, companion.ApprovalWindow)
	defer cancel()
	update := func(state string) { j.State = state; h.mu.Lock(); h.jobs[j.ID] = j; h.mu.Unlock() }
	defer time.AfterFunc(30*time.Minute, func() { h.mu.Lock(); delete(h.jobs, j.ID); h.mu.Unlock() })
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			update("denied")
			return
		case <-ticker.C:
		}
		decision, err := h.decisions.GetDecision(ctx, j.DecisionID)
		if err != nil || decision.State == ext.OutsideDecisionPending {
			continue
		}
		granted, err := h.authorize(ctx, "default", r.AccountID, r.SessionID)
		if err != nil {
			update("denied")
			return
		}
		if _, err = h.journal.Claim(ctx, h.authorize, h.decisions, "default", j.ID, r); err != nil {
			update("denied")
			return
		}
		target, err := h.authorize(ctx, "default", r.AccountID, r.SessionID)
		if err != nil || target.GrantEpoch != granted.GrantEpoch {
			update("denied")
			return
		}
		update("queued")
		if r.SessionID == "new" {
			s, e := h.space.StartSession(ctx, protocol.StartSessionParams{AccountID: r.AccountID, Text: r.Text})
			if e != nil || s.AccountID != r.AccountID || s.SessionKey == "" {
				update("delivery_unknown")
				return
			}
			j.SessionID = companionSessionID(s.AccountID, s.SessionKey)
		} else {
			m, e := h.space.Send(ctx, protocol.SendParams{SessionKey: target.SessionKey, ClientID: uuid.NewString(), Text: r.Text})
			if e != nil || m.Local == nil || m.Local.Status != protocol.LocalSent {
				update("delivery_unknown")
				return
			}
			j.SessionID = r.SessionID
		}
		update("delivered")
		return
	}
}
