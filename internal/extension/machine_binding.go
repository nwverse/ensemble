package extension

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Reusing a computer that is already in the hub, under whatever ID it has. The owner names it, sees what the hub says
// about it and confirms. This only reads machines.status and saves the choice: nothing is paired or issued, and the hub
// still decides on every use whether the computer may be opened.

const (
	actMachineFind       = "machine_find"
	actMachineBind       = "machine_bind"
	actMachineBindCancel = "machine_bind_cancel"
	actMachineUnbind     = "machine_unbind"
	actMachineUnbindAll  = "machine_unbind_all"
	fieldHubMachine      = "hub_machine_id"
)

// effectiveMachine is the computer the owner bound to a task's scope, else the ID derived for it.
func (a *accounts) effectiveMachine(ctx context.Context, acct protocol.Account, scope string) (mid string, bound bool, err error) {
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return "", false, err
	}
	mid, err = space.TaskMachine(ctx, acct.AccountID, scope)
	if err != nil {
		return "", false, err
	}
	if mid == "" {
		return scope, false, nil
	}
	return mid, true, nil
}

func bindingItems(l lang, bound bool) []wire.Component {
	if !bound {
		return nil
	}
	return []wire.Component{{Type: "button", Title: l.t("解除绑定", "Unbind"), Action: &wire.Action{ID: actMachineUnbind,
		Confirm: l.t("只清除 Ensemble 里的对应关系，不会撤销机器。要撤销请到「机器」页。", "This only clears the choice in Ensemble. The computer stays registered. Revoke it in Machines.")}}}
}

// unbindAllSection is on the account's list of tasks, for a paused account too: the task of a binding may be hidden or
// unusable by now, and the binding would still keep its computer from other accounts.
func unbindAllSection(ctx context.Context, l lang, space *core.Space, accountID string) []wire.Section {
	n, err := space.TaskMachineCount(ctx, accountID)
	if err != nil || n == 0 {
		return nil
	}
	return []wire.Section{{Title: l.t("已绑定的机器", "Bound computers"), Items: []wire.Component{
		{Type: "row", Title: l.t("本账号的绑定", "Bindings of this account"), Value: strconv.Itoa(n)},
		{Type: "button", Title: l.t("解除本账号的全部绑定", "Clear all bindings of this account"), Action: &wire.Action{ID: actMachineUnbindAll,
			Confirm: l.t("包括已隐藏任务的绑定。只清除 Ensemble 里的对应关系，不会撤销机器。", "This includes bindings of hidden tasks. It only clears the choices in Ensemble. The computers stay registered.")}},
	}}}
}

// Every ID taskMachineID makes looks like this.
var derivedMachineID = regexp.MustCompile(`^link-(grok|muse|cursor)-[0-9a-f]{24}$`)

// othersTask says whether id is made for a task that is not known to be this account's: a computer registered under it
// may already serve another account, though no binding says so. Tasks of one account may share a computer. Pairing an
// account again changes the IDs made for its tasks, so those of its removed predecessors are its own too, as far as
// their kept data shows it. An ID that nothing accounts for is refused: whose it was cannot be told.
func othersTask(ctx context.Context, space *core.Space, acct protocol.Account, id string) bool {
	if !derivedMachineID.MatchString(id) {
		return false
	}
	rows, err := space.Store().AccountSessions(ctx, acct.AccountID)
	if err != nil {
		return true
	}
	if slices.ContainsFunc(rows, func(s store.Session) bool { return taskMachineID(acct, s) == id }) {
		return false
	}
	removed, err := space.Store().RemovedAccounts(ctx)
	if err != nil {
		return true
	}
	for _, r := range removed {
		if r.Provider != acct.Provider || r.ExternalAccountID == "" || r.ExternalAccountID != acct.ExternalAccountID {
			continue
		}
		before, err := space.Store().AccountSessions(ctx, r.AccountID)
		if err != nil {
			return true
		}
		if acct.Provider == providerMuse && !shareThread(rows, before) {
			continue
		}
		was := protocol.Account{AccountID: r.AccountID, Provider: r.Provider, ExternalAccountID: r.ExternalAccountID, Status: protocol.AccountActive}
		if slices.ContainsFunc(before, func(s store.Session) bool {
			s.IsHidden = false
			return taskMachineID(was, s) == id
		}) {
			return false
		}
	}
	return true
}

