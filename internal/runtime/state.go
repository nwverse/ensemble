package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const stateFileVersion = 1

// SessionBinding maps a Persona assistant runtime session_id onto a paired club account and backing club session.
type SessionBinding struct {
	SessionID     string    `json:"session_id"`
	AccountID     string    `json:"account_id"`
	Provider      string    `json:"provider"`
	SessionKey    string    `json:"session_key,omitempty"`
	Launcher      string    `json:"launcher"`
	Cwd           string    `json:"cwd"`
	Title         string    `json:"title"`
	Assistant     bool      `json:"assistant"`
	BootstrapSent bool      `json:"bootstrap_sent,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	// Items and Working are filled for the file only: the transcript, and whether an answer was being waited for.
	Items   []Item `json:"items,omitempty"`
	Working bool   `json:"working,omitempty"`
	// Chat is set for an account that holds assistant conversations on a path of their own (chat.go).
	Chat *ChatBinding `json:"chat,omitempty"`
}

// ChatBinding is one Persona conversation's cloud conversation. It is saved before a request that starts something, so
// that a request whose answer was lost, by a restart too, is looked for and never made again.
type ChatBinding struct {
	// Format is chatFormat for a record whose RunID came in the answer to the request itself (distrust).
	Format int    `json:"format,omitempty"`
	ID     string `json:"id,omitempty"`
	RunID  string `json:"run_id,omitempty"` // the last run known
	// Awaiting: RunID's answer was not shown yet.
	Awaiting bool `json:"awaiting,omitempty"`
	// Unsure is the request that got no answer: chatStarting or chatSending, "" for none.
	Unsure string `json:"unsure,omitempty"`
	// UnsureMsg is that request's client_msg_id, "" for a tool's result.
	UnsureMsg string `json:"unsure_msg,omitempty"`
	// Req names the request all of the above is about. What a request writes back, takes back or stops is its own only
	// while this is still its name.
	Req string `json:"req,omitempty"`
	// Tool is a tool that was started and whose result did not reach the service yet: it may have done its work.
	Tool string `json:"tool,omitempty"`
	// Posted are the client_msg_ids of the last messages that went out, or may have. Lost are those of them that nothing
	// was ever seen of, and that a later message has followed: they stay unconfirmed. None is ever dropped (maxLostIDs).
	Posted []string `json:"posted,omitempty"`
	Lost   []string `json:"lost,omitempty"`
	// Old are Posted of an earlier format: they went out, or may have, and whether they arrived was a guess.
	Old []string `json:"old,omitempty"`
	// Stopped: the owner pressed Stop, and it is not confirmed yet. Closed: the conversation is gone from Persona, and
	// is kept only until its run is known to have stopped.
	Stopped bool `json:"stopped,omitempty"`
	Closed  bool `json:"closed,omitempty"`
	// StopSince is when stopping what is open now was first asked for. Trying ends a day after it (chatClosingFor).
	StopSince time.Time `json:"stop_since,omitzero"`
	// GaveUp: Closed, and not tried to be stopped any more. It is kept so that its account is never said to run nothing.
	GaveUp bool `json:"gave_up,omitempty"`
	// How the last turn failed, "" when it did not.
	Error     string `json:"error,omitempty"`
	ErrorKind string `json:"error_kind,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

// open says whether something may be running, or waits to be read, at the service.
func (c *ChatBinding) open() bool {
	return c != nil && c.ID != "" && (c.Awaiting || c.Unsure != "")
}

const chatFormat = 2

func newChatBinding() *ChatBinding { return &ChatBinding{Format: chatFormat} }

// distrust makes a record of an earlier format one that names no run. Those could take a run for a request's own by when it
// began, or for being the first, so what they name may be its owner's: it is not read, followed or stopped. The
// conversation, what may not be sent again and a tool that may have run are kept.
func (c *ChatBinding) distrust() {
	if c.Format >= chatFormat {
		return
	}
	c.Format = chatFormat
	if c.Awaiting && c.Unsure == "" {
		c.Unsure = chatSending
		if n := len(c.Posted); n > 0 {
			c.UnsureMsg = c.Posted[n-1]
		}
	}
	c.RunID, c.Awaiting, c.Req = "", false, randomUUID()
	c.Old, c.Posted = append(c.Old, c.Posted...), nil
}

// askStop notes that what is open is to be stopped. Asking again does not begin the time anew.
func (c *ChatBinding) askStop(now time.Time) {
	c.Stopped = c.open()
	if !c.Stopped {
		c.StopSince = time.Time{}
	} else if c.StopSince.IsZero() {
		c.StopSince = now.UTC()
	}
}

// giveUp leaves of a closed conversation only what says that it may still run, and that nothing is to be stopped or sent
// for it.
func (c *ChatBinding) giveUp() {
	*c = ChatBinding{Format: c.Format, ID: c.ID, RunID: c.RunID, Awaiting: c.Awaiting, Unsure: c.Unsure, Req: c.Req,
		Stopped: c.Stopped, StopSince: c.StopSince, Closed: true, GaveUp: true}
}

func (c *ChatBinding) endStop() { c.Stopped, c.StopSince = false, time.Time{} }

// restore takes back what a request that was refused had written over. A tool it was to report is as it is now: that it
// may have run can have been said meanwhile. Nor does the time in which stopping is tried begin anew.
func (c *ChatBinding) restore(b ChatBinding) {
	c.ID, c.RunID, c.Awaiting, c.Unsure, c.UnsureMsg, c.Req = b.ID, b.RunID, b.Awaiting, b.Unsure, b.UnsureMsg, b.Req
	since := c.StopSince
	if since.IsZero() || !b.StopSince.IsZero() && b.StopSince.Before(since) {
		since = b.StopSince
	}
	c.Posted, c.Lost, c.Stopped, c.StopSince = b.Posted, b.Lost, b.Stopped, since
}

type stateEnvelope struct {
	Version  int              `json:"version"`
	Bindings []SessionBinding `json:"bindings"`
}

func loadState(path string) ([]SessionBinding, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var env stateEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Version != stateFileVersion {
		return nil, fmt.Errorf("runtime state of version %d", env.Version)
	}
	return env.Bindings, nil
}

func saveState(path string, bindings []SessionBinding) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	sorted := slices.Clone(bindings)
	slices.SortFunc(sorted, func(a, b SessionBinding) int {
		if a.SessionID < b.SessionID {
			return -1
		}
		if a.SessionID > b.SessionID {
			return 1
		}
		return 0
	})
	raw, err := json.MarshalIndent(stateEnvelope{Version: stateFileVersion, Bindings: sorted}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
