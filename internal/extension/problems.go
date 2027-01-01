package extension

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
	"github.com/nwverse/ensemble/internal/provider/geminiapp"
	"github.com/nwverse/ensemble/internal/provider/gemininative"
)

// uiBrowserActionTimeout bounds interactive browser UI actions (recheck, manual sync, model refresh, open verify
// page) safely below Persona Hub's 20s ui.action timeout so the user always gets an explicit View + Toast instead of
// a silent hang or generic view-invalid failure.
var uiBrowserActionTimeout = 15 * time.Second

func withUIBrowserTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if uiBrowserActionTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, uiBrowserActionTimeout)
}

// A provider's error code reaches a person in several places: the account list, the account page, a pairing that
// failed, a send that failed, and the assistant (which tells the user). problemOf is the one place that says it in
// words: what happened, and what to do about it.

// place is where an account lives, for the words: its provider, and for a browser-driven one the computer it runs
// on (its display name, never its id) and the browser backend there.
type place struct {
	Provider  string
	Browser   bool
	MachineID string // internal binding id, never rendered as visible text
	Machine   string // the computer's display name, "" when not known
	Backend   string
	Online    bool // the computer is known to be online now
	Ready     bool // the computer's browser backend is ready now
	Offline   bool // the computer is known to be offline now
	Local     bool // the computer is this one (the standalone driver's own browser)
	// Pairing is the pairing button the words send the user back to, when they are for a pairing that failed
	// (nothing is paired yet): 「配对」 on the key page, 「验证并配对」 on the browser one. "" for a paired account.
	Pairing string
}

// problem is an account's last error in words.
type problem struct {
	Code  string
	Short string // a few words for a list row
	What  string // what happened
	Do    string // what to do
	// NeedsUser: it does not pass by waiting; the user has to do something.
	NeedsUser bool
	// Recheck: once the user did it, 「重新检查」 (a sync now) tells whether it is fixed.
	Recheck bool
}

// Text is the whole of it: what happened, then what to do.
func (p problem) Text(l lang) string { return p.What + l.t("", " ") + p.Do }

// siteFacts are what the words name for a browser-driven site: who checks, the address to open, and the check.
type siteFacts struct{ gate, host, check string }

func siteOf(l lang, p string) siteFacts {
	switch p {
	case "gemini_tasks":
		return siteFacts{"Google", "gemini.google.com", l.t("「我不是机器人」验证", "the \"I'm not a robot\" check")}
	case providerGeminiAgent:
		return siteFacts{"Google", "gemini.google.com/agent", l.t("「我不是机器人」验证", "the \"I'm not a robot\" check")}
	case providerAIStudio:
		return siteFacts{"Google", "aistudio.google.com", l.t("「我不是机器人」验证", "the \"I'm not a robot\" check")}
	case "dots", "chatgpt_work", "chatgpt_chat", "chatgpt_codex":
		return siteFacts{"ChatGPT", "chatgpt.com", l.t("「确认你是真人」验证", "the \"Verify you are human\" check")}
	case "claude_duet", "claude_chat", "claude_work", "claude_code":
		return siteFacts{"Claude", "claude.ai", l.t("「确认你是真人」验证", "the \"Verify you are human\" check")}
	case "muse":
		return siteFacts{"Muse", "muse.ai", l.t("人机验证", "the human check")}
	}
	return siteFacts{providerName(l, p), "", l.t("人机验证", "the human check")}
}

