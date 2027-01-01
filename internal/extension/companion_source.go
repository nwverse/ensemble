package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/wire"
)

const companionBridgeIdentity = "extension:ensemble-companion-bridge"

type companionCoreCall func(context.Context, string, string, json.RawMessage) (any, error)

// companionSource is only Pubished by Program.HTTP through Persona's authenticated
// extension proxy. That proxy strips supplied X-Persona-* headers and emits the
// verified extension principal. Do not expose the SDK socket directly.
func companionSource(grants func() []string, call companionCoreCall, provider ...func() *duplexHost) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fail := func(code int) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(struct {
				Code int `json:"code"`
			}{code})
		}
		if r.Host != "plugin" || !singleHeader(r, wire.HeaderRole, "extension") || !singleHeader(r, "X-Persona-Device", companionBridgeIdentity) {
			fail(403)
			return
		}
		if r.Method != http.MethodPost || r.URL.EscapedPath() != companion.PrivatePath || r.URL.RawQuery != "" {
			fail(404)
			return
		}
		ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || ct != "application/json" {
			fail(400)
			return
		}
		var req companion.Request
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
		d.DisallowUnknownFields()
		if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || !req.Valid() {
			fail(400)
			return
		}
		rawGrants := grants()
		if len(rawGrants) == 0 || len(rawGrants) > 16 {
			fail(403)
			return
		}
		allow := make(map[string]bool, len(rawGrants))
		for _, id := range rawGrants {
			if !core.ValidAccountID(id) || allow[id] {
				fail(403)
				return
			}
			allow[id] = true
		}
		var host *duplexHost
		if len(provider) > 0 {
			host = provider[0]()
		}
		if req.Op != "capabilities" && req.Op != "sessions" && host == nil {
			fail(403)
			return
		}
		if req.AccountID != "" && !allow[req.AccountID] {
			fail(403)
			return
		}
		st, err := call(r.Context(), core.DefaultSpace, "agentsrc.status", nil)
		status, ok := st.(protocol.StatusResult)
		if err != nil || !ok || !status.Enabled {
			fail(503)
			return
		}
		accounts := map[string]bool{}
		writable := map[string]bool{}
		out := companion.Reply{Mode: "persona-companion", Available: true}
		for _, a := range status.Accounts {
			if !allow[a.AccountID] || a.Status != protocol.AccountActive || a.AssistantControl == "" || a.AssistantControl == "off" {
				continue
			}
			accounts[a.AccountID] = true
			writable[a.AccountID] = host != nil && host.canWrite(a)
			if req.Op == "capabilities" {
				out.Accounts = append(out.Accounts, companion.Account{CanStart: writable[a.AccountID] && host.space.CanStart(a.Provider), ID: a.AccountID, Label: providerName("en", a.Provider), Provider: a.Provider})
			}
		}
		if req.AccountID != "" && !accounts[req.AccountID] {
			fail(403)
			return
		}
		if req.Op != "capabilities" && req.Op != "sessions" {
			code := host.handle(r.Context(), req, &out)
			if code != 200 {
				fail(code)
				return
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		if req.Op == "capabilities" {
			out.Capabilities = []companion.Capability{{ID: "sessions", Label: "Read granted Persona conversations"}}
			if host != nil {
				out.Capabilities = append(out.Capabilities, companion.Capability{ID: "thread", Label: "Conversation text"})
			}
		} else {
			v, err := call(r.Context(), core.DefaultSpace, "agentsrc.sessions", nil)
			s, ok := v.(protocol.SessionsResult)
			if err != nil || !ok {
				fail(503)
				return
			}
			start := 0
			if req.Cursor != "" {
				if strings.TrimSpace(req.Cursor) != req.Cursor {
					fail(400)
					return
				}
				n, err := strconv.Atoi(req.Cursor)
				if err != nil || n < 0 || n > 500 {
					fail(400)
					return
				}
				start = n
			}
			limit := req.Limit
			if limit == 0 {
				limit = 50
			}
			index := 0
			for _, row := range s.Sessions {
				if !accounts[row.AccountID] || (req.AccountID != "" && req.AccountID != row.AccountID) {
					continue
				}
				if index < start {
					index++
					continue
				}
				if len(out.Sessions) >= limit {
					out.NextCursor = strconv.Itoa(index)
					break
				}
				out.Sessions = append(out.Sessions, companion.Session{CanSend: writable[row.AccountID] && row.CanSend, ID: companionSessionID(row.AccountID, row.SessionKey), AccountID: row.AccountID, Title: clipRunes(row.Title, 160), Status: row.Status})
				index++
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}

func singleHeader(r *http.Request, name, value string) bool {
	v := r.Header.Values(name)
	return len(v) == 1 && v[0] == value
}

func companionSessionID(account, session string) string {
	sig := sha256.Sum256([]byte(account + "\x00" + session))
	return "pc_" + hex.EncodeToString(sig[:])
}
