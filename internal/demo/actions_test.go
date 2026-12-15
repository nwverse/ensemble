package demo

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

type demoCaller struct {
	t    *testing.T
	ctx  context.Context
	club *core.Club
}

func (c demoCaller) call(method string, params, out any) error {
	c.t.Helper()
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			c.t.Fatal(err)
		}
		raw = b
	}
	res, err := c.club.Call(c.ctx, core.DefaultSpace, method, raw)
	if err != nil {
		return err
	}
	if out != nil {
		b, _ := json.Marshal(res)
		return json.Unmarshal(b, out)
	}
	return nil
}

func (c demoCaller) sessions() map[string]protocol.Session {
	c.t.Helper()
	var res protocol.SessionsResult
	if err := c.call("agentsrc.sessions", nil, &res); err != nil {
		c.t.Fatal(err)
	}
	out := map[string]protocol.Session{}
	for _, s := range res.Sessions {
		out[s.SessionKey[strings.LastIndex(s.SessionKey, ":")+1:]] = s
	}
	return out
}

func (c demoCaller) read(key string) *core.PendingActionSnapshot {
	c.t.Helper()
	var res core.ActionReadResult
	if err := c.call(protocol.MethodClubActionsRead, protocol.SessionParams{SessionKey: key}, &res); err != nil {
		c.t.Fatalf("read %s: %v", key, err)
	}
	return res.Action
}

func (c demoCaller) resolve(key, decision, fp string) (protocol.ResolveActionResult, error) {
	c.t.Helper()
	var res protocol.ResolveActionResult
	err := c.call(protocol.MethodClubActionsResolve, protocol.ResolveActionParams{SessionKey: key, Decision: decision, CardFingerprint: fp}, &res)
	return res, err
}

// waitUpdated waits for an agentsrc.updated event naming key.
func waitUpdated(t *testing.T, sub *core.Subscription, key string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-sub.Ready():
			for _, e := range sub.Take() {
				if slices.Contains(e.SessionKeys, key) {
					return
				}
			}
		case <-deadline:
			t.Fatalf("no update event for %s", key)
		}
	}
}

