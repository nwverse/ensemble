package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
)

func TestAlwaysAllowListAndRevokeWhileTheOwnerRuns(t *testing.T) {
	u := newUpstream(t)
	data := shortDir(t)
	ctx := context.Background()
	dir, err := datadir.Open(data, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	st, _, err := dir.OpenSpace(core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	const acct, key = "a000000000001", "agent:gemini_tasks:a000000000001:t_1"
	if err := st.InsertAccount(ctx, store.Account{AccountID: acct, Provider: "gemini_tasks", DisplayName: "Gemini",
		Status: protocol.AccountActive, AssistantControl: "confirm", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertSessions(ctx, []store.Session{{SessionKey: key, AccountID: acct, Provider: "gemini_tasks",
		ExternalID: "t_1", Title: "构建任务", Kind: protocol.KindTask, CanSend: true}}, now); err != nil {
		t.Fatal(err)
	}
	for _, l := range []store.AlwaysAllowLease{
		{LeaseID: "aal_one", AccountID: acct, SessionKey: key, Scope: "turns", CreatedAt: now, MaxTurns: 20, UsedTurns: 3, GrantedVia: "club_agent_action_resolve"},
		{LeaseID: "aal_wide", AccountID: acct, Scope: "until_revoked", CreatedAt: now - 1, GrantedVia: "club_agent_always_allow_grant"},
		{LeaseID: "aal_old", AccountID: acct, SessionKey: key + "_other", Scope: "ttl", CreatedAt: now - 10, ExpiresAt: now - 5},
	} {
		if err := st.PutAlwaysAllowLease(ctx, l); err != nil {
			t.Fatal(err)
		}
	}

	// The owner keeps the data directory (and the store) open: list and revoke still work.
	code, out, errOut := runCmd(t, u, "always-allow", "list", "-data", data)
	if code != 0 || !strings.Contains(out, "aal_one") || !strings.Contains(out, "3/20") || !strings.Contains(out, "构建任务") ||
		!strings.Contains(out, "account "+acct) || strings.Contains(out, "aal_old") {
		t.Fatalf("list: %d %q %q", code, out, errOut)
	}
	code, out, _ = runCmd(t, u, "always-allow", "list", "-data", data, "-all", "-json", "-session", key)
	var listed struct {
		Leases []core.AlwaysAllowLeaseView `json:"leases"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &listed) != nil || len(listed.Leases) != 2 {
		t.Fatalf("list -all -json: %d %s", code, out)
	}
	if code, _, _ := runCmd(t, u, "always-allow", "revoke", "-data", data); code != 2 {
		t.Fatalf("revoke without a target: %d", code)
	}
	code, out, errOut = runCmd(t, u, "always-allow", "revoke", "-data", data, "-lease", "aal_one")
	if code != 0 || !strings.Contains(out, "revoked aal_one") || !strings.Contains(out, "1 lease(s) revoked") {
		t.Fatalf("revoke: %d %q %q", code, out, errOut)
	}
	if _, ok, _ := st.ActiveAlwaysAllowLease(ctx, acct, key, time.Now().UnixMilli()); !ok {
		t.Fatal("the account-wide lease should still cover the session")
	}
	code, out, _ = runCmd(t, u, "always-allow", "revoke", "-data", data, "-everything", "-reason", "done")
	if code != 0 || !strings.Contains(out, "revoked aal_wide") || !strings.Contains(out, "2 lease(s) revoked") {
		t.Fatalf("revoke everything: %d %q", code, out)
	}
	if _, ok, _ := st.ActiveAlwaysAllowLease(ctx, acct, key, time.Now().UnixMilli()); ok {
		t.Fatal("the owner still sees an active lease")
	}
	if l, _, _ := st.AlwaysAllowLease(ctx, "aal_wide"); l.RevokeReason != "done" {
		t.Fatalf("reason: %+v", l)
	}
	if code, _, _ := runCmd(t, u, "always-allow"); code != 2 {
		t.Fatalf("no subcommand: %d", code)
	}
}
