package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

// listFixture is one paired demo account the assistant may read, with its main session.
type listFixture struct {
	h     *exttest.Host
	club  *core.Club
	space *core.Space
	id    string
	main  string
}

func newListFixture(t *testing.T) listFixture {
	t.Helper()
	h, club := start(t)
	act(t, h, pageState{Page: pagePair, Provider: echo.Name}, actPair, map[string]string{fieldCredential: demoCredential})
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	status, _ := space.Status(ctx)
	id := status.Accounts[0].AccountID
	setControl(t, club, id, core.ControlRead)
	sessions, _ := space.Sessions(ctx)
	var main string
	for _, s := range sessions.Sessions {
		if s.CanSend {
			main = s.SessionKey
		}
	}
	if main == "" {
		t.Fatalf("sessions: %+v", sessions)
	}
	return listFixture{h: h, club: club, space: space, id: id, main: main}
}

// session stores one more session of the account, titled title, ranked at rank.
func (f listFixture) session(t *testing.T, external, title string, rank int64) string {
	t.Helper()
	key := core.SessionKey(echo.Name, f.id, external)
	if _, err := f.space.Store().UpsertSessions(context.Background(), []store.Session{{SessionKey: key, AccountID: f.id,
		Provider: echo.Name, ExternalID: external, Title: title, Kind: protocol.KindSide, CanSend: true, RankTimeMs: rank}}, rank); err != nil {
		t.Fatal(err)
	}
	return key
}

func (f listFixture) call(name string, args any) (string, error) {
	raw, ok := args.(json.RawMessage)
	if !ok {
		raw, _ = json.Marshal(args)
	}
	var res wire.ConnectorCallResult
	err := f.h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: name, Args: raw}, &res)
	return res.Text, err
}

type listOutput struct {
	Accounts []struct {
		AccountID string `json:"account_id"`
		Sessions  []struct {
			SessionKey  string          `json:"session_key"`
			Title       string          `json:"title"`
			Truncated   *bool           `json:"title_truncated"`
			FollowLease json.RawMessage `json:"follow_lease"`
		} `json:"sessions"`
		FollowLeases []struct {
			SessionTitle string `json:"session_title"`
		} `json:"follow_leases"`
	} `json:"accounts"`
	Missing []string `json:"missing_session_keys"`
}

// list calls club_agents_list and parses its JSON line (the first, unless a guide to hidden accounts comes first).
func (f listFixture) list(t *testing.T, args any) (listOutput, string) {
	t.Helper()
	text, err := f.call(toolList, args)
	if err != nil {
		t.Fatalf("list %v: %v", args, err)
	}
	first, _, _ := strings.Cut(text, "\n")
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "{") {
			first = line
			break
		}
	}
	var out listOutput
	if err := json.Unmarshal([]byte(first), &out); err != nil {
		t.Fatalf("list %v: %v in %q", args, err, first)
	}
	return out, text
}

func (o listOutput) keys() []string {
	var keys []string
	for _, a := range o.Accounts {
		for _, s := range a.Sessions {
			keys = append(keys, s.SessionKey)
		}
	}
	return keys
}

func longTitle(marker string) string {
	return strings.Repeat("长标题🙂", 750) + marker // 3750 runes and the marker
}

func TestListToolClipsLongTitles(t *testing.T) {
	f := newListFixture(t)
	const marker = "MARKER_END_42"
	long := f.session(t, "long", longTitle(marker), 2_000_000_000_000)
	short := f.session(t, "short", "短标题", 1_999_000_000_000)

	out, text := f.list(t, map[string]any{})
	first, rest, _ := strings.Cut(text, "\n")
	if strings.Contains(text, marker) {
		t.Fatalf("the full title is listed")
	}
	if len(first) > 4096 {
		t.Fatalf("listing weighs %d bytes", len(first))
	}
	if !strings.Contains(rest, "title_truncated=true") {
		t.Fatalf("no hint about cut titles: %q", rest)
	}
	var sawLong, sawShort bool
	for _, a := range out.Accounts {
		for _, s := range a.Sessions {
			switch s.SessionKey {
			case long:
				sawLong = true
				if utf8.RuneCountInString(s.Title) > listTitleRunes || !strings.HasSuffix(s.Title, "…") || s.Truncated == nil || !*s.Truncated {
					t.Fatalf("long title = %q (%d runes), truncated %v", s.Title, utf8.RuneCountInString(s.Title), s.Truncated)
				}
			case short:
				sawShort = true
				if s.Title != "短标题" || s.Truncated != nil {
					t.Fatalf("short title = %q, truncated %v", s.Title, s.Truncated)
				}
			}
		}
	}
	if !sawLong || !sawShort {
		t.Fatalf("sessions missing: %+v", out)
	}
	if strings.Count(first, `"title_truncated"`) != 1 {
		t.Fatalf("title_truncated on more than the long title: %s", first)
	}
	// query still matches the whole title
	out, _ = f.list(t, map[string]any{"query": marker})
	if keys := out.keys(); len(keys) != 1 || keys[0] != long {
		t.Fatalf("query on the cut part: %v", keys)
	}
}

