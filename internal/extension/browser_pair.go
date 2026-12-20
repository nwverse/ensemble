package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser"
)

const (
	pageBrowserPair     = "browser_pair"
	actBrowserPair      = "browser_pair"
	actBrowserDiscover  = "browser_discover"
	fieldMachine        = "machine_id"
	fieldGeminiAccounts = "gemini_accounts"
	// maxDiscoveredGoogle caps discovered Google accounts kept in pageState (<= wire.MultiChoicesMost), and
	// maxDiscoveredBytes caps the JSON payload so v.State always stays safely under wire.StateMost (16 KiB) even
	// alongside a long localized note.
	maxDiscoveredGoogle = 16
	maxDiscoveredBytes  = 4096
)

// uiBatchPairBudget bounds serial multi-account Gemini pairing safely below Persona Hub's 20s ui.action timeout so
// adding several Google accounts sequentially never hits HTTP 502 "扩展返回的界面无法显示" or spawns concurrent
// tabs against ego lite.
var (
	uiBatchPairBudget    = 15 * time.Second
	uiBatchPairMinRemain = 3 * time.Second
)

// discoveredGoogle is one signed-in Google account kept in pageState between discovery and selection.
type discoveredGoogle struct {
	Email    string `json:"e"`
	Name     string `json:"n,omitempty"`
	AuthUser int    `json:"u"`
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// sanitizeDiscovered normalizes emails, removes blank/duplicate entries, clips fields, and caps length so
// pageState stays bounded and wire.FieldKindMultichoice never receives empty or duplicate choices.
func sanitizeDiscovered(in []discoveredGoogle) []discoveredGoogle {
	seen := make(map[string]bool, len(in))
	out := make([]discoveredGoogle, 0, min(len(in), maxDiscoveredGoogle))
	for _, d := range in {
		email := strings.ToLower(strings.TrimSpace(d.Email))
		if email == "" || seen[email] {
			continue
		}
		email = clipRunes(email, 254)
		if seen[email] {
			continue
		}
		seen[email] = true
		idx := d.AuthUser
		if idx < 0 {
			idx = 0
		}
		out = append(out, discoveredGoogle{
			Email:    email,
			Name:     clipRunes(strings.TrimSpace(d.Name), maxDisplayName),
			AuthUser: idx,
		})
		if len(out) >= maxDiscoveredGoogle {
			break
		}
	}
	return out
}

func encodeDiscovered(list []discoveredGoogle) string {
	clean := sanitizeDiscovered(list)
	for len(clean) > 0 {
		b, _ := json.Marshal(clean)
		if len(b) <= maxDiscoveredBytes {
			return string(b)
		}
		clean = clean[:len(clean)-1]
	}
	return ""
}

func decodeDiscovered(raw string) []discoveredGoogle {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var list []discoveredGoogle
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil
	}
	return sanitizeDiscovered(list)
}

func (d discoveredGoogle) label() string {
	email := strings.ToLower(strings.TrimSpace(d.Email))
	name := strings.TrimSpace(d.Name)
	if name == "" || strings.EqualFold(name, email) {
		return email
	}
	if strings.Contains(strings.ToLower(name), email) {
		return name
	}
	return name + " (" + email + ")"
}

var browserProviders = []browser.Site{
	browser.SiteMuse,
	browser.SiteClaudeDuet,
	browser.SiteGeminiTasks,
	browser.SiteGeminiAgent,
	browser.SiteAIStudio,
	browser.SiteDots,
	browser.SiteChatGPTWork,
	browser.SiteChatGPTChat,
	browser.SiteChatGPTCodex,
	browser.SiteClaudeChat,
	browser.SiteClaudeWork,
	browser.SiteClaudeCode,
}

