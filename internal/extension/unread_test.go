package extension

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

// club_agents_list shows both unread states of a session (unread: Ensemble's, platform_unread: the service's own),
// what each account's service allows, and the sync mode in force.
func TestListToolShowsBothUnreadStates(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	key := core.SessionKey(echo.Name, f.id, "seen-on-web")
	if _, err := f.space.Store().UpsertSessions(ctx, []store.Session{{SessionKey: key, AccountID: f.id, Provider: echo.Name,
		ExternalID: "seen-on-web", Title: "web", Kind: protocol.KindSide, CanSend: true, RankTimeMs: 2_000_000_000_000,
		PlatformUnread: 2, PlatformUnreadKnown: true, PlatformUnreadAt: 2_000_000_000_000}}, 2_000_000_000_000); err != nil {
		t.Fatal(err)
	}
	text, err := f.call(toolList, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(text, "\n")
	var out struct {
		UnreadSync string `json:"unread_sync"`
		Accounts   []struct {
			PlatformUnread string `json:"platform_unread"`
			Sessions       []struct {
				SessionKey          string `json:"session_key"`
				Unread              *int   `json:"unread"`
				PlatformUnread      *int   `json:"platform_unread"`
				PlatformUnreadSince string `json:"platform_unread_since"`
			} `json:"sessions"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(line), &out); err != nil {
		t.Fatalf("%v in %s", err, line)
	}
	if out.UnreadSync != string(core.UnreadSyncTwoWay) || len(out.Accounts) != 1 || out.Accounts[0].PlatformUnread != "none" {
		t.Fatalf("%s", line)
	}
	seen := false
	for _, s := range out.Accounts[0].Sessions {
		if s.Unread == nil {
			t.Fatalf("Ensemble's unread is always there: %s", line)
		}
		switch s.SessionKey {
		case key:
			seen = true
			if s.PlatformUnread == nil || *s.PlatformUnread != 2 || s.PlatformUnreadSince != time.UnixMilli(2_000_000_000_000).UTC().Format(time.RFC3339) {
				t.Fatalf("%s", line)
			}
		default:
			if s.PlatformUnread != nil {
				t.Fatalf("an unknown service unread is left out: %s", line)
			}
		}
	}
	if !seen {
		t.Fatalf("%s", line)
	}
	for _, s := range []struct {
		info core.UnreadSyncInfo
		want string
	}{{core.UnreadSyncInfo{Reads: true, Clears: true}, "read_and_clear"}, {core.UnreadSyncInfo{Reads: true}, "read"}, {core.UnreadSyncInfo{}, "none"}} {
		if got := platformUnreadSupport(s.info); got != s.want {
			t.Errorf("%+v: %s", s.info, got)
		}
	}
}

// The unread_sync setting sets the club's mode; an empty or unknown one is the default (two-way), and the manifest
// offers exactly the four modes with two_way as its default.
func TestUnreadSyncSetting(t *testing.T) {
	for cfg, want := range map[string]core.UnreadSync{
		`{"demo_echo":true}`:                     core.UnreadSyncTwoWay,
		`{"unread_sync":"independent"}`:          core.UnreadSyncIndependent,
		`{"unread_sync":"platform_to_ensemble"}`: core.UnreadSyncFromPlatform,
		`{"unread_sync":"ensemble_to_platform"}`: core.UnreadSyncToPlatform,
		`{"unread_sync":"two_way"}`:              core.UnreadSyncTwoWay,
	} {
		club := core.New(core.Options{Registry: provider.NewRegistry(), FollowUps: []time.Duration{}})
		club.SetUnreadSync(core.UnreadSyncFromPlatform) // whatever it was, the setting decides
		startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(cfg))
		if got := club.UnreadSync(); got != want {
			t.Errorf("%s: %s, want %s", cfg, got, want)
		}
	}
	if m := (Config{UnreadSync: "sideways"}).unreadSync(); m != core.UnreadSyncTwoWay {
		t.Fatal(m)
	}
	var manifest struct {
		Configuration struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(pac.Manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Type    string `json:"type"`
		Default string `json:"default"`
		OneOf   []struct {
			Const string `json:"const"`
			Title string `json:"title"`
		} `json:"oneOf"`
	}
	raw, ok := manifest.Configuration.Properties["unread_sync"]
	if !ok || json.Unmarshal(raw, &p) != nil || p.Type != "string" || p.Default != string(core.DefaultUnreadSync) || len(p.OneOf) != len(core.UnreadSyncModes) {
		t.Fatalf("%+v", p)
	}
	for i, m := range core.UnreadSyncModes {
		if p.OneOf[i].Const != string(m) || p.OneOf[i].Title == "" {
			t.Errorf("choice %d: %+v", i, p.OneOf[i])
		}
	}
}
