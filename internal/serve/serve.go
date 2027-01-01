// Package serve is the standalone shell: club's protocol over HTTP, for the Lark gateway's agent bridge and the
// built-in Standalone Conversational Web Hub (`-web` / `-demo`).
//
//	POST /v1/spaces/{space}/rpc     {"method": "agentsrc.status", "params": {...}} → {"result": ...} or {"error": {"code", "message"}}
//	GET  /v1/spaces/{space}/events  server-sent events: "agentsrc.updated" with {"session_keys"?: [...]}
//
// By default it listens on a unix socket only (mode 0600), where every caller is trusted as the socket's owner. A TCP
// listener needs tokens, at three levels: read, write and admin — except when Web is explicitly enabled on a strict
// loopback address (`127.0.0.1`, `::1`, `localhost`), where same-origin requests carrying `X-Ensemble-Web: 1` and a
// loopback Host header are permitted without a tokens file — but only on a direct loopback connection: the peer
// (RemoteAddr) must be a loopback IP and the request must carry no reverse-proxy header (X-Forwarded-*, Forwarded,
// X-Real-IP, Via, CF-*, Tailscale-*, ...), and it must carry the local key — a random secret made at every start and
// printed in the startup log's URL (see localkey.go). A same-host proxy or port forwarder that adds no header cannot
// be told from a local browser, so the key, not the connection, is what proves the caller is the owner (#128).
// Otherwise the tokenless Web Hub answers 404 and its RPC/SSE 403; reaching it through Tailscale Serve, cloudflared,
// nginx or any other proxy needs -tokens.
package serve

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/web"
	"github.com/nwverse/ensemble/internal/web/cursorflow"
)

// maxBody is the largest request body taken.
const maxBody = 1 << 20

// webCSRFHeader is required on tokenless loopback Web UI RPC/SSE requests so cross-origin pages cannot invoke RPCs.
const webCSRFHeader = "X-Ensemble-Web"

type unixConnKey struct{}

// Options configure a standalone HTTP Server.
type Options struct {
	Tokens *Tokens
	Web    bool
	Demo   bool
	Space  string
	// DevicesFile keeps the devices that stay signed in to a Web Hub with Tokens; "" keeps them in memory.
	DevicesFile string
	// LocalKey is the tokenless Web Hub's local key (see NewLocalKey); a random one is made when it is empty. It is
	// not used with Tokens or without Web.
	LocalKey string
}

// Server answers club's protocol over HTTP (and optionally serves the standalone Web Hub).
type Server struct {
	cursor *cursorflow.Flow
	club   *core.Club
	// tokens, when set, are required on every protocol request; nil trusts unix socket callers (and loopback Web UI when web is true).
	tokens    *Tokens
	web       bool
	demo      bool
	space     string
	heartbeat time.Duration
	// localKey, set when web is on without tokens, must be carried by every tokenless Web request over TCP (#128).
	localKey *localKey
	// devices, set when web is on with tokens, are the browsers that stay signed in.
	devices *devices
}

// New is a server for club. tokens nil trusts every caller with admin: use it only on the unix socket.
func New(club *core.Club, tokens *Tokens) *Server {
	return NewWithOptions(club, Options{Tokens: tokens})
}

// NewWithOptions constructs a Server with optional standalone Web UI support.
func NewWithOptions(club *core.Club, opts Options) *Server {
	s := &Server{
		club:      club,
		tokens:    opts.Tokens,
		web:       opts.Web || opts.Demo,
		demo:      opts.Demo,
		space:     cmp.Or(strings.TrimSpace(opts.Space), core.DefaultSpace),
		heartbeat: 25 * time.Second,
	}
	if s.web && !s.demo {
		s.cursor = cursorflow.New(club, s.space, func(context.Context, string, json.RawMessage) error { return nil }) // admin checked on each RPC
	}
	if s.tokens != nil && s.web {
		s.devices = openDevices(opts.DevicesFile, s.tokens)
	}
	if s.tokens == nil && s.web {
		s.localKey = newLocalKey(cmp.Or(strings.TrimSpace(opts.LocalKey), NewLocalKey()))
	}
	return s
}

