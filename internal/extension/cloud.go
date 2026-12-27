package extension

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/store"
)

const (
	pageCloud       = "cloud_computer"
	actCloudFind    = "cloud_find"
	actCloudInspect = "cloud_inspect"
	cloudPageSize   = 20
	guestCheck      = `os=$(uname -s)
if [ "$os" = Linux ] && grep -Eq '^ID="?ubuntu"?$' /etc/os-release 2>/dev/null; then os=Ubuntu; fi
printf 'ENSEMBLE_OS_V1 %s %s\n' "$os" "$(uname -m)"`
	guestWindows = `if ([Environment]::OSVersion.Platform -eq 'Win32NT') { "ENSEMBLE_OS_V1 Windows " + [Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant() }`
)

type cloudProfile struct {
	title, summary, help string
	shell                bool
}

// These are provider surfaces. A conversation, file or local browser computer
// never grants a machine lease or establishes the state of a provider desktop.
func cloudProfileFor(l lang, p string) (cloudProfile, bool) {
	switch p {
	case cursorcloud.Name:
		return cloudProfile{"Cursor Cloud Agents", l.t("查找任务，核对系统、运行和制品", "Inspect tasks, runs and artifacts by agent ID"),
			l.t("GitHub @cursor、Slack @Build 与网页任务按同一账号下的 agent ID 合并。请在原帖核对触发人、权限和计费账号，在 Cursor 查看可用桌面。IDLE 时云机可能已休眠。", "GitHub @cursor, Slack @Build and web tasks share one agent ID per account. Check the original thread for initiator, permissions and payer. Check Cursor for desktop availability. An IDLE machine may be asleep."), true}, true
	case browser.SiteDots.Provider:
		return cloudProfile{"ChatGPT Dots", l.t("打开 Dot，核对云电脑与浏览器权限", "Open a dot and check cloud computer and browser permissions"),
			l.t("在 Dot 中选择云电脑。浏览器、桌面操作、网络访问由工作区分别控制。核对执行位置，避免选成本机。", "Select the cloud computer in the dot. Your workspace controls browser, desktop and network access separately. Check the execution target before use."), true}, true
	case browser.SiteChatGPTWork.Provider:
		return cloudProfile{"ChatGPT Work", l.t("打开任务，确认是否在 Work Cloud 执行", "Open a task and check whether it runs in Work Cloud"),
			l.t("在原任务确认使用 Work Cloud。工作区可分别禁用云浏览器、桌面和网络。仅凭 Work 会话无法判定执行位置。", "Confirm Work Cloud in the original task. Workspace controls for cloud browser, desktop and network are separate. A Work conversation alone does not establish the execution location."), true}, true
	case browser.SiteChatGPTCodex.Provider:
		return cloudProfile{"ChatGPT Codex", l.t("打开编码任务，查看桌面入口", "Check the desktop option in a coding task"),
			l.t("在 Codex 原任务核对账号与执行位置。若「环境」下有「桌面」，打开后可在原页查看并按需获取控制权。", "Check your account and execution location in Codex. If Desktop appears under Environment, view it and request control there."), true}, true
	case browser.SiteChatGPTChat.Provider:
		return cloudProfile{title: "ChatGPT", summary: l.t("查看对话中的浏览器操作", "Review browser activity in the conversation"),
			help: l.t("仅当原对话提供浏览器操作时，在 ChatGPT 中查看截图或接管。这里不导入登录态，也不能通过浏览器操作系统桌面。", "If the original chat offers browser actions, review screenshots or take over there. No sign-in is imported and no OS desktop is granted.")}, true
	case providerMuse:
		return cloudProfile{"Muse", l.t("核对会话与原机器", "Check the session and original computer"), l.t("请在 Muse 原会话核对云电脑。这里无法确认实时状态或直接打开供应商桌面。", "Check the cloud computer in the original Muse session. Live state and direct desktop access are unavailable here."), false}, true
	case grokBot:
		return cloudProfile{"Grok Bot", l.t("在原应用查看电脑预览", "Check the computer preview in Grok Bot"),
			l.t("在原应用对话右侧打开电脑预览。同账号的 Bot 共用文件和登录态。关闭预览后云任务可继续，常开窗口不保证永久在线或免费。", "Open the computer preview on the right in Grok Bot. Bots share files and logins within the account. Cloud work can continue after closing the preview. Leaving it open guarantees neither uptime nor free use."), true}, true
	}
	return cloudProfile{}, false
}

