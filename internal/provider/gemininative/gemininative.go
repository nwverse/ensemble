// Package gemininative is the Gemini App reached directly over its own native protocol (gRPC over HTTP/2 to
// robinfrontend-pa.googleapis.com), in pure Go and with no process of its own: no browser, no Gemini.app, no
// gateway in between. The protocol, model modes and image generation follow gemini-app2api (github.com/ShawTim/
// gemini-app2api, MIT, v1.15.0).
//
// Every turn is a temporary chat: nothing is kept in the Google account's Gemini history, and the club keeps the
// transcript (WantsHistory) and sends the recent turns with each message. That is also what lets one credential
// pool several Google accounts: any of them can answer any turn, so each turn goes to the next account that is not
// resting (round robin), and an account Google refused for quota or sign-in rests (per model for quota) while the
// others carry on. A turn that may have reached Google is never sent again to another account.
//
// The answer must prove it came from the model asked (its resolved mode and attribution): a downgraded or fallback
// answer is refused as MODEL_UNAVAILABLE, never shown as the model's.
//
// Risk: this is not a public API. Google may rate-limit, challenge or suspend an account that uses it; pair a
// secondary account (a family-group member account, not the owner's main one).
package gemininative

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// Name is the provider's name.
const Name = "gemini_native"

// SessionID is the one session an account has: every turn is a temporary chat, the club keeps the transcript.
const SessionID = "chat"

// DefaultModel is the model asked when none is.
const DefaultModel = "gemini-neon"

// ModelSpec is a selectable model: a native mode, and the native tools the turn may use.
type ModelSpec struct {
	ID          string
	Name        string
	Description string
	Mode        Mode
	Aliases     []string
	NativeTools bool // Google Search / YouTube grounding
	ImageGen    bool // Nano Banana: the answer is pictures
}

// Models are what gemini_native offers (gemini-app2api's MODEL_MODES and image generation specs): ModeCategory
// PRO=3 is Gemini 4 Neon, 8 Gemini 4 Carbon (Google AI Pro / Ultra accounts), FAST=1 Gemini 4 Hydrogen; thinking
// level 2 is the normal extended thinking (3, asynchronous Deep Think, is never asked).
var Models = []ModelSpec{
	{ID: "gemini-neon", Name: "Gemini 4 Neon", Description: "512K 上下文，深度思考（默认）",
		Mode: Mode{Category: 3, Thinking: 2, Attribution: "neon"}, Aliases: []string{"neon", "gemini-argon", "pro"}},
	{ID: "gemini-carbon", Name: "Gemini 4 Carbon", Description: "需 Google AI Pro / Ultra",
		Mode: Mode{Category: 8, Thinking: 2, Attribution: "carbon"}, Aliases: []string{"carbon", "ultra"}},
	{ID: "gemini-hydrogen", Name: "Gemini 4 Hydrogen", Description: "快速",
		Mode: Mode{Category: 1, Thinking: 2, Attribution: "hydrogen"}, Aliases: []string{"hydrogen", "fast"}},
	{ID: "gemini-neon-search", Name: "Gemini 4 Neon · 联网", Description: "Neon 加 Google 搜索 / YouTube 原生工具",
		Mode: Mode{Category: 3, Thinking: 2, Attribution: "neon"}, Aliases: []string{"search", "联网", "google search"},
		NativeTools: true},
	{ID: "nano-banana", Name: "Nano Banana 生图", Description: "用这条消息生成图片（Gemini 4 Hydrogen 的原生生图）",
		Mode: Mode{Category: 1, Thinking: 0}, Aliases: []string{"nano banana", "image", "生图", "画图"}, ImageGen: true},
}

// ResolveModel is the model v names (id, name or alias, any case; "" is DefaultModel), ok false for another.
func ResolveModel(v string) (ModelSpec, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		v = DefaultModel
	}
	for _, m := range Models {
		if v == m.ID || v == strings.ToLower(m.Name) || slices.Contains(m.Aliases, v) {
			return m, true
		}
	}
	return ModelSpec{}, false
}

