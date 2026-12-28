package extension

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
)

// Persona ends ui.action after 20s. Checking the key gets this long, which leaves room to save the account and draw.
// The first sync reads every recent task and has no such bound, so it never runs inside the action.
var cursorVerifyBudget = 12 * time.Second

// cursorSyncRefresh is how often, in seconds, a page that shows a background sync draws itself again (the apps' least).
const cursorSyncRefresh = 30

// cursorKeysURL is Cursor's own page for API keys. Signed out, it asks to sign in and comes back.
const cursorKeysURL = "https://cursor.com/dashboard/api-keys"

// cursorKeyGuide comes before the key field. The link opens outside and is not part of the form: it submits nothing
// and carries nothing that was typed.
func cursorKeyGuide(l lang) []wire.Section {
	return []wire.Section{{Title: l.t("先拿到 API Key", "Get your API key first"), Items: []wire.Component{
		{Type: "link", Title: l.t("打开 Cursor API Keys", "Open Cursor API Keys"), URL: cursorKeysURL},
		{Type: "text", Text: l.t("1. 登录要接入的那个 Cursor 账号。", "1. Sign in to the Cursor account you want to connect.")},
		{Type: "text", Text: l.t("2. 在 API Keys 页面创建或复制一个可用的密钥。", "2. Create or copy a working key on the API Keys page.")},
		{Type: "text", Text: l.t("3. 回到这里，粘贴到下面，点「添加」。", "3. Come back, paste it below and choose Add.")},
	}}}
}

// pairCursor answers as soon as the account is saved. Every other ending says whether anything was saved.
func (a *accounts) pairCursor(ctx context.Context, r *ext.UIRequest, st pageState, p protocol.AddAccountParams) (*wire.ActionResult, error) {
	l := lang(r.Locale)
	p.AsyncSync = true
	addCtx, cancel := context.WithTimeout(ctx, cursorVerifyBudget)
	var acct protocol.Account
	err := call(addCtx, a.club, protocol.MethodClubAccountsAdd, p, &acct)
	cancel()
	if err == nil {
		return a.added(ctx, r, acct), nil
	}
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Reason == protocol.ReasonAlreadyPaired && pe.AccountID != "" {
		// Pressed again after a lost answer, or added before: lead to that account. The key just typed is not kept.
		return &wire.ActionResult{View: a.view(ctx, r, pageState{Page: pageDone, Account: pe.AccountID}),
			Toast: l.t("这个账号之前已经添加好了，没有重复添加，原来的密钥不变", "This account was already added. Nothing was added twice and its saved key is unchanged")}, nil
	}
	var note string
	switch code := protocol.ReasonOf(err); {
	case code == protocol.ReasonSaveUnconfirmed:
		note = l.t("没能确认账号有没有保存。请先回账号列表看看有没有 Cursor Cloud，不要直接再添加。",
			"Could not confirm whether the account was saved. Check the account list for Cursor Cloud before adding it again.")
	case code == provider.CodeAuthFailed:
		note = l.t("Cursor 不接受这个密钥，账号没有保存。请核对账号，再到 API Keys 页面复制一个可用的密钥。",
			"Cursor did not accept this key, so nothing was saved. Check the account and copy a working key from the API Keys page.")
	case code == provider.CodeRateLimited:
		note = l.t("Cursor 暂时限制了请求，账号没有保存。请过几分钟再试。", "Cursor is limiting requests, so nothing was saved. Try again in a few minutes.")
	default:
		note = l.t("暂时没法向 Cursor 核对密钥，账号没有保存。请稍后再点「添加」。", "The key could not be checked with Cursor, so nothing was saved. Choose Add again later.")
	}
	st.Note, st.NoteTone = note, wire.ToneDanger
	return &wire.ActionResult{View: a.view(ctx, r, st), Toast: note}, nil
}

// cursorAdded is the done step's first section: the account is saved whatever its sync does.
func cursorAdded(l lang, acct protocol.Account, syncing bool) wire.Section {
	text := func(s string) wire.Component { return wire.Component{Type: "text", Text: s} }
	items := []wire.Component{text(l.t("已添加「", "Added \"") + accountTitleWithEmail(l, acct) + l.t("」，密钥已保存，不用再填。", "\". Its key is saved; do not enter it again."))}
	again := wire.Component{Type: "button", Title: l.t("重新同步", "Sync again"), Action: &wire.Action{ID: actSync}}
	switch {
	case syncing:
		items = append(items, text(l.t("正在后台同步已有任务，可以先离开这一页。", "Existing tasks are syncing in the background. You can leave this page.")))
	case acct.Status == protocol.AccountError || acct.LastError != "":
		items = append(items, text(l.t("账号已保存，但同步没成功：", "The account is saved, but syncing did not work: ")+problemWords(l, acct)), again)
	case acct.LastSyncedAt == 0:
		items = append(items, text(l.t("还没有同步过。", "Not synced yet.")), again)
	default:
		items = append(items, text(l.t("已有任务已经同步，之后会自动更新。", "Existing tasks are synced and keep updating on their own.")))
	}
	return wire.Section{Items: items}
}

// cursorControlItems asks the done step's question for a Cursor account. The level that lets the assistant start tasks
// has a button of its own: on a phone the row of five levels scrolls sideways and may hide it. Nothing is chosen for
// the user. Whatever the level, the assistant's Cursor writes ask each time (tools.go).
func cursorControlItems(l lang, control core.Control) []wire.Component {
	confirm := controlChoiceTitle(l, core.ControlConfirm)
	items := []wire.Component{{Type: "text", Text: l.t("想让助手派 Cursor 任务，选「"+confirm+"」。每次新开或追问前都会先问你。",
		"To let the assistant start Cursor tasks, choose "+confirm+". It asks you before every new task or follow-up.")}}
	if control != core.ControlConfirm {
		items = append(items, wire.Component{Type: "button", Title: l.t("设为「"+confirm+"」", "Set to "+confirm),
			Action: &wire.Action{ID: actControl, Values: map[string]string{fieldControl: string(core.ControlConfirm)}}})
	}
	return append(items,
		wire.Component{Type: "text", Style: "secondary", Text: l.t("也可以选别的：「只读」只能看任务。「持续跟进」和「直接放行」对 Cursor 也同样每次都问。",
			"Other levels: Read only looks at tasks. Follow and Auto still ask every time for Cursor.")},
		wire.Component{Type: "segmented", Name: fieldControl, Choices: controlChoices(l, control), Value: string(control), Action: &wire.Action{ID: actControl}})
}

// syncCursor is 立即同步, 重新检查 and 重新同步 for a Cursor account: a sync started and left to run, never a second one
// beside it. ok is false for every other account.
func (a *accounts) syncCursor(ctx context.Context, r *ext.UIRequest, st pageState) (*wire.ActionResult, bool) {
	acct, err := a.account(ctx, st.Account)
	if err != nil || acct.Provider != cursorcloud.Name {
		return nil, false
	}
	l := lang(r.Locale)
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err == nil {
		err = space.SyncInBackground(ctx, acct.AccountID)
	}
	if err != nil {
		st.Note, st.NoteTone = reason(l, err, ""), wire.ToneDanger
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, true
	}
	st.Note, st.NoteTone = "", ""
	return &wire.ActionResult{View: a.view(ctx, r, st), Toast: l.t("已在后台开始同步", "Syncing in the background")}, true
}