// browserPairView adds an account through a computer's browser: the computer to use and what to do on it first.
// For Gemini, it supports discovering multiple signed-in Google accounts in the same browser and choosing one or more
// to bind independently by email. When browser accounts are switched off in the settings it says so, and where.
func (a *accounts) browserPairView(ctx context.Context, r *ext.UIRequest, l lang, st *pageState) *wire.View {
	name := providerName(l, st.Provider)
	title := l.t("添加 ", "Add ") + name
	site, known := browserSite(st.Provider)
	if !known || !a.available(st.Provider) {
		return unavailableView(l, title, l.t("这类账号要借用电脑上的浏览器，这个功能还没打开。先到 ", "These accounts use a computer's browser, which is switched off. First switch on ")+
			settingsPath(l)+l.t(" 里打开「"+settingBrowser+"」，保存后再回来添加。", " → \""+settingBrowser+"\", save, then come back."))
	}
	v := &wire.View{Title: title}
	var machines []browser.Machine
	var choices []wire.Choice
	if a.browser != nil {
		var err error
		machines, err = a.browser.Machines(ctx)
		if err != nil {
			v.Sections = []wire.Section{{Items: []wire.Component{{Type: "text", Text: l.t("查不到你的电脑：", "Could not list your computers: ") + reason(l, err, "")}}}}
			return v
		}
		for _, m := range machines {
			label := m.Name
			if label == "" {
				label = m.MachineID
			}
			if m.Online {
				label += l.t(" · 在线", " · online")
			} else {
				label += l.t(" · 离线", " · offline")
			}
			choices = append(choices, wire.Choice{Value: m.MachineID + "|" + m.Backend, Title: label})
		}
	}
	host := siteHost(site.AppURL)
	if len(choices) == 0 {
		v.Sections = []wire.Section{{Items: []wire.Component{
			{Type: "empty", Icon: "link", Title: l.t("还没有能用的电脑", "No computer to use yet"),
				Detail: l.t("需要一台已经连上 Persona、并且装好了 Persona 能控制的浏览器（"+browserName+"）的电脑（比如家里的 Mac），在这个浏览器里登录好 ", "You need a computer connected to Persona (your Mac at home, say) with the browser Persona controls ("+browserName+") installed, and ") +
					host + l.t("。弄好后回到这里刷新。", " signed in in it. Then come back and refresh.")},
		}}}
		return v
	}
	selectedMachine := choices[0].Value
	if st.Machine != "" {
		for _, c := range choices {
			if c.Value == st.Machine {
				selectedMachine = c.Value
				break
			}
		}
	}
	selectedPlace := placeFromMachines(st.Provider, selectedMachine, pairBrowser, machines, a.browser)
	if googleMultiAccount(st.Provider) {
		return a.geminiPairView(ctx, r, l, st, title, host, choices, selectedMachine, selectedPlace)
	}
	browserRefZh := "Persona 控制的那个浏览器（" + browserName + "，不是你平时用的其他浏览器）"
	browserRefEn := "the browser Persona controls (" + browserName + ", not another browser you use)"
	if strings.Contains(st.Note, browserName) {
		browserRefZh = "Persona 控制的那个浏览器（不是你平时用的其他浏览器）"
		browserRefEn = "the browser Persona controls (not another browser you use)"
	}
	firstItems := []wire.Component{{Type: "text",
		Text: l.t("在你要用的那台电脑上，打开 "+browserRefZh+"，在里面登录 ", "On the computer you will use, open "+browserRefEn+" and sign in to ") + host +
			l.t("。登录好了再回来，选这台电脑，点「检查登录并添加」。", " in it. Then come back, choose the computer and tap Check sign-in and add.")}}
	if st.Problem != "" {
		firstItems = append(firstItems, liveScreenItems(l, "pair-"+st.Provider, st.Problem, selectedPlace, false)...)
	}
	v.Sections = []wire.Section{
		{Title: l.t("先做这一步", "First"), Items: firstItems},
		{Footer: l.t("Persona 会在这个浏览器里另开一个专用的空间来收发消息，用的就是你在这个浏览器里的登录；密码和登录信息不会离开那台电脑。那台电脑关机或断网时，这个账号会暂时用不了。",
			"Persona reads and writes in a space of its own inside that browser, using your sign-in there; passwords and sign-ins never leave that computer. While it is off or offline, this account cannot be used."),
			Items: []wire.Component{
				{Type: "field", Name: fieldMachine, Label: l.t("用哪台电脑", "Which computer"), Kind: wire.FieldKindChoice, Choices: choices,
					Value: selectedMachine},
				{Type: "field", Name: fieldName, Label: l.t("名字（可不填）", "Name (optional)"), Kind: wire.FieldKindText,
					Detail: l.t("给它起个好认的名字，比如「工作用 ", "A name you will recognize, like \"Work ") + name + l.t("」，以后也能改。", "\"; you can change it later.")},
				{Type: "button", Title: l.t("检查登录并添加", "Check sign-in and add"), Action: &wire.Action{ID: actBrowserPair, Submit: true}},
			}},
	}
	return v
}

