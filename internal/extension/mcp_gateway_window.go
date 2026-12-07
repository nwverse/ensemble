package extension

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

// The 反向 MCP 网关 page's 配对窗口 and 对外地址 sections: the pairing window (mcpgw/window.go: closed unless the owner
// opens it for 5, 10 or 30 minutes, each opening confirmed) and the one-click Tailscale Funnel (mcpgw/funnel.go:
// switched on and off by the gateway at the owner's confirmed request, its address made the default only when the
// owner asks, with the accounts still paired at the old address named first).

// gwWindowMinutes are the window lengths the owner chooses from; the first is the default.
var gwWindowMinutes = []int{10, 5, 30}

// gwRemaining is how long until ms, in minutes and seconds.
func gwRemaining(l lang, now time.Time, ms int64) string {
	d := time.UnixMilli(ms).Sub(now).Round(time.Second)
	if d < 0 {
		d = 0
	}
	m, s := int(d/time.Minute), int(d%time.Minute/time.Second)
	return fmt.Sprintf(l.t("%d 分 %02d 秒", "%d min %02d s"), m, s)
}

func gwCloseReasonWords(l lang, reason string) string {
	switch reason {
	case mcpgw.WindowClosedExpired:
		return l.t("到点自动关闭", "timed out")
	case mcpgw.WindowClosedOwner:
		return l.t("你手动关闭", "closed by you")
	case mcpgw.WindowClosedPaired:
		return l.t("配对成功后关闭", "closed after a pairing")
	case mcpgw.WindowClosedFailures:
		return l.t("失败次数过多，提前关闭", "closed early: too many failed attempts")
	case mcpgw.WindowClosedAutoPair:
		return l.t("自动配对结束后关闭", "closed when automatic pairing ended")
	}
	return reason
}

func gwOpenedByWords(l lang, by string) string {
	switch by {
	case mcpgw.WindowByAutoPair:
		return l.t("自动配对", "automatic pairing")
	case mcpgw.WindowByCLI:
		return l.t("命令行", "command line")
	}
	return l.t("你", "you")
}

