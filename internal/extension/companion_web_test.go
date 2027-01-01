package extension

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/persona/sdk/go/wire"
)

// webEcho is the echo provider under another name, so that the page has accounts to tell apart.
type webEcho struct {
	*echo.Provider
	name string
}

func (p webEcho) Name() string { return p.name }

// webUpstream is the bridge's way to the extension's own handler, with the identity Persona would vouch for.
type webUpstream struct{ handler func() http.Handler }

func (u webUpstream) Call(ctx context.Context, in companion.Request) (companion.Reply, error) {
	body, _ := json.Marshal(in)
	r := httptest.NewRequest(http.MethodPost, "http://plugin"+companion.PrivatePath, bytes.NewReader(body)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(wire.HeaderRole, "extension")
	r.Header.Set("X-Persona-Device", companionBridgeIdentity)
	w := httptest.NewRecorder()
	u.handler().ServeHTTP(w, r)
	var out companion.Reply
	switch w.Code {
	case http.StatusOK:
		return out, json.Unmarshal(w.Body.Bytes(), &out)
	case http.StatusForbidden:
		return out, companion.ErrDenied
	case http.StatusNotFound:
		return out, companion.ErrNotFound
	case http.StatusConflict:
		return out, companion.ErrConflict
	case http.StatusBadRequest:
		return out, companion.ErrInvalid
	}
	return out, companion.ErrUnavailable
}

// TestCompanionWebFixture is the Persona side for internal/web/companion-workspace.test.cjs: the real source, approval
// journal and bridge over echo accounts and a fake decision list. It runs only with COMPANION_WEB_DIR set, prints
// "ready <socket>" and then answers one line per command on stdin until stdin ends.
func TestCompanionWebFixture(t *testing.T) {
	dir := os.Getenv("COMPANION_WEB_DIR")
	if dir == "" {
		t.Skip("only for the Web Hub's browser tests")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	claude, grok := webEcho{echo.New(), "claude_chat"}, webEcho{echo.New(), "grok_bot"}
	club := core.New(core.Options{Registry: provider.NewRegistry(claude, grok), FollowUps: []time.Duration{}})
	defer club.Close()
	space, err := club.Space(ctx, core.DefaultSpace)
	must(err)
	cfg := &Config{CompanionContent: true, CompanionSend: true}
	confirm := "confirm"
	for _, a := range []struct {
		p     webEcho
		chats [][]string // title, then the messages
	}{
		{claude, [][]string{
			{"Plan the harbor picnic", "Draft a packing list for twelve people", "Add a rain plan"},
			{"Garden sensor readings", "Summarize last week's soil moisture", "Here is the key: sk-ant-api03-" + strings.Repeat("Fake0", 19) + "-FakeAA"},
			{"Translate the museum leaflet", "Translate the first page into French"},
		}},
		{grok, [][]string{
			{"Harbor ferry timetable", "Which ferries run on Sunday?"},
			{"Sort the recipe cards", "Group the cards by season"},
		}},
	} {
		cred := "echo-fixture"
		acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: a.p.name, Credential: cred})
		must(err)
		cfg.CompanionAccountIDs = append(cfg.CompanionAccountIDs, acct.AccountID)
		for _, chat := range a.chats {
			s, _, err := a.p.CreateSession(ctx, cred, chat[0], chat[1])
			must(err)
			for _, text := range chat[2:] {
				_, err = a.p.Send(ctx, cred, s.SessionRef(), provider.Outgoing{Text: text}, provider.SendContext{})
				must(err)
			}
		}
		_, err = club.Call(ctx, core.DefaultSpace, "club.accounts.sync", json.RawMessage(`{"account_id":"`+acct.AccountID+`"}`))
		must(err)
		_, err = space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: acct.AccountID, AssistantControl: &confirm})
		must(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "consent.sqlite"))
	must(err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	journal, err := companion.OpenConsentStore(db)
	must(err)
	cards := &fakeDecisions{refs: map[string]int{}}
	newHost := func() *duplexHost {
		return &duplexHost{root: ctx, space: space, config: func() *Config { return cfg }, epoch: uuid.NewString(),
			jobs: map[string]companion.Task{}, journal: journal, decisions: cards}
	}
	host := newHost()
	up := webUpstream{func() http.Handler {
		return companionSource(func() []string { return cfg.CompanionAccountIDs }, club.Call, func() *duplexHost { return host })
	}}
	stop := func() {}
	start := func() string {
		bctx, cancel := context.WithCancel(ctx)
		stop = cancel
		for range 50 { // the bridge before it may still hold the lock
			path, err := companion.StartBridge(bctx, dir, up)
			if err == nil {
				return path
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("the bridge does not start")
		return ""
	}
	fmt.Println("ready", start())
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		cmd, arg, _ := strings.Cut(in.Text(), " ")
		switch cmd {
		case "approve": // the newest card, as the owner
			cards.approve(cards.count() - 1)
		case "decline":
			cards.approve(cards.count() - 1)
			cards.mu.Lock()
			cards.cards[len(cards.cards)-1].Answer.Option = "Do not queue"
			cards.mu.Unlock()
		case "down":
			stop()
		case "up":
			start()
		case "restart": // the extension starts again: its open requests are gone
			host = newHost()
		case "control":
			for _, id := range cfg.CompanionAccountIDs {
				_, err = space.UpdateAccount(ctx, protocol.UpdateAccountParams{AccountID: id, AssistantControl: &arg})
				must(err)
			}
		case "content":
			cfg.CompanionContent = arg == "on"
		case "cards":
			fmt.Println(cards.count())
			continue
		case "sent": // how many times a text reached a provider
			n := 0
			for _, p := range []webEcho{claude, grok} {
				list, err := p.ListSessions(ctx, "echo-fixture")
				must(err)
				for _, s := range list {
					page, err := p.ListMessages(ctx, "echo-fixture", s.SessionRef(), provider.ListOptions{})
					must(err)
					for _, m := range page.Messages {
						if m.Role == protocol.RoleUser && m.Blocks[0].Text == arg {
							n++
						}
					}
				}
			}
			fmt.Println(n)
			continue
		default:
			t.Fatalf("unknown command %q", cmd)
		}
		fmt.Println("ok")
	}
	if err := in.Err(); err != nil {
		t.Fatal(err)
	}
}