func placeFromMachines(providerName, rawChoice, pairing string, machines []browser.Machine, drv browser.Driver) place {
	cred := parseMachineChoice(rawChoice)
	w := place{Provider: providerName, Browser: true, MachineID: cred.MachineID, Backend: cred.Backend, Pairing: pairing}
	if drv != nil && (drv.Name() == "ego" || cred.MachineID == "local") {
		w.Local = true
	}
	for _, m := range machines {
		if m.MachineID != cred.MachineID {
			continue
		}
		if w.Backend == "" {
			w.Backend = m.Backend
		}
		if m.Name != m.MachineID {
			w.Machine = m.Name
		}
		w.Online = m.Online
		w.Ready = m.Ready
		w.Offline = !m.Online
		break
	}
	return w
}

// googleMultiAccount says p's accounts are Google accounts of one browser (/u/<n>), each added on its own from the
// signed-in accounts found there: Gemini, Gemini Agent and Google AI Studio.
func googleMultiAccount(p string) bool {
	return p == providerGemini || p == providerGeminiAgent || p == providerAIStudio
}

// googleAccountPrefix is the ExternalAccountID prefix before the e-mail of p's accounts ("gemini:", "gemini_agent:",
// "aistudio:").
func googleAccountPrefix(p string) string {
	switch p {
	case providerAIStudio:
		return "aistudio:"
	case providerGeminiAgent:
		return "gemini_agent:"
	}
	return "gemini:"
}

// discoverGoogleAccounts finds the Google accounts signed in to the browser as p's site sees them (Gemini Agent's are
// gemini.google.com's, as Gemini's).
func discoverGoogleAccounts(ctx context.Context, p string, drv browser.Driver, machineID, backend string) ([]browser.DiscoveredAccount, error) {
	if p == providerAIStudio {
		return browser.DiscoverAIStudioAccounts(ctx, drv, machineID, backend)
	}
	return browser.DiscoverGeminiAccounts(ctx, drv, machineID, backend)
}

