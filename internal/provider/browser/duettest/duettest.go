// Package duettest is a synthetic claude.ai for tests of Claude Duet's delivery read: a browser.Driver that runs the
// adapter's real scripts in node against made-up channels, tasks and sessions. It answers reads only: any other
// request, and any answer over browser.run's 60000 bytes, fails the script. Nothing in it is anyone's data.
package duettest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider/browser"
)

// Row is a timeline row. An empty ID is a row the service gives no id.
type Row struct {
	ID    string `json:"id,omitempty"`
	Body  any    `json:"body"` // a string, or something else to be unreadable
	At    string `json:"created_at,omitempty"`
	User  string `json:"author_account_id,omitempty"`
	Files []any  `json:"attachments,omitempty"`
	Agent any    `json:"author_agent_id,omitempty"` // the agent when neither it nor User is given
	Seq   any    `json:"seq,omitempty"`             // the row's place in the channel, from 1, when not given
	// Anonymous is a row that names no author, whatever User and Agent say.
	Anonymous bool `json:"anonymous,omitempty"`
}

// Event is an event of a code session.
type Event struct {
	ID      string         `json:"event_id"`
	Type    string         `json:"event_type"`
	At      string         `json:"created_at,omitempty"`
	Payload map[string]any `json:"payload"`
}

// Say is an assistant's message in a code session.
func Say(id, at string, texts ...string) Event {
	var blocks []any
	for _, t := range texts {
		blocks = append(blocks, map[string]any{"type": "text", "text": t})
	}
	return Event{ID: id, Type: "assistant", At: at, Payload: map[string]any{"message": map[string]any{"content": blocks}}}
}

