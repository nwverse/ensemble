package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

// Use the gateway's authorization path even when the CLI runs on the same host.
func runMCPStatus(args []string, d deps, in io.Reader) int {
	fs := flag.NewFlagSet("mcp-status", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	issuer := fs.String("issuer", "", "paired MCP issuer")
	id := fs.String("task-id", "", "hand-off ID")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	base, err := mcpgw.CheckIssuer(*issuer)
	if err != nil || !mcpgw.IsHandoffID(*id) || fs.NArg() != 0 {
		fmt.Fprintln(d.stderr, "expected -issuer and -task-id")
		return 2
	}
	if isTerminal(os.Stdin) {
		fmt.Fprintln(d.stderr, "pipe the paired access token on stdin")
		return 2
	}
	b, err := io.ReadAll(io.LimitReader(in, 8193))
	if err != nil || len(b) > 8192 || len(bytes.TrimSpace(b)) == 0 {
		fmt.Fprintln(d.stderr, "expected OAuth access token on stdin")
		return 2
	}
	meta := map[string]any{"io.modelcontextprotocol/protocolVersion": mcpgw.VersionModern, "io.modelcontextprotocol/clientCapabilities": map[string]any{}, "io.modelcontextprotocol/clientInfo": map[string]string{"name": "personal-agent-club", "version": "1"}}
	payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": mcpgw.ToolTaskStatus, "arguments": map[string]string{"task_id": *id}, "_meta": meta}})
	req, err := http.NewRequestWithContext(d.ctx, "POST", base+mcpgw.MCPReadOnlyPath, bytes.NewReader(payload))
	if err != nil {
		return 1
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
	req.Header.Set("MCP-Protocol-Version", mcpgw.VersionModern)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", mcpgw.ToolTaskStatus)
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(d.stderr, "receipt request failed")
		return 1
	}
	defer res.Body.Close()
	var out struct {
		Result struct {
			IsError           bool
			StructuredContent map[string]any
		}
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil || out.Result.IsError || out.Result.StructuredContent["task_id"] != *id {
		fmt.Fprintf(d.stderr, "receipt unavailable (HTTP %d)\n", res.StatusCode)
		return 1
	}
	if err := json.NewEncoder(d.stdout).Encode(out.Result.StructuredContent); err != nil {
		return 1
	}
	return 0
}