// problemOf says code in words for an account at w; ok is false for no error.
func problemOf(l lang, code string, w place) (problem, bool) {
	if code == "" {
		return problem{}, false
	}
	label := providerName(l, w.Provider)
	site := siteOf(l, w.Provider)
	pairing := w.Pairing != ""
	machine := l.t("「"+w.Machine+"」", "\""+w.Machine+"\"")
	switch {
	case w.Local:
		machine = l.t("这台电脑", "this computer")
	case w.Machine == "" && pairing:
		machine = l.t("刚才选的那台电脑", "the computer you chose")
	case w.Machine == "":
		machine = l.t("配对这个账号时选的那台电脑", "the computer chosen when this account was paired")
	}
	// The browser the site is driven in, said in plain words (the product's name once, in parentheses): Persona's
	// runs share that browser's sign-ins and cookies with the user's own tabs in it, so what the user does there is
	// what the runs see. Another browser (Chrome) keeps its own.
	browserName := l.t("Persona 控制的那个浏览器", "the browser Persona controls")
	browserFirst := browserName
	// egoOnly warns off another browser: ego lite keeps its own sign-ins, so a check passed in Chrome does not count
	// there. Said only for ego lite: with another backend the borrowed browser may be Chrome itself.
	egoOnly := ""
	if w.Backend == "" || w.Backend == "ego" {
		browserFirst = l.t(browserName+"（ego lite）", browserName+" (ego lite)")
		egoOnly = l.t("要在这个浏览器里做，在 Chrome 等你自己的浏览器里验证可能不管用。",
			" Do it in that browser: passing the check in your own browser such as Chrome may not count.")
	}
	// that is the computer again, in a later sentence.
	that := l.t("那台电脑", "that computer")
	if w.Local {
		that = l.t("这台电脑", "this computer")
	}
	recheck := recheckButton(l, w.Pairing)
	// later is what happens next by itself: a paired account is tried again on its own, a pairing is not.
	later := l.t("不用处理，稍后会自动再试", "nothing to do; it is tried again later on its own")
	blocked := l.t("所以现在读不到、也发不出", "so nothing can be read or sent")
	if pairing {
		later = l.t("过一会儿再点"+recheck+"试一次", "tap "+recheck+" again in a while")
		blocked = l.t("所以没能配对", "so it could not be paired")
	}
	p := problem{Code: code}
	if w.Provider == geminiapp.Name {
		if gp, ok := geminiAppProblem(l, code, label, blocked, later); ok {
			gp.Code = code
			return gp, true
		}
	}
	if w.Provider == gemininative.Name {
		if gp, ok := geminiNativeProblem(l, code, label, blocked, later); ok {
			gp.Code = code
			return gp, true
		}
	}
	switch {
	case code == provider.CodeHumanCheck:
		p.NeedsUser, p.Recheck = true, true
		p.Short = l.t("被 "+site.gate+" 的人机验证拦住了", "stopped by "+site.gate+"'s human check")
		p.What = l.t(site.gate+" 怀疑是机器人在访问，暂时拦住了 "+label+"，"+blocked+"。",
			site.gate+" suspects a robot is visiting and is holding "+label+" back for now, "+blocked+".")
		p.Do = l.t("请到"+machine+"上，打开 "+browserFirst+"，在里面打开 "+site.host+"，按页面提示完成"+site.check+"；做完回来点"+recheck+"。"+egoOnly,
			"Go to "+machine+", open "+browserFirst+", open "+site.host+" in it and complete "+site.check+" as the page asks; then come back and tap "+recheck+"."+egoOnly)
	case code == provider.CodeDriveAccess:
		// Google AI Studio keeps its chats in the account's Google Drive, which only its owner can allow it.
		p.NeedsUser, p.Recheck = true, w.Browser
		p.Short = l.t("还没允许访问 Google Drive", "Google Drive not allowed")
		p.What = l.t(label+" 已经登录，但这个 Google 账号还没允许 AI Studio 访问 Google Drive；AI Studio 的对话都存在 Drive 里，"+blocked+"。",
			label+" is signed in, but this Google account has not allowed AI Studio to use Google Drive, where AI Studio keeps its chats, "+blocked+".")
		p.Do = l.t("请到"+machine+"上，在 "+browserFirst+"里打开 aistudio.google.com 的 History（历史）页，在弹出的「Allow Drive access」里点「Allow access」并按 Google 的提示同意；做完回来点"+recheck+"。"+egoOnly,
			"Go to "+machine+", open aistudio.google.com's History page in "+browserFirst+", tap Allow access in the \"Allow Drive access\" prompt and agree as Google asks; then come back and tap "+recheck+"."+egoOnly)
	case code == provider.CodeAuthFailed && w.Browser:
		p.NeedsUser, p.Recheck = true, true
		p.Short = l.t("那台电脑上没有登录", "signed out on that computer")
		p.What = l.t(label+" 在"+machine+"上没有登录，或者登录已经过期。",
			label+" is not signed in on "+machine+", or its sign-in expired.")
		p.Do = l.t("请到"+machine+"上，在 "+browserFirst+"里打开 "+site.host+" 重新登录；登好后点"+recheck+"。",
			"Go to "+machine+", open "+site.host+" in "+browserFirst+" and sign in again; then tap "+recheck+".")
	case code == provider.CodeAuthFailed && w.Provider == grokBot && !pairing:
		p.NeedsUser = true
		p.Short = l.t("登录失效", "signed out")
		p.What = l.t("Grok Bot 的登录已经失效。", "Grok Bot's sign-in is no longer valid.")
		p.Do = l.t("请在这个账号页点「重新登录」。", "Tap \"Sign in again\" on this account's page.")
	case code == provider.CodeAuthFailed:
		p.NeedsUser = true
		p.Short = l.t("密钥失效了", "the key no longer works")
		p.What = l.t(label+" 不认这个密钥（可能填错、过期或被撤销）。", label+" does not accept this key (mistyped, expired or revoked).")
		p.Do = l.t("到对方网站复制一个新的密钥，把这个账号移除后重新添加。", "Copy a new key from the service, then remove this account and add it again.")
		if pairing {
			p.Do = l.t("请检查后重新填写，再点"+recheck+"。", "Check it, enter it again and tap "+recheck+".")
		}
	case code == protocol.ReasonAccountMismatch:
		// The credential still works, but for another remote account than the one paired (another Google account
		// signed in in that browser, a key of someone else's account): nothing is read or sent until it is fixed.
		p.NeedsUser, p.Recheck = true, w.Browser
		p.Short = l.t("登录的是另一个账号", "signed in as another account")
		p.What = l.t(label+" 的凭据现在登录的是另一个账号，需要重新登录或重新配对。",
			label+"'s credential is now signed in as another account; sign in again or pair it again.")
		if w.Browser {
			p.Do = l.t("请到"+machine+"上，在 "+browserFirst+"里打开 "+site.host+"，用配对时的那个账号重新登录，再点"+recheck+"；要改用现在这个账号，就把这个账号移除后重新配对。",
				"Go to "+machine+", open "+site.host+" in "+browserFirst+" and sign in with the account it was paired as, then tap "+recheck+"; to use the account signed in now, remove this account and pair it again.")
		} else {
			p.Do = l.t("请用原来的账号重新登录；要改用另一个账号，就把这个账号移除后重新添加。",
				"Sign in again with the original account; to use another account, remove this one and add it again.")
		}
	case code == provider.CodeBrowserBusy && w.Browser:
		p.Recheck = true
		if w.Offline {
			p.Short = l.t("那台电脑不在线", "that computer is offline")
			p.What = l.t(machine+"现在不在线，没法通过它的浏览器访问 "+label+"。", machine+" is offline, so "+label+" cannot be reached through its browser.")
			p.Do = l.t("请确认"+that+"开着、联着网，Persona 在上面运行；连上后会自动再试，也可以点"+recheck+"。",
				"Make sure that computer is on, online and running Persona; it is tried again on its own once it is back, or tap "+recheck+".")
			if pairing {
				p.Do = l.t("请确认"+that+"开着、联着网，Persona 在上面运行，然后再点"+recheck+"。",
					"Make sure that computer is on, online and running Persona, then tap "+recheck+" again.")
			}
			break
		}
		p.Short = l.t("浏览器正忙或超时", "browser is busy or timed out")
		if w.Online {
			p.What = l.t(machine+"现在在线，但它的浏览器刚才正忙或脚本执行超时，没来得及回应 "+label+"。",
				machine+" is online, but its browser was busy or timed out before answering "+label+".")
		} else {
			p.What = l.t(machine+"上的浏览器刚才正忙或脚本执行超时，没来得及回应 "+label+"。",
				"The browser on "+machine+" was busy or timed out before answering "+label+".")
		}
		p.Do = l.t("多半是其他账号或任务正在使用浏览器，稍等几秒点"+recheck+"，或等后台自动重试。",
			"Another account or task was likely using the browser; wait a few seconds and tap "+recheck+", or let it retry on its own.")
		if pairing {
			p.Do = l.t("多半是浏览器正在处理别的页面，稍等几秒再点"+recheck+"试一次。",
				"The browser was likely busy with another page; wait a few seconds and tap "+recheck+" again.")
		}
	case code == provider.CodeBrowserBusy:
		p.Recheck = true
		p.Short = l.t("浏览器正忙或超时", "browser is busy or timed out")
		p.What = l.t("电脑上的浏览器刚才正忙或响应超时，没来得及回应 "+label+"。",
			"The browser on that computer was busy or timed out before answering "+label+".")
		p.Do = l.t("稍等几秒点"+recheck+"再试一次，或等后台自动重试。", "Wait a few seconds and tap "+recheck+", or let it retry on its own.")
	case code == provider.CodeNetworkError && w.Browser:
		p.Recheck = true
		p.Short = l.t("连不上那台电脑", "cannot reach that computer")
		p.What = l.t("连不上"+machine+"，没法通过它的浏览器访问 "+label+"。", "Cannot reach "+machine+", so "+label+" cannot be reached through its browser.")
		p.Do = l.t("请确认"+that+"开着、联着网，Persona 在上面运行；连上后会自动再试，也可以点"+recheck+"。",
			"Make sure that computer is on, online and running Persona; it is tried again on its own once it is back, or tap "+recheck+".")
		if pairing {
			p.Do = l.t("请确认"+that+"开着、联着网，Persona 在上面运行，然后再点"+recheck+"。",
				"Make sure that computer is on, online and running Persona, then tap "+recheck+" again.")
		}
		switch {
		case w.Local && w.Offline:
			// The standalone driver's own computer is never "offline": what is missing is the browser program.
			p.NeedsUser = true
			p.Short = l.t("这台电脑上没有可用的浏览器", "no browser to borrow on this computer")
			p.What = l.t("这台电脑上用不了 "+browserFirst+"，所以访问不了 "+label+"。",
				browserFirst+" is not available on this computer, so "+label+" cannot be reached.")
			p.Do = l.t("请在这台电脑上装好并打开它，然后点"+recheck+"。", "Install and open it on this computer, then tap "+recheck+".")
		case w.Offline:
			p.Short = l.t("那台电脑不在线", "that computer is offline")
			p.What = l.t(machine+"现在不在线，没法通过它的浏览器访问 "+label+"。", machine+" is offline, so "+label+" cannot be reached through its browser.")
		case w.Online && !w.Ready:
			p.Short = l.t("浏览器还没就绪", "browser not ready")
			p.What = l.t(machine+"现在在线，但它的浏览器暂时还没就绪，没法访问 "+label+"。",
				machine+" is online, but its browser is not ready yet to reach "+label+".")
			p.Do = l.t("请确认"+that+"上的浏览器已打开，稍等几秒再点"+recheck+"。",
				"Make sure the browser on "+that+" is running, wait a few seconds and tap "+recheck+".")
		case w.Online:
			p.Short = l.t("浏览器暂时没响应", "browser did not respond")
			p.What = l.t(machine+"现在在线，但刚才通过它的浏览器访问 "+label+" 时连接中断或超时。",
				machine+" is online, but the browser request to "+label+" was interrupted or timed out.")
			p.Do = l.t("多半是刚才网络波动或浏览器正忙；点"+recheck+"再试一次，或等后台自动重试。",
				"Most likely a brief hiccup or a busy browser; tap "+recheck+" to try again, or let it retry on its own.")
			if pairing {
				p.Do = l.t("多半是刚才网络波动或浏览器正忙；稍等几秒再点"+recheck+"试一次。",
					"Most likely a brief hiccup or a busy browser; wait a few seconds and tap "+recheck+" again.")
			}
		}
	case code == provider.CodeNetworkError:
		p.Short = l.t("连不上服务", "cannot reach the service")
		p.What = l.t("连不上 "+label+" 的服务器。", "Cannot reach "+label+"'s servers.")
		p.Do = l.t("多半是网络波动，"+strings.TrimPrefix(later, "不用处理，")+"。", "Most likely a network hiccup; "+later+".")
	case code == provider.CodeRateLimited:
		p.Short = l.t("对方限流", "rate limited")
		p.What = l.t(label+" 说请求太多，暂时限流了。", label+" says there were too many requests and is limiting them for now.")
		p.Do = l.t(later+"。", later+".")
	case code == provider.CodeModelUnavailable:
		p.Short = l.t("找不到或切不到指定模型", "model unavailable")
		p.What = l.t(label+" 没能切换到指定的模型（这个账号可能没有该模型，或页面未能选中），所以没有发出去，也没有改用别的模型。",
			label+" could not switch to the requested model (it may not be offered on this account, or the page did not select it), so nothing was sent and no fallback model was used.")
		p.Do = l.t("请打开账号页点「刷新可用模型」确认可用模型名，再重试。",
			"Open the account page, tap Refresh models to check the available names, and try again.")
	case code == provider.CodeCodexMode:
		p.NeedsUser = true
		p.Short = l.t("页面停在 Codex 模式", "the page is in Codex mode")
		p.What = l.t("chatgpt.com 的页面停在 Codex 模式，没能切回 ChatGPT，所以什么都没输入、也没有发出去。",
			"The chatgpt.com page is in Codex mode and would not switch to ChatGPT, so nothing was typed or sent.")
		p.Do = l.t("请在"+browserFirst+"里打开 chatgpt.com，用左上角的模式切换选「ChatGPT」，然后再试一次。",
			"Open chatgpt.com in "+browserFirst+", choose ChatGPT in the mode switch at the top left, and try again.")
	case code == provider.CodeProNotOffered:
		p.Short = l.t("这个账号没有 Pro 档", "no Pro on this account")
		p.What = l.t("这个 ChatGPT 账号的模型选择器里，思考强度滑杆没有 Pro 这一档，所以什么都没输入、也没有改用别的档位发出去。",
			"The effort slider in this ChatGPT account's model picker has no Pro stop, so nothing was typed, and it was not sent at another effort.")
		p.Do = l.t("请确认登录的是有 Pro 的账号或工作区，或者换一个模型再发。",
			"Check that the account or workspace signed in there has Pro, or send with another model.")
	case code == provider.CodePageConfirm:
		p.NeedsUser = true
		p.Short = l.t("要你先在网页上确认一次", "confirm once on the page")
		p.What = l.t("chatgpt.com 弹出了一个要你本人确认的提示（用 Pro 时是「Pro 的使用额度消耗速度更快」），确认之前它不会把消息发出去。Ensemble 没有替你点。",
			"chatgpt.com shows a dialog only you can answer (with Pro: that Pro uses your allowance faster) and does not send the message before that. Ensemble did not click it for you.")
		p.Do = l.t("请在"+browserFirst+"里打开 chatgpt.com，选同一个模型手动发一条，在弹窗里点「知道了」；输入框里如果还留着这条消息，先删掉。然后看看会话里有没有这条消息，没有再重发。",
			"Open chatgpt.com in "+browserFirst+", send something by hand with the same model and click \"Got it\" in the dialog; if this message is still in the box, delete it first. Then check the conversation, and send this message again only if it is not there.")
	case code == provider.CodeNoPendingAction:
		p.Short = l.t("没有待确认卡片", "no pending action")
		p.What = l.t(label+" 这个会话页面上当前没有待确认的操作卡片（可能已被处理或已消失）。",
			"There is no active confirmation card on this "+label+" session page (it may already have been handled).")
		p.Do = l.t("请先读取会话最新状态确认进展。", "Read the session's latest messages to check its progress.")
	case code == provider.CodeFingerprintMismatch:
		p.Short = l.t("确认卡片已变化", "confirmation card changed")
		p.What = l.t(label+" 页面上的待确认卡片在执行前发生了变化，为防止误操作已自动中止点击。",
			"The pending confirmation card on "+label+" changed before clicking, so execution was aborted to prevent a mis-click.")
		p.Do = l.t("请重新探测当前待确认卡片并核对最新命令后再操作。", "Inspect the current pending card again and verify the latest command before retrying.")
	case code == provider.CodeNotFound:
		p.Short = l.t("找不到", "not found")
		p.What = l.t(label+" 上找不到要找的内容（可能已删除，或这个账号下还没有）。", label+" has nothing at that address (deleted, or not made yet).")
		p.Do = l.t("确认它在 "+label+" 里还在；没问题就不用处理。", "Check it is still there in "+label+"; otherwise nothing to do.")
	case code == provider.CodeUpstreamError || code == provider.CodeBadResponse || code == provider.CodeUnavailable ||
		code == provider.CodeRequestFailed || code == "SYNC_FAILED":
		p.Recheck = w.Browser
		p.Short = l.t("对方出错", "the service failed")
		p.What = l.t(label+" 那边出错了，或者页面没有按预期回答。", label+" failed, or its page did not answer as expected.")
		p.Do = l.t("稍后会自动再试；一直这样的话点"+recheck+"看看。", "It is tried again later on its own; if it keeps happening, tap "+recheck+".")
		if !w.Browser || pairing {
			p.Do = l.t(later+"。", later+".")
		}
	default:
		// An unknown code stays out of the words (it is in Code, and in the logs).
		p.Short = l.t("出了点问题", "something went wrong")
		p.What = l.t(label+" 那边出了点问题。", label+" ran into a problem.")
		p.Do = l.t(later+"。", later+".")
	}
	if p.Do != "" && p.Do[0] >= 'a' && p.Do[0] <= 'z' {
		p.Do = strings.ToUpper(p.Do[:1]) + p.Do[1:] // an English sentence built from a clause
	}
	return p, true
}