// geminiPairView draws the pairing page of a Google multi-account service (Gemini, AI Studio): pick a computer to
// discover every signed-in Google account in that browser, then select one or more accounts (shown with their Google
// email) to add independently.
func (a *accounts) geminiPairView(ctx context.Context, r *ext.UIRequest, l lang, st *pageState, title, host string, choices []wire.Choice, selectedMachine string, selectedPlace place) *wire.View {
	v := &wire.View{Title: title}
	discovered := decodeDiscovered(st.Discovered)
	// Always persist the sanitized, byte-bounded representation back to pageState.
	st.Discovered = encodeDiscovered(discovered)
	if len(discovered) == 0 {
		// Name browserName at most once per page (noJargon): if st.Note already names it (e.g. a human-check error),
		// keep the step-1 instruction in plain words without repeating the parenthetical.
		browserRefZh := "Persona 控制的那个浏览器（" + browserName + "，不是你平时用的其他浏览器）"
		browserRefEn := "the browser Persona controls (" + browserName + ", not another browser you use)"
		if strings.Contains(st.Note, browserName) {
			browserRefZh = "Persona 控制的那个浏览器（不是你平时用的其他浏览器）"
			browserRefEn = "the browser Persona controls (not another browser you use)"
		}
		step1Items := []wire.Component{{Type: "text",
			Text: l.t("在你要用的那台电脑上，打开"+browserRefZh+"，在里面登录一个或多个 Google 账号并打开 ",
				"On the computer you will use, open "+browserRefEn+", sign in to one or more Google accounts and open ") + host +
				l.t("。登录好了再回来，选这台电脑，点「查找已登录的 Google 账号」。",
					". Then come back, choose the computer and tap Find signed-in Google accounts.")}}
		if st.Problem != "" {
			step1Place := selectedPlace
			step1Place.Pairing = pairGeminiDiscover
			step1Items = append(step1Items, liveScreenItems(l, "pair-"+st.Provider, st.Problem, step1Place, false)...)
		}
		v.Sections = []wire.Section{
			{Title: l.t("先做这一步", "First"), Items: step1Items},
			{Footer: l.t("同一个浏览器里登录的多个 Google 账号会被分别识别，你可以勾选要添加的一个或多个账号，各自独立收发消息、互不串号；密码和登录信息不会离开那台电脑。",
				"Multiple Google accounts signed in to the same browser are detected separately so you can choose one or more to add; each keeps its own chats and sign-in without leaving that computer."),
				Items: []wire.Component{
					{Type: "field", Name: fieldMachine, Label: l.t("用哪台电脑", "Which computer"), Kind: wire.FieldKindChoice, Choices: choices,
						Value: selectedMachine},
					{Type: "button", Title: l.t("查找已登录的 Google 账号", "Find signed-in Google accounts"), Action: &wire.Action{ID: actBrowserDiscover, Submit: true}},
				}},
		}
		return v
	}

	pairedEmails := a.pairedGoogleEmails(ctx, st.Provider)
	rows := make([]wire.Component, 0, len(discovered))
	var unpaired []wire.Choice
	for i, d := range discovered {
		email := strings.ToLower(strings.TrimSpace(d.Email))
		if email == "" {
			continue
		}
		already := pairedEmails[email]
		badge := &wire.Badge{Text: l.t("可添加", "Available"), Tone: wire.ToneNeutral}
		if already {
			badge = &wire.Badge{Text: l.t("已接入", "Added"), Tone: wire.TonePositive}
		} else {
			unpaired = append(unpaired, wire.Choice{Value: email, Title: d.label()})
		}
		rowTitle := strings.TrimSpace(d.Name)
		rowSub := email
		if rowTitle == "" || strings.EqualFold(rowTitle, email) {
			rowTitle = email
			rowSub = l.t("Google 账号", "Google account")
		}
		rows = append(rows, wire.Component{
			Type:     "row",
			Key:      fmt.Sprintf("gacct-%d", i),
			Icon:     "person",
			Title:    rowTitle,
			Subtitle: rowSub,
			Badge:    badge,
		})
	}

	sections := []wire.Section{
		{Title: l.t("已找到的 Google 账号", "Signed-in Google accounts"), Items: rows},
	}
	if st.Provider == providerAIStudio {
		// AI Studio keeps its chats in the account's Google Drive: an account that has not allowed it is refused at
		// add with what to do (DRIVE_ACCESS_REQUIRED), so say it up front.
		sections[0].Footer = l.t("Google AI Studio 把对话存在各自账号的 Google Drive 里：添加前请先在那台电脑的浏览器里打开 aistudio.google.com 的 History（历史）页，按提示点「Allow access」允许它访问 Drive。",
			"Google AI Studio keeps its chats in each account's Google Drive: before adding, open aistudio.google.com's History page in that computer's browser and tap Allow access when it asks for Drive.")
	}
	if st.Problem != "" {
		step2Place := selectedPlace
		if len(unpaired) == 0 {
			step2Place.Pairing = pairGeminiRefind
		} else {
			step2Place.Pairing = pairGeminiAdd
		}
		if screenHelp := liveScreenItems(l, "pair-"+st.Provider, st.Problem, step2Place, false); len(screenHelp) > 0 {
			sections[0].Items = append(sections[0].Items, screenHelp...)
		}
	}

	if len(unpaired) == 0 {
		sections = append(sections, wire.Section{
			Items: []wire.Component{
				{Type: "text", Text: l.t("这个浏览器里找到的 Google 账号都已经添加过了。如果还有其他 Google 账号，先在电脑上的浏览器里登录，再点「重新查找」。",
					"Every Google account found in that browser is already added. Sign in to another Google account in that browser, then tap Find again.")},
				{Type: "field", Name: fieldMachine, Label: l.t("用哪台电脑", "Which computer"), Kind: wire.FieldKindChoice, Choices: choices,
					Value: selectedMachine},
				{Type: "button", Title: l.t("重新查找", "Find again"), Action: &wire.Action{ID: actBrowserDiscover, Submit: true}},
				{Type: "button", Title: l.t("好了", "Done"), Action: &wire.Action{ID: actFinish}},
			},
		})
		v.Sections = sections
		return v
	}

	pickerKind := wire.FieldKindMultichoice
	defaultSelBytes, _ := json.Marshal([]string{unpaired[0].Value})
	pickerVal := string(defaultSelBytes)
	pickerDetail := l.t("可多选：每个选中的 Google 账号都会单独添加，各自保持独立对话和额度。",
		"Select one or more: each chosen Google account is added on its own with separate chats and allowance.")
	if r != nil && r.UIVersion > 0 && r.UIVersion < 6 {
		pickerKind = wire.FieldKindChoice
		pickerVal = unpaired[0].Value
		pickerDetail = l.t("选一个要添加的 Google 账号；添加后再回来继续加其他账号。",
			"Choose one Google account to add; come back afterwards to add another.")
	} else if len(unpaired) == 1 {
		pickerDetail = l.t("勾选后点「添加所选账号」即可绑定这个 Google 账号。",
			"Keep it selected and tap Add selected to connect this Google account.")
	}

	selectItems := []wire.Component{
		{Type: "field", Name: fieldMachine, Label: l.t("用哪台电脑", "Which computer"), Kind: wire.FieldKindChoice, Choices: choices,
			Value: selectedMachine},
		{Type: "field", Name: fieldGeminiAccounts, Label: l.t("选择要添加的 Google 账号", "Choose Google accounts to add"),
			Kind: pickerKind, Choices: unpaired, Value: pickerVal, Detail: pickerDetail},
		{Type: "field", Name: fieldName, Label: l.t("名字（可不填）", "Name (optional)"), Kind: wire.FieldKindText,
			Detail: l.t("只选一个账号时生效；一次选多个账号会自动使用各自的姓名，并在副标题显示完整邮箱，方便区分，以后也能改。",
				"Used when adding one account; adding several at once keeps each account's own name with its full email in the subtitle.")},
		{Type: "button", Title: l.t("添加所选账号", "Add selected"), Action: &wire.Action{ID: actBrowserPair, Submit: true}},
		{Type: "button", Title: l.t("重新查找", "Find again"), Action: &wire.Action{ID: actBrowserDiscover, Submit: true}},
	}
	sections = append(sections, wire.Section{
		Title: l.t("选择要添加的账号", "Choose accounts to add"),
		Footer: l.t("每个 Google 账号会使用各自独立的浏览器标签空间，发消息和同步前都会核对邮箱，不会串号。",
			"Each Google account runs in its own browser tab space and checks its email before reading or sending so accounts never mix."),
		Items: selectItems,
	})
	v.Sections = sections
	return v
}

