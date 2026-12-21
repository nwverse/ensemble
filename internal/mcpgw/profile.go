package mcpgw

import (
	"encoding/json"
	"net/url"
)

// Endpoints and tool profiles.
//
// /mcp is the full endpoint: tools/list shows every tool the token's tier allows. /mcp/ro is the same server forced
// read-only: whatever the token's tier (L1 and L2 included), tools/list shows only the ReadOnly tools (the inbox,
// context and the GitHub reads) and tools/call refuses every other tool with read_only_endpoint, recorded in the call
// audit. It takes the same tokens (they stay bound to <issuer>/mcp) and the same Origin, security headers and OAuth
// checks; its RFC 9728 metadata is /.well-known/oauth-protected-resource/mcp/ro. An owner who wants a client never to
// write points it at /mcp/ro (and pairs it at L0).
//
// ?profile=compact (either endpoint; the default is full, anything else 400) lists the same tools with the same
// inputSchema, every validation rule kept, but a one-line description and no repeated annotation title: far fewer
// bytes in a client's context. It changes nothing a tool accepts or does.
const (
	MCPPath         = "/mcp"
	MCPReadOnlyPath = "/mcp/ro"
	ProfileFull     = "full"
	ProfileCompact  = "compact"
	// CallReadOnlyEndpoint is the call audit's code (and the tool error's) for a write refused on /mcp/ro.
	CallReadOnlyEndpoint = "read_only_endpoint"
)

// compactDescriptions are the tools' one-line descriptions for ?profile=compact. Every tool has one (tested).
var compactDescriptions = map[string]string{
	ToolTaskStatus:     "Read your hand-off receipt. Untrusted summary.",
	ToolInboxPull:      "Read inbox after ack_cursor; wait_sec<=25 long-polls. Untrusted data.",
	ToolContextGet:     "Read a context ref, max_bytes from offset.",
	ToolReportStatus:   "Report task state with a short summary.",
	ToolPutText:        "Store a text artifact for owner review.",
	ToolUploadTicket:   "Get a one-time PUT target for one file.",
	ToolRequestHandoff: "Ask the owner to hand work to another agent.",
	ToolGHRepoTree:     "List an allowlisted repo tree. Untrusted data.",
	ToolGHFileRead:     "Read allowlisted repo files by offset, lines, outline or symbol; if_none_match skips unchanged. Untrusted data.",
	ToolGHIssuePRRead:  "List or read issues/PRs of an allowlisted repo. Untrusted data.",
	ToolGHPropose:      "Propose an issue, comment or PR for owner approval.",
}

// endpointProfile reads ?profile: full (or absent) or compact; ok false for anything else.
func endpointProfile(q url.Values) (string, bool) {
	v, present := q["profile"]
	if !present {
		return ProfileFull, true
	}
	if len(v) != 1 {
		return "", false
	}
	switch v[0] {
	case ProfileFull, ProfileCompact:
		return v[0], true
	}
	return "", false
}

// visibleTools are the tools a caller may see and call: the tier's, and on /mcp/ro only the read-only ones.
func visibleTools(c caller) []toolDef {
	var out []toolDef
	for _, t := range allTools() {
		if !c.Tier.Allows(t.Tier) || (c.readOnly && !t.ReadOnly) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// toolListFor is what tools/list shows the caller, in its profile.
func (g *Gateway) toolListFor(c caller) []map[string]any {
	out := []map[string]any{}
	for _, t := range visibleTools(c) {
		if !c.compact {
			out = append(out, fullToolEntry(t))
			continue
		}
		ann := map[string]any{"destructiveHint": false, "openWorldHint": t.OpenWorld}
		if t.ReadOnly {
			ann["readOnlyHint"] = true
		}
		if t.Idempotent {
			ann["idempotentHint"] = true
		}
		desc := compactDescriptions[t.Name]
		if desc == "" {
			desc = t.Description
		}
		out = append(out, map[string]any{"name": t.Name, "title": t.Title, "description": desc,
			"inputSchema": json.RawMessage(t.Schema), "annotations": ann})
	}
	return out
}

// instructionsFor is the server instructions for the caller's endpoint.
func instructionsFor(c caller) string {
	if c.readOnly {
		return instructions + " This is the read-only endpoint (/mcp/ro): only read-only tools are listed and every write is refused."
	}
	return instructions
}

// EndpointInfo describes the endpoints and profiles for the read-only doctor: what an L2 connection would be listed.
type EndpointInfo struct {
	FullTools, ReadOnlyTools          int
	FullListBytes, CompactListBytes   int
	ReadOnlyListBytes, ROCompactBytes int
}

// Endpoints measures the tool lists (no gateway, no database: the tool table only).
func Endpoints() EndpointInfo {
	size := func(c caller) (int, int) {
		l := (&Gateway{}).toolListFor(c)
		b, _ := json.Marshal(l)
		return len(l), len(b)
	}
	l2 := caller{Token: Token{Tier: TierL2}}
	var info EndpointInfo
	info.FullTools, info.FullListBytes = size(l2)
	l2.compact = true
	_, info.CompactListBytes = size(l2)
	l2.compact, l2.readOnly = false, true
	info.ReadOnlyTools, info.ReadOnlyListBytes = size(l2)
	l2.compact = true
	_, info.ROCompactBytes = size(l2)
	return info
}
