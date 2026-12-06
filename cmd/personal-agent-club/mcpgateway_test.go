package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/datadir"
	"github.com/nwverse/ensemble/internal/mcpgw"
	"github.com/nwverse/ensemble/internal/store"
)

// A data directory with one space and accounts, owned (locked) by a running "extension" for the test's length.
func ownedDataDir(t *testing.T) (root string, owner *datadir.Dir) {
	t.Helper()
	root = t.TempDir()
	dir, err := datadir.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	st, _, err := dir.OpenSpace("default")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, a := range []store.Account{
		{AccountID: "a_on", Provider: "groq", Status: "active", AssistantControl: "confirm"},
		{AccountID: "a_off", Provider: "groq", Status: "active", AssistantControl: "off"},
	} {
		if err := st.InsertAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	return root, dir
}

func TestMCPPairCommand(t *testing.T) {
	root, _ := ownedDataDir(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"mcp-pair", "-data", root, "-account", "a_on", "-tier", "L1", "-json"}, &out, &errOut); code != 0 {
		t.Fatalf("pair: %d %s", code, errOut.String())
	}
	var tk mcpgw.PairTicket
	if err := json.Unmarshal(out.Bytes(), &tk); err != nil || tk.Tier != mcpgw.TierL1 || len(tk.Code) != 25 || tk.AccountID != "a_on" {
		t.Fatalf("ticket: %v %+v", err, tk)
	}
	if time.Until(tk.ExpiresAt) > mcpgw.PairTTL || time.Until(tk.ExpiresAt) < mcpgw.PairTTL-time.Minute {
		t.Fatalf("expiry: %v", tk.ExpiresAt)
	}
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"mcp-pair", "-data", root, "-account", "a_on", "-tier", "L3"}, 2},
		{[]string{"mcp-pair", "-data", root, "-tier", "L0"}, 2},
		{[]string{"mcp-pair", "-data", root, "-account", "a_off"}, 1},
		{[]string{"mcp-pair", "-data", root, "-account", "a_missing"}, 1},
		{[]string{"mcp-pair", "-data", t.TempDir(), "-account", "a_on"}, 1},
	} {
		out.Reset()
		errOut.Reset()
		if code := run(c.args, &out, &errOut); code != c.code {
			t.Errorf("%v: %d %s", c.args, code, errOut.String())
		}
	}
	// The gateway's files are its own; the owner's key and credentials were not created by the command.
	if _, err := os.Stat(filepath.Join(root, mcpgw.DBName)); err != nil {
		t.Fatal(err)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// mcp-gateway starts while another process owns the data directory, and serves only its four prefixes.
func TestMCPGatewayRunsBesideTheOwner(t *testing.T) {
	root, _ := ownedDataDir(t)
	var out, errOut syncBuf
	d := defaultDeps(&out, &errOut)
	ctx, cancel := context.WithCancel(context.Background())
	d.ctx = ctx
	addrCh := make(chan string, 1)
	d.listening = func(a []net.Addr) { addrCh <- a[0].String() }
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- runWith([]string{"mcp-gateway", "-data", root, "-listen", "127.0.0.1:0", "-issuer", "https://mcp.example.test"}, d)
	}()
	var addr string
	select {
	case addr = <-addrCh:
	case c := <-codeCh:
		t.Fatalf("exited %d: %s", c, errOut.String())
	case <-time.After(10 * time.Second):
		t.Fatal("did not listen")
	}
	get := func(p string) int {
		resp, err := http.Get("http://" + addr + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := get("/.well-known/oauth-protected-resource"); c != 200 {
		t.Fatalf("metadata: %d", c)
	}
	for _, p := range []string{"/", "/v1/spaces/default/status"} {
		if c := get(p); c != 404 {
			t.Fatalf("%s: %d", p, c)
		}
	}
	cancel()
	select {
	case c := <-codeCh:
		if c != 0 {
			t.Fatalf("exit %d: %s", c, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop")
	}
	if strings.Contains(errOut.String(), "egw_") {
		t.Fatal("a secret was logged")
	}
}

func TestMCPGatewayFlags(t *testing.T) {
	for _, args := range [][]string{
		{"mcp-gateway"},
		{"mcp-gateway", "-issuer", "http://mcp.example.test"},
		{"mcp-gateway", "-issuer", "https://mcp.example.test/sub"},
		{"mcp-gateway", "-issuer", "https://mcp.example.test", "-space", "../x"},
		{"mcp-gateway", "-issuer", "https://mcp.example.test", "-trusted-proxy", "proxy.example"},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 2 {
			t.Errorf("%v: %d %s", args, code, errOut.String())
		}
	}
}