// pairedGoogleEmails are the Google accounts already added for providerName (Gemini or AI Studio).
func (a *accounts) pairedGoogleEmails(ctx context.Context, providerName string) map[string]bool {
	out := map[string]bool{}
	accts, err := a.accounts(ctx)
	if err != nil {
		return out
	}
	for _, acct := range accts {
		if acct.Provider != providerName {
			continue
		}
		if e := strings.ToLower(strings.TrimSpace(acct.Email)); e != "" {
			out[e] = true
		}
		if e, ok := strings.CutPrefix(strings.TrimSpace(acct.ExternalAccountID), googleAccountPrefix(providerName)); ok {
			if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
				out[e] = true
			}
		}
	}
	return out
}

func (a *accounts) discoverGeminiAction(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	refuse := func(note string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = clipRunes(note, wire.StringMost), wire.ToneDanger
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
	}
	if !a.available(st.Provider) {
		return refuse(l.t("这类账号还没打开：先到 ", "Not switched on: first switch on ") + settingsPath(l) +
			l.t(" 里打开「"+settingBrowser+"」", " → \""+settingBrowser+"\""))
	}
	rawChoice := strings.TrimSpace(r.Values[fieldMachine])
	if rawChoice == "" {
		rawChoice = st.Machine
	}
	cred := parseMachineChoice(rawChoice)
	if cred.MachineID == "" {
		return refuse(l.t("还没选电脑：在「用哪台电脑」里选一台，再试一次", "No computer chosen: choose one, then try again"))
	}
	// If the user switched computers, drop the previous computer's discovered accounts immediately so a failure on
	// the newly chosen computer never leaves stale accounts from the old computer on screen.
	if st.Machine != "" && rawChoice != st.Machine {
		st.Discovered = ""
	}
	st.Machine = rawChoice
	discCtx, cancel := withUIBrowserTimeout(ctx)
	var found []browser.DiscoveredAccount
	err := a.club.WithBrowserGate(discCtx, cred.MachineID, cred.Backend, true, func() error {
		var derr error
		found, derr = discoverGoogleAccounts(discCtx, st.Provider, a.browser, cred.MachineID, cred.Backend)
		return derr
	})
	cancel()
	if err != nil {
		code := provider.CodeOf(err)
		if code == provider.CodeAuthFailed || protocol.ReasonOf(err) == protocol.ReasonNotSignedIn {
			// Signed out: clear any previously discovered list so stale accounts are not shown on screen.
			st.Discovered = ""
			st.Problem = provider.CodeAuthFailed
			site, _ := browserSite(st.Provider)
			return refuse(l.t("那台电脑上 Persona 控制的浏览器里还没登录好 ", "The browser Persona controls on that computer is not signed in to ") + siteHost(site.AppURL) +
				l.t("：先在那个浏览器里登录 Google 账号，再回来点「查找已登录的 Google 账号」",
					": sign in to your Google account in that browser first, then come back and tap Find signed-in Google accounts"))
		}
		if code == provider.CodeHumanCheck || code == provider.CodeAuthFailed {
			st.Problem = code
		}
		mode := pairGeminiDiscover
		if len(decodeDiscovered(st.Discovered)) > 0 {
			mode = pairGeminiRefind
		}
		p, _ := problemOf(l, code, a.pairPlaceMode(ctx, st.Provider, rawChoice, mode))
		return refuse(p.Text(l))
	}
	disc := make([]discoveredGoogle, 0, len(found))
	for _, f := range found {
		disc = append(disc, discoveredGoogle{Email: f.Email, Name: f.Name, AuthUser: f.AuthUser})
	}
	st.Discovered = encodeDiscovered(disc)
	clean := decodeDiscovered(st.Discovered)
	st.NoteTone = wire.TonePositive
	st.Note = clipRunes(l.t(fmt.Sprintf("找到 %d 个已登录的 Google 账号，勾选要添加的账号即可", len(clean)),
		fmt.Sprintf("Found %s; select the ones to add", plural(len(clean), "signed-in Google account"))), wire.StringMost)
	return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
}