// Options configure the adapter.
type Options struct {
	Client *http.Client
	// Origin, TokenURL and UserinfoURL are Google's; tests point them elsewhere.
	Origin      string
	TokenURL    string
	UserinfoURL string
	// ImageHost is where generated pictures must be ("" is ImageHost); ImageOrigin, for tests, fetches the same
	// path from a local server instead.
	ImageHost   string
	ImageOrigin string
	// ClientID and ClientSecret are the OAuth client of a credential that names none ("": such a credential is
	// refused). Ensemble ships no client of its own.
	ClientID     string
	ClientSecret string
	// MediaDir is where generated pictures are kept; "" keeps none (the answer says so).
	MediaDir string
	// Timeout bounds one turn; 0 is 5 minutes.
	Timeout time.Duration
	Now     func() time.Time
}

// Adapter is the gemini_native provider.
type Adapter struct {
	client       *http.Client
	origin       string
	tokenURL     string
	userinfoURL  string
	imageHost    string
	imageOrigin  string
	clientID     string
	clientSecret string
	mediaDir     string
	timeout      time.Duration
	now          func() time.Time
	tokens       *tokens
	pool         *pool
}

// New is the adapter.
func New(o Options) *Adapter {
	if o.Client == nil {
		o.Client, _ = web.NewClient("")
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Minute
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	or := func(v, d string) string {
		if v = strings.TrimRight(strings.TrimSpace(v), "/"); v != "" {
			return v
		}
		return d
	}
	return &Adapter{client: web.UseClient(o.Client), origin: or(o.Origin, Origin), tokenURL: or(o.TokenURL, TokenURL),
		userinfoURL: or(o.UserinfoURL, UserinfoURL), imageHost: or(o.ImageHost, ImageHost), imageOrigin: or(o.ImageOrigin, ""),
		clientID: strings.TrimSpace(o.ClientID), clientSecret: strings.TrimSpace(o.ClientSecret), mediaDir: o.MediaDir,
		timeout: o.Timeout, now: o.Now, tokens: newTokens(), pool: newPool()}
}

var (
	_ provider.Adapter            = (*Adapter)(nil)
	_ provider.HistoryWanter      = (*Adapter)(nil)
	_ provider.ModelLister        = (*Adapter)(nil)
	_ provider.CredentialPinner   = (*Adapter)(nil)
	_ provider.Provider           = (*Adapter)(nil)
	_ provider.CapabilityDeclarer = (*Adapter)(nil)
	_ provider.Describer          = (*Adapter)(nil)
)

// Capabilities declares what gemini_native offers, exactly the capability interfaces its type has.
func (a *Adapter) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapModels, provider.CapHistory, provider.CapCredentialPin}
}

// Describe is how gemini_native introduces itself.
func (a *Adapter) Describe() provider.Descriptor {
	return provider.Descriptor{Label: "Gemini (native)", Origin: provider.OriginBuiltin}
}

func (a *Adapter) Name() string         { return Name }
func (a *Adapter) Connection() string   { return protocol.ConnectionServer }
func (a *Adapter) WantsHistory() bool   { return true }
func (a *Adapter) SupportsModels() bool { return true }

// CredentialHint says what to paste (no secret in it).
func (a *Adapter) CredentialHint() string {
	return `{"client_id":"…apps.googleusercontent.com","client_secret":"…","refresh_token":"…"}，或多个账号 "accounts":[{"label":"…","refresh_token":"…"}]，或直接粘贴 gemini-app2api 的 state.json`
}

func (a *Adapter) parse(credential string) (Credential, error) {
	return ParseCredential(credential, a.clientID, a.clientSecret)
}

// PinCredential rewrites a pasted credential into Ensemble's own spelling (only what calling Google needs: a
// pasted gemini-app2api state.json loses its API keys and everything else) and binds it to the account it was
// paired as.
func (a *Adapter) PinCredential(credential, externalAccountID string) (string, bool) {
	c, err := a.parse(credential)
	if err != nil {
		return credential, false
	}
	if c.Account == "" {
		c.Account = externalAccountID
	}
	pinned := c.Encode()
	return pinned, pinned != credential
}

