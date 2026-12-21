package extension

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider/echo"
)

const (
	providerMuse = "muse"

	methodMachinesPairLink = "machines.pair_link"
	methodMachinesStatus   = "machines.status"
)

type machinePairLinkParams struct {
	MachineID string `json:"machine_id,omitempty"`
	Name      string `json:"name,omitempty"`
	OS        string `json:"os,omitempty"`
	Icon      string `json:"icon,omitempty"`
}

type machinePairLinkResult struct {
	MachineID    string    `json:"machine_id"`
	Name         string    `json:"name"`
	Link         string    `json:"link"`
	ExpiresAt    time.Time `json:"expires_at"`
	Pending      bool      `json:"pending"`
	InstallLinux string    `json:"install_linux,omitempty"`
}

type machineStatusParams struct {
	MachineID string `json:"machine_id"`
}

type machineStatusResult struct {
	MachineID  string     `json:"machine_id"`
	Name       string     `json:"name,omitempty"`
	Exists     bool       `json:"exists"`
	Online     bool       `json:"online"`
	NodeOnline bool       `json:"node_online"`
	Pending    bool       `json:"pending"`
	LastSeen   *time.Time `json:"last_seen,omitempty"`
	Error      string     `json:"error,omitempty"`
}

func takeoverSupported(provider string) bool {
	switch provider {
	case grokBot, providerMuse, echo.Name:
		return true
	default:
		return false
	}
}

// takeoverMachineID returns a stable, hub-valid machine id for an account.
func takeoverMachineID(acct protocol.Account) string {
	p := strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(acct.Provider))
	id := "pac-" + p + "-" + strings.ToLower(acct.AccountID)
	if len(id) > 40 {
		id = id[:40]
	}
	return strings.TrimRight(id, "-")
}

