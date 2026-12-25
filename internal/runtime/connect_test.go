package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
)

// firstList runs then just before the first list of sessions is written: that list was read, and is not out yet.
type firstList struct {
	io.ReadWriteCloser
	once sync.Once
	then func()
}

func (f *firstList) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"runtime.sessions"`)) {
		f.once.Do(f.then)
	}
	return f.ReadWriteCloser.Write(p)
}

type noAccounts struct{ ClubClient }

func (noAccounts) Status(context.Context) (protocol.StatusResult, error) {
	return protocol.StatusResult{}, nil
}

// A turn that ends after the first list was read, and before it is out, still reaches Persona. This does not depend on
// timing: the turn ends inside the write of that list.
func TestATurnThatEndsWhileConnectingIsPushed(t *testing.T) {
	ours, theirs := net.Pipe()
	b := New(Options{Client: noAccounts{}})
	s := &sessionState{binding: SessionBinding{SessionID: "pac-asst-000000000001"}, status: "working", itemByID: map[string]Item{}}
	b.sessions[s.binding.SessionID] = s

	statuses := make(chan string, 10)
	node := NewPeer("n", theirs)
	node.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{"hub": true}, nil }
	node.OnEvent = func(event string, params json.RawMessage) {
		var ev struct{ Sessions []SessionRow }
		if event == "runtime.sessions" && json.Unmarshal(params, &ev) == nil && len(ev.Sessions) == 1 {
			statuses <- ev.Sessions[0].Status
		}
	}
	go func() { _ = node.Serve(t.Context()) }()

	conn := &firstList{ReadWriteCloser: ours}
	conn.then = func() {
		ended := make(chan struct{})
		registered := b.currentPeer() != nil
		go func() { defer close(ended); b.finishTurnDone(s, 0) }()
		if !registered {
			<-ended // nobody to tell: it returns at once. With somebody it waits for this very write.
		}
	}
	go func() { _, _ = b.serveConn(t.Context(), conn) }()
	last := ""
	for end := time.After(5 * time.Second); last != "done"; {
		select {
		case last = <-statuses:
		case <-end:
			t.Fatalf("Persona was told %q last", last)
		}
	}
}