func parseSelectedGeminiAccounts(raw string, discovered []discoveredGoogle) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	choices := make([]wire.Choice, 0, len(discovered))
	for _, d := range discovered {
		if e := strings.ToLower(strings.TrimSpace(d.Email)); e != "" {
			choices = append(choices, wire.Choice{Value: e, Title: d.label()})
		}
	}
	if strings.HasPrefix(raw, "[") {
		if len(choices) > 0 {
			return wire.MultiValue(raw, choices)
		}
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	return []string{strings.ToLower(raw)}, nil
}

type groupedErr struct {
	msg    string
	emails []string
}

func formatGroupedErrors(l lang, errs []groupedErr) string {
	emailSep := l.t("、", ", ")
	colon := l.t("：", ": ")
	parts := make([]string, 0, len(errs))
	namedBrowser := false
	for _, g := range errs {
		msg := g.msg
		if namedBrowser {
			msg = strings.ReplaceAll(msg, "（"+browserName+"）", "")
			msg = strings.ReplaceAll(msg, " ("+browserName+")", "")
		} else if strings.Contains(msg, browserName) {
			namedBrowser = true
		}
		parts = append(parts, strings.Join(g.emails, emailSep)+colon+msg)
	}
	return strings.Join(parts, l.t("；", "; "))
}