func takeoverSessionKey(ctx context.Context, space *core.Space, accountID string) (string, error) {
	list, err := space.Sessions(ctx)
	if err != nil {
		return "", err
	}
	var fallback string
	for _, s := range list.Sessions {
		if s.AccountID != accountID || !s.CanSend {
			continue
		}
		if s.Kind == protocol.KindMain {
			return s.SessionKey, nil
		}
		if fallback == "" {
			fallback = s.SessionKey
		}
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", protocol.NotFound("no sendable session for this account yet; sync or start a chat first")
}

func takeoverPrompt(provider string, res machinePairLinkResult) string {
	installLine := res.InstallLinux
	if installLine == "" {
		installLine = fmt.Sprintf("~/.persona/bin/persona-link pair '%s'", res.Link)
	}
	switch provider {
	case providerMuse:
		return fmt.Sprintf(`Connect this VM to my Persona hub as a paired machine (%s) using Persona Link active mode.
Rules: never print tokens, pairing links, or proxy credentials in chat.

1. Keep everything inside the persistent home directory ($HOME/.persona/bin, $HOME/.persona/link.json, $HOME/.persona/ensure-persona.sh) because everything outside $HOME is wiped when the VM recycles.
2. Install or update persona-node and persona-link (linux-amd64) and pair with:
   %s
   (Keep the current environment's HTTPS_PROXY / HTTP_PROXY active so persona-link connects through the egress proxy.)
3. Create an idempotent supervisor script $HOME/.persona/ensure-persona.sh that uses flock + setsid nohup to ensure both:
   - $HOME/.persona/bin/persona-node node --attach >> $HOME/.persona/node-attach.log 2>&1
   - $HOME/.persona/bin/persona-link run --log $HOME/.persona/link.log >/dev/null 2>&1
   are running (inheriting the current shell's HTTPS_PROXY).
4. Run $HOME/.persona/ensure-persona.sh now, add a guard to $HOME/.bashrc, and include it in your periodic Heartbeat task so the node auto-recovers after VM recycles.
5. Report back when persona-link status shows connected.`, res.MachineID, installLine)
	case grokBot:
		return fmt.Sprintf(`Connect this Grok Bot box to my Persona hub as a paired machine (%s) using Persona Link active mode.
Rules: never print tokens or pairing links in chat.

1. Install persona-node and persona-link (linux-amd64) into $HOME/.persona/bin/ and pair with:
   %s
2. Supervise both persona-node (node --attach) and persona-link (run --log $HOME/.persona/link.log) via flock + setsid nohup scripts in $HOME/.persona/ (never inside an interactive terminal window).
3. Add an xfce autostart .desktop entry and a $HOME/.bashrc guard so both survive reboots.
4. Report back once persona-link status shows connected.`, res.MachineID, installLine)
	default:
		return fmt.Sprintf("Pair this environment as Persona machine %s using: %s", res.MachineID, installLine)
	}
}

func wakePrompt(provider, machineID string) string {
	switch provider {
	case providerMuse:
		return fmt.Sprintf("My Persona machine (%s) appears offline (likely after a VM recycle). Please run $HOME/.persona/ensure-persona.sh with the current HTTPS_PROXY environment so persona-node and persona-link reconnect, and confirm once persona-link status is connected (do not print any credentials).", machineID)
	case grokBot:
		return fmt.Sprintf("My Persona machine (%s) appears offline. Please check pgrep -af 'persona-node|persona-link' and restart the $HOME/.persona/ supervisors via setsid nohup, then confirm once connected (do not print any credentials).", machineID)
	default:
		return fmt.Sprintf("Wake Persona machine %s and confirm once persona-link is connected.", machineID)
	}
}

func (a *accounts) machineSection(ctx context.Context, l lang, acct protocol.Account) (wire.Section, bool) {
	hub := a.hub.Load()
	mid := takeoverMachineID(acct)
	var st machineStatusResult
	var statusErr error
	if hub != nil {
		statusErr = hub.Call(ctx, methodMachinesStatus, machineStatusParams{MachineID: mid}, &st)
	}
	sec := wire.Section{
		// What it does (runTakeover): the assistant is sent setup instructions in its chat and pairs the cloud computer
		// it runs on as one of the hub's machines, which Persona can then work on like the owner's own.
		Title: l.t("高级：把它的云端电脑作为 Persona 机器", "Advanced: use its cloud computer as a Persona machine"),
		Footer: l.t("点击下方按钮会向这个助手发一条一次性配对指令，把它的云端电脑接入 Persona（出现在「机器」页），之后 Persona 就能在上面运行程序、处理文件；想多一台常驻云端电脑时才需要。",
			"Tapping below sends a one-time pairing command in this assistant's chat so its cloud computer joins the Machines page for running programs and handling files—only needed for an extra always-on computer."),
	}
	if hub == nil {
		sec.Items = []wire.Component{{
			Type:     "row",
			Title:    l.t("状态", "Status"),
			Value:    l.t("暂不可用", "Unavailable"),
			Subtitle: l.t("现在连不上你的 Persona，稍后再来看。", "Cannot reach Persona right now; check again later."),
		}}
		return sec, false
	}
	if statusErr != nil {
		sec.Items = []wire.Component{{
			Type:     "row",
			Title:    l.t("状态", "Status"),
			Value:    l.t("读取失败", "Status unavailable"),
			Subtitle: l.t("暂时查不到这台云端电脑的状态，稍后再来看。", "Cannot read this cloud computer's status right now; check again later."),
			Badge:    &wire.Badge{Text: l.t("查不到", "Unknown"), Tone: wire.ToneCaution},
		}}
		return sec, false
	}
	exhaustedHint := ""
	if blocked, _ := quotaExhaustedActive(acct.Quota, 0); blocked {
		exhaustedHint = l.t("注意：这个账号当前额度已用完，发消息前会被提示拦截。", "Note: this account is currently out of allowance, so sending will be blocked. ")
	}
	switch {
	case !st.Exists:
		sec.Items = []wire.Component{
			{
				Type:     "row",
				Title:    l.t("状态", "Status"),
				Value:    l.t("还没接入 Persona", "Not linked yet"),
				Subtitle: l.t("点下方按钮后，会往这个助手的对话里发一条一次性配对指令，把它的云端电脑接入 Persona 成为一台可用机器。", "Tapping below sends a one-time pairing command in this assistant's chat to connect its cloud computer as a usable Persona machine."),
				Badge:    &wire.Badge{Text: l.t("未接入", "Not connected"), Tone: wire.ToneNeutral},
			},
			{
				Type:  "button",
				Title: l.t("把它的云端电脑接入 Persona", "Connect its cloud computer to Persona"),
				Action: &wire.Action{
					ID: actTakeover,
					Confirm: exhaustedHint + l.t(
						"会生成一个一次性配对链接并写入配对指令，发到这个助手的对话里，让它把云端电脑接入 Persona。连上后需前往「机器」页点「这是我的电脑」确认。要继续吗？",
						"This generates a one-time pairing link and sends setup instructions in this assistant's chat to connect its cloud computer as a Persona machine. Once connected, confirm \"This is my computer\" on the Machines page. Continue?",
					),
				},
			},
		}
		return sec, false
	case st.Pending:
		badge := &wire.Badge{Text: l.t("待确认", "Pending"), Tone: wire.ToneCaution}
		val := l.t("等待云端电脑连上", "Waiting to connect")
		sub := l.t("已发送配对指令，正等这个助手完成配置并连上 Persona。连上后请到「机器」页点「这是我的电脑」确认；若超时未连上可重新发送。",
			"Pairing command sent; waiting for this assistant to finish setup and connect. Once it connects, confirm \"This is my computer\" on the Machines page, or resend if it timed out.")
		if st.Online {
			badge = &wire.Badge{Text: l.t("待你确认", "Confirm on Machines"), Tone: wire.ToneCaution}
			val = l.t("已连上，请去确认", "Connected, awaiting confirmation")
			sub = l.t("这台云端电脑已经连上 Persona：请到「机器」页找到它并点「这是我的电脑」，确认后即可使用。",
				"This cloud computer is connected to Persona: open the Machines page and tap \"This is my computer\" to finish setup and start using it.")
		}
		sec.Items = []wire.Component{
			{Type: "row", Title: l.t("电脑编号", "Machine ID"), Value: st.MachineID, Badge: badge},
			{Type: "row", Title: l.t("状态", "Status"), Value: val, Subtitle: sub},
			{
				Type:  "button",
				Title: l.t("重新发送配对指令", "Resend pairing command"),
				Action: &wire.Action{
					ID: actTakeover,
					Confirm: exhaustedHint + l.t(
						"会重新生成一个一次性配对链接（旧链接随之失效），再往这个助手的对话发一次配对指令，让它重新把云端电脑接入 Persona。要继续吗？",
						"This generates a fresh one-time pairing link (invalidating the previous one) and resends setup instructions in this assistant's chat. Continue?",
					),
				},
			},
		}
		return sec, true
	case st.Online:
		if st.NodeOnline {
			sec.Items = []wire.Component{
				{
					Type:  "row",
					Title: l.t("电脑编号", "Machine ID"),
					Value: st.MachineID,
					Badge: &wire.Badge{Text: l.t("在线可用", "Online & ready"), Tone: wire.TonePositive},
				},
				{
					Type:     "row",
					Title:    l.t("状态", "Status"),
					Value:    l.t("已接入并可正常工作", "Connected and ready"),
					Subtitle: l.t("这台云端电脑已出现在「机器」页，Persona 可以直接在上面运行程序、处理文件。只有遇到卡住或无响应时才需要重新连线。", "This cloud computer is live on the Machines page so Persona can run programs and handle files on it. Only reconnect if it becomes unresponsive."),
				},
				{
					Type:  "button",
					Title: l.t("重新连线云端电脑", "Reconnect cloud computer"),
					Action: &wire.Action{
						ID: actWake,
						Confirm: exhaustedHint + l.t(
							"当前云端电脑已经在线可用。确认后会给这个助手发一条消息，让它检查并重新建立连接。要继续吗？",
							"This cloud computer is already online and ready. Continuing sends a message in this assistant's chat asking it to check and restart the connection. Continue?",
						),
					},
				},
			}
			return sec, false
		}
		sec.Items = []wire.Component{
			{
				Type:  "row",
				Title: l.t("电脑编号", "Machine ID"),
				Value: st.MachineID,
				Badge: &wire.Badge{Text: l.t("在线未就绪", "Connected, not ready"), Tone: wire.ToneCaution},
			},
			{
				Type:     "row",
				Title:    l.t("状态", "Status"),
				Value:    l.t("通道已连上，后台服务未就绪", "Tunnel up, worker not ready"),
				Subtitle: l.t("云端电脑已连上通道，但后台执行服务还没就绪，暂时无法运行程序或打开终端。点下方按钮让助手唤醒并重启连接。", "The tunnel is connected, but the background worker is not ready to run programs or open a terminal yet. Tap below to wake it and restart the services."),
			},
			{
				Type:  "button",
				Title: l.t("唤醒云端电脑恢复可用", "Wake cloud computer to recover"),
				Action: &wire.Action{
					ID: actWake,
					Confirm: exhaustedHint + l.t(
						"会给这个助手发一条唤醒消息，让它在云端电脑上重新启动后台连接服务并恢复可用。要继续吗？",
						"This sends a wake message in this assistant's chat asking it to restart the background services on its cloud computer. Continue?",
					),
				},
			},
		}
		return sec, false
	default:
		sec.Items = []wire.Component{
			{
				Type:  "row",
				Title: l.t("电脑编号", "Machine ID"),
				Value: st.MachineID,
				Badge: &wire.Badge{Text: l.t("已离线", "Offline"), Tone: wire.ToneDanger},
			},
			{
				Type:     "row",
				Title:    l.t("状态", "Status"),
				Value:    l.t("云端电脑已断开", "Cloud computer disconnected"),
				Subtitle: l.t("云端电脑可能因闲置休眠或被回收重建而离线。点下方按钮会发消息唤醒这个助手，让它重新拉起连接并上线。", "Its cloud computer may have gone to sleep or been recycled. Tapping below sends a wake message asking this assistant to bring it back online."),
			},
			{
				Type:  "button",
				Title: l.t("唤醒云端电脑重新上线", "Wake cloud computer to reconnect"),
				Action: &wire.Action{
					ID: actWake,
					Confirm: exhaustedHint + l.t(
						"会给这个助手发一条唤醒消息，让它重新启动云端电脑上的连接服务，使其在「机器」页恢复在线。要继续吗？",
						"This sends a wake message in this assistant's chat asking it to restart the connection so its cloud computer comes back online on the Machines page. Continue?",
					),
				},
			},
		}
		return sec, false
	}
}

func (a *accounts) runTakeover(ctx context.Context, acctID string) (string, error) {
	hub := a.hub.Load()
	if hub == nil {
		return "", fmt.Errorf("hub unavailable")
	}
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return "", err
	}
	acct, err := space.Account(ctx, acctID)
	if err != nil {
		return "", err
	}
	if !takeoverSupported(acct.Provider) {
		return "", protocol.Unsupported("provider does not support machine takeover")
	}
	if err := exhausted(acct.Quota, a.club.Now().UnixMilli()); err != nil {
		return "", err
	}
	sessionKey, err := takeoverSessionKey(ctx, space, acct.AccountID)
	if err != nil {
		return "", err
	}
	mid := takeoverMachineID(acct)
	var pairRes machinePairLinkResult
	err = hub.Call(ctx, methodMachinesPairLink, machinePairLinkParams{
		MachineID: mid,
		Name:      accountName(acct),
		OS:        "linux",
		Icon:      "server",
	}, &pairRes)
	if err != nil {
		return "", err
	}
	text := takeoverPrompt(acct.Provider, pairRes)
	if _, err := space.Send(ctx, protocol.SendParams{
		SessionKey: sessionKey,
		ClientID:   uuid.NewString(),
		Text:       text,
	}); err != nil {
		return "", err
	}
	return pairRes.MachineID, nil
}

func (a *accounts) runWake(ctx context.Context, acctID string) (string, error) {
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return "", err
	}
	acct, err := space.Account(ctx, acctID)
	if err != nil {
		return "", err
	}
	if !takeoverSupported(acct.Provider) {
		return "", protocol.Unsupported("provider does not support machine wake")
	}
	sessionKey, err := takeoverSessionKey(ctx, space, acct.AccountID)
	if err != nil {
		return "", err
	}
	mid := takeoverMachineID(acct)
	if _, err := space.Send(ctx, protocol.SendParams{
		SessionKey: sessionKey,
		ClientID:   uuid.NewString(),
		Text:       wakePrompt(acct.Provider, mid),
	}); err != nil {
		return "", err
	}
	return mid, nil
}