// problemError is a failure already said in words (reason answers its text).
type problemError struct {
	p    problem
	text string
}

func (e *problemError) Error() string { return e.text }

// explain turns err into its words when it carries a provider's code (a pairing or a send the provider refused),
// and leaves it as it is otherwise.
func explain(l lang, err error, w place) error {
	code := protocol.ReasonOf(err)
	if code == "" || !providerCode(code) {
		return err
	}
	p, _ := problemOf(l, code, w)
	return &problemError{p: p, text: p.Text(l)}
}

func providerCode(code string) bool {
	switch code {
	case provider.CodeAuthFailed, provider.CodeRateLimited, provider.CodeNotFound, provider.CodeUnavailable,
		provider.CodeBadResponse, provider.CodeNetworkError, provider.CodeBrowserBusy, provider.CodeUpstreamError,
		provider.CodeRequestFailed, provider.CodeHumanCheck, provider.CodeModelUnavailable,
		provider.CodeCodexMode, provider.CodeProNotOffered, provider.CodePageConfirm,
		provider.CodeNoPendingAction, provider.CodeFingerprintMismatch, protocol.ReasonAccountMismatch, provider.CodeDriveAccess:
		return true
	}
	return false
}

// asProblem is err's words, when it has them.
func asProblem(err error) (*problemError, bool) {
	var pe *problemError
	return pe, errors.As(err, &pe)
}

