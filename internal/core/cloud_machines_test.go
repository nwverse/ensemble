package core

import (
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

func TestCloudMachineAccounts(t *testing.T) {
	club := New(Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
	t.Cleanup(club.Close)
	s, err := club.Space(t.Context(), DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range []store.Account{
		{AccountID: "a1", Provider: "grok_bot", ExternalAccountID: "one", Status: protocol.AccountPaused},
		{AccountID: "a2", Provider: "grok_bot", ExternalAccountID: "one", Status: protocol.AccountActive}, // the same login again
		{AccountID: "a3", Provider: "grok_bot", ExternalAccountID: "one", Status: protocol.AccountActive},
		{AccountID: "a4", Provider: "grok_bot", ExternalAccountID: "two", Status: protocol.AccountError},
		{AccountID: "a5", Provider: "muse", ExternalAccountID: "one", Status: protocol.AccountActive},
		{AccountID: "a6", Provider: "grok_bot", Status: protocol.AccountActive}, // unknown logins are not one login
		{AccountID: "a7", Provider: "grok_bot", Status: protocol.AccountActive},
	} {
		a.CreatedAt = int64(i + 1)
		if err := s.store.InsertAccount(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.CloudMachineAccounts(t.Context(), "grok_bot")
	if err != nil {
		t.Fatal(err)
	}
	ids := ""
	for _, a := range got {
		ids += a.AccountID + " "
	}
	if ids != "a2 a4 a6 a7 " {
		t.Errorf("accounts = %s", ids)
	}
}