func TestListToolClipsFollowLeaseSessionTitle(t *testing.T) {
	f := newListFixture(t)
	const marker = "LEASE_MARKER_7"
	full := longTitle(marker)
	key := f.session(t, "leased", full, 2_000_000_000_000)
	setControl(t, f.club, f.id, core.ControlFollow)
	if _, err := f.space.GrantFollowLease(context.Background(), protocol.GrantFollowLeaseParams{AccountID: f.id, SessionKey: key,
		TTL: "2h", MaxTurns: 2}); err != nil {
		t.Fatal(err)
	}
	out, text := f.list(t, map[string]any{})
	if strings.Contains(text, marker) || strings.Contains(text, full) {
		t.Fatalf("the full title is listed")
	}
	var leases int
	for _, a := range out.Accounts {
		for _, l := range a.FollowLeases {
			leases++
			if utf8.RuneCountInString(l.SessionTitle) > listTitleRunes {
				t.Fatalf("follow_leases session_title = %d runes", utf8.RuneCountInString(l.SessionTitle))
			}
		}
		for _, s := range a.Sessions {
			if s.SessionKey != key {
				continue
			}
			var l struct {
				SessionTitle string `json:"session_title"`
			}
			if err := json.Unmarshal(s.FollowLease, &l); err != nil || l.SessionTitle == "" || utf8.RuneCountInString(l.SessionTitle) > listTitleRunes {
				t.Fatalf("session follow_lease = %s, %v", s.FollowLease, err)
			}
		}
	}
	if leases != 1 {
		t.Fatalf("follow leases listed: %d", leases)
	}
}

