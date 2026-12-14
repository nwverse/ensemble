package gemininative

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/ensemble/internal/vault"
)

// The whole way through the club: pairing a pasted gemini-app2api state.json, the first sync pinning it to the
// minimal credential (its API keys gone), sends carrying the stored transcript, a model chosen per send, and an
// unknown model refused before anything goes out.
func TestThroughTheClub(t *testing.T) {
	f := newFake(t)
	f.answer = ok("cedar", 3, "Gemini 4 Neon")
	a := f.adapter(t, Options{})
	v := vault.NewMemory()
	club := core.New(core.Options{Registry: provider.NewRegistry(a), FollowUps: []time.Duration{},
		OpenSpace: func(string) (store.Store, vault.Vault, error) { return store.NewMemory(), v, nil }})
	defer club.Close()
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	state := `{"profile":{"clientId":"` + testClient + `","clientSecret":"s3cret"},"accounts":[{"label":"side","refreshToken":"alice"}],
		"keys":[{"label":"k","key":"sk-gateway-secret"}]}`
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: Name, Credential: state})
	if err != nil {
		t.Fatal(err)
	}
	if acct.Provider != Name {
		t.Fatalf("%+v", acct)
	}
	if err := space.SyncAccount(ctx, acct.AccountID); err != nil {
		t.Fatal(err)
	}
	stored, _, _ := v.Get(ctx, acct.AccountID)
	if strings.Contains(stored, "sk-gateway-secret") || !strings.Contains(stored, `"account":"google:sub-alice"`) {
		t.Fatalf("pinned credential %s", stored)
	}
	key := core.SessionKey(Name, acct.AccountID, SessionID)
	m, err := space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: "00000000-0000-4000-8000-000000000001", Text: "remember cedar"})
	if err != nil || m.Local == nil || m.Local.Status != protocol.LocalSent {
		t.Fatalf("%+v %v", m, err)
	}
	f.answer = ok("It was cedar", 1, "Gemini 4 Hydrogen")
	m, err = space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: "00000000-0000-4000-8000-000000000002",
		Text: "which word?", Model: "hydrogen"})
	if err != nil || m.Local == nil || m.Local.Status != protocol.LocalSent {
		t.Fatalf("%+v %v", m, err)
	}
	last := f.turns[len(f.turns)-1]
	if last.Mode != 1 || !strings.Contains(last.Text, "[User]\nremember cedar") || !strings.Contains(last.Text, "[Assistant]\ncedar") ||
		!strings.HasSuffix(last.Text, "[User]\nwhich word?") {
		t.Fatalf("second turn %+v", last)
	}
	n := len(f.turns)
	m, _ = space.Send(ctx, protocol.SendParams{SessionKey: key, ClientID: "00000000-0000-4000-8000-000000000003",
		Text: "x", Model: "gpt-9"})
	if len(f.turns) != n || (m.Local != nil && m.Local.Status == protocol.LocalSent) {
		t.Fatalf("an unknown model must not reach Google: %+v", m)
	}
}
