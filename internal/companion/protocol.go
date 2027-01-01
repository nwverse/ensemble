package companion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const PrivatePath = "/companion/v1/rpc"
const maxReply = 2 << 20

type Request struct {
	Op             string `json:"op"`
	AccountID      string `json:"account_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	Text           string `json:"text,omitempty"`
}

type Account struct {
	CanStart bool   `json:"can_start,omitempty"`
	ID       string `json:"id"`
	Label    string `json:"label"`
	Provider string `json:"provider"`
}
type Capability struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}
type Session struct {
	CanSend   bool   `json:"can_send,omitempty"`
	ID        string `json:"id"`
	AccountID string `json:"account_id"`
	Title     string `json:"title"`
	Status    string `json:"status,omitempty"`
}
type Task struct {
	SessionID     string `json:"session_id,omitempty"`
	DecisionID    string `json:"decision_id,omitempty"`
	ID            string `json:"id"`
	State         string `json:"state"`
	Summary       string `json:"summary,omitempty"`
	Result        string `json:"result,omitempty"`
	Duplicate     bool   `json:"duplicate,omitempty"`
	DispatchReady bool   `json:"dispatch_ready,omitempty"`
}
type Turn struct {
	Role string `json:"role"`
	Text string `json:"text"`
	Time int64  `json:"time"`
}
type Reply struct {
	Turns []Turn `json:"turns,omitempty"`

	Mode         string       `json:"mode"`
	Available    bool         `json:"available"`
	Accounts     []Account    `json:"accounts,omitempty"`
	Capabilities []Capability `json:"capabilities,omitempty"`
	Sessions     []Session    `json:"sessions,omitempty"`
	NextCursor   string       `json:"next_cursor,omitempty"`
	Task         *Task        `json:"task,omitempty"`
}

var (
	ErrInvalid     = errors.New("invalid companion request")
	ErrUnavailable = errors.New("persona companion unavailable")
	ErrDenied      = errors.New("persona companion scope denied")
	ErrNotFound    = errors.New("companion target unavailable")
	ErrConflict    = errors.New("companion request conflict")
	idRE           = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	keyRE          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

func (r Request) Valid() bool {
	req := r
	req.Op = ""
	switch r.Op {
	case "thread":
		if !idRE.MatchString(r.AccountID) || !idRE.MatchString(r.SessionID) || len(r.Cursor) > 256 {
			return false
		}
		req.AccountID, req.SessionID, req.Cursor = "", "", ""
	case "capabilities":
	case "sessions":
		if r.AccountID != "" && !idRE.MatchString(r.AccountID) || len(r.Cursor) > 512 || r.Limit < 0 || r.Limit > 100 {
			return false
		}
		req.AccountID, req.Cursor, req.Limit = "", "", 0
	case "task", "dispatch":
		if !idRE.MatchString(r.TaskID) {
			return false
		}
		req.TaskID = ""
	case "submit":
		if !idRE.MatchString(r.AccountID) || !idRE.MatchString(r.SessionID) || !keyRE.MatchString(r.IdempotencyKey) || strings.TrimSpace(r.Text) == "" ||
			!utf8.ValidString(r.Text) || utf8.RuneCountInString(r.Text) > 4000 {
			return false
		}
		req.AccountID, req.SessionID, req.IdempotencyKey, req.Text = "", "", "", ""
	default:
		return false
	}
	return req == Request{}
}

func (r Reply) ValidFor(req Request) bool {
	if r.Mode != "persona-companion" || !r.Available {
		return false
	}
	if req.Op != "thread" && len(r.Turns) > 0 {
		return false
	}
	switch req.Op {
	case "thread":
		return len(r.Turns) <= 100 && len(r.Accounts) == 0 && len(r.Sessions) == 0 && len(r.Capabilities) == 0 && r.Task == nil && len(r.NextCursor) <= 256
	case "capabilities":
		return r.Task == nil && len(r.Sessions) == 0 && r.NextCursor == ""
	case "sessions":
		if r.Task != nil || len(r.Accounts) != 0 || len(r.Capabilities) != 0 || len(r.Sessions) > 100 || len(r.NextCursor) > 512 {
			return false
		}
		for _, s := range r.Sessions {
			if !idRE.MatchString(s.ID) || !idRE.MatchString(s.AccountID) || (req.AccountID != "" && req.AccountID != s.AccountID) {
				return false
			}
		}
		return true
	case "task", "submit", "dispatch":
		if r.Task == nil || !idRE.MatchString(r.Task.ID) || len(r.Accounts) != 0 || len(r.Capabilities) != 0 || len(r.Sessions) != 0 || r.NextCursor != "" {
			return false
		}
		if (req.Op == "task" || req.Op == "dispatch") && r.Task.ID != req.TaskID {
			return false
		}
		if r.Task.DispatchReady && r.Task.State != "waiting_input" {
			return false
		}
		switch r.Task.State {
		case "pending_approval", "queued", "delivery_unknown", "delivered", "running", "waiting_input", "done", "failed", "denied":
		default:
			return false
		}
		return req.Op != "submit" || r.Task.Duplicate || r.Task.State == "pending_approval"
	}
	return false
}

// Transport only represents the explicitly configured private companion bridge.
// No cookie, token, origin, host or user headers are relayed by the BFF.
type Transport interface {
	Call(context.Context, Request) (Reply, error)
}

type UnixClient struct{ client *http.Client }

func NewUnixClient(path string) (*UnixClient, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrInvalid
	}
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			// The bridge reserves its own 0700 directory and mode 0600 socket;
			// reuse is refused if permissions/type have widened since startup.
			p, err := os.Lstat(filepath.Dir(path))
			if err != nil || !p.IsDir() || p.Mode().Perm() != 0700 {
				return nil, ErrUnavailable
			}
			f, err := os.Lstat(path)
			if err != nil || f.Mode()&os.ModeSocket == 0 || f.Mode().Perm() != 0600 {
				return nil, ErrUnavailable
			}
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}
	return &UnixClient{&http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *UnixClient) Call(ctx context.Context, r Request) (Reply, error) {
	if !r.Valid() {
		return Reply{}, ErrInvalid
	}
	b, _ := json.Marshal(r)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://companion.invalid"+PrivatePath, bytes.NewReader(b))
	if err != nil {
		return Reply{}, ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return Reply{}, ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest:
		return Reply{}, ErrInvalid
	case http.StatusForbidden:
		return Reply{}, ErrDenied
	case http.StatusNotFound:
		return Reply{}, ErrNotFound
	case http.StatusConflict:
		return Reply{}, ErrConflict
	default:
		return Reply{}, ErrUnavailable
	}
	b, err = io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(b) > maxReply {
		return Reply{}, ErrUnavailable
	}
	var result Reply
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&result) != nil || d.Decode(new(any)) != io.EOF || !result.ValidFor(r) {
		return Reply{}, ErrUnavailable
	}
	return result, nil
}
