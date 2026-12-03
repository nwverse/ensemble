package extension

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
)

// readHarness pairs the demo agent at the read level and seeds its main session with msg; call runs club_agent_read
// with args (session_key filled in) and answers its raw JSON.
func readHarness(t *testing.T, msg store.Message) (call func(args map[string]any) (string, error), space *core.Space, main string) {
	t.Helper()
	h, club := start(t)
	act(t, h, pageState{Page: pagePair, Provider: echo.Name}, actPair, map[string]string{fieldCredential: demoCredential})
	ctx := context.Background()
	space, _ = club.Space(ctx, core.DefaultSpace)
	status, _ := space.Status(ctx)
	setControl(t, club, status.Accounts[0].AccountID, core.ControlRead)
	sessions, _ := space.Sessions(ctx)
	for _, s := range sessions.Sessions {
		if s.CanSend {
			main = s.SessionKey
		}
	}
	if main == "" {
		t.Fatalf("sessions: %+v", sessions)
	}
	if _, err := space.Store().UpsertMessages(ctx, main, []store.Message{msg}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	call = func(args map[string]any) (string, error) {
		args["session_key"] = main
		raw, _ := json.Marshal(args)
		var res wire.ConnectorCallResult
		err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: Connector, Name: toolRead, Args: raw}, &res)
		if err != nil {
			return "", err
		}
		_, body, ok := strings.Cut(res.Text, "\n")
		if !ok {
			t.Fatalf("no JSON in %q", res.Text)
		}
		return body, nil
	}
	return call, space, main
}

type readReply struct {
	HasMore     *bool `json:"has_more"`
	HasMoreText bool  `json:"has_more_text"`
	Messages    []struct {
		ID         string `json:"id"`
		Chars      int    `json:"chars"`
		Truncated  bool   `json:"truncated"`
		TotalChars int    `json:"total_chars"`
		NextOffset *int   `json:"next_offset"`
		Incomplete bool   `json:"incomplete_at_source"`
		Text       string `json:"text"`
	} `json:"messages"`
}

// parseRead parses a club_agent_read reply (body, err as the call answers them).
func parseRead(t *testing.T) func(body string, err error) readReply {
	return func(body string, err error) readReply {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var r readReply
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatalf("parse: %v\n%.300s", err, body)
		}
		return r
	}
}