func (a *accounts) pairGeminiSelection(ctx context.Context, r *ext.UIRequest, l lang, st pageState) (*wire.ActionResult, error) {
	refuse := func(note string) (*wire.ActionResult, error) {
		st.Note, st.NoteTone = clipRunes(note, wire.StringMost), wire.ToneDanger
		return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
	}
	rawChoice := strings.TrimSpace(r.Values[fieldMachine])
	if rawChoice == "" {
		rawChoice = st.Machine
	}
	baseCred := parseMachineChoice(rawChoice)
	if baseCred.MachineID == "" {
		return refuse(l.t("还没选电脑：在「用哪台电脑」里选一台，再试一次", "No computer chosen: choose one, then try again"))
	}
	// If the user switched computers after discovery, do not bind the old computer's accounts onto the new one.
	if st.Machine != "" && rawChoice != st.Machine {
		st.Machine = rawChoice
		st.Discovered = ""
		return refuse(l.t("你刚换了另一台电脑，请先点「查找已登录的 Google 账号」重新检测这台电脑上的账号",
			"You switched computers; tap Find signed-in Google accounts first to check the accounts on this computer"))
	}
	customName := strings.TrimSpace(r.Values[fieldName])
	if len(utf16.Encode([]rune(customName))) > maxDisplayName {
		return refuse(l.t(fmt.Sprintf("名字太长了：最多 %d 个字，请删短一点", maxDisplayName), fmt.Sprintf("The name is too long: at most %d characters", maxDisplayName)))
	}
	discovered := decodeDiscovered(st.Discovered)
	selected, err := parseSelectedGeminiAccounts(r.Values[fieldGeminiAccounts], discovered)
	if err != nil {
		return refuse(l.t("没认出选中的 Google 账号，请重新查找后再选", "Could not read the selected Google accounts; find them again"))
	}
	if len(selected) == 0 {
		return refuse(l.t("还没选 Google 账号：请先勾选至少一个要添加的账号", "No Google account chosen: select at least one account to add"))
	}
	// Normalize and deduplicate selected emails while keeping the user's chosen order.
	unique := make([]string, 0, len(selected))
	seenSel := make(map[string]bool, len(selected))
	for _, rawEmail := range selected {
		email := strings.ToLower(strings.TrimSpace(rawEmail))
		if email == "" || seenSel[email] {
			continue
		}
		seenSel[email] = true
		unique = append(unique, email)
	}
	if len(unique) == 0 {
		return refuse(l.t("还没选 Google 账号：请先勾选至少一个要添加的账号", "No Google account chosen: select at least one account to add"))
	}
	idxByEmail := map[string]int{}
	for _, d := range discovered {
		idxByEmail[strings.ToLower(strings.TrimSpace(d.Email))] = d.AuthUser
	}
	type addOutcome struct {
		email string
		acct  protocol.Account
		err   error
	}
	// Multi-account batch add runs strictly serially (never spawning concurrent tabs against the same browser, which
	// trips Google /sorry anti-bot checks and overloads ego lite) with AsyncSync=true so initial syncs drain
	// asynchronously and staggered in the background. A total deadline budget keeps the action safely inside Persona
	// Hub's 20s ui.action timeout; any remaining accounts stay selectable for one more tap.
	asyncSync := len(unique) > 1
	batchDeadline := time.Now().Add(uiBatchPairBudget)
	results := make([]addOutcome, 0, len(unique))
	deferred := 0
	for i, email := range unique {
		if i > 0 && uiBatchPairBudget > 0 && time.Until(batchDeadline) < uiBatchPairMinRemain {
			deferred = len(unique) - i
			break
		}
		cred := browser.Credential{
			MachineID:    baseCred.MachineID,
			Backend:      baseCred.Backend,
			AccountEmail: email,
		}
		if idx, ok := idxByEmail[email]; ok {
			v := idx
			cred.AuthUser = &v
		}
		name := ""
		if len(unique) == 1 {
			name = customName
		}
		var acct protocol.Account
		p := protocol.AddAccountParams{
			Provider:    st.Provider,
			Credential:  browser.EncodeCredential(cred),
			DisplayName: name,
			AsyncSync:   asyncSync,
		}
		callCtx := ctx
		var cancel context.CancelFunc
		if uiBatchPairBudget > 0 {
			remain := time.Until(batchDeadline)
			if remain <= 0 {
				deferred = len(unique) - i
				break
			}
			callCtx, cancel = context.WithTimeout(ctx, remain)
		}
		err := call(callCtx, a.club, protocol.MethodClubAccountsAdd, p, &acct)
		if cancel != nil {
			cancel()
		}
		results = append(results, addOutcome{email: email, acct: acct, err: err})
	}

	var added []protocol.Account
	var errGroups []groupedErr
	errIndex := map[string]int{}
	var pairPlace place
	pairPlaceLoaded := false
	for _, res := range results {
		if res.err != nil {
			if !pairPlaceLoaded {
				pairPlace = a.pairPlaceMode(ctx, st.Provider, rawChoice, pairGeminiAdd)
				pairPlaceLoaded = true
			}
			if why := protocol.ReasonOf(res.err); why == provider.CodeHumanCheck || why == provider.CodeAuthFailed {
				if st.Problem == "" || why == provider.CodeHumanCheck {
					st.Problem = why
				}
			}
			msg := reason(l, explain(l, res.err, pairPlace), "")
			if gi, ok := errIndex[msg]; ok {
				errGroups[gi].emails = append(errGroups[gi].emails, res.email)
			} else {
				errIndex[msg] = len(errGroups)
				errGroups = append(errGroups, groupedErr{msg: msg, emails: []string{res.email}})
			}
			continue
		}
		added = append(added, res.acct)
	}
	st.Machine = rawChoice
	if len(added) == 0 {
		if len(errGroups) == 0 && deferred > 0 {
			return refuse(l.t("电脑上的浏览器刚才正忙或响应超时，这次还没来得及添加所选账号；请稍等几秒再点「添加所选账号」",
				"The browser on that computer was busy or timed out before adding the selected accounts; wait a few seconds and tap Add selected again"))
		}
		return refuse(formatGroupedErrors(l, errGroups))
	}
	if len(added) == 1 && len(errGroups) == 0 && deferred == 0 {
		return a.added(ctx, r, added[0]), nil
	}
	var namesList []string
	for _, acct := range added {
		namesList = append(namesList, accountTitleWithEmail(l, acct))
	}
	note := l.t(fmt.Sprintf("已添加 %d 个账号：%s。对话正在后台错峰同步，稍后可在「Agents」页看到", len(added), strings.Join(namesList, "、")),
		fmt.Sprintf("Added %s: %s. Chats are syncing staggered in the background and will appear on Agents shortly", plural(len(added), "account"), strings.Join(namesList, ", ")))
	st.NoteTone = wire.TonePositive
	if deferred > 0 {
		note += l.t(fmt.Sprintf("；还有 %d 个所选账号未及处理，再点一次「添加所选账号」即可继续添加", deferred),
			fmt.Sprintf("; %s left to add—tap Add selected once more to continue", plural(deferred, "selected account")))
		st.NoteTone = wire.ToneCaution
	}
	if len(errGroups) > 0 {
		note += l.t("；以下未能添加：", "; could not add: ") + formatGroupedErrors(l, errGroups)
		st.NoteTone = wire.ToneCaution
	}
	st.Note = clipRunes(note, wire.StringMost)
	return &wire.ActionResult{View: a.view(ctx, r, st), Toast: st.Note}, nil
}