// gwWindowSection is the pairing window: closed (with the last closing and the requests turned away in the last day)
// and a confirmed button that opens it, or open with the time left, its failures and a button that closes it now.
func (a *accounts) gwWindowSection(l lang, c clock, view gwView) wire.Section {
	w := view.Window
	sec := wire.Section{Title: l.t("配对窗口", "Pairing window"),
		Footer: l.t("像蓝牙的配对模式：平时关闭，外人扫描网关地址只会看到 404，看不出这里有网关；已配对的 Agent 照常调用和刷新令牌，不受影响。新 Agent 要连上来（生成配对码手动配对，或一键自动配对）时才临时打开，到点自动关闭；一键自动配对会自己开一个短窗口，跑完立刻关上。窗口期内配对入口严格限流，失败 "+strconv.Itoa(mcpgw.MaxWindowFailures)+" 次会提前关闭。",
			"Like Bluetooth pairing mode: closed normally, so anyone scanning the gateway's address sees only 404s and cannot tell a gateway is there; paired agents keep calling and refreshing as usual. Open it only while a new agent connects (a pairing code by hand, or automatic pairing); it closes by itself. Automatic pairing opens a short window of its own and closes it when done. While open, the pairing endpoints are strictly rate-limited and "+strconv.Itoa(mcpgw.MaxWindowFailures)+" failed attempts close it early.")}
	audit := fmt.Sprintf(l.t("%d 次，来自 %d 个地址", "%d from %d addresses"), view.Audit.RejectedClosed, view.Audit.RejectedAddresses)
	if w.Open {
		sec.Items = []wire.Component{
			{Type: "row", Key: "gw-window", Title: l.t("状态", "Status"), Badge: &wire.Badge{Text: l.t("开放中", "Open"), Tone: wire.ToneCaution},
				Value: fmt.Sprintf(l.t("还剩 %s · %s关闭", "%s left · closes %s"), gwRemaining(l, c.now, w.OpenUntil), c.at(l, w.OpenUntil))},
			{Type: "row", Title: l.t("打开者", "Opened by"), Value: gwOpenedByWords(l, w.OpenedBy)},
			{Type: "row", Title: l.t("失败次数", "Failed attempts"), Value: fmt.Sprintf("%d / %d", w.Failures, mcpgw.MaxWindowFailures)},
		}
		if w.CloseOnPair {
			sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("配对成功一个账号后立即关闭。", "Closes as soon as one account pairs.")})
		}
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("立即关闭配对", "Close pairing now"),
			Action: &wire.Action{ID: actGWWindowClose}})
		return sec
	}
	last := l.t("从未打开", "Never opened")
	if w.ClosedAt > 0 {
		last = c.at(l, w.ClosedAt) + " · " + gwCloseReasonWords(l, w.CloseReason)
	}
	choices := make([]wire.Choice, 0, len(gwWindowMinutes))
	for _, m := range gwWindowMinutes {
		choices = append(choices, wire.Choice{Value: strconv.Itoa(m), Title: fmt.Sprintf(l.t("%d 分钟", "%d minutes"), m)})
	}
	sec.Items = []wire.Component{
		{Type: "row", Key: "gw-window", Title: l.t("状态", "Status"), Badge: &wire.Badge{Text: l.t("已关闭", "Closed"), Tone: wire.TonePositive}, Value: last},
		{Type: "row", Title: l.t("关着时挡掉的请求（24 小时）", "Turned away while closed (24 h)"), Value: audit},
		{Type: "field", Name: fieldGWMinutes, Label: l.t("开放时长", "Open for"), Kind: wire.FieldKindChoice, Choices: choices, Value: strconv.Itoa(gwWindowMinutes[0])},
		{Type: "field", Name: fieldGWCloseOn, Label: l.t("配对成功一个就立即关闭", "Close after the first pairing"), Kind: wire.FieldKindToggle, Value: "true"},
		{Type: "button", Title: l.t("开启配对", "Open pairing"), Action: &wire.Action{ID: actGWWindowOpen, Submit: true,
			Confirm: l.t("开启后，配对入口（OAuth 元数据、注册、授权页）会对公网开放所选的几分钟，到点自动关闭。只在你准备让一个新 Agent 连上来时开启。继续吗？",
				"While open, the pairing endpoints (OAuth metadata, registration, the authorization page) answer on the internet for the minutes chosen, then close by themselves. Open it only when a new agent is about to connect. Continue?")}},
	}
	return sec
}

// gwFunnelSteps are what the owner has to do for what the gateway found missing.
func gwFunnelSteps(l lang, missing []string) []string {
	var out []string
	for _, m := range missing {
		switch m {
		case mcpgw.FunnelMissingTailscale:
			out = append(out, l.t("在运行网关的电脑上安装 Tailscale 并登录（tailscale up）。", "Install Tailscale on the computer running the gateway and sign in (tailscale up)."))
		case mcpgw.FunnelMissingLogin:
			out = append(out, l.t("在运行网关的电脑上登录 Tailscale（tailscale up），确认 tailscale status 正常。", "Sign in to Tailscale on the gateway's computer (tailscale up) and check tailscale status."))
		case mcpgw.FunnelMissingHTTPS:
			out = append(out, l.t("打开 Tailscale 管理后台 → DNS，启用 MagicDNS 和 HTTPS Certificates。", "In the Tailscale admin console → DNS, enable MagicDNS and HTTPS Certificates."))
		case mcpgw.FunnelMissingAttr:
			out = append(out, l.t(`打开 Tailscale 管理后台 → Access controls，在 policy 的 "nodeAttrs" 里给这台机器加 {"target": ["<这台机器或它的 tag/用户>"], "attr": ["funnel"]}，保存后等一分钟。`,
				`In the Tailscale admin console → Access controls, add {"target": ["<this machine, its tag or user>"], "attr": ["funnel"]} under "nodeAttrs" in the policy, save, and wait a minute.`))
		case mcpgw.FunnelMissingPort:
			out = append(out, l.t("443、8443、10000 这三个 Funnel 端口在这台机器的名字下都已被别的服务占用：先腾出一个（tailscale funnel status 查看）。",
				"Funnel ports 443, 8443 and 10000 all serve something else under this machine's name: free one first (see tailscale funnel status)."))
		case mcpgw.FunnelMissingTarget:
			out = append(out, l.t("网关没有监听本机 TCP 地址：用 -listen 127.0.0.1:<端口> 启动它。", "The gateway does not listen on a local TCP address: start it with -listen 127.0.0.1:<port>."))
		default:
			out = append(out, m)
		}
	}
	return out
}