// Handler is the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/spaces/{space}/rpc", s.rpc)
	mux.HandleFunc("GET /v1/spaces/{space}/events", s.events)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	if s.devices != nil {
		mux.HandleFunc("POST /v1/web/device", s.rememberDevice)
		mux.HandleFunc("DELETE /v1/web/device", s.forgetDevice)
	}
	if s.web {
		var routes web.Router = mux
		if s.tokens == nil {
			// Without tokens the Web Hub exists only for direct loopback callers: a proxied or remote one gets 404.
			// Its page also takes the local key from the startup URL (see localOnly).
			routes = localOnly{mux: mux, key: s.localKey}
		}
		web.Register(routes, func(r *http.Request) web.Meta {
			m := web.Meta{Demo: s.demo, AuthRequired: s.tokens != nil}
			if s.localKey != nil && r.Context().Value(unixConnKey{}) == nil {
				m.LocalKeyRequired = true
				m.LocalKeyOK = s.localKey.carried(r)
				if !m.LocalKeyOK {
					// Nothing about the club to a caller without the key: it may be a remote one behind a proxy.
					return m
				}
			}
			m.Version, m.Space = s.club.Info().Version, s.space
			return m
		})
	}
	return mux
}

type rpcRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	Result any             `json:"result,omitempty"`
	Error  *protocol.Error `json:"error,omitempty"`
}

func (s *Server) level(r *http.Request) Level {
	if s.tokens == nil {
		if !s.web {
			return LevelAdmin
		}
		if r.Context().Value(unixConnKey{}) != nil {
			return LevelAdmin
		}
		if !isDirectLoopback(r) || !s.localKey.carried(r) {
			return LevelNone
		}
		if !isLoopbackHost(r.Host) || r.Header.Get(webCSRFHeader) != "1" {
			return LevelNone
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !isLoopbackOrigin(origin) {
			return LevelNone
		}
		return LevelAdmin
	}
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return s.deviceLevel(r)
	}
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return LevelNone
	}
	return s.tokens.Level(strings.TrimSpace(tok))
}

// authorize answers 401 or 403 and returns false when the request may not do what needs level.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, need Level) bool {
	have := s.level(r)
	switch {
	case have == LevelNone:
		if s.tokens != nil {
			s.dropDeadDevice(w, r)
			w.Header().Set("WWW-Authenticate", `Bearer realm="personal-agent-club"`)
			writeJSON(w, http.StatusUnauthorized, rpcResponse{Error: &protocol.Error{Code: "unauthorized", Message: "a valid token is required"}})
		} else if !isDirectLoopback(r) {
			writeJSON(w, http.StatusForbidden, rpcResponse{Error: &protocol.Error{Code: "forbidden",
				Message: "the tokenless Web Hub only trusts direct loopback connections; serve with -tokens to reach it through a proxy"}})
		} else if !s.localKey.carried(r) {
			writeJSON(w, http.StatusForbidden, rpcResponse{Error: &protocol.Error{Code: "local_key_required",
				Message: "the tokenless Web Hub needs its local key: open the URL with ?key= that serve printed at startup"}})
		} else {
			writeJSON(w, http.StatusForbidden, rpcResponse{Error: &protocol.Error{Code: "forbidden",
				Message: "loopback Host and X-Ensemble-Web: 1 header are required"}})
		}
		return false
	case have < need:
		writeJSON(w, http.StatusForbidden, rpcResponse{Error: &protocol.Error{Code: "forbidden",
			Message: fmt.Sprintf("this needs a %s token", need)}})
		return false
	}
	return true
}

// HeaderView, set to ViewOpen on an agentsrc.messages call, says the owner opened the session on screen.
const (
	HeaderView = "X-Ensemble-View"
	ViewOpen   = "open"
)

func (s *Server) rpc(w http.ResponseWriter, r *http.Request) {
	if s.level(r) == LevelNone {
		s.authorize(w, r, LevelRead)
		return
	}
	var req rpcRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{Error: protocol.Invalid("the body must be {\"method\": ..., \"params\": ...}")})
		return
	}
	if !s.authorize(w, r, Required(req.Method)) {
		return
	}
	ctx := r.Context()
	if req.Method == protocol.AgentSourceNamespace+"."+protocol.MethodMessages && r.Header.Get(HeaderView) == ViewOpen {
		// The Web Hub opened this session on screen: its newest page refreshes it in the background (#102). Other
		// readers (the assistant runtime's ServeClient) never send the header, so their scans open no browser tab.
		ctx = core.WithUserFacing(ctx)
	}
	if _, group := core.GroupMethod(req.Method); group && r.PathValue("space") != s.space {
		writeJSON(w, http.StatusForbidden, rpcResponse{Error: &protocol.Error{Code: "forbidden", Message: "group outside the configured owner space"}})
		return
	}
	var res any
	var err error
	if strings.HasPrefix(req.Method, "club.cursor.") {
		if s.cursor == nil || r.PathValue("space") != s.space || r.Header.Get(webCSRFHeader) != "1" || (r.TLS == nil && !(isDirectLoopback(r) && isLoopbackHost(r.Host))) {
			writeJSON(w, http.StatusForbidden, rpcResponse{Error: protocol.Unsupported("Cursor Web requires the configured secure owner space")})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		res, err = s.cursor.Call(ctx, req.Method, req.Params)
	} else {
		res, err = s.club.Call(ctx, r.PathValue("space"), req.Method, req.Params)
	}
	if err != nil {
		var pe *protocol.Error
		if !errors.As(err, &pe) {
			pe = &protocol.Error{Message: err.Error()}
		}
		writeJSON(w, statusOf(pe.Code), rpcResponse{Error: pe})
		return
	}
	writeJSON(w, http.StatusOK, rpcResponse{Result: res})
}

