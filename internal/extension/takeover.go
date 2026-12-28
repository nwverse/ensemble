package extension

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/echo"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	providerMuse         = "muse"
	methodMachinesStatus = "machines.status"
)

type machineStatusParams = wire.MachinesStatusParams
type machineStatusResult = wire.MachinesStatusResult

// Account-only lookup is confined to the demo. Real cloud sessions never
// inherit an account's old machine or a browser host as their task computer.
func takeoverSupported(p string) bool                { return p == echo.Name }
func takeoverMachineID(acct protocol.Account) string { return "pac-echo-" + acct.AccountID }

func taskProvider(p string) bool { return p == grokBot || p == providerMuse }

// A routing hint for the owner's Machines page, never an access credential.
// Grok documents a single computer per account, with separate screens per bot.
// https://docs.grok.com/grok-bot/computer-and-apps
// Keep the local account boundary even if external identifiers coincide.
func taskMachineID(acct protocol.Account, s store.Session) string {
	if (!taskProvider(acct.Provider) && acct.Provider != cursorcloud.Name) || acct.Status != protocol.AccountActive ||
		!core.ValidAccountID(acct.AccountID) || s.IsHidden || s.Provider != acct.Provider ||
		s.AccountID != acct.AccountID || s.ExternalID == "" ||
		s.SessionKey != core.SessionKey(acct.Provider, acct.AccountID, s.ExternalID) {
		return ""
	}
	scope := s.SessionKey
	label := "muse"
	if acct.Provider == cursorcloud.Name {
		// A Cursor agent can outlive a guest. Match only the local task, never
		// infer a guest identity from a run, a repository, or a display name.
		if acct.ExternalAccountID == "" || cursorcloud.AgentURL(s.ExternalID) == "" || s.Kind != protocol.KindTask {
			return ""
		}
		label = "cursor"
	}
	if acct.Provider == grokBot {
		if acct.ExternalAccountID == "" {
			return ""
		}
		scope = acct.AccountID
		label = "grok"
	}
	sum := sha256.Sum256([]byte(acct.Provider + "\x00" + acct.ExternalAccountID + "\x00" + scope))
	return fmt.Sprintf("link-%s-%x", label, sum[:12])
}