// shareThread says whether two pairings of Muse list the same side chat. Muse's external account ID names the computer
// of the browser, not who is signed in there, and every account has a "main" chat: only a side chat's ID tells that
// both are one Muse account.
func shareThread(a, b []store.Session) bool {
	return slices.ContainsFunc(a, func(x store.Session) bool {
		return x.ExternalID != "main" && slices.ContainsFunc(b, func(y store.Session) bool { return y.ExternalID == x.ExternalID })
	})
}

// bindMachineSection offers to use an existing computer while the task has none; candidate is one already looked up.
func (a *accounts) bindMachineSection(ctx context.Context, l lang, acct protocol.Account, s store.Session, candidate string) []wire.Section {
	scope := taskMachineID(acct, s)
	if _, bound, err := a.effectiveMachine(ctx, acct, scope); scope == "" || err != nil || bound {
		return nil
	}
	if st, ok := a.machineState(ctx, scope); !ok || st.Exists {
		return nil // unknown, or the task's own registration is there: reuse that one
	}
	sec := wire.Section{Title: l.t("使用已有机器", "Use an existing computer"),
		Footer: l.t("只填机器编号，不要粘贴配对链接或密钥。Hub 不提供设备身份，请自行确认它就是这个任务的原机。", "Enter only the machine ID, never a pairing link or key. The hub gives no device identity, so check yourself that this is the task’s original computer.")}
	if candidate == "" {
		sec.Items = []wire.Component{
			{Type: "field", Kind: wire.FieldKindText, Label: l.t("「机器」页中的机器编号", "Machine ID from Machines"), Name: fieldHubMachine},
			{Type: "button", Title: l.t("查找这台机器", "Find this computer"), Action: &wire.Action{ID: actMachineFind, Submit: true}},
		}
		return []wire.Section{sec}
	}
	st, note := a.bindable(ctx, l, candidate)
	if note != "" {
		sec.Items = []wire.Component{{Type: "text", Text: note}}
	} else {
		name := clipRunes(st.Name, 80)
		online := l.t("离线", "Offline")
		if st.Online {
			online = l.t("在线", "Online")
		}
		sec.Items = []wire.Component{
			{Type: "row", Title: l.t("机器名", "Machine name"), Value: name},
			{Type: "row", Title: l.t("机器编号", "Machine ID"), Value: candidate},
			{Type: "row", Title: l.t("Link 状态", "Link"), Value: online},
			{Type: "button", Title: l.t("绑定到这个任务", "Bind to this task"), Action: &wire.Action{ID: actMachineBind,
				Confirm: l.t("确认「"+name+"」就是这个任务的原机，并且你有权使用？Grok Bot 的绑定对同账号的所有 Bot 生效。", "Is “"+name+"” this task’s original computer, and are you allowed to use it? For Grok Bot the binding covers every bot of the account.")}},
		}
	}
	sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("换一台", "Choose another"), Action: &wire.Action{ID: actMachineBindCancel}})
	return []wire.Section{sec}
}

// bindable reads a computer from the hub; note says why it cannot be bound, "" when it can.
func (a *accounts) bindable(ctx context.Context, l lang, id string) (st machineStatusResult, note string) {
	st, ok := a.machineState(ctx, id)
	switch {
	case !ok:
		return st, l.t("无法核实这台机器。它可能属于别的助手，或机器读取权限已撤销。", "This computer cannot be verified. It may belong to another assistant, or machine read access was revoked.")
	case !st.Exists:
		return st, l.t("当前 Hub 没有这个编号。请从「机器」页核对。", "This hub has no such ID. Check it in Machines.")
	case st.Pending:
		return st, l.t("这台机器还在等待主人确认。请先在「机器」页核对并确认。", "This computer still awaits the owner’s confirmation. Verify and confirm it in Machines first.")
	}
	return st, ""
}