// Verify signs every Google account of the credential in (a refresh, never a model turn: nothing billable) and
// names them. A pool is one account of the club; its id is stable over its members.
func (a *Adapter) Verify(ctx context.Context, credential string) (provider.RemoteAccount, error) {
	c, err := a.parse(credential)
	if err != nil {
		return provider.RemoteAccount{}, err
	}
	var ids, emails []string
	for _, s := range c.Accounts {
		tok, err := a.access(ctx, c, s, true)
		if err != nil {
			return provider.RemoteAccount{}, err
		}
		sub, email := a.identity(ctx, tok)
		id := "rt:" + s.id()
		if sub != "" {
			id = "google:" + sub
		}
		ids = append(ids, id)
		emails = append(emails, cmpOr(email, s.Label))
	}
	ext := ids[0]
	if len(ids) > 1 {
		sorted := slices.Clone(ids)
		slices.Sort(sorted)
		ext = "pool:" + Credential{ClientID: c.ClientID, Accounts: slotsOf(sorted)}.fingerprint()
	}
	alias := emails[0]
	if len(emails) > 1 {
		alias = cmpOr(alias, "Google") + " +" + strconv.Itoa(len(emails)-1)
	}
	return provider.RemoteAccount{ExternalAccountID: ext, Alias: alias}, nil
}

func slotsOf(ids []string) []Slot {
	out := make([]Slot, len(ids))
	for i, id := range ids {
		out[i] = Slot{RefreshToken: id}
	}
	return out
}

func cmpOr(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

// ListSessions is the one chat.
func (a *Adapter) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	return []provider.RemoteSession{{ExternalID: SessionID, Title: "Gemini", Kind: protocol.KindMain, CanSend: true,
		Ref: map[string]string{"model": DefaultModel}}}, nil
}

// ListMessages has nothing to read: the club keeps the transcript, Google keeps none (temporary chats).
func (a *Adapter) ListMessages(context.Context, string, provider.SessionRef, provider.ListOptions) (provider.RemotePage, error) {
	return provider.RemotePage{}, nil
}

// ListModels is the models above, the default current.
func (a *Adapter) ListModels(context.Context, string) (provider.ModelCatalog, error) {
	cat := provider.ModelCatalog{Current: DefaultModel}
	for _, m := range Models {
		cat.Models = append(cat.Models, provider.ModelOption{ID: m.ID, Name: m.Name, Description: m.Description,
			Current: m.ID == DefaultModel})
	}
	return cat, nil
}

// PoolStatus is each Google account of credential as the pool sees it now (labels and hashes only).
func (a *Adapter) PoolStatus(credential string) []SlotState {
	c, err := a.parse(credential)
	if err != nil {
		return nil
	}
	ids := make([]string, len(Models))
	for i, m := range Models {
		ids[i] = m.ID
	}
	return a.pool.states(c, ids, a.now())
}

// History bounds: the newest turns that fit, oldest first.
const (
	historyTurns = 200
	historyBytes = 1 << 20
)

// Prompt is the one user text a turn sends: the message alone, or the recent transcript (labeled turns, as
// gemini-app2api flattens a conversation) ending with it.
func Prompt(history []provider.Turn, text string) string {
	var kept []string
	size := len(text)
	for i := len(history) - 1; i >= 0 && len(kept) < historyTurns; i-- {
		t := history[i]
		if strings.TrimSpace(t.Text) == "" {
			continue
		}
		label := "[User]\n"
		if t.Role == protocol.RoleAssistant {
			label = "[Assistant]\n"
		}
		item := label + t.Text
		if size+len(item) > historyBytes {
			break
		}
		size += len(item)
		kept = append(kept, item)
	}
	if len(kept) == 0 {
		return text
	}
	slices.Reverse(kept)
	return "[Conversation]\n" + strings.Join(kept, "\n\n") + "\n\n[User]\n" + text
}

// imagePrompt is a Nano Banana turn's text (gemini-app2api's buildImageGenerationPrompt).
func imagePrompt(text string) string {
	return "Generate an image matching this description:\n\n" + text
}

