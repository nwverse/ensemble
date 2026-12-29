package providers_test

import (
	"slices"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/cue"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/provider/geminiapp"
	"github.com/nwverse/ensemble/internal/provider/gemininative"
	"github.com/nwverse/ensemble/internal/provider/grokbot"
	"github.com/nwverse/ensemble/internal/provider/groq"
	"github.com/nwverse/ensemble/internal/provider/muse2api"
)

// builtins is one of every provider compiled into Ensemble. Nothing here calls a service: the browser providers get
// no driver at all, which is enough to ask what they are.
func builtins(t *testing.T) []provider.Provider {
	t.Helper()
	m, err := muse2api.New(muse2api.Options{URL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	out := []provider.Provider{cue.New(cue.Options{}), grokbot.New(grokbot.Options{}), cursorcloud.New(nil, "mac-test"), groq.New(groq.Options{}), m,
		echo.New(), geminiapp.New(geminiapp.Options{}), gemininative.New(gemininative.Options{})}
	for _, site := range []browser.Site{browser.SiteMuse, browser.SiteClaudeDuet, browser.SiteGeminiTasks, browser.SiteGeminiAgent, browser.SiteAIStudio} {
		out = append(out, browser.New(site, nil))
	}
	// The ChatGPT entries share one login and one tab space: built as the shells build them.
	for _, a := range browser.NewChatGPTGroup(nil) {
		out = append(out, a)
	}
	for _, a := range browser.NewClaudeGroup(nil) {
		out = append(out, a)
	}
	return out
}

// A built-in provider declares exactly the capabilities its type has, so that As answers for it just as the bare type
// assertion it replaced did: a capability left out of the list would silently switch a feature off, and one named
// without its interface would never be found.
func TestBuiltinsDeclareWhatTheyImplement(t *testing.T) {
	for _, a := range builtins(t) {
		d, ok := a.(provider.CapabilityDeclarer)
		if !ok {
			t.Errorf("%s does not declare its capabilities", a.Name())
			continue
		}
		declared, implemented := d.Capabilities(), provider.Implemented(a)
		if !slices.Equal(declared, implemented) {
			t.Errorf("%s declares %v, implements %v", a.Name(), declared, implemented)
		}
		for _, c := range declared {
			if _, ok := provider.Lookup(c); !ok {
				t.Errorf("%s declares %q, which is not in the catalog", a.Name(), c)
			}
		}
		if _, ok := a.(provider.Describer); !ok {
			t.Errorf("%s does not describe itself", a.Name())
		}
	}
}

// What each built-in provider can use now. It is the survey of what the services can do, as the core sees it: a
// change here is a change in what the owner is offered, and should be deliberate.
func TestBuiltinsEffectiveCapabilities(t *testing.T) {
	type C = provider.Capability
	browserAlways := []C{provider.CapCredentialPin, provider.CapCredentialForget, provider.CapMachine,
		provider.CapBrowserOpen, provider.CapBrowserMachines, provider.CapIdleTabs}
	want := map[string][]C{
		"cue":          {provider.CapMCPRead},
		"cursor_cloud": {provider.CapLiveState, provider.CapInterrupt, provider.CapStart, provider.CapStartOptions, provider.CapModels, provider.CapStoredTexts, provider.CapAssistantChat},
		"grok_bot": {provider.CapQuota, provider.CapBoxState, provider.CapConfirmSend, provider.CapLiveState,
			provider.CapCredentialRefresh, provider.CapWatch, provider.CapDeviceLogin, provider.CapUnread},
		"groq":     {provider.CapTools, provider.CapHistory},
		"muse2api": {provider.CapHistory},
		"echo":     {provider.CapConfirmSend, provider.CapLiveState, provider.CapStart},
		// The Gemini desktop app on a Mac: tasks it works on in a connected folder, started, followed and stopped.
		"gemini_app": {provider.CapTurnState, provider.CapInterrupt, provider.CapStart},
		// The Gemini App over its native protocol: temporary chats, the club keeps the transcript; a pasted
		// credential is rewritten into the minimal one it needs.
		"gemini_native": {provider.CapModels, provider.CapHistory, provider.CapCredentialPin},
		"muse": slices.Concat([]C{provider.CapQuota, provider.CapPendingActions}, browserAlways,
			[]C{provider.CapMCPSettings, provider.CapUnread}),
		// Claude Duet adds the login's other claude.ai entries (entry_siblings).
		"claude_duet": slices.Concat([]C{provider.CapQuota}, browserAlways,
			[]C{provider.CapRepos, provider.CapMCPRead, provider.CapMCPSettings, provider.CapMCPPair, provider.CapUnread,
				provider.CapSiblings}),
		// claude.ai's chats start on a chosen model; Cowork and Claude Code sessions also report the service's own
		// unread and their permission prompts (pending actions).
		"claude_chat": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels}, browserAlways, []C{provider.CapMCPSettings}),
		"claude_work": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels, provider.CapPendingActions}, browserAlways, []C{provider.CapMCPSettings, provider.CapUnread}),
		"claude_code": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels, provider.CapPendingActions}, browserAlways, []C{provider.CapMCPSettings, provider.CapUnread}),
		// ChatGPT's cloud Codex tasks, started on a chosen Codex model; approvals are pending actions.
		"chatgpt_codex": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels, provider.CapPendingActions}, browserAlways, []C{provider.CapMCPSettings}),
		"gemini_tasks": slices.Concat([]C{provider.CapQuota, provider.CapBoxState, provider.CapComputer,
			provider.CapStart, provider.CapStartOptions, provider.CapModels, provider.CapPendingActions,
			provider.CapStoredTexts}, browserAlways, []C{provider.CapMCPRead, provider.CapMCPSettings, provider.CapMCPPair, provider.CapUnread}),
		// One ChatGPT login is three entries: Dots adds the other two (entry_siblings) and reports unread rooms;
		// Work and Chat start new conversations with a chosen model.
		"dots": slices.Concat([]C{provider.CapQuota}, browserAlways,
			[]C{provider.CapMCPRead, provider.CapMCPSettings, provider.CapMCPPair, provider.CapUnread, provider.CapSiblings}),
		"chatgpt_work": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels}, browserAlways, []C{provider.CapMCPSettings, provider.CapMCPPair}),
		"chatgpt_chat": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels}, browserAlways, []C{provider.CapMCPSettings, provider.CapMCPPair}),
		// Gemini Agent: one thread per Google account, read and sent; no new sessions, models, approvals, remote MCP or
		// unread of its own (none observed on /agent).
		"gemini_agent": slices.Concat([]C{provider.CapQuota}, browserAlways, []C{provider.CapMCPSettings}),
		// Google AI Studio: its chat prompts, started on a chosen model; no remote MCP, no unread of its own.
		"aistudio": slices.Concat([]C{provider.CapQuota, provider.CapStart, provider.CapStartOptions,
			provider.CapModels}, browserAlways, []C{provider.CapMCPSettings}),
	}
	seen := map[string]bool{}
	for _, a := range builtins(t) {
		seen[a.Name()] = true
		w, ok := want[a.Name()]
		if !ok {
			t.Errorf("no golden capabilities for %s: %v", a.Name(), provider.Effective(a))
			continue
		}
		if got := provider.Effective(a); !slices.Equal(got, w) {
			t.Errorf("%s: Effective = %v, want %v", a.Name(), got, w)
		}
		d := provider.Describe(a)
		if d.Origin != provider.OriginBuiltin || d.Label == "" {
			t.Errorf("%s: Describe = %+v", a.Name(), d)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("%s was not built", name)
		}
	}
	// Every provider name built into Ensemble is one of these, so no plugin can stand in for a provider this test
	// does not cover.
	for _, name := range provider.Builtin {
		if !seen[name] {
			t.Errorf("built-in %s is not covered", name)
		}
	}
}