// taskMachine draws what the hub knows of a task's computer. watch is the watch page's state, nil elsewhere.
func (a *accounts) taskMachine(ctx context.Context, l lang, acct protocol.Account, s store.Session, allowActions bool, watch *pageState) wire.Section {
	sec := wire.Section{Title: l.t("通过 Persona Link 加入机器列表", "Join Machines with Persona Link"),
		Footer: l.t("编号只用于匹配。请在供应商原任务中核对机器和访问许可。已有配对请复用，切勿在聊天中粘贴配对信息。", "The ID matches records only. Verify the machine and permission in the original task. Reuse existing pairings. Keep pairing details out of chat.")}
	scope := taskMachineID(acct, s)
	if scope == "" {
		sec.Items = []wire.Component{{Type: "text", Text: l.t("任务身份失效，请重新同步。", "Task identity unavailable. Sync again.")}}
		return sec
	}
	mid, bound, err := a.effectiveMachine(ctx, acct, scope)
	if err != nil { // never fall back to the derived ID: the owner may have chosen another computer
		sec.Items = []wire.Component{{Type: "text", Text: l.t("读不到已绑定的机器，请刷新重试。", "The bound computer could not be read. Refresh and try again.")}}
		return sec
	}
	title := l.t("任务对应的机器编号", "Machine ID for this session")
	if bound {
		title = l.t("已绑定的机器", "Bound computer")
	}
	sec.Items = []wire.Component{{Type: "row", Title: title, Value: mid}}
	st, ok := a.machineState(ctx, mid)
	if watch != nil {
		watch.watchFor(mid, bound, time.Now())
	}
	if watch != nil && ok { // a failed read says nothing about the computer
		watch.observeLink(st, time.Now())
	}
	var value, hint string
	switch {
	case !ok:
		value = l.t("无法核实或权限已撤销", "Unavailable or access revoked")
		hint = l.t("请检查 Persona 的机器读取权限，再刷新。", "Check machine read access in Persona and refresh.")
	case bound && (!st.Exists || st.Pending):
		value = l.t("绑定的机器登记已变化", "The bound computer’s registration changed")
		hint = l.t("登记已移除或重新等待确认。请停下，在「机器」页和原任务核对原机，再决定是否解除绑定。", "It was removed or awaits confirmation again. Stop and verify the original computer in Machines and the original task before you unbind it.")
	case !allowActions && !st.Exists:
		value = l.t("未配对或已失效", "Unpaired or expired")
		hint = l.t("请返回原任务检查授权和机器状态。", "Return to the task to verify access and machine state.")
	case !st.Exists:
		value = l.t("未配对或已失效", "Unpaired or expired")
		hint = l.t("仅限你拥有且允许安装 Link 的原机。先检查已有机器。若尚未添加，在同一助手的「机器 → 添加电脑」选择原机系统，将此编号粘贴为名称。", "Only on your own computer with permission to install Link. Check existing machines first. In this assistant’s Machines → Add computer, select the original OS and paste the ID as its name.")
	case st.Pending && !st.Online:
		value = l.t("待配对", "Awaiting pairing")
		hint = l.t("在原机器完成 Persona Link 配对。如已过期，请在「机器」页更新原配对。", "Finish in Persona Link on the original computer. Renew an expired pairing in Machines.")
	case st.Pending:
		value = l.t("待主人确认", "Awaiting owner confirmation")
		hint = l.t("核对原机器与编号后，在「机器」页确认。这一步不能代办。", "Verify the original computer and ID, then confirm in Machines yourself.")
	case !st.Online || st.Error != "":
		value = l.t("连接中断 · 待重连", "Disconnected · reconnect")
		hint = l.t("通过供应商恢复原机器，在原机重连 Persona Link 后刷新。不要重复添加。", "Resume the original machine through the provider, reconnect Persona Link and refresh. Do not add it again.")
	case !st.NodeOnline:
		value = l.t("已接入 · 终端未就绪", "Connected · terminal unavailable")
		hint = l.t("在「机器」页检查节点状态。", "Check the node in Machines.")
	case !allowActions:
		value = l.t("已接入 · 请核实原机", "Connected · verify the original machine")
		hint = l.t("仅显示 Link 连接。请返回原任务核对供应商状态。", "Only the Link connection is shown. Check the provider in the original task.")
	default:
		value = l.t("已接入 · 在线", "Connected · online")
		hint = l.t("请核对机器名称。打开原生终端需 Persona 确认，命令以该机用户权限运行。", "Check the machine name. The native terminal requires Persona confirmation and runs as the machine user.")
	}
	if watch != nil && watch.stopped() {
		hint = "" // the advice to pair, confirm or reconnect would contradict the row below, which says to stop
	}
	sec.Items = append(sec.Items, wire.Component{Type: "row", Title: "Persona", Value: value, Subtitle: hint})
	if watch != nil {
		sec.Items = append(sec.Items, linkHistory(l, *watch, ok && st.Online)...)
	}
	if allowActions && ok && !st.Exists && !bound {
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("复制机器编号", "Copy machine ID"), Action: &wire.Action{ID: "copy_machine_id", Copy: &wire.CopyAction{Text: mid}}}, wire.Component{Type: "text", Text: l.t("仅在原机的 Persona Link 中私下配对。连上后由主人核对并确认「这是我的电脑」。没有许可时请使用原应用。", "Pair privately in Persona Link on the original computer. The owner must check and confirm it in Machines. Without permission, use the original app.")})
	}
	if ok && !st.LastSeen.IsZero() && st.Exists {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: l.t("上次在线", "Last seen"), Value: cloudTime(st.LastSeen.UnixMilli())})
	}
	if ok && st.Exists && st.Name != "" {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: l.t("机器名", "Machine name"), Value: clipRunes(st.Name, 80)})
	}
	if allowActions && ok && st.Exists && st.Online && st.NodeOnline && !st.Pending && st.Error == "" && a.hubCaps().TerminalSessions {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Key: "task-terminal", Title: l.t("在 Persona 打开终端", "Open terminal in Persona"), Action: &wire.Action{ID: "native-terminal", Open: nativeTerminalLink(mid)}})
	}
	if allowActions && watch == nil && ok && museAsleep(acct, st) {
		sec.Items = append(sec.Items, museWakeButton(l))
	}
	if watch == nil {
		sec.Items = append(sec.Items, bindingItems(l, bound)...)
	}
	sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("刷新连接状态", "Refresh connection"), Action: &wire.Action{ID: actTaskRefresh}})
	return sec
}

// The watch page reads only the hub. It neither drives the provider UI nor
// wakes a guest. Closing it ends polling. Link owns service reconnection.
func machineWatch(l lang, ui string, st pageState) wire.Section {
	st.WatchMachine = !st.WatchMachine
	st.BindMachine, st.Note, st.NoteTone = "", "", "" // a result shown here is not news on the page it opens
	title := l.t("查看连接 · 每 30 秒刷新", "Watch connection · every 30 seconds")
	if !st.WatchMachine {
		title = l.t("停止查看并返回任务", "Stop watching and return")
	}
	action := &wire.Action{ID: "open", Push: &wire.Push{UI: ui, State: ext.EncodeState(st), Title: title}}
	if !st.WatchMachine {
		action = &wire.Action{ID: "back", Pop: true}
	}
	return wire.Section{Title: l.t("连接保活与恢复", "Connection and recovery"), Items: []wire.Component{
		{Type: "text", Text: l.t("在获准的原机上用 Persona Link 的系统服务保持连接。休眠后先在供应商处恢复原机，再检查 Link。查看状态不会阻止休眠。", "Use the Persona Link service on the authorized computer. After sleep, resume it with the provider and check Link. Watching does not prevent sleep.")},
		{Type: "link", Title: l.t("查看 Persona Link 服务说明", "Persona Link service guide"), URL: "https://github.com/nwverse/persona/blob/main/docs/operations/link.md"},
		{Type: "button", Title: title, Action: action},
	}}
}