// placer finds where accounts live for one answer: the computers are asked for (browser.machines, a call to
// another computer) at most once, and only for an account that has an error to explain.
type placer struct {
	space    *core.Space
	drv      browser.Driver
	machines []browser.Machine
	asked    bool
}

func newPlacer(space *core.Space, drv browser.Driver) *placer { return &placer{space: space, drv: drv} }

type placerKey struct{}

// placerFor is the placer an action put in ctx for the view it draws next (so the computers are asked once for
// both), or a new one.
func placerFor(ctx context.Context, space *core.Space, drv browser.Driver) *placer {
	if pl, ok := ctx.Value(placerKey{}).(*placer); ok && pl.space == space {
		return pl
	}
	return newPlacer(space, drv)
}

// of is where acct lives, to say code in words; for no code the words are not needed, and nothing is looked up.
func (pl *placer) of(ctx context.Context, acct protocol.Account, code string) place {
	w := basicPlace(acct)
	if !w.Browser || code == "" {
		return w
	}
	id, backend := pl.space.AccountMachine(ctx, acct.AccountID)
	w.MachineID = id
	w.Backend = backend
	if id != "" {
		pl.name(ctx, &w, id)
	}
	return w
}

// name fills in computer id's display name ("" when it has none or is not listed: its id is never shown), whether
// it is online, offline or this computer, and its backend.
func (pl *placer) name(ctx context.Context, w *place, id string) {
	if pl.drv == nil {
		return
	}
	if w.MachineID == "" {
		w.MachineID = id
	}
	if pl.drv.Name() == "ego" || id == "local" {
		// The standalone driver's own browser: the computer club runs on.
		w.Local = true
	}
	if !pl.asked {
		pl.asked = true
		pl.machines, _ = pl.drv.Machines(ctx)
	}
	for _, m := range pl.machines {
		if m.MachineID != id {
			continue
		}
		if w.Backend == "" {
			w.Backend = m.Backend
		}
		if m.Name != id {
			w.Machine = m.Name
		}
		w.Online = m.Online
		w.Ready = m.Ready
		w.Offline = !m.Online
		return
	}
}