func TestListToolSessionKeysFilter(t *testing.T) {
	f := newListFixture(t)
	k2 := f.session(t, "second", "第二对话", 2_000_000_000_000)
	const nope = "agent:echo:nope:x"

	// (a) one key: one account, one session, nothing missing
	out, _ := f.list(t, map[string]any{"session_keys": []string{k2}})
	if len(out.Accounts) != 1 || len(out.Accounts[0].Sessions) != 1 || out.Accounts[0].Sessions[0].SessionKey != k2 || out.Missing != nil {
		t.Fatalf("(a) %+v", out)
	}
	// (b) an unknown key is missing
	out, _ = f.list(t, map[string]any{"session_keys": []string{k2, nope}})
	if fmt.Sprint(out.keys()) != fmt.Sprint([]string{k2}) || fmt.Sprint(out.Missing) != fmt.Sprint([]string{nope}) {
		t.Fatalf("(b) %+v", out)
	}
	// (c) provider still applies
	out, _ = f.list(t, map[string]any{"provider": "gemini_tasks", "session_keys": []string{k2}})
	if len(out.Accounts) != 0 || fmt.Sprint(out.Missing) != fmt.Sprint([]string{k2}) {
		t.Fatalf("(c) %+v", out)
	}
	// (d) query still applies
	out, _ = f.list(t, map[string]any{"query": "zzz", "session_keys": []string{k2}})
	if len(out.Accounts) != 0 || fmt.Sprint(out.Missing) != fmt.Sprint([]string{k2}) {
		t.Fatalf("(d) %+v", out)
	}
	// (f) an empty list is no filter
	_, empty := f.list(t, map[string]any{"session_keys": []string{}})
	_, none := f.list(t, map[string]any{})
	if empty != none || !strings.Contains(none, f.main) || !strings.Contains(none, k2) || strings.Contains(none, "missing_session_keys") {
		t.Fatalf("(f) %q vs %q", empty, none)
	}
	// (g) too many keys
	many := make([]string, maxListSessionKeys+1)
	for i := range many {
		many[i] = fmt.Sprintf("agent:echo:x:%d", i)
	}
	if _, err := f.call(toolList, map[string]any{"session_keys": many}); err == nil || !strings.Contains(err.Error(), "at most 200") {
		t.Fatalf("(g) %v", err)
	}
	// (h) not a list
	if _, err := f.call(toolList, json.RawMessage(`{"session_keys":"`+k2+`"}`)); err == nil {
		t.Fatal("(h) a string taken for session_keys")
	}
	// (i) blanks and duplicates
	out, _ = f.list(t, map[string]any{"session_keys": []string{" " + k2 + " ", "", k2, "  "}})
	if fmt.Sprint(out.keys()) != fmt.Sprint([]string{k2}) || out.Missing != nil {
		t.Fatalf("(i) %+v", out)
	}
	// (j) sessions ranked below the listing are found by their keys, merged after the listed ones in listing order
	rows := make([]store.Session, 0, 510)
	for i := range 510 {
		ext := fmt.Sprintf("filler-%03d", i)
		rows = append(rows, store.Session{SessionKey: core.SessionKey(echo.Name, f.id, ext), AccountID: f.id, Provider: echo.Name,
			ExternalID: ext, Title: ext, Kind: protocol.KindSide, RankTimeMs: 3_000_000_000_000 + int64(i)})
	}
	if _, err := f.space.Store().UpsertSessions(context.Background(), rows, 3_000_000_000_000); err != nil {
		t.Fatal(err)
	}
	old := f.session(t, "old", "很久以前", 1)
	if listed, _ := f.space.Sessions(context.Background()); strings.Contains(fmt.Sprint(listed.Sessions), old) {
		t.Fatalf("(j) fixture: the old session is still in the listing")
	}
	inside := core.SessionKey(echo.Name, f.id, "filler-300")
	if listed, _ := f.space.Sessions(context.Background()); !strings.Contains(fmt.Sprint(listed.Sessions), inside) ||
		strings.Contains(fmt.Sprint(listed.Sessions), k2) {
		t.Fatalf("(j) fixture: %s must be in the listing and %s below it", inside, k2)
	}
	out, _ = f.list(t, map[string]any{"session_keys": []string{old, inside, k2}})
	if fmt.Sprint(out.keys()) != fmt.Sprint([]string{inside, k2, old}) || out.Missing != nil {
		t.Fatalf("(j) %+v", out)
	}
	// (e) an account at off: its keys are missing and its id is nowhere
	setControl(t, f.club, f.id, core.ControlOff)
	_, text := f.list(t, map[string]any{"session_keys": []string{k2}})
	out, _ = f.list(t, map[string]any{"session_keys": []string{k2}})
	if len(out.Accounts) != 0 || fmt.Sprint(out.Missing) != fmt.Sprint([]string{k2}) {
		t.Fatalf("(e) %+v", out)
	}
	if strings.Contains(strings.ReplaceAll(text, k2, ""), f.id) {
		t.Fatalf("(e) the off account's id is listed: %q", text)
	}
}

func TestListToolSessionKeysSkipsUnwantedAccounts(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	if _, err := f.space.AddAccount(ctx, protocol.AddAccountParams{Provider: echo.Name, Credential: demoCredential + "-2"}); err != nil {
		t.Fatal(err)
	}
	st, _ := f.space.Status(ctx)
	if len(st.Accounts) != 2 {
		t.Fatalf("accounts: %+v", st.Accounts)
	}
	for _, a := range st.Accounts {
		setControl(t, f.club, a.AccountID, core.ControlRead)
	}
	out, _ := f.list(t, map[string]any{})
	if len(out.Accounts) != 2 {
		t.Fatalf("both accounts not listed: %+v", out)
	}
	out, _ = f.list(t, map[string]any{"session_keys": []string{f.main}})
	if len(out.Accounts) != 1 || out.Accounts[0].AccountID != f.id || fmt.Sprint(out.keys()) != fmt.Sprint([]string{f.main}) {
		t.Fatalf("%+v", out)
	}
}