// ShowOutgoing implements provider.OutgoingShower: an image turn goes out as a prompt around the text, without the
// transcript; any other turn carries the recent transcript.
func (a *Adapter) ShowOutgoing(text, model string, _ bool) (string, string) {
	if spec, ok := ResolveModel(model); ok && spec.ImageGen {
		return imagePrompt(strings.TrimSpace(text)), ""
	}
	return text, provider.HistoryNote
}

func modelUnavailable(cause string) error {
	return &provider.Error{Code: provider.CodeModelUnavailable, Cause: cause}
}

// Send answers one message: through the next Google account of the credential that is not resting, failing over
// to the next only while Google refused the turn outright (quota, sign-in) and never once it may have been taken.
func (a *Adapter) Send(ctx context.Context, credential string, _ provider.SessionRef, msg provider.Outgoing, sc provider.SendContext) (provider.SendResult, error) {
	spec, ok := ResolveModel(msg.Model)
	if !ok {
		return provider.SendResult{}, modelUnavailable("unknown model")
	}
	c, err := a.parse(credential)
	if err != nil {
		return provider.SendResult{}, err
	}
	text := Prompt(sc.History, msg.Text)
	if spec.ImageGen {
		text = imagePrompt(msg.Text)
	}
	if len(text) > maxPromptBytes || !utf8.ValidString(text) {
		return provider.SendResult{}, &provider.Error{Code: "PROMPT_TOO_LARGE"}
	}
	sentAt := a.now().UnixMilli()
	slots, wait := a.pool.order(c, spec.ID, a.now())
	if len(slots) == 0 {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeRateLimited, Retryable: true, RetryAfter: wait,
			Cause: "every account of the pool is resting"}
	}
	req := turnRequest{Text: text, Mode: spec.Mode, NativeTools: spec.NativeTools, ImageGen: spec.ImageGen,
		InstanceID: newInstanceID()}
	var last error
	quota := false
	for _, s := range slots {
		res, tok, err := a.turnOn(ctx, c, s, req, !spec.ImageGen)
		if err == nil {
			a.pool.clear(s, spec.ID)
			return a.answer(ctx, msg, spec, res, tok, sentAt), nil
		}
		te, isTurn := err.(*turnError)
		if !isTurn {
			// The sign-in itself: a refused grant rests the account, anything else (network) stops here.
			if provider.CodeOf(err) == provider.CodeAuthFailed {
				a.pool.rest(s, "", a.now(), CoolAuth)
				last = err
				continue
			}
			return provider.SendResult{}, err
		}
		switch te.Class {
		case failQuota, failQuotaLow:
			d := te.RetryAfter
			if d == 0 {
				d = map[string]time.Duration{failQuota: CoolQuotaExhausted, failQuotaLow: CoolQuotaLow}[te.Class]
			}
			a.pool.rest(s, spec.ID, a.now(), d)
			quota = true
			last = &provider.Error{Code: provider.CodeRateLimited, HTTPStatus: te.HTTPStatus, Retryable: true, RetryAfter: d,
				Cause: "quota: " + te.Cause}
		case failAuth:
			a.pool.rest(s, "", a.now(), CoolAuth)
			last = &provider.Error{Code: provider.CodeAuthFailed, HTTPStatus: te.HTTPStatus}
		default:
			return a.failed(msg, te, sentAt)
		}
		if te.Accepted {
			return a.failed(msg, te, sentAt)
		}
	}
	if quota {
		if wait := a.pool.wait(c, spec.ID, a.now()); wait > 0 {
			return provider.SendResult{}, &provider.Error{Code: provider.CodeRateLimited, Retryable: true, RetryAfter: wait,
				Cause: "every account of the pool is resting"}
		}
	}
	return provider.SendResult{}, last
}

// turnOn runs the turn on one Google account, refreshing its token once when Google refused it.
func (a *Adapter) turnOn(ctx context.Context, c Credential, s Slot, req turnRequest, strict bool) (turnResult, string, error) {
	tok, err := a.access(ctx, c, s, false)
	if err != nil {
		return turnResult{}, "", err
	}
	res, err := a.runTurn(ctx, tok, req, strict)
	if te, ok := err.(*turnError); ok && te.Class == failAuth && !te.Accepted {
		if tok, err = a.access(ctx, c, s, true); err != nil {
			return turnResult{}, "", err
		}
		res, err = a.runTurn(ctx, tok, req, strict)
	}
	return res, tok, err
}