func TestBuiltinLabels(t *testing.T) {
	want := map[string]string{"cue": "Cue (Manus)", "cursor_cloud": "Cursor Cloud", "grok_bot": "Grok Bot", "groq": "Groq", "muse2api": "Muse2API",
		"echo": "Echo", "muse": browser.SiteMuse.Label, "claude_duet": browser.SiteClaudeDuet.Label,
		"gemini_tasks": browser.SiteGeminiTasks.Label, "gemini_agent": browser.SiteGeminiAgent.Label, "dots": browser.SiteDots.Label,
		"chatgpt_work": browser.SiteChatGPTWork.Label, "chatgpt_chat": browser.SiteChatGPTChat.Label, "aistudio": browser.SiteAIStudio.Label,
		"chatgpt_codex": browser.SiteChatGPTCodex.Label, "claude_chat": browser.SiteClaudeChat.Label,
		"claude_work": browser.SiteClaudeWork.Label, "claude_code": browser.SiteClaudeCode.Label,
		"gemini_app": "Gemini.app (macOS)", "gemini_native": "Gemini (native)"}
	for _, a := range builtins(t) {
		if got := provider.Describe(a).Label; got != want[a.Name()] {
			t.Errorf("%s: label %q, want %q", a.Name(), got, want[a.Name()])
		}
	}
}

// Which built-in providers can be Persona's assistant, and what each cannot do then (docs/assistant-members.md has the
// same table). It follows from the capabilities alone.
func TestBuiltinsAsAssistant(t *testing.T) {
	type F = provider.AssistantFit
	web := F{Usable: true}
	webNew := F{Usable: true, NewChats: true}
	want := map[string]F{
		"cue": web, "muse2api": web, "gemini_native": web, "muse": web, "claude_duet": web, "dots": web, "gemini_agent": web,
		"claude_chat": webNew, "claude_work": webNew, "claude_code": webNew, "chatgpt_codex": webNew, "gemini_tasks": webNew,
		"chatgpt_work": webNew, "chatgpt_chat": webNew, "aistudio": webNew,
		"grok_bot":     {Usable: true, TurnSignal: true},
		"echo":         {Usable: true, TurnSignal: true, NewChats: true},
		"gemini_app":   {Usable: true, TurnSignal: true, Interrupt: true, NewChats: true},
		"groq":         {Usable: true, NativeTools: true},
		"cursor_cloud": {Usable: true, TurnSignal: true, Interrupt: true, NewChats: true, Cloud: true},
	}
	for _, a := range builtins(t) {
		if got := provider.FitAssistant(a); got != want[a.Name()] {
			t.Errorf("%s: %+v, want %+v", a.Name(), got, want[a.Name()])
		}
	}
}
