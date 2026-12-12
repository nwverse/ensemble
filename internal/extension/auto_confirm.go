package extension

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
)

const (
	// autoConfirmProtocolV1 is the hub's guarded conditional auto-confirm negotiation.
	autoConfirmProtocolV1 = "guarded-auto-confirm-v1"
	// autoConfirmTTL stays below the hub's default 120-second policy cap. A policy with a shorter cap safely falls
	// back to the phone card.
	autoConfirmTTL = 60 * time.Second
	// maxAutoConfirmGrants bounds one connector process's short-lived, single-use credentials.
	maxAutoConfirmGrants = 128
)

// autoConfirmRecord is what a describe-time credential is bound to. The hub supplies the same raw args to do; the
// extension refuses any other action, args, account, session, control level, operation, or lease.
type autoConfirmRecord struct {
	action     string
	argsHash   [sha256.Size]byte
	accountID  string
	sessionKey string
	leaseID    string
	// alwaysAllowID is the always-allow lease (aal_…) a club_agent_action_resolve credential was issued under; set,
	// leaseID is empty and actions.do re-checks that lease, the live card and EvaluateAlwaysAllowCard instead of the
	// level's own auto-confirm rules.
	alwaysAllowID string
	level         core.Control
	operation     core.Operation
	issuedAt      time.Time
	expiresAt     time.Time
}

// autoConfirmVault holds only in-memory, single-use grants. Tokens are never logged or persisted.
type autoConfirmVault struct {
	mu     sync.Mutex
	grants map[string]autoConfirmRecord
}

func (v *autoConfirmVault) issue(rec autoConfirmRecord, now time.Time) (wire.ConnectorAutoConfirm, bool) {
	rec.issuedAt = now
	rec.expiresAt = now.Add(autoConfirmTTL)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.grants == nil {
		v.grants = make(map[string]autoConfirmRecord)
	}
	v.pruneLocked(now)
	for {
		var raw [24]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return wire.ConnectorAutoConfirm{}, false
		}
		token := "ac1_" + hex.EncodeToString(raw[:])
		if _, exists := v.grants[token]; exists {
			continue
		}
		if len(v.grants) >= maxAutoConfirmGrants {
			oldestToken, oldestAt := "", time.Time{}
			for candidate, grant := range v.grants {
				if oldestToken == "" || grant.issuedAt.Before(oldestAt) {
					oldestToken, oldestAt = candidate, grant.issuedAt
				}
			}
			delete(v.grants, oldestToken)
		}
		v.grants[token] = rec
		return wire.ConnectorAutoConfirm{Token: token, ExpiresAt: rec.expiresAt}, true
	}
}

func (v *autoConfirmVault) pruneLocked(now time.Time) {
	for token, rec := range v.grants {
		if !now.Before(rec.expiresAt) {
			delete(v.grants, token)
		}
	}
}

// take atomically consumes a token only when it matches the action and exact raw args bytes it was issued for.
// Expired and mismatched grants are discarded as well.
func (v *autoConfirmVault) take(token, action string, args json.RawMessage, now time.Time) (autoConfirmRecord, bool) {
	if token == "" {
		return autoConfirmRecord{}, false
	}
	hash := sha256.Sum256(args)
	v.mu.Lock()
	defer v.mu.Unlock()
	rec, ok := v.grants[token]
	if !ok {
		return autoConfirmRecord{}, false
	}
	if !now.Before(rec.expiresAt) || rec.action != action || rec.argsHash != hash {
		delete(v.grants, token)
		return autoConfirmRecord{}, false
	}
	delete(v.grants, token)
	return rec, true
}

// autoConfirmLeaseID binds a lease only where the operation consumes it. Auto may have a still-active follow lease
// after a Follow -> Auto switch, but its auto-confirm credential must not expect that lease.
func autoConfirmLeaseID(level core.Control, lease *store.FollowLease) string {
	if level != core.ControlFollow || lease == nil {
		return ""
	}
	return lease.LeaseID
}

// issueAutoConfirm returns a credential only after the caller's control, lease and guard checks allowed the call and
// the hub explicitly negotiated guarded auto-confirm. Follow needs a lease on this exact session and operation.
func (t *tools) issueAutoConfirm(p wire.ConnectorCallParams, rec autoConfirmRecord, verdict core.Verdict) *wire.ConnectorAutoConfirm {
	if p.ApprovalProtocol != autoConfirmProtocolV1 || verdict != core.Allow || rec.accountID == "" {
		return nil
	}
	if rec.alwaysAllowID != "" {
		// The owner's always-allow lease stands in for Auto / a follow lease: any level that lets the assistant ask to
		// send, for one exact session, for the card's allow only.
		if rec.operation != core.OpSend || rec.sessionKey == "" ||
			(rec.level != core.ControlConfirm && rec.level != core.ControlFollow && rec.level != core.ControlAuto) {
			return nil
		}
		rec.leaseID = ""
	} else {
		switch rec.level {
		case core.ControlAuto:
			rec.leaseID = ""
			if rec.operation != core.OpSend && rec.operation != core.OpStart && rec.operation != core.OpInterrupt {
				return nil
			}
		case core.ControlFollow:
			if (rec.operation != core.OpSend && rec.operation != core.OpInterrupt) ||
				rec.sessionKey == "" || rec.leaseID == "" {
				return nil
			}
		default:
			return nil
		}
	}
	rec.action = p.Name
	rec.argsHash = sha256.Sum256(p.Args)
	grant, ok := t.autoConfirms.issue(rec, t.club.Now())
	if !ok {
		return nil
	}
	return &grant
}

// takeAutoConfirm validates the hub's approval fields before any write. A bad or replayed token fails closed; it is
// never downgraded to an ordinary card path here.
func (t *tools) takeAutoConfirm(p wire.ConnectorDoParams) (*autoConfirmRecord, error) {
	if p.ApprovalMode == "" && p.ApprovalToken == "" {
		return nil, nil
	}
	if p.ApprovalMode == "" || p.ApprovalToken == "" {
		return nil, protocol.Invalid("approval_mode and approval_token are required together")
	}
	if p.ApprovalMode != wire.ConnectorApprovalModeAutoConfirm {
		return nil, protocol.Invalid("unsupported approval_mode")
	}
	rec, ok := t.autoConfirms.take(p.ApprovalToken, p.Name, p.Args, t.club.Now())
	if !ok {
		return nil, protocol.Invalid("approval token is invalid, expired, replayed, or bound to another action or arguments")
	}
	return &rec, nil
}

func (r autoConfirmRecord) matches(accountID, sessionKey string, level core.Control, op core.Operation,
	lease *store.FollowLease, now int64) bool {
	if r.accountID != accountID || r.sessionKey != sessionKey || r.level != level || r.operation != op {
		return false
	}
	if r.alwaysAllowID != "" {
		return r.leaseID == "" // the always-allow lease itself is re-checked on the live card in actions.do
	}
	switch level {
	case core.ControlAuto:
		return r.leaseID == ""
	case core.ControlFollow:
		return r.leaseID != "" && lease != nil && lease.LeaseID == r.leaseID &&
			lease.SessionKey == sessionKey && lease.IsActive(now)
	}
	return false
}

func (t *tools) checkAutoConfirm(rec *autoConfirmRecord, accountID, sessionKey string, level core.Control,
	op core.Operation, lease *store.FollowLease) error {
	if rec == nil {
		return nil
	}
	if !rec.matches(accountID, sessionKey, level, op, lease, t.club.Now().UnixMilli()) {
		return protocol.Invalid("approval token no longer matches the account, session, control level or active lease")
	}
	return nil
}