func (a *accounts) machineBindingAction(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	candidate := st.BindMachine
	st.BindMachine = ""
	say := func(note, tone string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = note, tone
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: note}, nil
	}
	refuse := func(note string) (*wire.ActionResult, error) { return say(note, wire.ToneDanger) }
	done := func(note string) (*wire.ActionResult, error) { return say(note, wire.TonePositive) }
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err == nil && r.Action == actMachineUnbindAll && st.Page == pageCloud && st.CloudSession == "" {
		if _, err := space.ClearTaskMachines(ctx, st.Account); err != nil {
			return refuse(l.t("没能解除绑定，请重试。", "Could not unbind. Try again."))
		}
		return done(l.t("已解除本账号的全部绑定", "All bindings of this account cleared"))
	}
	if err != nil || st.Page != pageCloud || st.CloudSession == "" || st.WatchMachine {
		return refuse(l.t("请重新选择任务", "Select a task again"))
	}
	acct, err := space.Account(ctx, st.Account)
	if err != nil {
		return refuse(l.t("账号不可用。", "Account unavailable."))
	}
	s, ok, err := space.Store().Session(ctx, st.CloudSession)
	scope := ""
	if err == nil && ok {
		scope = taskMachineID(acct, s) // checks the account, its status and that the session is its own
	}
	if scope == "" {
		return refuse(l.t("任务身份失效，请重新同步。", "Task identity unavailable. Sync again."))
	}
	switch r.Action {
	case actMachineBindCancel:
		return &wire.ActionResult{View: a.view(ctx, r, st)}, nil
	case actMachineUnbind:
		if err := space.SetTaskMachine(ctx, acct.AccountID, scope, ""); err != nil {
			return refuse(l.t("没能解除绑定，请重试。", "Could not unbind. Try again."))
		}
		return done(l.t("已解除绑定", "Unbound"))
	case actMachineFind:
		candidate = strings.TrimSpace(r.Values[fieldHubMachine])
	}
	if !core.ValidHubMachineID(candidate) {
		return refuse(l.t("请只填机器编号，不要填配对链接。", "Enter only the machine ID, not a pairing link."))
	}
	if othersTask(ctx, space, acct, candidate) {
		return refuse(l.t("这个编号属于另一个账号的任务，或无法确认它原来属于本账号，不能绑定。", "This ID belongs to a task of another account, or cannot be confirmed as this account’s own from before. It cannot be bound."))
	}
	// The sandbox and the hub are asked again on the bind itself: what the page showed may be old.
	if allowed, sandbox, err := machineActions(ctx, l, space, acct); err != nil {
		return refuse(sandboxUnverified(l))
	} else if !allowed {
		return refuse(l.t("账号沙箱未在运行（"+sandbox+"），现在不能绑定。请在原应用恢复后重试。", "The account sandbox is not running ("+sandbox+"), so nothing can be bound now. Resume it in the original app and try again."))
	}
	if own, ok := a.machineState(ctx, scope); !ok || own.Exists {
		return refuse(l.t("这个任务已有登记或暂时无法核实，请刷新后使用原登记。", "This task already has a registration, or it cannot be verified now. Refresh and use the existing one."))
	}
	if _, note := a.bindable(ctx, l, candidate); note != "" {
		return refuse(note)
	}
	if r.Action == actMachineFind {
		st.BindMachine = candidate
		st.Note, st.NoteTone = "", ""
		return &wire.ActionResult{View: a.view(ctx, r, st)}, nil
	}
	if err := space.SetTaskMachine(ctx, acct.AccountID, scope, candidate); errors.Is(err, core.ErrMachineBoundElsewhere) {
		return refuse(l.t("这台机器已绑定到另一个账号的任务，不能跨账号共用。", "This computer is bound to a task of another account and cannot be shared across accounts."))
	} else if err != nil {
		return refuse(l.t("没能保存绑定，请重试。", "Could not save the binding. Try again."))
	}
	return done(l.t("已绑定。打开终端仍需 Persona 确认。", "Bound. Opening a terminal still needs confirmation in Persona."))
}
