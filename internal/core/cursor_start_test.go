package core

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
)

// startCursor counts launches and can refuse or hide agents of the synthetic Cursor.
type startCursor struct {
	proofCursor
	posts  int
	refuse bool
}

func (c *startCursor) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		c.posts++
		if c.refuse {
			return &http.Response{StatusCode: 402, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
		}
	}
	return c.proofCursor.RoundTrip(r)
}

// The assistant's start (club.sessions.start) keeps the same receipt as the web flow.
func TestConfiguredCursorStartNeverRepeatsAnUnknownLaunch(t *testing.T) {
	c := &startCursor{proofCursor: proofCursor{at: "2026-04-13T18:40:00Z"}}
	s := proofSpace(t, c, filepath.Join(t.TempDir(), "club.db"))
	if err := s.store.InsertAccount(t.Context(), store.Account{AccountID: "local", Provider: cursorcloud.Name, Status: protocol.AccountActive}); err != nil {
		t.Fatal(err)
	}
	a, _ := s.adapter(cursorcloud.Name)
	a.(*cursorcloud.Adapter).SetTarget("box", "ubuntu")
	start := func(client string) (protocol.Session, error) {
		return s.StartSession(t.Context(), protocol.StartSessionParams{AccountID: "local", Text: "x", ClientID: client})
	}
	check := func(what string, err error, reason string, posts int) {
		t.Helper()
		if protocol.ReasonOf(err) != reason || (reason == "" && err != nil) || c.posts != posts {
			t.Fatalf("%s: %v, posts %d, want %q and %d", what, err, c.posts, reason, posts)
		}
	}
	c.refuse = true
	if _, err := start("one"); err == nil || protocol.ReasonOf(err) == provider.CodeStartUnconfirmed || c.posts != 1 {
		t.Fatalf("refused: %v, posts %d", err, c.posts)
	}
	c.refuse = false
	first, err := start("one")
	check("after a definite refusal", err, "", 2)
	again, err := start("one")
	check("same request", err, "", 2)
	if again.SessionKey != first.SessionKey {
		t.Fatalf("%s is not %s", again.SessionKey, first.SessionKey)
	}
	c.lose = true
	_, err = start("two")
	check("lost answer", err, provider.CodeStartUnconfirmed, 3)
	_, err = start("two")
	check("same request, still unknown", err, provider.CodeStartUnconfirmed, 3)
	_, err = start("three")
	check("new request, still unknown", err, provider.CodeStartUnconfirmed, 3)
	c.lose = false
	_, err = start("four")
	check("the launch was found by its own ID", err, "", 4)
}