func gwFunnelBadge(l lang, f mcpgw.FunnelState) *wire.Badge {
	switch f.State {
	case mcpgw.FunnelOn:
		return &wire.Badge{Text: l.t("已开启", "On"), Tone: wire.TonePositive}
	case mcpgw.FunnelPending:
		return &wire.Badge{Text: l.t("处理中", "Working"), Tone: wire.ToneNeutral}
	case mcpgw.FunnelError:
		return &wire.Badge{Text: l.t("没成功", "Failed"), Tone: wire.ToneDanger}
	}
	return &wire.Badge{Text: l.t("未开启", "Off"), Tone: wire.ToneNeutral}
}

func gwAccountNames(l lang, list []gwAccount) string {
	names := make([]string, 0, len(list))
	for _, ga := range list {
		names = append(names, accountTitle(l, ga.Acct))
	}
	return joinFit(l, names, 300)
}

// gwFunnelSection is the gateway's public addresses: the default one, the Tailscale Funnel with what is missing for
// it, the confirmed switch, and (once on) making its address the default or going back, with the accounts that
// would have to pair again named.
func (a *accounts) gwFunnelSection(l lang, c clock, view gwView) wire.Section {
	f := view.Funnel
	primary := view.Meta.Issuer
	sec := wire.Section{Title: l.t("对外地址", "Public address"),
		Footer: l.t("一键 Tailscale Funnel：由网关在这台电脑上执行 tailscale funnel，把网关发布到 https://<机器>.<tailnet>.ts.net（443、8443 或 10000 端口之一），不需要自己的服务器或域名。开启后新旧地址同时可用，已配对的账号不受影响；要不要把新地址设为默认、何时让各账号重新配对，由你决定。ts.net 的证书会进证书透明日志，地址同样能被扫到，所以配对窗口和 404 保护照常生效。网关从不改你的 tailnet 设置。",
			"One-click Tailscale Funnel: the gateway runs tailscale funnel on this computer and publishes itself at https://<machine>.<tailnet>.ts.net (port 443, 8443 or 10000), no server or domain of your own needed. Once on, old and new addresses both work and paired accounts are unaffected; you decide whether the new one becomes the default and when accounts pair again. ts.net certificates go to Certificate Transparency logs, so the address can be scanned too: the pairing window and 404s apply the same. The gateway never changes your tailnet's settings.")}
	sec.Items = []wire.Component{
		{Type: "row", Key: "gw-default-addr", Title: l.t("默认地址（新配对用）", "Default (for new pairings)"), Value: view.mcpURL()},
		{Type: "row", Key: "gw-funnel", Title: "Tailscale Funnel", Badge: gwFunnelBadge(l, f), Value: cmpOr(f.URL, "-")},
	}
	if f.State == mcpgw.FunnelError && f.Detail != "" && len(f.Checks.Missing) == 0 {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("上次执行出错：", "Last attempt failed: ") + clipRunes(f.Detail, 160)})
	}
	if f.Checks.CheckedAt == 0 {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("网关还没有检查过这台电脑的 Tailscale（需要新版网关在运行）。",
			"The gateway has not checked this computer's Tailscale yet (a current gateway must be running).")})
	} else if len(f.Checks.Missing) > 0 {
		steps := gwFunnelSteps(l, f.Checks.Missing)
		for i := range steps {
			steps[i] = strconv.Itoa(i+1) + ". " + steps[i]
		}
		sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("开启 Funnel 前需要你本人完成：\n", "Before Funnel can be switched on, please:\n") + strings.Join(steps, "\n")})
	} else if !f.On() {
		sec.Items = append(sec.Items, wire.Component{Type: "row", Title: l.t("检查结果", "Checks"),
			Value: fmt.Sprintf(l.t("已登录 · HTTPS 证书可用 · Funnel 已授权 · 将用 %s", "Signed in · HTTPS ready · Funnel allowed · will use %s"),
				mcpgw.FunnelURL(f.Checks.DNSName, f.Checks.Port))})
	}
	if !view.Live {
		sec.Items = append(sec.Items, wire.Component{Type: "text", Text: l.t("网关离线：Funnel 的开关要等它重新在线才会执行。", "The gateway is offline: Funnel changes wait until it is back.")})
	}
	if !f.Desired {
		sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("通过 Tailscale Funnel 对外", "Publish through Tailscale Funnel"),
			Action: &wire.Action{ID: actGWFunnelOn, Confirm: l.t("网关会在这台电脑上执行 tailscale funnel --bg，把它发布到公网的 ts.net 地址。现有地址 "+primary+" 继续可用，默认地址不变，已配对的账号不受影响。继续吗？",
				"The gateway will run tailscale funnel --bg on this computer and publish itself at a public ts.net address. "+primary+" keeps working, the default address stays, and paired accounts are unaffected. Continue?")}})
		return sec
	}
	if f.On() {
		if view.funnelDefault() {
			sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("默认地址改回 ", "Make the default ") + primary + l.t("", " again"),
				Action: &wire.Action{ID: actGWFunnelDefault, Values: map[string]string{fieldGWIssuer: ""},
					Confirm: l.t("新配对和自动配对改用 "+primary+"。两个地址都继续可用，已配对的账号不受影响。继续吗？",
						"New and automatic pairings use "+primary+" again. Both addresses keep working; paired accounts are unaffected. Continue?")}})
		} else {
			repair := view.needsRepair(f.URL)
			if len(repair) > 0 {
				sec.Items = append(sec.Items, wire.Component{Type: "row", Title: fmt.Sprintf(l.t("仍连在 %s 的账号（%d 个）", "Still paired at %s (%d)"), primary, len(repair)),
					Value: gwAccountNames(l, repair)})
			}
			confirm := l.t("把 "+f.URL+" 设为默认地址：之后的配对码、自动配对都用它。", "Make "+f.URL+" the default: later codes and automatic pairings use it. ")
			if len(repair) > 0 {
				confirm += fmt.Sprintf(l.t("已配对的 %d 个账号（%s）仍连旧地址 %s，不会被断开；只要旧地址还在，它们照常可用。想让它们改走新地址，需要你逐个重新配对。继续吗？",
					"%d paired accounts (%s) stay on %s and are not disconnected; they keep working while it is up. To move them, pair each again. Continue?"), len(repair), gwAccountNames(l, repair), primary)
			} else {
				confirm += l.t("继续吗？", "Continue?")
			}
			sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("设为默认地址", "Make it the default"),
				Action: &wire.Action{ID: actGWFunnelDefault, Values: map[string]string{fieldGWIssuer: gwIssuerFunnel}, Confirm: confirm}})
		}
	}
	offConfirm := l.t("网关会撤掉它建的 Funnel（只撤这一条，不动别的 serve/funnel 设置）。", "The gateway removes the Funnel it made (only that one; other serve/funnel settings are untouched). ")
	if f.On() {
		if at := view.pairedAt(f.URL); len(at) > 0 {
			offConfirm += fmt.Sprintf(l.t("在 Funnel 地址上配对的 %d 个账号（%s）会连不上，要用 %s 重新配对。", "%d accounts paired at the Funnel address (%s) lose their connection and must pair again at %s. "),
				len(at), gwAccountNames(l, at), primary)
		}
		if view.funnelDefault() {
			offConfirm += l.t("默认地址会改回 "+primary+"。", "The default goes back to "+primary+". ")
		}
	}
	sec.Items = append(sec.Items, wire.Component{Type: "button", Title: l.t("关闭 Tailscale Funnel", "Switch Tailscale Funnel off"), Role: "destructive",
		Action: &wire.Action{ID: actGWFunnelOff, Confirm: offConfirm + l.t("继续吗？", "Continue?")}})
	return sec
}