func TestReadLongMessageContinuation(t *testing.T) {
	full := strings.Repeat("长", 30000)
	call, space, main := readHarness(t, store.Message{ExternalID: "rc_long", Role: protocol.RoleAssistant,
		Blocks: []protocol.Block{protocol.TextBlock(full)}, CreateTimeMs: time.Now().UnixMilli() + 60_000})
	page, err := space.Messages(context.Background(), protocol.MessagesParams{SessionKey: main, Limit: defaultTurns * 2})
	if err != nil {
		t.Fatal(err)
	}
	find := func(r readReply) int {
		for i, m := range r.Messages {
			if m.ID == "rc_long" {
				return i
			}
		}
		t.Fatalf("rc_long not read: %+v", r.Messages)
		return -1
	}

	// Default: the whole text, as before.
	r := parseRead(t)(call(map[string]any{}))
	m := r.Messages[find(r)]
	if m.Chars != 30000 || m.Text != full || m.Truncated || m.NextOffset != nil || m.TotalChars != 0 || r.HasMoreText ||
		r.HasMore == nil || *r.HasMore != page.HasMore {
		t.Fatalf("default read: chars=%d truncated=%v next=%v has_more_text=%v", m.Chars, m.Truncated, m.NextOffset, r.HasMoreText)
	}

	// max_chars: the beginning, and where to go on.
	body, err := call(map[string]any{"max_chars": 5000})
	r = parseRead(t)(body, err)
	m = r.Messages[find(r)]
	if m.Chars != 5000 || len16(m.Text) != 5000 || m.Text != full[:len("长")*5000] || !m.Truncated || m.NextOffset == nil || *m.NextOffset != 5000 ||
		m.TotalChars != 30000 || !r.HasMoreText {
		t.Fatalf("max_chars: chars=%d truncated=%v next=%v total=%d has_more_text=%v", m.Chars, m.Truncated, m.NextOffset, m.TotalChars, r.HasMoreText)
	}
	// Metadata before text, and has_more before messages, so a cut further down the line keeps them.
	if i, j := strings.Index(body, `"truncated"`), strings.Index(body, `"text"`); i < 0 || i > j {
		t.Fatalf("truncated after text: %d %d", i, j)
	}
	if i, j := strings.Index(body, `"has_more"`), strings.Index(body, `"messages"`); i < 0 || i > j {
		t.Fatalf("has_more after messages: %d %d", i, j)
	}

	// message_id + offset: the rest of that one message.
	r = parseRead(t)(call(map[string]any{"message_id": "rc_long", "offset": 25000}))
	if len(r.Messages) != 1 || r.Messages[0].ID != "rc_long" {
		t.Fatalf("message_id read %d messages", len(r.Messages))
	}
	if m := r.Messages[0]; m.Chars != 5000 || m.Text != full[len("长")*25000:] || m.NextOffset != nil || m.TotalChars != 30000 {
		t.Fatalf("offset: chars=%d next=%v total=%d", m.Chars, m.NextOffset, m.TotalChars)
	}
	r = parseRead(t)(call(map[string]any{"message_id": "rc_long", "offset": 10000, "max_chars": 5000}))
	if m := r.Messages[0]; m.Text != full[len("长")*10000:len("长")*15000] || m.NextOffset == nil || *m.NextOffset != 15000 {
		t.Fatalf("offset + max_chars: chars=%d next=%v", m.Chars, m.NextOffset)
	}

	// Refused: offset without message_id, negative values, an unknown id.
	for _, args := range []map[string]any{{"offset": 5}, {"max_chars": -1}, {"message_id": "rc_long", "offset": -1}} {
		if _, err := call(args); err == nil || !strings.Contains(err.Error(), "offset") && !strings.Contains(err.Error(), "max_chars") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if _, err := call(map[string]any{"message_id": "nope"}); err == nil || !strings.Contains(err.Error(), "没有这条消息") {
		t.Fatalf("unknown message_id: %v", err)
	}
}

func TestReadExposesScrapeTruncation(t *testing.T) {
	cut := strings.Repeat("长", 10000)
	call, _, _ := readHarness(t, store.Message{ExternalID: "rc_cut", Role: protocol.RoleAssistant,
		Blocks: []protocol.Block{{Type: "text", Text: cut, Truncated: true, FullChars: 14000}}, CreateTimeMs: time.Now().UnixMilli() + 60_000})
	// Read whole: all that is stored comes back, flagged incomplete at the source, with nothing to continue.
	r := parseRead(t)(call(map[string]any{}))
	found := false
	for _, m := range r.Messages {
		if m.ID != "rc_cut" {
			continue
		}
		found = true
		if m.Text != cut || m.Chars != 10000 || !m.Truncated || m.TotalChars != 14000 || m.NextOffset != nil ||
			!m.Incomplete || r.HasMoreText {
			t.Fatalf("chars=%d truncated=%v total=%d next=%v incomplete=%v has_more_text=%v", m.Chars, m.Truncated,
				m.TotalChars, m.NextOffset, m.Incomplete, r.HasMoreText)
		}
	}
	if !found {
		t.Fatalf("rc_cut not read: %+v", r.Messages)
	}
	// Read in part: there is a next_offset to go on with, so has_more_text too, and it stays incomplete at the source.
	r = parseRead(t)(call(map[string]any{"message_id": "rc_cut", "max_chars": 4000}))
	if len(r.Messages) != 1 {
		t.Fatalf("%+v", r.Messages)
	}
	if m := r.Messages[0]; m.Chars != 4000 || m.NextOffset == nil || *m.NextOffset != 4000 || !m.Incomplete ||
		m.TotalChars != 14000 || !r.HasMoreText {
		t.Fatalf("part: chars=%d next=%v incomplete=%v total=%d has_more_text=%v", m.Chars, m.NextOffset, m.Incomplete,
			m.TotalChars, r.HasMoreText)
	}
}

func TestReadToolSchemaHasContinuationParams(t *testing.T) {
	tool := readTools.Tools[1]
	if tool.Name != toolRead {
		t.Fatalf("tool 1 is %s", tool.Name)
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(tool.InputSchema, &s); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"max_chars", "message_id", "offset"} {
		if _, ok := s.Properties[p]; !ok {
			t.Errorf("no %s", p)
		}
	}
	if !slices.Equal(s.Required, []string{"session_key"}) {
		t.Fatalf("required = %v", s.Required)
	}
	if !strings.Contains(tool.Description, "next_offset") || !strings.Contains(tool.Description, "has_more_text") ||
		!strings.Contains(tool.Description, "incomplete_at_source") {
		t.Fatalf("description does not say how to go on")
	}
}

func TestCut16NeverSplitsSurrogate(t *testing.T) {
	s := "a😀b😀"
	for _, tc := range []struct {
		from, n int
		part    string
		end     int
	}{
		{0, 0, s, 6}, {0, 1, "a", 1}, {0, 2, "a", 1}, {0, 3, "a😀", 3}, {1, 1, "😀", 3},
		{2, 0, "😀b😀", 6}, {3, 2, "b", 4}, {4, 1, "😀", 6}, {6, 5, "", 6}, {9, 0, "", 6},
	} {
		if part, end := cut16(s, tc.from, tc.n); part != tc.part || end != tc.end {
			t.Errorf("cut16(%d, %d) = %q %d, want %q %d", tc.from, tc.n, part, end, tc.part, tc.end)
		}
	}
	if len16(s) != 6 {
		t.Fatalf("len16 = %d", len16(s))
	}
}
