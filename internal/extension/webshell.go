package extension

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

// The account terminal page's three Persona-backed entries (nwverse/persona#16741), each only as far as the hub
// says it can:
//
//   - open the native terminal of the computer the account runs on (persona://terminal/<machine>): Persona asks the
//     owner first and opens its own Terminal; no stream passes through this program;
//   - machines.exec: one bounded command on that computer, which Persona runs only after the owner approves its
//     card on the phone (and audits); used when there is no SSH target;
//   - the interactive WebShell (persona://ext-terminal/...): a real PTY this program runs over ssh / tailscale ssh to
//     the account's explicitly configured SSH target (webshell_pty.go).

const (
	actTermMachineExec = "term_machine_exec"
	fieldTermMachine   = "term_machine"
	fieldTermMachCmd   = "term_machine_cmd"

	termModeMachine = "machine"

	scopeMachinesExec    = "machines.exec"
	pointTerminalSession = "terminal_sessions"

	// machineExecWait bounds one machines.exec call: the owner's approval on the phone, then the run (<= 60 s).
	machineExecWait    = 5 * time.Minute
	machineExecTimeout = 30 * time.Second
)

// hubCaps is what this hub run offers the terminal page: terminal_sessions (the interactive WebShell, which also
// means the persona://terminal and ext-terminal links survive on full pages) and the machines.exec grant.
type hubCaps struct {
	TerminalSessions bool
	MachinesExec     bool
}

func hubCapsOf(init *ext.Init) hubCaps {
	if init == nil {
		return hubCaps{}
	}
	return hubCaps{
		TerminalSessions: init.Hub.ExtensionPoints[pointTerminalSession] > 0,
		MachinesExec:     slices.Contains(init.Hub.Scopes, scopeMachinesExec),
	}
}

func (a *accounts) hubCaps() hubCaps {
	if a.caps == nil {
		return hubCaps{}
	}
	if c := a.caps.Load(); c != nil {
		return *c
	}
	return hubCaps{}
}

// termComputer is one Persona computer an account's work runs on.
type termComputer struct {
	ID     string
	Label  string
	Kind   string // "browser" (its browser runs there) or "cloud" (its own cloud computer, paired by takeover)
	Online bool
}

// termComputers are the account's Persona computers the hub knows and the owner confirmed: the one its browser runs
// on, plus a synthetic machine for demo fixtures. Task machines are shown separately.
func (a *accounts) termComputers(ctx context.Context, space *core.Space, acct protocol.Account) []termComputer {
	var out []termComputer
	add := func(id, kind, label string) {
		if id == "" || slices.ContainsFunc(out, func(c termComputer) bool { return c.ID == id }) {
			return
		}
		st, ok := a.machineState(ctx, id)
		if !ok || !st.Exists || st.Pending {
			return
		}
		out = append(out, termComputer{ID: id, Label: firstNonBlank(st.Name, label, id), Kind: kind, Online: st.Online && st.NodeOnline && st.Error == ""})
	}
	if space != nil {
		if mid, _ := space.AccountMachine(ctx, acct.AccountID); mid != "" {
			add(mid, "browser", a.browserMachineLabel(ctx, space, acct))
		}
	}
	if takeoverSupported(acct.Provider) {
		add(takeoverMachineID(acct), "cloud", "")
	}
	return out
}