// gwWindowAction handles the pairing window's and the Funnel's actions; handled says whether it was one of them.
func (a *accounts) gwWindowAction(r actionReq, view gwView, gst *mcpgw.Store) (msg, tone string, handled bool, err error) {
	ctx, l, now := r.ctx, r.l, r.now
	switch r.action {
	case actGWWindowOpen:
		minutes := gwWindowMinutes[0]
		if v := strings.TrimSpace(r.values[fieldGWMinutes]); v != "" {
			n, perr := strconv.Atoi(v)
			if perr != nil || (n != 5 && n != 10 && n != 30) {
				return l.t("开放时长只能是 5、10 或 30 分钟", "The window is 5, 10 or 30 minutes"), wire.ToneDanger, true, nil
			}
			minutes = n
		}
		closeOnPair := r.values[fieldGWCloseOn] != "false"
		w, err := gst.OpenPairingWindow(ctx, time.Duration(minutes)*time.Minute, mcpgw.WindowByOwner, closeOnPair, now)
		if err != nil {
			return "", "", true, err
		}
		loc := r.loc
		if loc == nil {
			loc = time.Local
		}
		msg := fmt.Sprintf(l.t("配对窗口已开启 %d 分钟，%s自动关闭", "Pairing is open for %d minutes, closing %s"), minutes, time.UnixMilli(w.OpenUntil).In(loc).Format("15:04"))
		if !view.Live {
			msg += l.t("（网关现在离线）", " (the gateway is offline now)")
		}
		return msg, wire.ToneCaution, true, nil
	case actGWWindowClose:
		closed, err := gst.ClosePairingWindow(ctx, mcpgw.WindowClosedOwner, now)
		if err != nil {
			return "", "", true, err
		}
		if !closed {
			return l.t("配对窗口本来就关着", "Pairing was already closed"), wire.ToneNeutral, true, nil
		}
		return l.t("配对窗口已关闭", "Pairing closed"), wire.TonePositive, true, nil
	case actGWFunnelOn, actGWFunnelOff:
		on := r.action == actGWFunnelOn
		if err := gst.RequestFunnel(ctx, on, now); err != nil {
			return "", "", true, err
		}
		if !on && view.funnelDefault() {
			if err := gst.SetDefaultIssuer(ctx, ""); err != nil {
				return "", "", true, err
			}
		}
		msg := l.t("已请网关关闭 Tailscale Funnel，几秒后刷新这页看结果", "Asked the gateway to switch Tailscale Funnel off; refresh in a few seconds")
		if on {
			msg = l.t("已请网关开启 Tailscale Funnel，几秒后刷新这页看结果", "Asked the gateway to switch Tailscale Funnel on; refresh in a few seconds")
		}
		if !view.Live {
			msg += l.t("（网关现在离线，等它在线后执行）", " (the gateway is offline; it happens once it is back)")
		}
		return msg, wire.ToneNeutral, true, nil
	case actGWFunnelDefault:
		issuer := ""
		if r.values[fieldGWIssuer] == gwIssuerFunnel {
			if !view.Funnel.On() {
				return l.t("Tailscale Funnel 没有开启", "Tailscale Funnel is not on"), wire.ToneDanger, true, nil
			}
			issuer = view.Funnel.URL
		}
		if err := gst.SetDefaultIssuer(ctx, issuer); err != nil {
			return "", "", true, err
		}
		if issuer == "" {
			return l.t("默认地址已改回 ", "The default is ") + view.Meta.Issuer + l.t("", " again"), wire.TonePositive, true, nil
		}
		return l.t("默认地址已改为 ", "The default is now ") + issuer, wire.TonePositive, true, nil
	}
	return "", "", false, nil
}

// actionReq is what gwWindowAction needs of a page action.
type actionReq struct {
	ctx    context.Context
	l      lang
	now    time.Time
	loc    *time.Location
	action string
	values map[string]string
}
