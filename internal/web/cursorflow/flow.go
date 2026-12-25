// Package cursorflow is the narrow Cursor Web boundary, scoped to one owner and space.
// It deliberately does not register generic account or start methods on a guest page.
package cursorflow

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
)

const (
	Receipt = "club.cursor.receipt"
	Names   = "club.cursor.names"
	Prepare = "club.cursor.prepare"
	Add     = "club.cursor.add"
	Check   = "club.cursor.check"
	Start   = "club.cursor.start"
)

type review struct {
	previous string
	expires  time.Time
	account  string
	target   provider.StartTarget
}
type Flow struct {
	club      *core.Club
	space     string
	authorize func(context.Context, string, json.RawMessage) error
	key       func() (*rsa.PrivateKey, error)
	mu        sync.Mutex
	pending   map[string]review
}

func New(c *core.Club, space string, authorize func(context.Context, string, json.RawMessage) error) *Flow {
	return &Flow{club: c, space: space, authorize: authorize, pending: make(map[string]review),
		key: sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })}
}
func (f *Flow) issue(r review) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for id, v := range f.pending {
		if !v.expires.After(now) {
			delete(f.pending, id)
		}
	}
	if len(f.pending) >= 64 {
		return ""
	}
	id := rand.Text()
	r.expires = now.Add(3 * time.Minute)
	f.pending[id] = r
	return id
}
func (f *Flow) take(id, account string) (review, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.pending[id]
	delete(f.pending, id)
	return r, ok && r.account == account && time.Now().Before(r.expires)
}

type input struct {
	Account  string `json:"account_id"`
	Name     string `json:"environment"`
	Platform string `json:"platform"`
	Ticket   string `json:"ticket"`
	Sealed   []byte `json:"sealed"`
	Confirm  bool   `json:"confirm"`
	Title    string `json:"title"`
	Text     string `json:"text"`
	Model    string `json:"model"`
	Verify   bool   `json:"verify"`
}
type result struct {
	Blocked     string `json:"blocked,omitempty"`
	Ticket      string `json:"ticket,omitempty"`
	Public      []byte `json:"public,omitempty"`
	Account     string `json:"accountId,omitempty"`
	Session     string `json:"sessionKey,omitempty"`
	Environment string `json:"environmentId,omitempty"`
	Build       string `json:"buildId,omitempty"`
}

func failure(err error, fallback string) string {
	var pe *protocol.Error
	code := provider.CodeOf(err)
	if errors.As(err, &pe) {
		code = pe.Reason
	}
	switch code {
	case cursorcloud.CodePlatform:
		return "platform"
	case cursorcloud.CodeBuild:
		return "build"
	case cursorcloud.CodeEnvironment:
		return "environment"
	case protocol.ReasonAlreadyPaired:
		return "paired"
	case protocol.ReasonQuotaExhausted:
		return "quota"
	case protocol.ReasonAccountNotFound, protocol.ReasonAccountPaused:
		return "account"
	case provider.CodeStartUnconfirmed:
		return "unknown"
	}
	return fallback
}

// Call returns expected provider failures as safe states. Authorization errors
// remain transport errors so the guest discards all state on revocation.
func (f *Flow) Call(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	allowed := func() bool { return f.authorize != nil && f.authorize(ctx, method, raw) == nil }
	if !allowed() {
		return nil, protocol.Unsupported("owner grant required")
	}
	s, err := f.club.Space(ctx, f.space)
	if err != nil {
		return nil, protocol.Unsupported("space unavailable")
	}
	var p input
	if json.Unmarshal(raw, &p) != nil {
		return result{Blocked: "input"}, nil
	}
	r := result{}
	switch method {
	case Prepare:
		key, e := f.key()
		if e != nil {
			return result{Blocked: "secure"}, nil
		}
		r.Public, e = x509.MarshalPKIXPublicKey(&key.PublicKey)
		if e != nil {
			return result{Blocked: "secure"}, nil
		}
		r.Ticket = f.issue(review{})
	case Add:
		if _, ok := f.take(p.Ticket, ""); !ok || !p.Confirm {
			return result{Blocked: "expired"}, nil
		}
		key, e := f.key()
		if e != nil {
			return result{Blocked: "secure"}, nil
		}
		// Only ciphertext crosses the guest bridge. The label binds this sealed
		// key to the one-use preparation issued by this specific page or server.
		secret, e := rsa.DecryptOAEP(sha256.New(), rand.Reader, key, p.Sealed, []byte(p.Ticket))
		if e != nil {
			return result{Blocked: "secure"}, nil
		}
		defer clear(secret)
		a, e := s.PairCursor(ctx, string(secret), allowed)
		if e != nil {
			r.Blocked = failure(e, "pair")
		} else {
			r.Account = a.AccountID
		}
		s.AuditCursorWeb(method, r.Account, r.Blocked)
		if !allowed() {
			return nil, protocol.Unsupported("owner grant expired")
		}
		return r, nil
	case Names:
		names, e := s.CursorNames(ctx, p.Account)
		if e != nil {
			return result{Blocked: failure(e, "check")}, nil
		}
		if !allowed() {
			return nil, protocol.Unsupported("owner grant expired")
		}
		return map[string]any{"names": names}, nil
	case Receipt:
		receipt, _, e := s.CursorReceipt(ctx, p.Account, true, allowed)
		if !allowed() {
			return nil, protocol.Unsupported("owner grant expired")
		}
		if e != nil {
			return result{Blocked: failure(e, "unknown")}, nil
		}
		return receipt, nil
	case Check:
		name := strings.TrimSpace(p.Name)
		if p.Account == "" || name == "" || len(name) > 256 || cursorcloud.PlatformLabel(p.Platform) == "" {
			return result{Blocked: "input"}, nil
		}
		prior, revision, e := s.CursorReceipt(ctx, p.Account, false, allowed)
		if e != nil {
			return result{Blocked: failure(e, "check")}, nil
		}
		if prior.ID != "" && !prior.Verified {
			return result{Blocked: "unknown"}, nil
		}
		target, e := s.CheckCursor(ctx, p.Account, name, p.Platform)
		if e != nil {
			return result{Blocked: failure(e, "check")}, nil
		}
		if !allowed() {
			return nil, protocol.Unsupported("owner grant expired")
		}
		r.Ticket = f.issue(review{account: p.Account, target: target, previous: revision})
		r.Environment, r.Build = target.EnvironmentID, target.BuildID
	case Start:
		v, ok := f.take(p.Ticket, p.Account)
		if !ok || !p.Confirm || p.Account == "" || v.target.Name != p.Name || v.target.Platform != p.Platform {
			return result{Blocked: "expired"}, nil
		}
		s.AuditCursorWeb(method, p.Account, "confirmed")
		session, e := s.StartCursor(ctx, protocol.StartSessionParams{AccountID: p.Account, Title: p.Title, Text: p.Text, Model: p.Model, Verify: p.Verify}, v.target, v.previous, allowed)
		if e != nil {
			r.Blocked = failure(e, "unknown")
		} else {
			r.Session = session.SessionKey
		}
		s.AuditCursorWeb(method, p.Account, r.Blocked)
		if !allowed() {
			return nil, protocol.Unsupported("owner grant expired")
		}
		return r, nil
	default:
		return nil, protocol.Unsupported("unsupported Cursor method")
	}
	if r.Ticket == "" {
		return result{Blocked: "busy"}, nil
	}
	return r, nil
}