// Swap is another person signed in from request number From to To, both included, counted from 1, of the Nth script of
// a step (0: of each). Site.Swapped says whether it came to that.
type Swap struct {
	Step  string `json:"-"`
	Nth   int    `json:"-"`
	Login string `json:"login"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

// Turn is Site.Turns'.
type Turn struct {
	After    int              `json:"after"`
	Channels map[string][]Row `json:"channels"`
}

// Site is the synthetic service. Rows and events are oldest first.
type Site struct {
	mu       sync.Mutex
	Channels map[string][]Row
	Tasks    map[string][]map[string]any
	Sessions map[string][]Event
	// Fail answers a status for a request whose path contains the key.
	Fail map[string]int
	// Login is the signed-in person's id, "acct_1" when empty.
	Login string
	// Main is the channel the page at /duet has for the main chat, "chan_main" when empty.
	Main string
	// NoSeq leaves the rows' numbers out.
	NoSeq bool
	// Anchored has a page's cursor name its oldest row, so that what is put in between two pages is on the later one. By
	// default a cursor counts from the oldest row of all.
	Anchored bool
	// Offset has it count from the newest row of all, so that a row that goes or comes moves the later pages.
	Offset bool
	// Turns change the channels between two pages, of one script or of two: from the page after the first After ones on,
	// counted over all scripts, they are these. Turned is how many came to pass, with a page asked for after them.
	Turns  []Turn
	Turned int
	// Swap signs someone else in for part of one script and back again.
	Swap *Swap
	// Before runs ahead of each script, to change the service between two of them. step names the script: scan, task,
	// events, fetch or login ("" another one).
	Before func(step string, s *Site)

	// Slow is how long a script of a step takes before it is run. It ends, as one of browser.run does, at the time it was
	// given, and then it has not been run.
	Slow func(step string) time.Duration

	Runs     int
	Limits   []time.Duration // the time each script was given, as Steps
	Steps    []string        // the scripts run, by step
	Modes    []string        // how each of them reads the channel, as Steps: down, back, again or over ("" for other steps)
	Requests []string
	Trace    [][]string // the requests of each script, as Steps
	// Swapped counts the requests answered while Swap's person was signed in, and SwappedLooks those of them that asked
	// who it is.
	Swapped, SwappedLooks int
	// Authors are the author fields each row was really sent with, by its ID: none, account, agent or account+agent.
	Authors map[string]string
	// Cursors are answered instead of the next cursor of a page: by "<channel or session>|<the page's own cursor>".
	Cursors map[string]any
	Largest int // the largest answer, in bytes
}

func (s *Site) Name() string { return "synthetic" }
func (s *Site) Machines(context.Context) ([]browser.Machine, error) {
	return nil, nil
}

// Pages is how many pages of channels were asked for so far (Turn.After).
func (s *Site) Pages() (n int) {
	for _, p := range s.Requests {
		n += btoi(strings.Contains(p, "/timeline"))
	}
	return n
}

// Again says the script that runs now, of a Before, is the first that reads the channel a second time.
func (s *Site) Again() bool {
	n := 0
	for _, m := range s.Modes {
		n += btoi(m == "again")
	}
	return n == 1 && s.Modes[len(s.Modes)-1] == "again"
}

// Update changes the service.
func (s *Site) Update(f func(s *Site)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// Since are the steps run after the first n, and how many there are now.
func (s *Site) Since(n int) ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Steps[n:]...), len(s.Steps)
}

const page = `
const S = JSON.parse(require("fs").readFileSync(process.argv[2], "utf8"));
const requests = [];
let swapped = 0, looks = 0;
const authors = {};
const away = () => !!S.swap && requests.length >= S.swap.from && requests.length <= S.swap.to;
const cursor = (id, cur, next) => (S.cursors || {})[id + "|" + cur] !== undefined ? S.cursors[id + "|" + cur] : next;
const signed = (r) => { const { anonymous, ...row } = r || {}; if (!r) return r;
  if (anonymous) { delete row.author_account_id; delete row.author_agent_id; }
  else if (!row.author_account_id && !row.author_agent_id) row.author_agent_id = "cagt_1";
  authors[r.id || ""] = [row.author_account_id !== undefined ? "account" : "", row.author_agent_id !== undefined ? "agent" : ""].filter(Boolean).join("+") || "none";
  return row; };
let href = "https://claude.ai/duet";
globalThis.location = { get href() { return href; } };
globalThis.document = { readyState: "complete" };
Object.defineProperty(globalThis, "performance", { value: { clearResourceTimings() {}, getEntriesByType: () =>
  Object.keys(S.tasks || {}).map(c => ({ name: "https://claude.ai/v1/code/aibo/channels/" + c + "/tasks" })) }, configurable: true });
globalThis.fetch = async (path, init) => {
  requests.push(path);
  if (away()) { swapped++; if (path === "/api/account") looks++; }
  if (init && init.method && init.method !== "GET") throw new Error("the synthetic service only answers reads: " + init.method + " " + path);
  if (!String(path).startsWith("/")) throw new Error("a request left the service: " + path);
  const answer = (status, v) => ({ status, ok: status < 300, json: async () => JSON.parse(JSON.stringify(v)), text: async () => JSON.stringify(v) });
  for (const k of Object.keys(S.fail || {})) if (path.includes(k)) return answer(S.fail[k], { error: "https://signed.example/?token=synthetic-secret" });
  const u = new URL(path, "https://claude.ai"), limit = Number(u.searchParams.get("limit") || 50), cur = u.searchParams.get("cursor") || "";
  let m;
  if (u.pathname === "/api/account") return answer(200, { uuid: away() ? S.swap.login : S.login || "acct_1", display_name: "Synthetic" });
  if (u.pathname === "/api/organizations") return answer(200, [{ uuid: "org-synthetic", capabilities: ["chat"] }]);
  if ((m = u.pathname.match(/^\/v1\/code\/channels\/(chan_[A-Za-z0-9]+)\/timeline$/))) {
    S.served = (S.served || 0) + 1;
    for (const t of S.turns || []) if (S.served > t.after) S.channels = t.channels;
    const rows = (S.channels || {})[m[1]];
    if (!rows || (cur[0] === "b" && !rows.some(r => r.id === cur.slice(1)))) return answer(404, {});
    const end = !cur ? rows.length : cur[0] === "b" ? rows.findIndex(r => r.id === cur.slice(1)) : cur[0] === "n" ? Math.max(0, rows.length - Number(cur.slice(1))) : Number(cur.slice(1)), from = Math.max(0, end - Math.min(limit, 50));
    return answer(200, { data: rows.slice(from, end).map((r, i) => signed(r && !S.noSeq && r.seq === undefined ? { ...r, seq: from + i + 1 } : r)).reverse(), next_cursor: cursor(m[1], cur, from > 0 ? (S.anchored ? "b" + rows[from].id : S.offset ? "n" + (rows.length - from) : "c" + from) : null) });
  }
  if ((m = u.pathname.match(/^\/v1\/code\/channels\/(chan_[A-Za-z0-9]+)$/)))
    return answer(200, { channel: { id: m[1], template: m[1] === (S.main || "chan_main") ? "aibo" : "" } });
  if ((m = u.pathname.match(/^\/v1\/code\/aibo\/channels\/(chan_[A-Za-z0-9]+)\/tasks$/)))
    return (S.tasks || {})[m[1]] ? answer(200, { data: S.tasks[m[1]] }) : answer(404, {});
  if ((m = u.pathname.match(/^\/v1\/code\/sessions\/session_([A-Za-z0-9]+)\/events$/))) {
    const evs = (S.sessions || {})[m[1]];
    if (!evs) return answer(404, {});
    const from = cur ? Number(cur.slice(1)) : 0, to = Math.min(evs.length, from + limit);
    return answer(200, { data: evs.slice(from, to).map((e, i) => ({ ...e, sequence_num: from + i })), next_cursor: cursor(m[1], cur, to < evs.length ? "e" + to : null) });
  }
  throw new Error("an address this repository does not know: " + path);
};
const page = { url: async () => href, title: async () => "", goto: async (u) => { href = u; }, waitForLoadState: async () => {},
  waitForFunction: async () => {}, waitForSelector: async () => {}, close: async () => {},
  evaluate: async (f, a) => JSON.parse(JSON.stringify(await f(a === undefined ? undefined : JSON.parse(JSON.stringify(a))) ?? null)) };
const task = { page: () => page, finish: async () => {}, close: async () => {}, pages: async () => [page] };
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
new AsyncFunction("task", "page", "taskSpace", '"use strict";\n' + require("fs").readFileSync(process.argv[3], "utf8"))(task, page, async () => task)
  .then(value => ({ value }), e => ({ error: String((e && e.stack) || e) }))
  .then(r => console.log(JSON.stringify({ r, requests, swapped, looks, authors })));
`

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Run runs a script as browser.run would.
func (s *Site) Run(ctx context.Context, req browser.RunRequest) (browser.RunResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Runs++
	var args struct {
		Op   string `json:"op"`
		Mode string `json:"mode"`
	}
	if _, rest, ok := strings.Cut(req.Script, "const ARGS = "); ok {
		_ = json.NewDecoder(strings.NewReader(rest)).Decode(&args)
	}
	s.Steps, s.Modes = append(s.Steps, args.Op), append(s.Modes, args.Mode)
	if s.Before != nil {
		s.Before(args.Op, s)
	}
	given := time.Duration(req.TimeoutMS) * time.Millisecond
	s.Limits = append(s.Limits, given)
	if s.Slow != nil {
		takes := s.Slow(args.Op)
		select {
		case <-time.After(min(takes, given)):
		case <-ctx.Done():
			return browser.RunResult{}, ctx.Err()
		}
		if takes >= given {
			return browser.RunResult{}, errors.New("synthetic: the script timed out")
		}
	}
	dir, err := os.MkdirTemp("", "duettest-")
	if err != nil {
		return browser.RunResult{}, err
	}
	defer os.RemoveAll(dir)
	swap := s.Swap
	nth := 0
	for _, step := range s.Steps {
		if step == args.Op {
			nth++
		}
	}
	if swap != nil && (swap.Step != args.Op || (swap.Nth > 0 && swap.Nth != nth)) {
		swap = nil
	}
	served := s.Pages()
	state, err := json.Marshal(map[string]any{"swap": swap, "cursors": s.Cursors, "noSeq": s.NoSeq, "anchored": s.Anchored, "offset": s.Offset, "turns": s.Turns, "served": served, "channels": s.Channels, "tasks": s.Tasks, "sessions": s.Sessions, "fail": s.Fail, "login": s.Login, "main": s.Main})
	if err != nil {
		return browser.RunResult{}, err
	}
	for name, b := range map[string][]byte{"page.cjs": []byte(page), "state.json": state, "script.js": []byte(req.Script)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return browser.RunResult{}, err
		}
	}
	cmd := exec.CommandContext(ctx, "node", filepath.Join(dir, "page.cjs"), filepath.Join(dir, "state.json"), filepath.Join(dir, "script.js"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return browser.RunResult{}, fmt.Errorf("node: %w: %s", err, stderr.String())
	}
	var out struct {
		R        json.RawMessage   `json:"r"`
		Requests []string          `json:"requests"`
		Swapped  int               `json:"swapped"`
		Looks    int               `json:"looks"`
		Authors  map[string]string `json:"authors"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return browser.RunResult{}, fmt.Errorf("node answered %q", b)
	}
	s.Requests = append(s.Requests, out.Requests...)
	served = s.Pages()
	for i, t := range s.Turns {
		if served > t.After { // it is so from here on
			s.Channels, s.Turned = t.Channels, max(s.Turned, i+1)
		}
	}
	s.Trace = append(s.Trace, out.Requests)
	if s.Authors == nil {
		s.Authors = map[string]string{}
	}
	maps.Copy(s.Authors, out.Authors)
	s.Swapped, s.SwappedLooks = s.Swapped+out.Swapped, s.SwappedLooks+out.Looks
	s.Largest = max(s.Largest, len(out.R))
	if len(out.R) > 60000 {
		return browser.RunResult{}, fmt.Errorf("an answer of %d bytes is over browser.run's 60000", len(out.R))
	}
	return browser.RunResult{Backend: "ego", Output: string(out.R)}, nil
}