// statusOf is the HTTP status of a protocol code, as the Persona hub maps them for its apps.
func statusOf(code string) int {
	switch code {
	case protocol.CodeNotFound:
		return http.StatusNotFound
	case protocol.CodeInvalid:
		return http.StatusBadRequest
	case protocol.CodeConflict:
		return http.StatusConflict
	case protocol.CodeUnsupported:
		return http.StatusNotImplemented
	}
	return http.StatusBadGateway
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(w, r, LevelRead) {
		return
	}
	space := r.PathValue("space")
	if _, err := s.club.Space(r.Context(), space); err != nil {
		var pe *protocol.Error
		if !errors.As(err, &pe) {
			pe = &protocol.Error{Message: err.Error()}
		}
		writeJSON(w, statusOf(pe.Code), rpcResponse{Error: pe})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, rpcResponse{Error: &protocol.Error{Message: "streaming unsupported"}})
		return
	}
	sub := s.club.Subscribe(space)
	defer sub.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()
	tick := time.NewTicker(s.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if s.level(r) < LevelRead { // a remembered device signed out or past its time
				return
			}
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
		case <-sub.Ready():
			for _, e := range sub.Take() {
				data, _ := json.Marshal(protocol.UpdatedEvent{SessionKeys: e.SessionKeys})
				if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", protocol.EventUpdated, data); err != nil {
					return
				}
			}
		}
		flusher.Flush()
	}
}

// Config is where to listen.
type Config struct {
	// Socket is a unix socket path.
	Socket string
	// Addr is a TCP address (host:port); it needs Tokens unless Web is true on a strict loopback address.
	Addr string
	// Tokens are required for non-loopback TCP (and any TCP without Web); on the socket too when set.
	Tokens *Tokens
	// Web serves the built-in standalone Conversational Hub UI on `/`.
	Web bool
	// Demo marks the Web UI metadata as running in synthetic zero-credential demo mode.
	Demo bool
	// Space is the default space the Web UI opens ("default" when empty).
	Space string
	// DevicesFile is where the devices that stay signed in to the Web Hub are kept (see Options).
	DevicesFile string
	// LocalKey is the tokenless Web Hub's local key (see NewLocalKey); Run makes a random one when it is empty, which
	// no one can then open the Hub over TCP with, so a caller that prints the URL sets it.
	LocalKey string
}

// Check refuses a config that would listen without protection: TCP without tokens (unless Web is bound strictly to
// loopback), or nothing to listen on.
func (c Config) Check() error {
	if c.Socket == "" && c.Addr == "" {
		return errors.New("nothing to listen on: give a unix socket or a TCP address")
	}
	if c.Addr != "" && c.Tokens == nil {
		if !c.Web && !c.Demo {
			return errors.New("listening on TCP needs a tokens file (read, write and admin tokens)")
		}
		if !isLoopbackAddr(c.Addr) {
			return errors.New("web UI without a tokens file may only listen on loopback (127.0.0.1, ::1, or localhost); pass -tokens to expose it further")
		}
	}
	return nil
}

// localOnly registers handlers that answer 404 unless the request is local (see isLocal), so the tokenless Web Hub's
// pages, assets, meta and tiles do not even show they exist to a proxied or remote caller that a proxy header gives
// away. The page and its static assets hold nothing of the club; what does (meta, RPC, SSE) also needs the local key.
// The page itself takes the key from the startup URL: GET /?key=<the key> sets its cookie and redirects to the same
// page without the key, so it stays out of the address bar, history and Referer.
type localOnly struct {
	mux *http.ServeMux
	key *localKey
}

func (l localOnly) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	page := pattern == "GET /{$}"
	l.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if !isLocal(r) {
			http.NotFound(w, r)
			return
		}
		if page && l.key != nil && r.URL.Query().Has(LocalKeyParam) {
			q := r.URL.Query()
			key := strings.TrimSpace(q.Get(LocalKeyParam))
			q.Del(LocalKeyParam)
			if l.key.match(key) {
				l.key.setCookie(w, key)
			}
			// A wrong key is dropped all the same: the page then asks for the right one.
			to := "/"
			if len(q) > 0 {
				to += "?" + q.Encode()
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		h(w, r)
	})
}

