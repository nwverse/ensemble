package browser

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// simResult is what testdata/chatgpt/sim.mjs reports of a send script run on its simulated chatgpt.com.
type simResult struct {
	Out   map[string]any `json:"out"`
	Mode  string         `json:"mode"`
	Label string         `json:"label"`
	Pill  bool           `json:"pill"`
	Sent  string         `json:"sent"`
	Log   []string       `json:"log"`
}

func runChatGPTSim(t *testing.T, scenario, script string) simResult {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	sim, err := filepath.Abs(filepath.Join("testdata", "chatgpt", "sim.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "script.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("node", sim, path, scenario).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	var r simResult
	if err := json.Unmarshal(out[strings.LastIndex(strings.TrimSpace(string(out)), "\n")+1:], &r); err != nil {
		t.Fatalf("%s: %v\n%s", scenario, err, out)
	}
	return r
}

// On chatgpt.com as it is (2026-12-08): the bare home page draws no 聊天 / 工作 switch, so a Work start reopens the
// page with a query (?model=auto), which draws it, and switches to 工作 there; before, it failed with "no switch".
func TestChatGPTWorkStartReopensThePageForItsModeSwitch(t *testing.T) {
	r := runChatGPTSim(t, "work", chatgptSendScript("work", "", chatgptPick{Model: "GPT-6.2 Sol", Slug: "gpt-6.2-sol-wm", Names: []string{"GPT-6.2 Sol"}}, "回复 OK", 1))
	if r.Out["error"] != nil || r.Out["sent"] != true || r.Out["origin"] != "tpp" || r.Out["model"] != "gpt-6.2-sol-wm" {
		t.Fatalf("work start: %+v", r)
	}
	if r.Mode != "work" || r.Sent != "回复 OK" || !containsPrefix(r.Log, "goto https://chatgpt.com/?model=auto") || !containsPrefix(r.Log, "click 工作") {
		t.Fatalf("work start: %+v", r)
	}
	// A Work start without a model goes the same way.
	if r := runChatGPTSim(t, "work", chatgptSendScript("work", "", chatgptPick{}, "回复 OK", 1)); r.Out["sent"] != true || r.Mode != "work" {
		t.Fatalf("work start without a model: %+v", r)
	}
	// And a chat start without a model reaches chat mode (the bare page is the -wm view, no switch).
	if r := runChatGPTSim(t, "chat", chatgptSendScript("chat", "", chatgptPick{}, "回复 OK", 1)); r.Out["sent"] != true || r.Mode != "chat" || r.Out["origin"] != "" {
		t.Fatalf("chat start without a model: %+v", r)
	}
}

// Deep Research: the start opens ?hints=research (which draws the switch), stays in 聊天, and selects 深度研究 from the
// composer's "+" overlay (plain buttons whose text is the name and a subtitle), then sees its pill.
func TestChatGPTDeepResearchStartUsesTheComposerOverlay(t *testing.T) {
	pick := chatgptPick{Model: "Deep Research", Tool: chatgptToolResearch}
	r := runChatGPTSim(t, "research", chatgptSendScript("chat", "", pick, "回复 OK", 1))
	if r.Out["error"] != nil || r.Out["sent"] != true || !r.Pill || r.Mode != "chat" || r.Sent != "回复 OK" {
		t.Fatalf("deep research start: %+v", r)
	}
	if !containsPrefix(r.Log, "goto https://chatgpt.com/?hints=research") || !containsPrefix(r.Log, "click 添加文件等内容") || !containsPrefix(r.Log, "click 深度研究") ||
		r.Out["toolUnverified"] != false || r.Out["model"] != "Deep Research" {
		t.Fatalf("deep research path: %+v", r)
	}
	// The row clicked and its overlay closed, but the page shows no mark of the tool (its selected look changed):
	// sent, said to be unverified, rather than refused.
	if r := runChatGPTSim(t, "research-nopill", chatgptSendScript("chat", "", pick, "回复 OK", 1)); r.Out["sent"] != true || r.Out["toolUnverified"] != true || !containsPrefix(r.Log, "click 深度研究") {
		t.Fatalf("unmarked deep research: %+v", r)
	}
	// A page whose hint already selects the tool: nothing else is clicked.
	if r := runChatGPTSim(t, "research-hintselects", chatgptSendScript("chat", "", pick, "回复 OK", 1)); r.Out["sent"] != true || containsPrefix(r.Log, "click 添加文件等内容") {
		t.Fatalf("hint-selected deep research: %+v", r)
	}
	// No "+" at all: refused before anything is typed.
	if r := runChatGPTSim(t, "research-noplus", chatgptSendScript("chat", "", pick, "回复 OK", 1)); r.Out["error"] != "model unavailable" || r.Sent != "" {
		t.Fatalf("no tool menu: %+v", r)
	}
}

func containsPrefix(log []string, prefix string) bool {
	for _, l := range log {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

// The page keeps the sidebar's own menus (整理侧边栏, 排序方式 …, with menuitem / menuitemradio rows) mounted and
// hidden: picking a model the address did not select (6 Pro, under the picker's 更多模型) opens the picker's submenu,
// never a hidden sidebar menu, nor clicks a hidden row.
func TestChatGPTPickerIgnoresTheSidebarsHiddenMenus(t *testing.T) {
	pick := chatgptPick{Model: "6 Pro", Slug: "gpt-6-pro", Names: []string{"6 Pro", "Pro"}}
	r := runChatGPTSim(t, "pro-submenu", chatgptSendScript("chat", "", pick, "回复 OK", 1))
	if r.Out["error"] != nil || r.Out["sent"] != true || r.Label != "gpt-6-pro" {
		t.Fatalf("6 Pro by the picker: %+v", r)
	}
	if !containsPrefix(r.Log, "click 更多模型") || !containsPrefix(r.Log, "click Pro") || containsPrefix(r.Log, "click 整理侧边栏") || containsPrefix(r.Log, "click 最近更新") {
		t.Fatalf("picker path: %v", r.Log)
	}
	// 6 Pro the address selects: no picker at all.
	if r := runChatGPTSim(t, "pro", chatgptSendScript("chat", "", pick, "回复 OK", 1)); r.Out["sent"] != true || r.Label != "gpt-6-pro" || containsPrefix(r.Log, "click 选择 ChatGPT 模型") {
		t.Fatalf("6 Pro by address: %+v", r)
	}
}