// NeedNode skips a test where node is not installed.
func NeedNode(t testing.TB) { Need(t, "node") }

// Need skips a test where a program is not installed, and fails it instead when ENSEMBLE_TEST_NO_SKIP is set: a run
// meant as evidence must not pass by skipping.
func Need(t testing.TB, program string) {
	t.Helper()
	if _, err := exec.LookPath(program); err == nil {
		return
	}
	if os.Getenv("ENSEMBLE_TEST_NO_SKIP") != "" {
		t.Fatalf("%s is not installed", program)
	}
	t.Skip(program + " not installed")
}

// Sum is b's SHA-256 in hex.
func Sum(b string) string {
	s := sha256.Sum256([]byte(b))
	return hex.EncodeToString(s[:])
}

// Patch is a made-up patch of about size bytes, with what a careless copy loses: trailing spaces, tabs, CRLF, blank
// context lines, wide characters, a quoted fence and "\ No newline at end of file".
func Patch(name string, size int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%[1]s.txt b/%[1]s.txt\nindex 1111111..2222222 100644\n--- a/%[1]s.txt\n+++ b/%[1]s.txt\n@@ -1,3 +1,900 @@\n \n-old\t \n", name)
	for i := 0; b.Len() < size; i++ {
		switch i % 6 {
		case 0:
			fmt.Fprintf(&b, "+%s line %d with trailing space  \n", name, i)
		case 1:
			fmt.Fprintf(&b, "+\t%s 第 %d 行，合成数据 🧩\r\n", name, i)
		case 2:
			b.WriteString(" \n")
		case 3:
			b.WriteString(" ```\n")
		default:
			fmt.Fprintf(&b, "+%s %s\n", name, strings.Repeat(string(rune('a'+i%26)), 40+i%17))
		}
	}
	b.WriteString("+last\n\\ No newline at end of file\n")
	return b.String()
}

// Split cuts s into n pieces of about the same size; every other cut falls inside a line.
func Split(s string, n int) []string {
	var out []string
	for i := range n - 1 {
		at := len(s) / (n - i)
		if i%2 == 0 {
			if j := strings.IndexByte(s[at:], '\n'); j >= 0 && at+j+1 < len(s) {
				at += j + 1
			}
		}
		for at < len(s) && s[at]&0xC0 == 0x80 {
			at++
		}
		out = append(out, s[:at])
		s = s[at:]
	}
	return append(out, s)
}

// Fence is a piece as an agent posts it: a heading, then a fenced block. The fence needs a line of its own, so a piece
// cut inside a line gets a line break that is not the file's.
func Fence(heading, piece string) string {
	if !strings.HasSuffix(piece, "\n") {
		piece += "\n"
	}
	return heading + "\n```diff\n" + piece + "```"
}