func TestListToolSchemaHasSessionKeys(t *testing.T) {
	// The host's schema check takes snake_case keys only, so the limit is in the description (as drive_refs' and
	// mcp_repos' are), not a maxItems.
	var s struct {
		Properties map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
			Items       struct {
				Type string `json:"type"`
			} `json:"items"`
		} `json:"properties"`
	}
	if readTools.Tools[0].Name != toolList {
		t.Fatalf("first read tool = %s", readTools.Tools[0].Name)
	}
	if err := json.Unmarshal(readTools.Tools[0].InputSchema, &s); err != nil {
		t.Fatal(err)
	}
	k := s.Properties["session_keys"]
	if k.Type != "array" || k.Items.Type != "string" || maxListSessionKeys != 200 ||
		!strings.Contains(k.Description, fmt.Sprintf("最多 %d 个", maxListSessionKeys)) {
		t.Fatalf("session_keys = %+v", k)
	}
	if _, ok := s.Properties["provider"]; !ok {
		t.Fatal("provider gone")
	}
	if _, ok := s.Properties["query"]; !ok {
		t.Fatal("query gone")
	}
}

// club_agent_read finds a session by its key, not by walking the listing: one ranked below it is readable, one of an
// account at off is still not found.
func TestReadLooksUpSessionByKeyBeyondListing(t *testing.T) {
	f := newListFixture(t)
	old := f.session(t, "old", "很久以前", 1)
	rows := make([]store.Session, 0, 510)
	for i := range 510 {
		ext := fmt.Sprintf("filler-%03d", i)
		rows = append(rows, store.Session{SessionKey: core.SessionKey(echo.Name, f.id, ext), AccountID: f.id, Provider: echo.Name,
			ExternalID: ext, Title: ext, Kind: protocol.KindSide, RankTimeMs: 3_000_000_000_000 + int64(i)})
	}
	if _, err := f.space.Store().UpsertSessions(context.Background(), rows, 3_000_000_000_000); err != nil {
		t.Fatal(err)
	}
	if listed, _ := f.space.Sessions(context.Background()); strings.Contains(fmt.Sprint(listed.Sessions), old) {
		t.Fatalf("fixture: the old session is still in the listing")
	}
	if _, err := f.call(toolRead, map[string]any{"session_key": old}); err != nil {
		t.Fatalf("read beyond the listing: %v", err)
	}
	setControl(t, f.club, f.id, core.ControlOff)
	if _, err := f.call(toolRead, map[string]any{"session_key": old}); err == nil || !strings.Contains(err.Error(), "没有这个会话") {
		t.Fatalf("read at off: %v", err)
	}
}

// A hidden session and the assistant's own active session are not in the assistant's view: asked for by key they are
// missing from club_agents_list, and club_agent_read does not find them.
func TestListToolSessionKeysHiddenAndAssistantSessionsAreMissing(t *testing.T) {
	f := newListFixture(t)
	ctx := context.Background()
	k2 := f.session(t, "second", "第二对话", 2_000_000_000_000)
	hidden := core.SessionKey(echo.Name, f.id, "hidden")
	if _, err := f.space.Store().UpsertSessions(ctx, []store.Session{{SessionKey: hidden, AccountID: f.id, Provider: echo.Name,
		ExternalID: "hidden", Title: "藏起来的", Kind: protocol.KindSide, CanSend: true, RankTimeMs: 2_500_000_000_000, IsHidden: true}},
		2_500_000_000_000); err != nil {
		t.Fatal(err)
	}
	if r, ok, err := f.space.Store().Session(ctx, hidden); err != nil || !ok || !r.IsHidden {
		t.Fatalf("fixture: hidden session = %+v, %v, %v", r, ok, err)
	}
	out, text := f.list(t, map[string]any{"session_keys": []string{hidden, k2}})
	if fmt.Sprint(out.keys()) != fmt.Sprint([]string{k2}) || fmt.Sprint(out.Missing) != fmt.Sprint([]string{hidden}) ||
		strings.Contains(text, "藏起来的") {
		t.Fatalf("hidden: %+v", out)
	}
	if _, err := f.call(toolRead, map[string]any{"session_key": hidden}); err == nil || !strings.Contains(err.Error(), "没有这个会话") {
		t.Fatalf("read hidden: %v", err)
	}

	if err := f.space.SetAssistantSessionKeys(ctx, []string{k2}); err != nil {
		t.Fatal(err)
	}
	out, _ = f.list(t, map[string]any{"session_keys": []string{k2, f.main}})
	if fmt.Sprint(out.keys()) != fmt.Sprint([]string{f.main}) || fmt.Sprint(out.Missing) != fmt.Sprint([]string{k2}) {
		t.Fatalf("assistant's own: %+v", out)
	}
	if _, err := f.call(toolRead, map[string]any{"session_key": k2}); err == nil || !strings.Contains(err.Error(), "没有这个会话") {
		t.Fatalf("read assistant's own: %v", err)
	}
}