// isLocal reports whether r came over the unix socket or straight from a loopback peer with no proxy in between.
func isLocal(r *http.Request) bool {
	return r.Context().Value(unixConnKey{}) != nil || isDirectLoopback(r)
}

// isDirectLoopback reports whether r's TCP peer is a loopback IP and r carries no header a reverse proxy adds. A proxy
// on this host (tailscale serve, cloudflared, nginx) connects from loopback and may rewrite Host, so the peer address
// alone cannot tell a local browser from a forwarded remote caller.
func isDirectLoopback(r *http.Request) bool {
	return isLoopbackPeer(r.RemoteAddr) && !hasProxyHeader(r.Header)
}

// isLoopbackPeer reports whether remoteAddr (host:port, as net/http sets it) is a loopback IP, IPv4-mapped included.
func isLoopbackPeer(remoteAddr string) bool {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap().IsLoopback()
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// proxyHeaders are headers (lower case) reverse proxies and tunnels add; proxyHeaderPrefixes are families of them.
var (
	proxyHeaders = map[string]bool{
		"forwarded":           true,
		"via":                 true,
		"x-real-ip":           true,
		"x-client-ip":         true,
		"x-cluster-client-ip": true,
		"true-client-ip":      true,
		"fastly-client-ip":    true,
		"cdn-loop":            true,
	}
	proxyHeaderPrefixes = []string{"x-forwarded-", "cf-", "tailscale-"}
)

// hasProxyHeader reports whether h carries any header a reverse proxy or tunnel adds (case-insensitively).
func hasProxyHeader(h http.Header) bool {
	for k := range h {
		k = strings.ToLower(k)
		if proxyHeaders[k] {
			return true
		}
		for _, p := range proxyHeaderPrefixes {
			if strings.HasPrefix(k, p) {
				return true
			}
		}
	}
	return false
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || host == "" {
		return false
	}
	return isLoopbackHostname(host)
}

func isLoopbackHost(hostPort string) bool {
	h := strings.TrimSpace(hostPort)
	if h == "" {
		return false
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	} else if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return isLoopbackHostname(h)
}

func isLoopbackOrigin(origin string) bool {
	for _, scheme := range []string{"http://", "https://"} {
		if rest, ok := strings.CutPrefix(strings.ToLower(origin), scheme); ok {
			rest, _, _ = strings.Cut(rest, "/")
			return isLoopbackHost(rest)
		}
	}
	return false
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Listen opens the listeners of c.
func Listen(c Config) ([]net.Listener, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	var ls []net.Listener
	if c.Socket != "" {
		l, err := listenUnix(c.Socket)
		if err != nil {
			return nil, err
		}
		ls = append(ls, l)
	}
	if c.Addr != "" {
		l, err := net.Listen("tcp", c.Addr)
		if err != nil {
			for _, x := range ls {
				_ = x.Close()
			}
			return nil, err
		}
		ls = append(ls, l)
	}
	return ls, nil
}

func listenUnix(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if conn, err := net.Dial("unix", path); err == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("%s is in use by another process", path)
		}
		_ = os.Remove(path)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}

// Run serves club on c's listeners until ctx ends.
func Run(ctx context.Context, club *core.Club, c Config) ([]net.Addr, <-chan error, error) {
	ls, err := Listen(c)
	if err != nil {
		return nil, nil, err
	}
	// Requests' contexts end with ctx, so event streams close on shutdown instead of holding it up.
	base, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	handler := NewWithOptions(club, Options{
		Tokens:   c.Tokens,
		Web:      c.Web,
		Demo:     c.Demo,
		Space:    c.Space,
		LocalKey: c.LocalKey,

		DevicesFile: c.DevicesFile,
	}).Handler()
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			if conn.LocalAddr() != nil && conn.LocalAddr().Network() == "unix" {
				return context.WithValue(ctx, unixConnKey{}, true)
			}
			return ctx
		},
	}
	errs := make(chan error, len(ls)+1)
	addrs := make([]net.Addr, len(ls))
	for i, l := range ls {
		addrs[i] = l.Addr()
		go func() {
			if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	done := make(chan error, 1)
	go func() {
		var err error
		select {
		case <-ctx.Done():
		case err = <-errs:
		}
		cancelBase()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		if c.Socket != "" {
			_ = os.Remove(c.Socket)
		}
		done <- err
	}()
	return addrs, done, nil
}
