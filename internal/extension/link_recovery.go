package extension

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// What the watch page has seen of one registration (pageState.WatchSeen). Empty: no read yet.
const (
	watchNew     = "new"     // not confirmed yet: a first pairing, not an interruption
	watchUp      = "up"      // confirmed, link and node both answering
	watchDown    = "down"    // confirmed, link or node away
	watchRecheck = "recheck" // was confirmed, then gone or waiting for confirmation again
)

// observeLink records one successful hub read on the watch page. It only describes what this page saw: the hub reports
// no device identity, so a computer replaced under the same confirmed registration looks like a recovery. The history
// lives in the page state, grants nothing, and starts over when the owner opens the page again.
func (st *pageState) observeLink(m machineStatusResult, now time.Time) {
	switch {
	case st.WatchSeen == watchRecheck:
		// Being confirmed again does not say it is the same computer. Only the owner can settle that.
	case !m.Exists || m.Pending:
		if st.WatchSeen == "" || st.WatchSeen == watchNew {
			st.WatchSeen = watchNew
		} else {
			st.WatchSeen, st.WatchSinceMs, st.WatchGapMs = watchRecheck, now.UnixMilli(), 0
		}
	case !m.Online || !m.NodeOnline || m.Error != "":
		if st.WatchSeen != watchDown && st.WatchSeen != watchNew {
			st.WatchSeen, st.WatchSinceMs, st.WatchGapMs = watchDown, now.UnixMilli(), 0
		}
	case st.WatchSeen == watchDown:
		// At least 1 ms, so a recovery is never mistaken for a link that was up all along.
		gap := max(now.UnixMilli()-st.WatchSinceMs, 1)
		st.WatchSeen, st.WatchSinceMs, st.WatchGapMs = watchUp, now.UnixMilli(), gap
	case st.WatchSeen != watchUp:
		st.WatchSeen, st.WatchSinceMs = watchUp, now.UnixMilli()
	}
}

// linkHistory is the watch page's row for what observeLink recorded, or none while there is nothing to tell. linkOnline:
// the hub just said the link is up, so only the node is missing and the computer needs no resuming.
func linkHistory(l lang, st pageState, linkOnline bool) []wire.Component {
	row := wire.Component{Type: "row", Key: "link-history", Title: l.t("断线与恢复", "Interruption and recovery")}
	switch {
	case st.WatchSeen == watchRecheck:
		row.Value = l.t("登记有变化 · 请停下核对", "Registration changed · stop and verify")
		row.Subtitle = l.t("登记曾失效或重新等待确认，可能已换机。请在原任务和「机器」页核对原机，不要重复添加或重新启动付费任务。核对后返回并重新进入本页。",
			"The registration disappeared or awaited confirmation again, so the computer may have changed. Verify it in the original task and Machines. Do not add it again or start another paid task. Then go back and reopen this page.")
	case st.WatchSeen == watchDown:
		row.Value = l.t("等待恢复 · 首次看到断线 ", "Waiting to recover · interruption first seen ") + cloudTime(st.WatchSinceMs)
		row.Subtitle = l.t("在供应商处恢复原机后，等待 Link 和节点重连。沿用原登记。", "Resume the original computer with the provider, then wait for Link and its node. Keep the existing registration.")
		if linkOnline {
			row.Subtitle = l.t("Link 已连接，正在等待节点。请在「机器」页检查节点，沿用原登记。", "Link is connected and its node is not ready. Check the node in Machines. Keep the existing registration.")
		}
	case st.WatchGapMs > 0:
		row.Value = l.t("已恢复 · 约 ", "Recovered · about ") + gapText(l, st.WatchGapMs)
		row.Subtitle = l.t("从本页首次看到断线算到首次看到恢复，受刷新间隔影响。请核实仍是原机，再返回任务打开终端。",
			"Measured from when this page first saw the interruption to when it first saw the recovery, so refresh timing affects it. Verify it is the same computer, then return to the task to open a terminal.")
	default:
		return nil
	}
	return []wire.Component{row}
}

func gapText(l lang, ms int64) string {
	s := (ms + 999) / 1000
	switch {
	case s < 60:
		return fmt.Sprintf(l.t("%d 秒", "%d s"), s)
	case s < 3600:
		return fmt.Sprintf(l.t("%d 分 %d 秒", "%d min %d s"), s/60, s%60)
	}
	return fmt.Sprintf(l.t("%d 小时 %d 分", "%d h %d min"), s/3600, s%3600/60)
}