var cloudID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,159}$`)

// Build links locally, never from a saved session ref or a provider response.
func cloudURL(p, id string) string {
	if !cloudID.MatchString(id) {
		return ""
	}
	switch p {
	case cursorcloud.Name:
		return cursorcloud.AgentURL(id)
	case browser.SiteDots.Provider:
		return "https://chatgpt.com/dots/" + id
	case browser.SiteChatGPTWork.Provider, browser.SiteChatGPTChat.Provider:
		return "https://chatgpt.com/c/" + id
	case browser.SiteChatGPTCodex.Provider:
		return "https://chatgpt.com/local/" + id
	}
	return ""
}

// A ChatGPT desktop can be opened in the provider UI. An SSH target
// always belongs to the owner and is never derived from a thread.
func chatGPTDesktop(p string) bool {
	return p == browser.SiteChatGPTCodex.Provider || p == browser.SiteChatGPTWork.Provider || p == browser.SiteDots.Provider
}

func validCloudSource(v string) bool {
	switch v {
	case "", "unknown", "GitHub @cursor", "Slack @Build", "Cursor Web", "API":
		return true
	}
	return false
}

// This form looks up a synced task locally. Source is an owner annotation
// for this page only. It cannot select credentials or authorize a dispatch.
func cloudLookup(l lang) wire.Section {
	return wire.Section{Title: l.t("查找已有任务", "Find an existing task"), Footer: l.t("只在本账号查找，不发送消息。入口标注仅在当前页面保留。", "Searches this account locally without sending a message. Source labels last only for this page."),
		Items: []wire.Component{
			{Type: "field", Kind: wire.FieldKindText, Label: "Agent ID", Name: "cloud_agent_id", Placeholder: "bc-…"},
			{Type: "field", Kind: wire.FieldKindChoice, Label: l.t("触发入口", "Source"), Name: "cloud_source", Value: "unknown", Choices: []wire.Choice{{Value: "unknown", Title: l.t("未核实", "Unverified")}, {Value: "GitHub @cursor"}, {Value: "Slack @Build"}, {Value: "Cursor Web"}, {Value: "API"}}},
			{Type: "button", Title: l.t("在已同步的任务中查找", "Find in synced tasks"), Action: &wire.Action{ID: actCloudFind, Submit: true}},
		}}
}

func cloudPush(ui, account, key, title string) *wire.Action {
	return &wire.Action{ID: "open", Push: &wire.Push{UI: ui, Title: title, State: ext.EncodeState(pageState{Page: pageCloud, Account: account, CloudSession: key})}}
}
func cloudTime(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05 UTC")
}
func cloudProblem(l lang, err error) string {
	var e *provider.Error
	if errors.As(err, &e) {
		switch e.Code {
		case provider.CodeAuthFailed:
			if e.HTTPStatus == 403 {
				return l.t("没有读取权限，请在原任务核对账号与团队权限。", "Access denied. Check the account and team permissions in the original task.")
			}
			return l.t("授权已失效，请回到账号页重新授权。", "Authorization expired. Reconnect on the account page.")
		case provider.CodeNotFound:
			return l.t("找不到任务或运行，请在 Cursor 核实访问权限。", "Task or run unavailable. Check access in Cursor.")
		}
	}
	return l.t("读取失败，请确认账号可用并核实任务权限。", "Read failed. Check the account and task permissions.")
}

// machineActions says whether a task's computer may be paired or bound now: Grok Bot's only while the account's sandbox
// runs. sandbox is that sandbox's state in words, "" for the other providers. The page and the actions sent from it both
// ask here, since the sandbox may stop while the page is open.
func machineActions(ctx context.Context, l lang, space *core.Space, acct protocol.Account) (allowed bool, sandbox string, err error) {
	switch acct.Provider {
	case providerMuse, cursorcloud.Name:
		return true, "", nil
	case grokBot:
		box, supported, err := space.AccountBoxState(ctx, acct.AccountID)
		if err != nil {
			return false, "", err
		}
		if !supported {
			return false, l.t("未知", "Unknown"), nil
		}
		sandbox, _ = boxStateLabel(l, box.State)
		return box.State == "running", sandbox, nil
	}
	return false, "", nil
}

func sandboxUnverified(l lang) string {
	return l.t("无法核实沙箱访问权限，请检查账号后重试。", "Cannot verify sandbox access. Check the account and retry.")
}

func (a *accounts) cloudView(ctx context.Context, r *ext.UIRequest, l lang, st *pageState, report *provider.CloudReport) *wire.View {
	v := &wire.View{Title: l.t("云电脑", "Cloud computer")}
	unavailable := func() *wire.View {
		return &wire.View{Title: v.Title, Sections: []wire.Section{{Items: []wire.Component{{Type: "text", Text: l.t("账号或任务不可用，请返回账号页检查。", "Account or task unavailable. Check the account page.")}}}}}
	}
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return unavailable()
	}
	acct, err := space.Account(ctx, st.Account)
	profile, ok := cloudProfileFor(l, acct.Provider)
	if err != nil || !ok {
		return unavailable()
	}
	v.Title = profile.title
	intro := wire.Section{Items: []wire.Component{{Type: "text", Text: profile.help}}, Footer: l.t("账号上次同步", "Last account sync") + " · " + cloudTime(acct.LastSyncedAt)}
	v.Sections = []wire.Section{intro}
	if st.CloudSession == "" {
		v.Sections = append(v.Sections, unbindAllSection(ctx, l, space, acct.AccountID)...)
	}
	if acct.Status != protocol.AccountActive {
		v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "text", Text: l.t("账号已暂停或授权不可用。请先回账号页恢复或重新登录。", "Account paused or unavailable. Resume or sign in on the account page.")}}})
		return v
	}
	if st.CloudSession == "" {
		if acct.Provider == cursorcloud.Name {
			v.Sections = append(v.Sections, cloudLookup(l))
		}
		rows, err := space.Store().AccountSessions(ctx, st.Account)
		if err != nil {
			return unavailable()
		}
		sec := wire.Section{Title: l.t("已同步的会话", "Synced sessions")}
		skipped := 0
		for _, s := range rows {
			if s.IsHidden || s.AccountID != st.Account || s.Provider != acct.Provider || (!taskProvider(s.Provider) && cloudURL(s.Provider, s.ExternalID) == "") {
				continue
			}
			if skipped < st.CloudOffset {
				skipped++
				continue
			}
			if len(sec.Items) == cloudPageSize {
				next := *st
				next.CloudOffset = skipped + cloudPageSize
				next.Note, next.NoteTone = "", ""
				sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("下一页", "Next page"), Action: &wire.Action{ID: "open", Push: &wire.Push{UI: ui(r), Title: v.Title, State: ext.EncodeState(next)}}})
				break
			}
			title := clipRunes(cmp.Or(s.Title, s.ExternalID), 90)
			detail := cloudTime(s.RankTimeMs)
			if s.Provider == cursorcloud.Name {
				detail = s.ExternalID + " · " + detail
			}
			sec.Items = append(sec.Items, wire.Component{Type: "row", Title: title, Detail: detail, Action: cloudPush(ui(r), st.Account, s.SessionKey, title)})
		}
		if len(sec.Items) == 0 {
			sec.Items = []wire.Component{{Type: "text", Text: l.t("暂无可打开的会话。请检查账号同步情况。", "No sessions to open. Check account sync.")}}
		}
		v.Sections = append(v.Sections, sec)
		return v
	}
	s, ok, err := space.Store().Session(ctx, st.CloudSession)
	if err != nil || !ok || s.IsHidden || s.AccountID != acct.AccountID || s.Provider != acct.Provider {
		return unavailable()
	}
	sec := wire.Section{Title: clipRunes(cmp.Or(s.Title, profile.title), 100), Footer: l.t("任务活动、浏览器截图、提供方桌面和 Persona 在线状态需分别核实。", "Verify task activity, browser screenshots, provider desktop and Persona connectivity separately.")}
	if link := cloudURL(s.Provider, s.ExternalID); link != "" {
		title := l.t("打开原任务", "Open original task")
		if s.Provider == browser.SiteChatGPTCodex.Provider {
			title = l.t("去 Codex 查看桌面入口", "Check desktop access in Codex")
		}
		sec.Items = append(sec.Items, wire.Component{Type: "link", Title: title, URL: link})
	} else if !taskProvider(s.Provider) {
		return unavailable()
	}
	if s.Provider == cursorcloud.Name {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: "Agent ID", Value: s.ExternalID})
		if validCloudSource(st.CloudSource) && st.CloudSource != "" && st.CloudSource != "unknown" {
			sec.Items = append(sec.Items, wire.Component{Type: "row", Title: l.t("手动标注的入口", "Manually selected source"), Value: st.CloudSource})
		}
		if st.CloudSource == "Slack @Build" {
			sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("Slack 默认使用团队服务账号运行。每条消息的审批、连接与账单仍跟随发送者，请在原帖核对。", "Slack defaults to a team service account. Approvals, connections and billing follow the sender of each message. Check the original thread.")})
		} else {
			sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("查询账号只代表读取权限，发起人和付费方请在原任务核实。", "Read access does not identify who initiated or paid for the task. Verify in the original task.")})
		}
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("只读查询运行和制品", "Check run and artifacts (read only)"), Action: &wire.Action{ID: actCloudInspect}})
	} else {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: l.t("会话活动时间", "Session activity"), Value: cloudTime(s.RankTimeMs)}, wire.Component{Type: "text", Text: l.t("此入口没有截图或桌面实时状态，请在原应用核实。", "No screenshot or live desktop state here. Verify in the original app.")})
	}
	v.Sections = append(v.Sections, sec)
	if report != nil && s.Provider == cursorcloud.Name && report.AgentID == s.ExternalID {
		v.Sections = append(v.Sections, cloudReportSection(l, *report))
	}
	if taskProvider(s.Provider) || s.Provider == cursorcloud.Name {
		if taskMachineID(acct, s) == "" {
			return unavailable()
		}
		if st.WatchMachine {
			v.RefreshAfter = 30
			v.Sections = []wire.Section{{Title: sec.Title, Items: []wire.Component{{Type: "text", Text: l.t("仅检查 Persona 连接。返回后停止刷新。", "Checking Persona only. Go back to stop refreshing.")}}}, a.taskMachine(ctx, l, acct, s, false, st), machineWatch(l, ui(r), *st)}
			return v
		}
		allowActions, sandbox, err := machineActions(ctx, l, space, acct)
		if err != nil {
			v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "text", Text: sandboxUnverified(l)}}})
			return v
		}
		if s.Provider == grokBot {
			v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "row", Title: l.t("账号沙箱 · 只读", "Account sandbox · read only"), Value: sandbox, Subtitle: l.t("此状态不能证明任务运行位置。查询不会唤醒机器。", "This does not establish task location. Checking does not wake the machine.")}}})
		}
		if s.Provider == cursorcloud.Name {
			v.Sections = append(v.Sections, wire.Section{Items: []wire.Component{{Type: "text", Text: l.t("同一 Agent 恢复后可能更换云机。请核对原机，已添加的电脑直接在「机器」页使用。", "The same agent may resume on a different computer. Verify the original guest. Use Machines for an existing registration.")}}})
		}
		v.Sections = append(v.Sections, a.taskMachine(ctx, l, acct, s, allowActions, nil))
		if allowActions {
			v.Sections = append(v.Sections, a.bindMachineSection(ctx, l, acct, s, st.BindMachine)...)
		}
		v.Sections = append(v.Sections, machineWatch(l, ui(r), *st))
		if taskProvider(s.Provider) {
			v.Sections = append(v.Sections, a.terminalEntrySection(ctx, l, ui(r), acct))
		}
	}
	if s.Provider == grokBot {
		v.Sections = append(v.Sections, wire.Section{Title: l.t("查看 Grok Bot 桌面", "View the Grok Bot desktop"), Items: []wire.Component{
			{Type: "text", Text: l.t("在已登录的 Grok Bot 中选择上面的会话，点击右侧电脑预览。各 Bot 屏幕不同，账号内共用一台电脑。网页直连桌面尚未验证。", "Select this conversation in Grok Bot and click the computer preview on the right. Screens differ but the account shares one computer. Direct web desktop access is unverified.")},
			{Type: "link", Title: l.t("打开官方桌面说明", "Official computer guide"), URL: "https://docs.grok.com/grok-bot/computer-and-apps"},
		}})
	}
	if chatGPTDesktop(s.Provider) {
		v.Sections = append(v.Sections, a.terminalEntrySection(ctx, l, ui(r), acct))
	}
	if profile.shell {
		v.Sections = append(v.Sections, guestSection(ctx, r, l, space, s))
		if s.Provider == cursorcloud.Name {
			v.Sections = append(v.Sections, wire.Section{
				Title: l.t("接入 Persona", "Connect to Persona"),
				Items: []wire.Component{
					{Type: "row", Title: l.t("机器在线状态", "Machine presence"), Value: l.t("请在目标 Hub 核对", "Check on the target hub")},
					{Type: "text", Text: l.t("在目标 Hub 打开「机器 → 添加电脑」。Ubuntu 选 Linux，Windows 选 Windows，macOS 选 Mac。核对域名和设备，由本人在 Persona Link 配对并确认。", "Open Machines → Add computer on your intended hub. Choose Linux for Ubuntu, Windows for Windows or Mac for macOS. Check the domain and device before pairing personally in Persona Link.")},
					{Type: "text", Text: l.t("在「机器」确认在线后，再从 Persona 打开桌面。休眠唤醒后核对同一设备，避免重复配对。", "Once online in Machines, open the desktop from Persona. After wake, verify the same machine before considering a new pairing.")},
				}, Footer: l.t("配对时暂停录屏，勿把链接或密钥发给助手。", "Pause recording for pairing. Keep links and keys out of chat.")})
		}
	}
	return v
}

func proofLabel(l lang, outcome string) string {
	switch outcome {
	case provider.ProofReported:
		return l.t("Agent 自报通过，有本轮截图或录屏（内容未核对）", "Agent reported a pass, with media from this run (content not checked)")
	case provider.ProofRunning:
		return l.t("进行中，尚无结论", "In progress, no result yet")
	case provider.ProofFailed:
		return l.t("未通过，Agent 自报验证失败", "Failed, reported by the agent")
	case provider.ProofBlocked:
		return l.t("未验证，Agent 自报无法验证", "Unverified, the agent was blocked")
	case provider.ProofMissing:
		return l.t("未验证，缺少本轮截图或录屏", "Unverified, no screenshot or video from this run")
	case provider.ProofStale:
		return l.t("未验证，只有旧制品", "Unverified, only older artifacts")
	case provider.ProofNoReport:
		return l.t("未验证，缺少结果说明", "Unverified, no closing result")
	case provider.ProofOtherRun:
		return l.t("未验证，最新运行不是派活的那一轮", "Unverified, the latest run is not the launched one")
	case provider.ProofUnfinished:
		return l.t("未验证，运行没有正常完成", "Unverified, the run did not finish")
	case provider.ProofUntracked:
		return l.t("未验证，还不能确认首轮运行，请稍后再查", "Unverified, the launched run is not confirmed yet. Check again later")
	}
	return l.t("未验证，无法读取证据", "Unverified, evidence unavailable")
}

func cloudReportSection(l lang, c provider.CloudReport) wire.Section {
	sec := wire.Section{Title: l.t("Cursor 查询结果", "Cursor snapshot"), Footer: l.t("制品跨运行保留。按文件扩展名统计非空文件，时间接近也无法证明制品来自本次运行。", "Artifacts persist across runs. Counts use extensions of nonempty files. Timing alone cannot establish attribution.")}
	add := func(title, value string) {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: title, Value: value})
	}
	add("Agent", c.AgentStatus)
	add(l.t("最新运行", "Latest run"), cmp.Or(c.RunID, "—"))
	if c.RunID != "" {
		add(l.t("执行状态", "Run status"), c.RunStatus)
		add(l.t("开始", "Started"), cloudTime(c.RunStartMs))
		add(l.t("更新", "Updated"), cloudTime(c.RunUpdateMs))
	}
	if c.Proof != "" {
		pr := l.t("未发现", "None found")
		if c.PullRequest {
			pr = l.t("已有，是否草稿请在 GitHub 核对", "Present. Check its draft state on GitHub")
		}
		add(l.t("端到端验证", "End-to-end verification"), proofLabel(l, c.Proof))
		add("PR", pr)
		sec.Footer = l.t("Ensemble 只检查运行、文件名编号和写入时间，没有看过画面。通过与否是 Agent 自己说的，画面内容和 PR 请本人查看。", "Ensemble checks only the run, the tag in file names and write times, never the picture. The result is the agent's own claim. Review the media and PR yourself.")
	}
	if m := c.Artifacts; m != nil {
		add(l.t("图片 / 视频", "Images / videos"), fmt.Sprintf("%d / %d", m.Images, m.Videos))
		if m.Images+m.Videos > 0 {
			add(l.t("最近媒体更新", "Latest media update"), cloudTime(m.LatestMediaMs))
			if c.RunStartMs > 0 {
				add(l.t("早于本次运行的媒体", "Media predating run"), fmt.Sprint(m.OlderMedia))
			}
		}
	} else {
		add(l.t("制品", "Artifacts"), l.t("列表不可用", "List unavailable"))
	}
	return sec
}

// Only accept a whole, small, allow-listed diagnostic in the last cached
// assistant message. It is a report, not attestation. Never run or echo it.
var guestLine = regexp.MustCompile(`^ENSEMBLE_OS_V1 ((?:Linux|Ubuntu|Darwin) (?:x86_64|arm64|aarch64)|Windows (?:x64|arm64))$`)

func guestSection(ctx context.Context, r *ext.UIRequest, l lang, space *core.Space, s store.Session) wire.Section {
	sec := wire.Section{Title: l.t("客机系统自报", "Guest self-report"), Footer: l.t("仅检查本地缓存的末条回复。输出可被模拟，不证明当前在线。请勿发送密钥或配对链接。", "Checks only the last cached reply. Output may be simulated and cannot prove uptime. Never send keys or pairing links.")}
	value := l.t("没有匹配的报告", "No matching report")
	rows, _, err := space.Store().Messages(ctx, s.SessionKey, 1, nil)
	if err != nil {
		value = l.t("缓存不可用", "Cache unavailable")
	} else if len(rows) == 1 && rows[0].Role == protocol.RoleAssistant && len(rows[0].Blocks) == 1 {
		b := rows[0].Blocks[0]
		if b.Type == "text" && !b.Truncated && len(b.Text) <= 80 {
			if m := guestLine.FindStringSubmatch(strings.TrimSpace(b.Text)); m != nil {
				value = m[1] + " · " + cloudTime(rows[0].CreateTimeMs)
			}
		}
	}
	sec.Items = []wire.Component{{Type: "text", Text: value}, {Type: "text", Text: l.t("确认云端执行位置后，可在允许的终端手动运行。若由任务执行，只返回输出原文，可能计费。", "Confirm the cloud target, then run manually in a permitted terminal. If using a task, request only the single output line. Charges may apply.")}}
	command := func(language, text string) wire.Component {
		cmd := wire.Component{Type: "code", Language: language, Text: text}
		if r.UIVersion > 0 && r.UIVersion < 4 {
			cmd = wire.Component{Type: "text", Text: text}
		}
		return cmd
	}
	sec.Items = append(sec.Items, wire.Component{Type: "text", Text: "macOS / Ubuntu · sh"}, command("sh", guestCheck), wire.Component{Type: "text", Text: "Windows · PowerShell"}, command("powershell", guestWindows))
	return sec
}