// failed is a turn that did not answer, after the request may have gone: refused outright (an *provider.Error,
// nothing taken) when Google said so before answering, unconfirmed when the answer broke off.
func (a *Adapter) failed(msg provider.Outgoing, te *turnError, sentAt int64) (provider.SendResult, error) {
	switch te.Class {
	case failUnavailable:
		return provider.SendResult{}, &provider.Error{Code: provider.CodeUnavailable, HTTPStatus: te.HTTPStatus, Retryable: true}
	case failDowngrade:
		return provider.SendResult{}, modelUnavailable(te.Cause)
	case failHTTP2:
		return provider.SendResult{}, &provider.Error{Code: "HTTP2_UNAVAILABLE", Cause: te.Cause}
	case failRefused:
		return provider.SendResult{Status: provider.Sent, ExternalID: "u:" + msg.ClientID, Messages: []provider.RemoteMessage{
			userMessage(msg, sentAt),
			{ExternalID: "a:" + msg.ClientID, Role: protocol.RoleSystem, CreateTimeMs: max(a.now().UnixMilli(), sentAt+1),
				Blocks: []protocol.Block{{Type: "status", Status: "refused"}}},
		}}, nil
	case failQuota, failQuotaLow:
		return provider.SendResult{}, &provider.Error{Code: provider.CodeRateLimited, Retryable: true, RetryAfter: te.RetryAfter}
	}
	if !te.Accepted {
		return provider.SendResult{}, &provider.Error{Code: provider.CodeBadResponse, HTTPStatus: te.HTTPStatus, Cause: te.Cause}
	}
	return provider.SendResult{Status: provider.Unconfirmed, Error: "SEND_UNCONFIRMED"}, nil
}

func userMessage(msg provider.Outgoing, at int64) provider.RemoteMessage {
	return provider.RemoteMessage{ExternalID: "u:" + msg.ClientID, Role: protocol.RoleUser,
		Blocks: []protocol.Block{protocol.TextBlock(msg.Text)}, CreateTimeMs: at}
}

// answer is the exchange as the club keeps it: the user's message and Gemini's answer (text, and generated
// pictures saved as local attachments).
func (a *Adapter) answer(ctx context.Context, msg provider.Outgoing, spec ModelSpec, res turnResult, tok string, sentAt int64) provider.SendResult {
	text := res.Text
	if spec.ImageGen {
		text = strings.TrimSpace(placeholders.ReplaceAllString(text, ""))
	}
	var blocks []protocol.Block
	if strings.TrimSpace(text) != "" {
		b := protocol.TextBlock(strings.TrimSpace(text))
		b.Truncated = !res.Completed
		blocks = append(blocks, b)
	}
	missing := 0
	for i, img := range res.Images {
		if i >= maxGeneratedImages {
			break
		}
		path, err := a.saveImage(ctx, tok, img.URL)
		if err != nil {
			missing++
			continue
		}
		blocks = append(blocks, protocol.Block{Type: "attachment", Kind: "image", Name: path})
	}
	if missing > 0 {
		blocks = append(blocks, protocol.TextBlock("（Gemini 生成了 "+strconv.Itoa(missing)+" 张图片，但没能取回保存。）"))
	}
	reply := provider.RemoteMessage{ExternalID: "a:" + msg.ClientID, Role: protocol.RoleAssistant, Blocks: blocks,
		CreateTimeMs: max(a.now().UnixMilli(), sentAt+1)}
	if len(blocks) == 0 {
		reply.Role, reply.Blocks = protocol.RoleSystem, []protocol.Block{{Type: "status", Status: "empty_answer"}}
	}
	return provider.SendResult{Status: provider.Sent, ExternalID: "u:" + msg.ClientID, Model: spec.ID,
		Messages: []provider.RemoteMessage{userMessage(msg, sentAt), reply}}
}
