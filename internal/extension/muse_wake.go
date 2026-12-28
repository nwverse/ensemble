package extension

import (
	"context"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Muse puts its computer to sleep minutes after its last activity and resumes it when a signed-in Muse page is opened.
// Persona Link then reconnects by itself. So waking it takes one read of the account, the same one "Check again" does:
// no message is sent, no model is asked and no quota is used. Only the owner's press does it. Nothing here repeats it
// or keeps the computer awake.
const actMuseWake = "muse_wake"

// museAsleep says whether the wake button makes sense: a confirmed Muse computer whose link is down.
func museAsleep(acct protocol.Account, st machineStatusResult) bool {
	return acct.Provider == providerMuse && acct.Status == protocol.AccountActive && st.Exists && !st.Pending && !st.Online
}

func museWakeButton(l lang) wire.Component {
	return wire.Component{Type: "button", Key: "muse-wake", Title: l.t("唤醒 Muse 云机", "Wake the Muse computer"),
		Action: &wire.Action{ID: actMuseWake}}
}

// wakeMuse opens Muse once in the browser the account is read from. It never says the computer is up: only the hub
// knows, and the page shows that on its next refresh.
func (a *accounts) wakeMuse(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	answer := func(note, tone string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = clipRunes(note, wire.StringMost), tone
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
	}
	again := l.t("请重新选择 Muse 会话", "Select the Muse session again")
	if st.Page != pageCloud || st.CloudSession == "" {
		return answer(again, wire.ToneCaution)
	}
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	acct, err := space.Account(ctx, st.Account)
	if err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	s, ok, err := space.Store().Session(ctx, st.CloudSession)
	if err != nil || !ok || acct.Provider != providerMuse || taskMachineID(acct, s) == "" {
		return answer(again, wire.ToneCaution)
	}
	mid, _, err := a.effectiveMachine(ctx, acct, taskMachineID(acct, s))
	if err != nil {
		return answer(l.t("读不到已绑定的机器，请刷新重试。", "The bound computer could not be read. Refresh and try again."), wire.ToneCaution)
	}
	// The page may be old: a computer that is back, or that awaits confirmation, is left alone.
	if m, ok := a.machineState(ctx, mid); !ok || !museAsleep(acct, m) {
		return answer(l.t("机器状态已变化，没有唤醒。", "The computer’s state has changed, so nothing was done."), wire.ToneCaution)
	}
	syncCtx, cancel := withUIBrowserTimeout(ctx)
	err = space.RecheckAccount(syncCtx, acct.AccountID)
	cancel()
	code := ""
	if err != nil {
		if code = protocol.ReasonOf(err); code == "" {
			return answer(reason(l, err, ""), wire.ToneDanger)
		}
	} else if acct, err = space.Account(ctx, acct.AccountID); err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	} else {
		code = acct.LastError
	}
	if code != "" {
		if !providerCode(code) {
			code = provider.CodeUpstreamError
		}
		pl := newPlacer(space, a.browser)
		p, _ := problemOf(l, code, pl.of(ctx, acct, code))
		return answer(l.t("没能打开 Muse。", "Muse could not be opened. ")+p.Text(l), wire.ToneCaution)
	}
	return answer(l.t("已打开 Muse。云机通常在一分钟内醒来，Persona Link 会自动重连，请稍后点「刷新连接状态」。",
		"Muse was opened. Its computer usually wakes within a minute and Persona Link reconnects by itself. Refresh the connection shortly."), wire.TonePositive)
}
