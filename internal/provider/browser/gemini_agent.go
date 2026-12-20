package browser

import (
	"net/url"
	"strconv"
	"strings"
)

// Gemini Agent (https://gemini.google.com/agent), scaffold (2026-12):
//
// gemini_tasks already drives Gemini's 任务 / Tasks mode: the composer's data-value="40" switch on /app, the remote
// computer behind it, its settings on /gemini-spark (<gemini-agent-settings>), and the task statuses MaZiqc lists.
// /agent is Google's entry for its agent, which runs on the same account, origin and remote computer, so Ensemble
// supports it inside gemini_tasks (same accounts, pairing, tab lease, localStorage scoping, MaZiqc / hNvQHb reads)
// rather than as a separate provider. See docs/gemini-agent.md for the comparison.
//
// Only the address is known for certain here. What /agent shows (whether it redirects to /app in task mode or is a
// page of its own, where its conversations live, its composer, send and stop buttons, task list, status and approval
// prompts) has not been observed on a real signed-in page yet, so no selector, route shape or RPC for it is written
// down: geminiAgentObserved stays empty and nothing is routed to /agent until each item is filled from a real
// observation (through the owner's Ego browser) with its date.

// geminiAgentPath is the Gemini Agent entry path, under the account's /u/<n> prefix when there is one.
const geminiAgentPath = "/agent"

// geminiAgentURLFor is the Gemini Agent entry address for an account prefix ("" or "/u/<n>").
func geminiAgentURLFor(prefix string) string {
	return geminiOrigin + prefix + geminiAgentPath
}

// geminiAgentRoute reports whether raw is a Gemini Agent address (https://gemini.google.com[/u/<n>]/agent[/…]),
// and if so the /u/<n> index it names (-1 when it names none) and whatever path follows /agent ("" for the entry
// itself). It reads the address only; it says nothing about what the page there shows.
func geminiAgentRoute(raw string) (authUser int, rest string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "gemini.google.com") {
		return -1, "", false
	}
	p := u.EscapedPath()
	authUser = -1
	if after, found := strings.CutPrefix(p, "/u/"); found {
		idx, tail, _ := strings.Cut(after, "/")
		n, err := strconv.Atoi(idx)
		if err != nil || n < 0 || idx != strconv.Itoa(n) {
			return -1, "", false
		}
		authUser = n
		p = "/" + tail
	}
	if p != geminiAgentPath && !strings.HasPrefix(p, geminiAgentPath+"/") {
		return -1, "", false
	}
	rest = strings.Trim(strings.TrimPrefix(p, geminiAgentPath), "/")
	return authUser, rest, true
}

// geminiAgentFacts are the facts about the real /agent page that the start, send, read, list and stop scripts need.
// Each is filled only from a dated real-page observation; an empty field means not observed yet.
type geminiAgentFacts struct {
	// Landing is where a signed-in /u/<n>/agent ends up: "/agent" when it stays, else the path it redirects to.
	Landing string
	// ConversationPath is the address shape of one agent conversation, e.g. "/app/<id>" or "/agent/<id>".
	ConversationPath string
	// ListedInMaZiqc reports whether agent conversations are listed by MaZiqc with the task statuses (2 to 5).
	ListedInMaZiqc *bool
	// ComposerSel is the agent page's message input.
	ComposerSel string
	// SendSel is the agent page's send button.
	SendSel string
	// StopSel is the agent page's stop button while a run is going.
	StopSel string
	// StatusSel is where the page shows a run's state (running, waiting for the user, done).
	StatusSel string
	// ApprovalSel is the prompt the agent shows when it asks the user to approve a step.
	ApprovalSel string
	// OutputSel is where the agent's answer is shown.
	OutputSel string
	// ObservedAt is the date (YYYY-MM-DD) the facts were observed on a real signed-in page.
	ObservedAt string
}

// geminiAgentObserved holds what has been observed of the real /agent page: nothing yet.
var geminiAgentObserved geminiAgentFacts

// geminiAgentFactNames are the facts' names in the order docs/gemini-agent.md's checklist gives them.
var geminiAgentFactNames = []string{
	"landing", "conversation path", "listed in MaZiqc", "composer", "send button", "stop button",
	"run status", "approval prompt", "output", "observed at",
}

// missing lists the facts not observed yet, by geminiAgentFactNames.
func (f geminiAgentFacts) missing() []string {
	have := []bool{
		f.Landing != "", f.ConversationPath != "", f.ListedInMaZiqc != nil, f.ComposerSel != "", f.SendSel != "",
		f.StopSel != "", f.StatusSel != "", f.ApprovalSel != "", f.OutputSel != "", f.ObservedAt != "",
	}
	var out []string
	for i, ok := range have {
		if !ok {
			out = append(out, geminiAgentFactNames[i])
		}
	}
	return out
}

// geminiAgentReady reports whether everything the /agent scripts need has been observed on the real page. Until it
// is, nothing is routed to /agent and gemini_tasks keeps starting tasks through /app's verified 任务 switch.
func geminiAgentReady() bool {
	return len(geminiAgentObserved.missing()) == 0
}
