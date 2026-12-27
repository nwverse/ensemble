package extension

import (
	"fmt"
	"strings"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/wire"
)

// refreshSection is the accounts page's 后台检查: what the adaptive refresh (core/browser_budget.go) is doing, by
// computer and then by account. There is none with the fixed policy, whose interval is on the settings page.
func refreshSection(l lang, c clock, st protocol.BrowserRefresh, accounts []protocol.Account) (wire.Section, bool) {
	if st.Status == nil || len(st.Status.Computers) == 0 {
		return wire.Section{}, false
	}
	names := map[string]string{}
	for _, a := range accounts {
		names[a.AccountID] = a.DisplayName
	}
	out := wire.Section{Title: l.t("后台检查（自适应）", "Background checks (adaptive)")}
	row := func(title, value, subtitle string) {
		out.Items = append(out.Items, wire.Component{Type: "row", Title: title, Value: value, Subtitle: subtitle})
	}
	for _, m := range st.Status.Computers {
		name := m.ID
		if m.ID == core.ThisComputer {
			name = l.t("运行 Ensemble 的这台电脑", "The computer Ensemble runs on")
		}
		why := m.Reason
		switch {
		case !m.Readable:
			why = l.t("读不到那台电脑的内存压力，按固定间隔、一次一个", "Cannot read that computer's memory pressure: fixed interval, one at a time")
		case m.Pressure == "unknown":
			why = l.t("还没有可靠读数，先按固定间隔、一次一个", "No reliable reading yet: fixed interval, one at a time")
		}
		row(name, l.t("内存压力：", "Memory pressure: ")+pressureWord(l, m.Pressure), why)
		every := strings.TrimSuffix(m.Interval, "m")
		interval := l.t("每 "+every+" 分钟", "every "+every+" min")
		if m.Paused {
			interval = l.t("已暂停，等内存松下来", "paused until memory is back")
		}
		row(l.t("实际间隔", "Interval now"), interval, "")
		row(l.t("现在能同时查", "At once now"), fmt.Sprint(m.AtOnce),
			l.t(fmt.Sprintf("最大并发设为 %d，压力允许 %d，在用的浏览器 %d 个；同一个浏览器一次只查一个账号", m.MaxConcurrency, m.Slots, m.Backends),
				fmt.Sprintf("set to at most %d, pressure allows %d, %d browsers in use; one browser checks one account at a time", m.MaxConcurrency, m.Slots, m.Backends)))
		for _, a := range m.Accounts {
			row(names[a.AccountID], nextCheck(l, c, a), l.t("上次刷新：", "last refresh: ")+c.lastSynced(l, a.LastAt))
		}
	}
	return out, true
}

func pressureWord(l lang, level string) string {
	switch level {
	case "normal":
		return l.t("正常", "normal")
	case "elevated":
		return l.t("偏紧", "elevated")
	case "critical":
		return l.t("很紧张", "critical")
	}
	return l.t("未知", "unknown")
}

// nextCheck says when an account is checked next, or what it waits for.
func nextCheck(l lang, c clock, a protocol.AccountRefresh) string {
	switch a.WaitingFor {
	case "memory":
		return l.t("等内存松下来", "waiting for memory")
	case "turn":
		return l.t("排队中", "in the queue")
	case "approval":
		return l.t("页面在等你确认或正在通话，先不碰", "left alone: the page waits for your approval or is in a call")
	case "open":
		return l.t("你正开着这个页面，先不碰", "left alone: you have the page open")
	case "sending":
		return l.t("正在发消息", "a message is being sent")
	}
	if a.State == "running" {
		return l.t("正在查", "checking now")
	}
	return l.t("下次：", "next: ") + c.at(l, a.NextAt)
}
