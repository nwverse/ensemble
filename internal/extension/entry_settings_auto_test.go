package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/persona/sdk/go/exttest"
)

func (f *entryFixture) updateTwice(revision string, values map[string]any, confirmed ...string) error {
	return f.call("update", map[string]any{"contribution": EntrySettingsContribution, "entry": f.account,
		"revision": revision, "values": values, "second_confirmed": confirmed}, nil)
}

// Auto is named as an option of two confirmations, with the account page's own risk text, to a hub that keeps them
// and to no other.
func TestEntrySettingsAutoDeclaresTwoConfirmations(t *testing.T) {
	f := newEntryFixture(t)
	for _, locale := range []string{"zh-Hans", "en"} {
		var res struct {
			Entries []entrySetting `json:"entries"`
		}
		if err := f.call("list", map[string]any{"contribution": EntrySettingsContribution, "locale": locale, "second_confirmation": true}, &res); err != nil {
			t.Fatal(err)
		}
		c := res.Entries[0].SecondConfirmations
		if len(c) != 1 || c[0].Field != fieldControl || c[0].Value != "auto" {
			t.Fatalf("%s: %+v", locale, c)
		}
		if page := autoConfirmItems(lang(locale))[0].Subtitle; c[0].Message != page || len([]rune(page)) > 1000 {
			t.Errorf("%s: the cards say %q, the page %q", locale, c[0].Message, page)
		}
	}
	if e := f.entry(t); e.SecondConfirmations != nil {
		t.Fatalf("told an older hub: %+v", e.SecondConfirmations)
	}
}

// Without the hub's word that the owner confirmed twice, Auto is refused, alone or among other fields, and nothing of
// the call is saved. With it Auto is on.
func TestEntrySettingsAutoNeedsTwoConfirmations(t *testing.T) {
	f := newEntryFixture(t)
	rev := f.entry(t).Revision
	for _, values := range []map[string]any{{fieldControl: "auto"}, {fieldControl: " auto "}, {fieldControl: "auto", fieldName: "改名", fieldPaused: true}} {
		for _, confirmed := range [][]string{nil, {}, {fieldName}} {
			err := f.updateTwice(rev, values, confirmed...)
			if codeOf(err) != codeEntryInvalid || !strings.Contains(err.Error(), "two confirmations") || len(err.Error()) > 300 {
				t.Errorf("%v %v: %v", values, confirmed, err)
			}
		}
	}
	// The word is the hub's alone: among the values it is no setting.
	if err := f.update(rev, map[string]any{fieldControl: "auto", "second_confirmed": []string{fieldControl}}); codeOf(err) != codeEntryInvalid {
		t.Errorf("as a value: %v", err)
	}
	if f.entry(t).Revision != rev {
		t.Fatal("a refused call saved something")
	}
	if err := f.updateTwice("stale", map[string]any{fieldControl: "auto"}, fieldControl); codeOf(err) != codeEntryStale {
		t.Errorf("stale: %v", err)
	}
	if err := f.updateTwice(rev, map[string]any{fieldControl: "auto"}, fieldControl); err != nil || f.acct(t).AssistantControl != "auto" {
		t.Fatalf("confirmed twice: %v %q", err, f.acct(t).AssistantControl)
	}
	// Already on: another setting needs no second confirmation; nor does any step down.
	if err := f.update(f.entry(t).Revision, map[string]any{fieldControl: "auto", fieldInbox: false}); err != nil {
		t.Errorf("another field while on: %v", err)
	}
	for _, level := range []core.Control{core.ControlFollow, core.ControlConfirm, core.ControlRead, core.ControlOff} {
		if err := f.updateTwice(f.entry(t).Revision, map[string]any{fieldControl: "auto"}, fieldControl); err != nil {
			t.Fatal(err)
		}
		if err := f.update(f.entry(t).Revision, map[string]any{fieldControl: level}); err != nil || f.acct(t).AssistantControl != string(level) {
			t.Errorf("down to %s: %v", level, err)
		}
	}
}

// quotaModelGemini has models to choose from and an allowance.
type quotaModelGemini struct{ *fakeModelGemini }

func (quotaModelGemini) ReadQuota(context.Context, string) ([]provider.QuotaReading, error) {
	return []provider.QuotaReading{{Kind: protocol.QuotaKindRequests, Limit: 100, Remaining: 60, Window: "day"}}, nil
}

// null is no value for the default model or the avatar's allowance: it neither clears them nor lets the rest of the
// call through, while an explicit empty model still clears it.
func TestEntrySettingsNullModelAndQuota(t *testing.T) {
	club := core.New(core.Options{Registry: provider.NewRegistry(quotaModelGemini{&fakeModelGemini{}}), WatchLimit: -1})
	startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"browser_providers":true}`))
	ctx := context.Background()
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: providerGemini, Credential: "fixture-gemini-cred"})
	if err != nil {
		t.Fatal(err)
	}
	if err := call(ctx, club, protocol.MethodClubAccountsSync, protocol.AccountParams{AccountID: acct.AccountID}, nil); err != nil {
		t.Fatal(err)
	}
	f := &entryFixture{club: club, space: space, account: acct.AccountID, handler: entrySettingsHandler(club, nil)}
	if err := f.update(f.entry(t).Revision, map[string]any{fieldDefaultModel: "Pro", fieldQuotaDisplay: protocol.QuotaDisplayAuto}); err != nil {
		t.Fatal(err)
	}
	before := f.entry(t)
	for _, k := range []string{fieldDefaultModel, fieldQuotaDisplay} {
		for _, values := range []map[string]any{{k: nil}, {k: nil, fieldName: "不该保存"}} {
			if err := f.update(before.Revision, values); codeOf(err) != codeEntryInvalid {
				t.Errorf("%v: %v", values, err)
			}
			if now := f.entry(t); now.Revision != before.Revision {
				t.Fatalf("%v changed %+v to %+v", values, before.Values, now.Values)
			}
		}
	}
	if err := f.update(before.Revision, map[string]any{fieldDefaultModel: ""}); err != nil || f.acct(t).DefaultModel != "" {
		t.Errorf("explicit empty: %v", err)
	}
}
