package runtime

import (
	"encoding/json"
	"errors"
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
	ID    string `json:"id,omitempty"`
	RunID string `json:"run_id,omitempty"` // the last run known
	// Awaiting: RunID's answer was not shown yet.
	Awaiting bool `json:"awaiting,omitempty"`
	// Unsure is the request that got no answer: chatStarting or chatSending, "" for none.
	Unsure string `json:"unsure,omitempty"`
	// UnsureMsg is that request's client_msg_id, "" for a tool's result. Before is the newest run there was when it went
	// out, and Until when, in the service's time, its own run must have begun (provider.ChatSent).
	UnsureMsg string    `json:"unsure_msg,omitempty"`
	Before    string    `json:"before,omitempty"`
	Until     time.Time `json:"until,omitzero"`
	// Tool is a tool that was started and whose result did not reach the service yet: it may have done its work.
	Tool string `json:"tool,omitempty"`
	// Posted are the client_msg_ids of the last messages that went out, or may have. Lost are those of them that nothing
	// was ever seen of, and that a later message has followed: they stay unconfirmed. None is ever dropped (maxLostIDs).
	Posted []string `json:"posted,omitempty"`
	Lost   []string `json:"lost,omitempty"`
	// Stopped: the owner pressed Stop, and it is not confirmed yet. Closed: the conversation is gone from Persona, and
	// is kept only until its run is known to have stopped.
	Stopped bool `json:"stopped,omitempty"`
	Closed  bool `json:"closed,omitempty"`
	// How the last turn failed, "" when it did not.
	Error     string `json:"error,omitempty"`
	ErrorKind string `json:"error_kind,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

// open says whether something may be running, or waits to be read, at the service.
func (c *ChatBinding) open() bool {
	return c != nil && c.ID != "" && (c.Awaiting || c.Unsure != "")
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
		return nil, nil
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