func parseMachineChoice(raw string) browser.Credential {
	raw = strings.TrimSpace(raw)
	mid, backend, _ := strings.Cut(raw, "|")
	return browser.Credential{MachineID: strings.TrimSpace(mid), Backend: strings.TrimSpace(backend)}
}

func browserProviderLabel(p string) (string, bool) {
	s, ok := browserSite(p)
	return s.Label, ok
}

func browserSite(p string) (browser.Site, bool) {
	for _, s := range browserProviders {
		if s.Provider == p {
			return s, true
		}
	}
	return browser.Site{}, false
}

func (a *accounts) pairBrowserAccount(ctx context.Context, providerName, rawChoice, displayName string) (protocol.Account, error) {
	cred := parseMachineChoice(rawChoice)
	if cred.MachineID == "" {
		return protocol.Account{}, protocol.Invalid("choose a computer")
	}
	var acct protocol.Account
	p := protocol.AddAccountParams{
		Provider:    providerName,
		Credential:  browser.EncodeCredential(cred),
		DisplayName: strings.TrimSpace(displayName),
	}
	pairCtx, cancel := withUIBrowserTimeout(ctx)
	err := call(pairCtx, a.club, protocol.MethodClubAccountsAdd, p, &acct)
	cancel()
	if err != nil {
		return protocol.Account{}, err
	}
	return acct, nil
}