// basicPlace is where acct lives without looking its computer up (a list row's few words do not name it).
func basicPlace(acct protocol.Account) place {
	_, ok := browserProviderLabel(acct.Provider)
	return place{Provider: acct.Provider, Browser: ok}
}

// The pairing pages a failed pairing's words send the user back to, by their button: 「添加」 on the key page
// (pairView), 「检查登录并添加」 on the browser one (browserPairView), and Gemini's discovery / multi-account add
// buttons.
const (
	pairKey            = "key"
	pairBrowser        = "browser"
	pairGeminiDiscover = "gemini_discover"
	pairGeminiRefind   = "gemini_refind"
	pairGeminiAdd      = "gemini_add"
)

// pairPlace is where a browser pairing on rawChoice (the machine field) would have lived.
func (a *accounts) pairPlace(ctx context.Context, providerName, rawChoice string) place {
	return a.pairPlaceMode(ctx, providerName, rawChoice, pairBrowser)
}

func (a *accounts) pairPlaceMode(ctx context.Context, providerName, rawChoice, mode string) place {
	cred := parseMachineChoice(rawChoice)
	w := place{Provider: providerName, Browser: true, Pairing: mode, Backend: cred.Backend}
	if cred.MachineID != "" {
		newPlacer(nil, a.browser).name(ctx, &w, cred.MachineID)
	}
	return w
}