func TestDemoPendingActionCards(t *testing.T) {
	ctx := context.Background()
	club, err := NewClub(ctx, "0.7.62-test", core.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer club.Close()
	c := demoCaller{t, ctx, club}

	// The listing says which sessions wait (a card or the agent waiting), which run and which are idle.
	sessions := c.sessions()
	for id, want := range map[string]string{
		"task-cjk-bench":       protocol.SessionStatusWaiting,
		"duet-standalone-arch": protocol.SessionStatusWaiting,
		"muse-ui-spec":         protocol.SessionStatusWaiting,
		"task-release-audit":   protocol.SessionStatusWaiting,
		"bot_nightwatch/main":  protocol.SessionStatusRunning,
		"dot-bilingual-docs":   protocol.SessionStatusIdle,
		"groq-triage":          protocol.SessionStatusIdle,
	} {
		s, ok := sessions[id]
		if !ok || s.Status != want {
			t.Fatalf("%s: status %q, want %q (%+v)", id, s.Status, want, s)
		}
	}
	bench, duet, muse := sessions["task-cjk-bench"], sessions["duet-standalone-arch"], sessions["muse-ui-spec"]
	if bench.PendingActionFingerprint == "" || bench.PendingActionSummary == "" || sessions["task-release-audit"].PendingActionFingerprint != "" {
		t.Fatalf("listed pending card: bench=%+v audit=%+v", bench, sessions["task-release-audit"])
	}
	if bench.Model != "Gemini 2.5 Pro" {
		t.Fatalf("bench model: %q", bench.Model)
	}

	// The safe card passes the real dev-build whitelist and the red lines; the force push passes neither.
	safe := c.read(bench.SessionKey)
	if safe == nil || safe.Kind != provider.ActionKindRunCommand || safe.Command != "go test ./..." || !safe.SafeEligible ||
		safe.SafeReason != "dev_build_whitelisted_command" || safe.AutoConfirmRedline == nil || !safe.AutoConfirmRedline.Pass ||
		safe.Fingerprint != bench.PendingActionFingerprint {
		t.Fatalf("safe card: %+v", safe)
	}
	red := c.read(duet.SessionKey)
	if red == nil || red.Command != "git push --force origin main" || red.SafeEligible || red.AutoConfirmRedline == nil ||
		red.AutoConfirmRedline.Pass || red.AutoConfirmRedline.Reason != "remote_publish_forbidden" {
		t.Fatalf("red-line card: %+v", red)
	}
	choice := c.read(muse.SessionKey)
	if choice == nil || choice.Kind != provider.ActionKindChoice || len(choice.Options) != 2 || choice.SafeEligible {
		t.Fatalf("choice card: %+v", choice)
	}
	if a := c.read(sessions["task-release-audit"].SessionKey); a != nil {
		t.Fatalf("no card expected on the audit session: %+v", a)
	}
	if err := c.call(protocol.MethodClubActionsRead, protocol.SessionParams{SessionKey: sessions["dot-bilingual-docs"].SessionKey}, nil); protocol.ReasonOf(err) != protocol.ReasonProviderUnavailable {
		t.Fatalf("read on an agent without cards: %v", err)
	}

	// A stale fingerprint clicks nothing.
	if _, err := c.resolve(bench.SessionKey, "allow", "demo-stale"); protocol.ReasonOf(err) != protocol.ReasonFingerprintMismatch {
		t.Fatalf("stale fingerprint: %v", err)
	}
	if again := c.read(bench.SessionKey); again == nil || again.Fingerprint != safe.Fingerprint {
		t.Fatalf("card after a mismatch: %+v", again)
	}
	// A decision the card does not offer clicks nothing either.
	if _, err := c.resolve(duet.SessionKey, "option:1", red.Fingerprint); err == nil {
		t.Fatal("option:1 on a command card resolved")
	}

	sub := club.Subscribe(core.DefaultSpace)
	defer sub.Close()

	res, err := c.resolve(bench.SessionKey, "allow", safe.Fingerprint)
	if err != nil || !res.Resolved || res.Decision != "allow" || res.CardFingerprint != safe.Fingerprint || !res.Settled {
		t.Fatalf("allow: %+v %v", res, err)
	}
	waitUpdated(t, sub, bench.SessionKey)
	if s := c.sessions()["task-cjk-bench"]; s.Status != protocol.SessionStatusRunning || s.PendingActionFingerprint != "" {
		t.Fatalf("bench right after allow: %+v", s)
	}
	if _, err := c.resolve(bench.SessionKey, "allow", safe.Fingerprint); protocol.ReasonOf(err) != protocol.ReasonNoPendingAction {
		t.Fatalf("second resolve: %v", err)
	}
	if a := c.read(bench.SessionKey); a != nil {
		t.Fatalf("card still pending after allow: %+v", a)
	}

	if res, err := c.resolve(duet.SessionKey, "deny", red.Fingerprint); err != nil || !res.Resolved || res.Decision != "deny" {
		t.Fatalf("deny: %+v %v", res, err)
	}
	if s := c.sessions()["duet-standalone-arch"]; s.Status != protocol.SessionStatusIdle || s.PendingActionFingerprint != "" {
		t.Fatalf("duet right after deny: %+v", s)
	}
	if res, err := c.resolve(muse.SessionKey, "option:2", choice.Fingerprint); err != nil || !res.Resolved || res.Decision != "option:2" {
		t.Fatalf("option:2: %+v %v", res, err)
	}

	// The follow-up re-read stores each receipt.
	receipts := map[string]string{
		bench.SessionKey: "已获准并执行 `go test ./...`",
		duet.SessionKey:  "已按你的决定跳过 `git push --force origin main`",
		muse.SessionKey:  "已按你的选择采用方案 2：全暗色终端指挥台风格",
	}
	deadline := time.Now().Add(5 * time.Second)
	for key, want := range receipts {
		for {
			var page protocol.MessagePage
			if err := c.call("agentsrc.messages", protocol.MessagesParams{SessionKey: key}, &page); err != nil {
				t.Fatal(err)
			}
			last := page.Messages[len(page.Messages)-1]
			if strings.Contains(last.Blocks[len(last.Blocks)-1].Text, want) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: no receipt %q: last=%+v", key, want, last)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// The next full sync settles every answered session idle, its card gone.
	space, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []protocol.Session{bench, duet, muse} {
		if err := space.SyncAccount(ctx, s.AccountID); err != nil {
			t.Fatal(err)
		}
	}
	after := c.sessions()
	for _, id := range []string{"task-cjk-bench", "duet-standalone-arch", "muse-ui-spec"} {
		if s := after[id]; s.Status != protocol.SessionStatusIdle || s.PendingActionFingerprint != "" || s.PendingActionSummary != "" {
			t.Fatalf("%s after a full sync: %+v", id, s)
		}
	}
}

func TestDemoCardFingerprintsAreDeterministic(t *testing.T) {
	fps := func() []string {
		suite, _ := NewSuite(nil)
		var out []string
		for _, ad := range suite.adapters {
			for _, s := range ad.sessions {
				if s.card != nil {
					out = append(out, s.card.fingerprint(ad.spec.name, s.remote.ExternalID))
				}
			}
		}
		return out
	}
	a, b := fps(), fps()
	if len(a) != 3 || !slices.Equal(a, b) {
		t.Fatalf("fingerprints: %v vs %v", a, b)
	}
	card := demoCard{Kind: provider.ActionKindRunCommand, Command: "go test ./..."}
	other := card
	other.Command = "go test -race ./..."
	if card.fingerprint("p", "s") == other.fingerprint("p", "s") || card.fingerprint("p", "s") == card.fingerprint("p", "t") {
		t.Fatal("fingerprint ignores what the card says or where it is")
	}
}