func firstNonBlank(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// nativeTerminalLink is persona://terminal/<machine>, the owner-confirmed jump to a computer's own terminal.
func nativeTerminalLink(machineID string) string {
	return "persona://terminal/" + url.PathEscape(machineID)
}

// terminalPersonaSections are the WebShell, native-terminal and machines.exec sections of the terminal page.
func (a *accounts) terminalPersonaSections(ctx context.Context, l lang, space *core.Space, acct protocol.Account, saved core.SSHTarget, hasSSH bool) []wire.Section {
	caps := a.hubCaps()
	var sections []wire.Section

	// Interactive WebShell: a live PTY to the SSH target.
	if hasSSH {
		title := l.t("打开交互式终端", "Open interactive terminal") + " · " + saved.Target
		row := wire.Component{
			Type:     "row",
			Key:      "webshell-open",
			Icon:     "code",
			Title:    title,
			Subtitle: fmt.Sprintf(l.t("%s · %s。请核对目标，可能与任务机器不同。", "%s · %s. Verify authorization. This may differ from the task computer."), transportLabel(saved.Transport), accountTitle(l, acct)),
		}
		if caps.TerminalSessions {
			targetID := webShellTarget(acct.AccountID, saved)
			row.Subtitle += " · " + l.t("核对编号末 8 位 ", "Check last 8 characters ") + targetID[len(targetID)-8:]
			row.Action = &wire.Action{ID: "webshell", Open: webShellOpenLink(acct.AccountID, saved)}
			row.Badge = &wire.Badge{Text: l.t("需确认", "Confirm first"), Tone: wire.TonePositive}
		} else {
			row.Badge = &wire.Badge{Text: l.t("需更新 Persona", "Update Persona"), Tone: wire.ToneNeutral}
			row.Subtitle = l.t("你的 Persona 还不支持扩展的交互式终端；更新 Persona 后这里就能直接打开。", "Your Persona does not support extension terminals yet; update it to open one here.")
		}
		sections = append(sections, wire.Section{
			Title:  l.t("交互式网页终端", "Interactive web terminal") + " · WebShell",
			Footer: l.t("确认后新建 SSH 会话，以远端登录用户权限直接执行输入，不逐条审批。输入 exit 退出。关闭会断开连接，重开需重新确认，不恢复上次会话。后台进程可能继续运行。", "Confirmation opens a new SSH session. Input runs as the remote login user without per-command approval. Type exit to quit. Closing disconnects. Reopen and confirm for a new session. Background jobs may continue."),
			Items:  []wire.Component{row},
		})
	}

	if !hasSSH && taskProvider(acct.Provider) {
		sections = append(sections, wire.Section{Title: "WebShell", Items: []wire.Component{{Type: "text", Text: l.t("尚无 SSH 目标。只使用自己获准的地址，或回到原应用及 Persona「机器」页。", "No SSH destination. Use only an authorized address, the original app or Persona Machines.")}}})
	}
	computers := a.termComputers(ctx, space, acct)
	if len(computers) == 0 {
		return sections
	}
	var native []wire.Component
	for _, c := range computers {
		sub := l.t("在 Persona 的终端页打开这台电脑的命令行；打开前会先问你。", "Opens this computer's command line in Persona's Terminal; Persona asks you first.")
		if c.Kind == "browser" {
			sub = l.t("这个账号的网页在这台电脑的浏览器里运行。遇到登录或人机验证卡住时，可以在这里看它的终端。", "This account's site runs in this computer's browser. If it is stuck on a sign-in or a human check, look at its terminal here.")
		}
		row := wire.Component{
			Type:     "row",
			Key:      "native-term-" + c.ID,
			Icon:     "tv",
			Title:    fmt.Sprintf(l.t("打开「%s」的终端", "Open %s's terminal"), c.Label),
			Subtitle: sub,
		}
		switch {
		case !c.Online:
			row.Badge = &wire.Badge{Text: l.t("离线", "Offline"), Tone: wire.ToneNeutral}
		case caps.TerminalSessions:
			row.Action = &wire.Action{ID: "native-terminal", Open: nativeTerminalLink(c.ID)}
			row.Badge = &wire.Badge{Text: l.t("在线", "Online"), Tone: wire.TonePositive}
		default:
			row.Badge = &wire.Badge{Text: l.t("需更新 Persona", "Update Persona"), Tone: wire.ToneNeutral}
		}
		native = append(native, row)
	}
	sections = append(sections, wire.Section{
		Title: l.t("电脑的终端", "Computer terminal"),
		Items: native,
	})

	// machines.exec: the fallback when there is no SSH target, or to run on the computer itself.
	var execItems []wire.Component
	if !caps.MachinesExec {
		execItems = append(execItems, wire.Component{
			Type:     "row",
			Icon:     "lock",
			Title:    l.t("还没允许在电脑上执行命令", "Running commands on computers is not allowed yet"),
			Subtitle: l.t("在 Persona 的 设置 › 扩展 › Ensemble 里打开「在你的电脑上执行命令」后可用；每条命令仍要你在手机上确认。", "Turn on \"Run commands on your computers\" for Ensemble in Persona's Settings › Extensions; every command still needs your approval on the phone."),
			Badge:    &wire.Badge{Text: l.t("未授权", "Not granted"), Tone: wire.ToneNeutral},
		})
	} else {
		var choices []wire.Choice
		for _, c := range computers {
			if c.Online {
				choices = append(choices, wire.Choice{Value: c.ID, Title: c.Label})
			}
		}
		if len(choices) == 0 {
			execItems = append(execItems, wire.Component{
				Type:  "row",
				Title: l.t("这些电脑现在都不在线", "None of these computers is online"),
				Badge: &wire.Badge{Text: l.t("离线", "Offline"), Tone: wire.ToneNeutral},
			})
		} else {
			execItems = append(execItems,
				wire.Component{Type: "field", Name: fieldTermMachine, Label: l.t("电脑", "Computer"), Kind: wire.FieldKindChoice, Value: choices[0].Value, Choices: choices},
				wire.Component{Type: "field", Name: fieldTermMachCmd, Label: l.t("命令", "Command"), Kind: wire.FieldKindText, Placeholder: l.t("例如 uname -a && uptime", "e.g. uname -a && uptime")},
				wire.Component{
					Type:  "button",
					Title: l.t("发到手机确认后执行", "Run after approval on the phone"),
					Action: &wire.Action{ID: actTermMachineExec, Submit: true,
						Confirm: l.t("Persona 会把这条命令发到你的手机，你批准后才会在这台电脑上执行一次。继续吗？", "Persona sends this command to your phone and runs it once on the computer only after you approve. Continue?")},
				},
			)
		}
	}
	sections = append(sections, wire.Section{
		Title: l.t("在电脑上执行一条命令（不需要 SSH）", "Run one command on the computer (no SSH needed)"),
		Footer: l.t("由 Persona 在这台电脑上执行：每条命令都要你在手机上批准，并记入审计日志；最长 30 秒，输出最多 16 KB。",
			"Persona runs it on the computer: each command needs your approval on the phone and is audited; up to 30 seconds and 16 KB of output."),
		Items: execItems,
	})
	return sections
}

// runMachineExec handles actTermMachineExec: the command is checked here, then handed to Persona's machines.exec in
// the background (the owner may take a while to approve on the phone); the outcome lands in the page's recent runs.
func (a *accounts) runMachineExec(ctx context.Context, r *ext.UIRequest, l lang, space *core.Space, acct protocol.Account, done, refuse func(string) (*wire.ActionResult, error)) (*wire.ActionResult, error) {
	if !a.hubCaps().MachinesExec {
		return refuse(l.t("还没允许 Ensemble 在电脑上执行命令：先在 Persona 的扩展设置里打开。", "Ensemble may not run commands on computers yet; turn it on in Persona's extension settings first."))
	}
	cmd, err := validateTerminalCommand(r.Values[fieldTermMachCmd])
	if err != nil {
		return refuse(commandValidationWords(l, err))
	}
	mid := strings.TrimSpace(r.Values[fieldTermMachine])
	var target *termComputer
	for _, c := range a.termComputers(ctx, space, acct) {
		if c.ID == mid {
			target = &c
			break
		}
	}
	if target == nil || !target.Online {
		return refuse(l.t("这台电脑不是这个账号的，或现在不在线。", "That computer is not this account's, or it is offline."))
	}
	hub := a.hub.Load()
	if hub == nil {
		return refuse(l.t("现在连不上你的 Persona，稍后再试。", "Cannot reach Persona right now; try again later."))
	}
	now := a.club.Now()
	reasonText := fmt.Sprintf(l.t("Ensemble 账号「%s」的终端页", "Ensemble account %s's terminal page"), accountTitle(l, acct))
	params := wire.MachinesExecParams{
		MachineID:      wire.HubMachineID(target.ID),
		Command:        cmd,
		TimeoutMs:      int(machineExecTimeout / time.Millisecond),
		MaxOutputBytes: termMaxOutputSize,
		Reason:         oneLine(reasonText, 190),
	}
	a.term().addHistory(acct.AccountID, termRunRecord{
		Target: target.Label, Transport: termModeMachine, Command: cmd, RanAt: now.UnixMilli(), Unconfirmed: true,
		Output: l.t("已发到你的手机，等你批准后执行。", "Sent to your phone; it runs once you approve."),
	})
	go a.finishMachineExec(hub, l, acct.AccountID, target.Label, now.UnixMilli(), params)
	return done(l.t("已发到你的手机：批准后会在「"+target.Label+"」上执行，结果显示在下面的最近执行记录里。", "Sent to your phone: once you approve it runs on "+target.Label+", and the result shows under Recent runs."))
}

type machinesExecer interface {
	MachinesExec(ctx context.Context, p wire.MachinesExecParams) (wire.MachinesExecResult, error)
	Invalidate(ui string) error
}

func (a *accounts) finishMachineExec(hub machinesExecer, l lang, accountID, label string, ranAt int64, p wire.MachinesExecParams) {
	ctx, cancel := context.WithTimeout(context.Background(), machineExecWait)
	defer cancel()
	res, err := hub.MachinesExec(ctx, p)
	rec := termRunRecord{Target: label, Transport: termModeMachine, Command: p.Command, RanAt: ranAt}
	if err != nil {
		rec.ExitCode = 1
		rec.ErrMsg = machineExecWords(l, err)
	} else {
		rec.ExitCode, rec.DurationMs = res.ExitCode, res.DurationMs
		rec.Output, rec.Truncated = capTerminalOutput(res.Output, termMaxOutputSize)
		rec.Truncated = rec.Truncated || res.Truncated
		if res.TimedOut {
			rec.ErrMsg = l.t("超时被停止", "Stopped: timed out")
		}
	}
	a.term().replaceHistory(accountID, ranAt, termModeMachine, rec)
	for _, u := range []string{HomeUI, AccountsUI} {
		_ = hub.Invalidate(u)
	}
}

// machineExecWords says why machines.exec did not run, in the owner's words.
func machineExecWords(l lang, err error) string {
	var e *ext.Error
	code := ""
	if errors.As(err, &e) {
		code = e.Code
	}
	switch code {
	case "user_denied":
		return l.t("你在手机上拒绝了，没有执行。", "You declined on the phone; nothing ran.")
	case "approval_not_granted":
		return l.t("没有在时限内批准，没有执行。", "Not approved in time; nothing ran.")
	case "permission_denied":
		return l.t("Ensemble 还没有获得「在你的电脑上执行命令」权限。", "Ensemble has not been granted \"Run commands on your computers\".")
	case "machine_offline":
		return l.t("这台电脑离线了，没有执行。", "The computer went offline; nothing ran.")
	case "node_outdated":
		return l.t("这台电脑上的 Persona 太旧，更新后才能执行命令。", "Persona on that computer is too old; update it to run commands.")
	case "unknown_method":
		return l.t("你的 Persona 还不支持在电脑上执行命令，更新后再试。", "Your Persona cannot run commands on computers yet; update it and try again.")
	}
	return l.t("没有执行成功：", "Did not run: ") + err.Error()
}