// recheck is 「重新检查」: a high-priority sync now (bounded safely below Persona Hub's 20s ui.action timeout), then the
// account as it is after it, in words.
func (a *accounts) recheck(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	answer := func(note, tone string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = clipRunes(note, wire.StringMost), tone
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
	}
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	pl := newPlacer(space, a.browser)
	ctx = context.WithValue(ctx, placerKey{}, pl)
	acct, err := space.Account(ctx, st.Account)
	if err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	if acct.Status == protocol.AccountPaused {
		// A paused account is not synced: nothing was checked.
		return answer(l.t("这个账号已暂停同步，没有检查：先在下面点「恢复同步」。", "This account is paused, so nothing was checked: resume it first."), wire.ToneCaution)
	}
	syncCtx, cancel := withUIBrowserTimeout(ctx)
	err = space.RecheckAccount(syncCtx, st.Account)
	cancel()
	if err != nil {
		if code := protocol.ReasonOf(err); code != "" && providerCode(code) {
			p, _ := problemOf(l, code, pl.of(ctx, acct, code))
			return answer(l.t("暂时没检查完。", "Could not finish checking. ")+p.Text(l), wire.ToneCaution)
		}
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	if acct, err = space.Account(ctx, st.Account); err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	p, ok := problemOf(l, acct.LastError, pl.of(ctx, acct, acct.LastError))
	if !ok {
		return answer(l.t("检查过了，已经恢复正常，最新的对话也拉下来了", "Checked: working again, and the latest chats are in"), wire.TonePositive)
	}
	return answer(l.t("检查过了，还没好。", "Checked; still not working. ")+p.Text(l), wire.ToneCaution)
}

// needsLiveScreen reports whether code requires the user to act in the browser on a remote bound computer (human
// verification / CAPTCHA or re-sign-in). Persona's extension UI protocol restricts LinkComponent and ActionResult
// open_url to https://, persona://settings/extensions/<own-id> and inbox_item's source URL (rejecting /screen/<id>
// and persona://screen/<id>), so the UI gives clear Live Screen navigation guidance and a one-tap action to bring
// the verification/sign-in page to front in that computer's browser first.
func needsLiveScreen(code string, w place) bool {
	if !w.Browser || w.Local || w.MachineID == "" {
		return false
	}
	return code == provider.CodeHumanCheck || code == provider.CodeAuthFailed || code == provider.CodeDriveAccess
}

// recheckButton returns the quoted button title the user taps after fixing a problem (on the account page or on a
// pairing page).
func recheckButton(l lang, pairing string) string {
	switch pairing {
	case pairKey:
		return l.t("「添加」", "\"Add\"")
	case pairBrowser:
		return l.t("「检查登录并添加」", "\"Check sign-in and add\"")
	case pairGeminiDiscover:
		return l.t("「查找已登录的 Google 账号」", "\"Find signed-in Google accounts\"")
	case pairGeminiRefind:
		return l.t("「重新查找」", "\"Find again\"")
	case pairGeminiAdd:
		return l.t("「添加所选账号」", "\"Add selected\"")
	default:
		return l.t("「重新检查」", "\"Check again\"")
	}
}

// liveScreenItems renders the Live Screen status/guidance row (and, on the account page when the bound computer is
// online, a one-tap button that opens and focuses the site in that computer's browser). Never emits raw machine_id
// or non-https/unsupported open URLs.
func liveScreenItems(l lang, keySuffix, code string, w place, showOpenButton bool) []wire.Component {
	if !needsLiveScreen(code, w) {
		return nil
	}
	isAuth := code == provider.CodeAuthFailed
	comp := l.t("绑定电脑", "the bound computer")
	compShort := comp
	if w.Machine != "" {
		comp = l.t("「"+w.Machine+"」", "\""+w.Machine+"\"")
		compShort = l.t("「"+clipRunes(w.Machine, 14)+"」", "\""+clipRunes(w.Machine, 14)+"\"")
	}
	recheck := recheckButton(l, w.Pairing)
	switch {
	case w.Online:
		title := l.t("去"+comp+"实时屏幕完成验证", "Open "+comp+" Live Screen to verify")
		btnTitle := l.t("在"+compShort+"打开验证页", "Open check page on "+compShort)
		if isAuth {
			title = l.t("去"+comp+"实时屏幕重新登录", "Open "+comp+" Live Screen to sign in")
			btnTitle = l.t("在"+compShort+"打开登录页", "Open sign-in page on "+compShort)
		}
		items := []wire.Component{{
			Type:     "row",
			Key:      "live-screen-" + keySuffix,
			Icon:     "tv",
			Title:    title,
			Subtitle: l.t("前往 Persona「机器」›"+comp+"›「查看屏幕」进入实时屏幕操作，完成后回来点"+recheck, "Open Machines › "+comp+" › View Screen in Persona to finish in the browser, then tap "+recheck),
			Badge:    &wire.Badge{Text: l.t("在线", "Online"), Tone: wire.TonePositive},
		}}
		if showOpenButton {
			items = append(items, wire.Component{
				Type:   "button",
				Key:    "open-browser-" + keySuffix,
				Title:  btnTitle,
				Action: &wire.Action{ID: actOpenBrowserVerify},
			})
		}
		return items
	case w.Offline:
		return []wire.Component{{
			Type:     "row",
			Key:      "live-screen-" + keySuffix,
			Icon:     "tv",
			Title:    l.t(comp+"当前离线，暂时无法查看实时屏幕", comp+" is offline; Live Screen is unavailable"),
			Subtitle: l.t("请先确认那台电脑开机并连上 Persona，再从「机器」›"+comp+"›「查看屏幕」处理", "Make sure that computer is on and connected to Persona, then open Machines › "+comp+" › View Screen"),
			Badge:    &wire.Badge{Text: l.t("离线", "Offline"), Tone: wire.ToneCaution},
		}}
	default:
		return []wire.Component{{
			Type:     "row",
			Key:      "live-screen-" + keySuffix,
			Icon:     "tv",
			Title:    l.t("需前往绑定电脑的实时屏幕处理", "Finish on the bound computer's Live Screen"),
			Subtitle: l.t("确认那台电脑在线后，从 Persona「机器」页进入对应电脑的「查看屏幕」完成操作，再回来点"+recheck, "Once that computer is online, open View Screen from Persona's Machines page, finish there, and tap "+recheck),
			Badge:    &wire.Badge{Text: l.t("未在线", "Not online"), Tone: wire.ToneNeutral},
		}}
	}
}

// brokenBrowserNextSubtitle enriches the home page's "Needs you" next-step row when the top broken account is a
// browser-backed account blocked by human verification or sign-in, naming the bound computer's Live Screen path.
func brokenBrowserNextSubtitle(l lang, acct protocol.Account, w place) string {
	p, ok := problemOf(l, acct.LastError, w)
	if !ok {
		return problemWords(l, acct) + l.t(" 点这里打开它。", " Tap to open it.")
	}
	if !needsLiveScreen(acct.LastError, w) {
		return problemWords(l, acct) + l.t(" 点这里打开它。", " Tap to open it.")
	}
	comp := l.t("绑定电脑", "the bound computer")
	if w.Machine != "" {
		comp = l.t("「"+w.Machine+"」", "\""+w.Machine+"\"")
	}
	if w.Online {
		action := l.t("打开验证页", "open the check page")
		if acct.LastError == provider.CodeAuthFailed {
			action = l.t("打开登录页", "open the sign-in page")
		}
		return p.Short + l.t("：点这里可在"+comp+action+"，或直接到「机器」›"+comp+"›「查看屏幕」处理。",
			": tap here to "+action+" on "+comp+", or go to Machines › "+comp+" › View Screen.")
	}
	if w.Offline {
		return p.Short + l.t("："+comp+"当前离线，点这里查看详情。", ": "+comp+" is offline; tap to open it.")
	}
	return p.Short + l.t("：点这里查看实时屏幕处理指引。", ": tap to view Live Screen steps.")
}

// openBrowserVerify opens and focuses the service's page in the bound computer's browser so the user immediately sees
// the verification or sign-in page when entering Persona's Live Screen.
func (a *accounts) openBrowserVerify(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	answer := func(note, tone string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = clipRunes(note, wire.StringMost), tone
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
	}
	space, err := a.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	pl := newPlacer(space, a.browser)
	ctx = context.WithValue(ctx, placerKey{}, pl)
	acct, err := space.Account(ctx, st.Account)
	if err != nil {
		return answer(reason(l, err, ""), wire.ToneDanger)
	}
	code := acct.LastError
	if code == "" {
		code = provider.CodeHumanCheck
	}
	w := pl.of(ctx, acct, code)
	if !w.Browser || w.MachineID == "" {
		return answer(l.t("这个账号不需要在电脑浏览器里操作", "This account does not use a computer browser"), wire.ToneCaution)
	}
	if w.Offline {
		comp := l.t("那台电脑", "that computer")
		if w.Machine != "" {
			comp = l.t("「"+w.Machine+"」", "\""+w.Machine+"\"")
		}
		return answer(l.t(comp+"现在不在线，无法打开浏览器页面。请先确认它开机并连上 Persona",
			comp+" is offline now and cannot open the browser page. Make sure it is on and connected to Persona"), wire.ToneCaution)
	}
	openCtx, cancel := withUIBrowserTimeout(ctx)
	err = space.OpenAccountBrowser(openCtx, acct.AccountID)
	cancel()
	if err != nil {
		tone := wire.ToneDanger
		if protocol.ReasonOf(err) == provider.CodeBrowserBusy {
			tone = wire.ToneCaution
		}
		return answer(reason(l, explain(l, err, w), ""), tone)
	}
	site := siteOf(l, acct.Provider)
	host := site.host
	if host == "" {
		host = providerName(l, acct.Provider)
	}
	if w.Local {
		return answer(l.t("已在这台电脑的浏览器里打开 "+host+"，完成后回来点「重新检查」",
			"Opened "+host+" in this computer's browser; tap Check again when done"), wire.TonePositive)
	}
	comp := l.t("绑定电脑", "the bound computer")
	if w.Machine != "" {
		comp = l.t("「"+w.Machine+"」", "\""+w.Machine+"\"")
	}
	return answer(l.t("已在"+comp+"的浏览器里打开 "+host+"。接下来请到 Persona「机器」›"+comp+"›「查看屏幕」完成操作，做完回来点「重新检查」",
		"Opened "+host+" in the browser on "+comp+". Now open Machines › "+comp+" › View Screen in Persona to finish, then tap Check again"), wire.TonePositive)
}

// geminiNativeProblem is gemini_native's own reading of a code: a pasted Google sign-in (possibly several accounts
// in turn) over a protocol that is not public, so a refusal is about those Google accounts, never a browser.
func geminiNativeProblem(l lang, code, label, blocked, later string) (problem, bool) {
	var p problem
	switch code {
	case provider.CodeAuthFailed, "INVALID_CREDENTIAL":
		p.NeedsUser = true
		p.Short = l.t("Google 登录凭据失效了", "the Google sign-in no longer works")
		p.What = l.t(label+" 的 Google 登录凭据被拒绝或读不懂（refresh token 被撤销、OAuth 客户端不对，或账号被要求重新验证），"+blocked+"。",
			label+"'s Google sign-in was refused or could not be read (a revoked refresh token, a wrong OAuth client, or the account must be verified again), "+blocked+".")
		p.Do = l.t("请把这个账号移除后，用新的凭据重新添加；如果 Google 要求验证，先在浏览器里登录那个 Google 账号处理。",
			"Remove this account and add it again with a fresh credential; if Google asks for a verification, sign in to that Google account in a browser first.")
	case provider.CodeRateLimited:
		p.Short = l.t("这批 Google 账号都在歇着", "every Google account of it is resting")
		p.What = l.t(label+" 里所有 Google 账号这个模型的额度都用完了，或刚被 Google 限流，正在歇着。", "Every Google account of "+label+" is out of this model's quota or was just rate-limited, and rests.")
		p.Do = l.t("换个模型（如 Hydrogen），或多加几个副号；"+later+"。", "Pick another model (like Hydrogen), or add more secondary accounts; "+later+".")
	case provider.CodeModelUnavailable:
		p.Short = l.t("回答不是来自所选模型", "the answer did not come from the chosen model")
		p.What = l.t("Gemini 把这次回答降级到了别的模型（或这个账号没有该模型的资格，如 Carbon 需要 Google AI Pro / Ultra），为了不冒充，回答没有收下。",
			"Gemini downgraded this answer to another model (or the account is not entitled to it: Carbon needs Google AI Pro / Ultra); it was not kept rather than passed off.")
		p.Do = l.t("换一个模型再发，或用有资格的账号。", "Send again with another model, or with an entitled account.")
	case "HTTP2_UNAVAILABLE":
		p.NeedsUser = true
		p.Short = l.t("网络出口不支持 HTTP/2", "the network path cannot do HTTP/2")
		p.What = l.t(label+" 要用 HTTP/2 连 Google，但现在的代理或网络出口只给了 HTTP/1.1，"+blocked+"。", label+" needs HTTP/2 to Google, but the proxy or egress in use only gave HTTP/1.1, "+blocked+".")
		p.Do = l.t("换一个支持 HTTP/2（CONNECT 隧道）的代理，或不经代理直连。", "Use a proxy that tunnels (CONNECT) so HTTP/2 works, or go direct.")
	default:
		return problem{}, false
	}
	return p, true
}

// geminiAppProblem is gemini_app's own reading of a code: it runs on this Mac, through Gemini.app and its helper,
// never a key or a browser, so the generic words (a key that no longer works, a computer's browser) would mislead.
func geminiAppProblem(l lang, code, label, blocked, later string) (problem, bool) {
	var p problem
	switch code {
	case provider.CodeAuthFailed:
		p.NeedsUser = true
		p.Short = l.t("Gemini.app 登录的不是这个账号", "Gemini.app is signed in as another account")
		p.What = l.t("这台 Mac 上的 Gemini.app 现在登录的不是这个账号固定的那个 Google 账号（或两处读到的账号不一致），"+blocked+"。",
			"Gemini.app on this Mac is not signed in as the Google account this account is pinned to (or two readings disagree), "+blocked+".")
		p.Do = l.t("请在 Gemini.app 里切回那个账号；要改用现在这个账号，就把这个账号移除后重新添加。",
			"Switch Gemini.app back to that account; to use the account signed in now, remove this account and add it again.")
	case provider.CodeUnavailable:
		p.NeedsUser = true
		p.Short = l.t("这台 Mac 上的 Gemini.app 现在用不了", "Gemini.app on this Mac is not usable now")
		p.What = l.t(label+" 没法驱动 Gemini.app："+"可能是 Gemini.app 没装或没开、辅助程序没授权辅助功能，或 Ensemble 还在扩展沙箱里，"+blocked+"。",
			label+" cannot drive Gemini.app: it may not be installed or open, its helper may lack the accessibility permission, or Ensemble still runs in the extension sandbox, "+blocked+".")
		p.Do = l.t("请确认 Gemini.app 已安装并打开；在 系统设置 › 隐私与安全性 › 辅助功能 里给 gemini-ax-helper 授权；在 Persona 里用时先关掉 Ensemble 的沙箱（personad extension sandbox personal-agent-club off）。",
			"Make sure Gemini.app is installed and open; allow gemini-ax-helper under System Settings › Privacy & Security › Accessibility; under Persona, turn Ensemble's sandbox off first (personad extension sandbox personal-agent-club off).")
	case provider.CodeNotFound:
		p.NeedsUser = true
		p.Short = l.t("项目文件夹不在或没连接", "project folder missing or not connected")
		p.What = l.t("这个账号的项目文件夹不在了，或者没有在 Gemini.app 里连接，"+blocked+"。",
			"This account's project folder is gone or not connected in Gemini.app, "+blocked+".")
		p.Do = l.t("请在 Gemini.app 里连接这个文件夹（或它的上级文件夹）。", "Connect the folder (or a folder above it) in Gemini.app.")
	case provider.CodeBrowserBusy:
		p.Short = l.t("Gemini.app 正忙", "Gemini.app is busy")
		p.What = l.t("Gemini.app 正在处理这个任务，或在等你在 Gemini.app 里确认。", "Gemini.app is working on the task, or waits for you to confirm something in it.")
		p.Do = l.t("等它做完，或到 Gemini.app 里处理确认；"+later+"。", "Wait for it, or answer the confirmation in Gemini.app; "+later+".")
	default:
		return problem{}, false
	}
	return p, true
}
