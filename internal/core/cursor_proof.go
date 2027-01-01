package core

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
)

func proofKey(account, agent string) string { return "cursor.proof.v1." + account + "." + agent }

// startWithProof appends the fixed verification request and remembers which run
// must answer it. scoped is a reviewed per-task adapter, or nil for the account's
// configured target.
func (s *Space) startWithProof(ctx context.Context, p protocol.StartSessionParams, scoped *cursorcloud.Adapter) (protocol.Session, error) {
	acct, err := s.requireAccount(ctx, p.AccountID)
	if err != nil {
		return protocol.Session{}, err
	}
	if acct.Provider != cursorcloud.Name {
		return protocol.Session{}, protocol.Unsupported("verify is only available for Cursor Cloud")
	}
	if strings.TrimSpace(p.Text) == "" {
		return protocol.Session{}, badInput("text is required")
	}
	if scoped == nil {
		a, err := s.cursorAccount(ctx, p.AccountID)
		if err != nil {
			return protocol.Session{}, err
		}
		name, platform := a.Target()
		scoped = a.ForTask(name, platform, nil)
	}
	tag := p.ProofTag
	if tag == "" {
		tag = cursorcloud.NewProofTag()
	} else if !cursorcloud.ValidProofTag(tag) {
		return protocol.Session{}, badInput("proof_tag is malformed")
	}
	// The record precedes the POST. Until the run is filled in, the evidence
	// stays unattributed and can never read as a pass.
	scoped.OnLaunch(func(agent, run string) error {
		b, _ := json.Marshal(cursorcloud.Proof{Tag: tag, Run: run})
		return s.store.PutSetting(context.WithoutCancel(ctx), proofKey(acct.AccountID, agent), string(b))
	})
	p.Text = strings.TrimSpace(p.Text) + cursorcloud.ProofRequest(tag)
	return s.startSession(ctx, p, scoped)
}

// cursorProof is nil when the launch did not ask for verification.
func (s *Space) cursorProof(ctx context.Context, account, agent string) (*cursorcloud.Proof, error) {
	raw, ok, err := s.store.Setting(ctx, proofKey(account, agent))
	if err != nil || !ok {
		return nil, err
	}
	p := new(cursorcloud.Proof)
	if json.Unmarshal([]byte(raw), p) != nil {
		return &cursorcloud.Proof{}, nil // unreadable, judged as untracked
	}
	return p, nil
}

// settleProof fills in the run of a launch whose answer was lost, only when
// Cursor's run list proves it. followed means a later run already exists.
func (s *Space) settleProof(ctx context.Context, a *cursorcloud.Adapter, key, account, agent string) (p *cursorcloud.Proof, followed bool, err error) {
	p, err = s.cursorProof(ctx, account, agent)
	if err != nil || p == nil || p.Tag == "" || p.Run != "" {
		return p, false, err
	}
	run, followed := a.FirstRun(ctx, key, agent)
	if run == "" {
		return p, followed, nil
	}
	p.Run = run
	b, _ := json.Marshal(p)
	return p, false, s.store.PutSetting(ctx, proofKey(account, agent), string(b))
}
