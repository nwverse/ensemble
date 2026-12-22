package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf16"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
)

// The entry_settings contribution (persona's schema/extension/entry_settings.schema.json): every paired account's
// settings, as its account page has them, for the Persona assistant's persona_settings
// (extension.personal-agent-club.<account>[.<field>]). The hub calls entry_settings.list to show them and entry_settings.update
// only after the owner approved exactly that change on the phone; no club_* tool reaches these calls (they are the
// hub's namespace, not the connector's). A change goes through club.accounts.update, the page's own path, so its
// checks and side effects are the page's: stepping Assistant control down to Off, Read or Confirm revokes the
// account's follow leases, and Off or Read its always-allow leases, as on the page.
//
// Turning on Auto takes two confirmations, as on the page: the list names that option in second_confirmations with the
// page's own risk text, the hub shows two cards one after the other and says so in second_confirmed. A hub that does
// not do so (it never names the field) is refused; one card is never enough.

const (
	// EntrySettingsNamespace is the hub's calls' namespace, EntrySettingsContribution the manifest's item.
	EntrySettingsNamespace    = "entry_settings"
	EntrySettingsContribution = "accounts"

	entrySettingsList   = "list"
	entrySettingsUpdate = "update"

	fieldPaused = "paused"
)

// Error codes of the entry settings calls (entry_settings.schema.json's EntrySettingsErrorCode).
const (
	codeEntryNotFound = "not_found"
	codeEntryStale    = "stale_revision"
	codeEntryInvalid  = "invalid"
)

type entrySettingsListParams struct {
	Contribution string `json:"contribution"`
	Locale       string `json:"locale,omitempty"`
	// SecondConfirmation: this hub shows two cards for the options in second_confirmations.
	SecondConfirmation bool `json:"second_confirmation,omitempty"`
}

// secondConfirmation is one option the owner has to confirm on two cards, with what they agree to.
type secondConfirmation struct {
	Field   string `json:"field"`
	Value   string `json:"value"`
	Message string `json:"message"`
}

type entrySettingsUpdateParams struct {
	Contribution string                     `json:"contribution"`
	Entry        string                     `json:"entry"`
	Revision     string                     `json:"revision"`
	Values       map[string]json.RawMessage `json:"values"`
	// SecondConfirmed are the fields whose new value the owner confirmed on two cards: the hub's word, which no
	// argument of the assistant's reaches.
	SecondConfirmed []string `json:"second_confirmed,omitempty"`
}

// entrySetting is one account as the hub lists it. Schema is written in the page's order.
type entrySetting struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Revision string          `json:"revision"`
	Schema   json.RawMessage `json:"schema"`
	Values   map[string]any  `json:"values"`
	// SecondConfirmations are only for a hub that asked for them: an older one refuses a key it does not know.
	SecondConfirmations []secondConfirmation `json:"second_confirmations,omitempty"`
}

type entrySettings struct {
	club      *core.Club
	runtimeOn *atomic.Bool
}

// entrySettingsHandler is the entry_settings namespace's handler.
func entrySettingsHandler(club *core.Club, runtimeOn *atomic.Bool) ext.Handler {
	s := &entrySettings{club: club, runtimeOn: runtimeOn}
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if c := ext.Contribution(params); c != EntrySettingsContribution {
			return nil, ext.NoContribution(c)
		}
		switch method {
		case entrySettingsList:
			var p entrySettingsListParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, entryError(codeEntryInvalid, err.Error())
			}
			return s.list(ctx, lang(p.Locale), p.SecondConfirmation)
		case entrySettingsUpdate:
			var p entrySettingsUpdateParams
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, entryError(codeEntryInvalid, err.Error())
			}
			return s.update(ctx, p)
		}
		return nil, ext.UnknownMethod(EntrySettingsNamespace + "." + method)
	}
}

func (s *entrySettings) runtimeEnabled() bool { return s.runtimeOn == nil || s.runtimeOn.Load() }

func (s *entrySettings) space(ctx context.Context) (*core.Space, error) {
	return s.club.Space(ctx, core.DefaultSpace)
}

func (s *entrySettings) list(ctx context.Context, l lang, twice bool) (map[string]any, error) {
	space, err := s.space(ctx)
	if err != nil {
		return nil, err
	}
	status, err := space.Status(ctx)
	if err != nil {
		return nil, err
	}
	entries := []entrySetting{}
	for _, acct := range status.Accounts {
		e := s.entry(l, space, acct)
		if twice {
			e.SecondConfirmations = []secondConfirmation{{Field: fieldControl, Value: string(core.ControlAuto), Message: autoRiskText(l)}}
		}
		entries = append(entries, e)
	}
	return map[string]any{"entries": entries}, nil
}

// entryValues are an account's settings as the page shows them.
func entryValues(acct protocol.Account, models bool) map[string]any {
	control, _ := core.ParseControl(acct.AssistantControl)
	v := map[string]any{
		fieldName:             acct.DisplayName,
		fieldPaused:           acct.Status == protocol.AccountPaused,
		fieldControl:          string(control),
		fieldAssistantBackend: acct.AssistantBackend,
		fieldInbox:            !acct.InboxOff,
	}
	if acct.Quota != nil {
		v[fieldQuotaDisplay] = quotaDisplayValue(acct)
	}
	if models {
		v[fieldDefaultModel] = acct.DefaultModel
	}
	return v
}

// entryRevision changes whenever any value the hub shows changes.
func entryRevision(values map[string]any) string {
	raw, _ := json.Marshal(values) // map keys are sorted
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

type schemaChoice struct {
	Const string `json:"const"`
	Title string `json:"title"`
}

type schemaProp struct {
	Name        string         `json:"-"`
	Type        string         `json:"type"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	OneOf       []schemaChoice `json:"oneOf,omitempty"`
	MinLength   *int           `json:"minLength,omitempty"`
	MaxLength   *int           `json:"maxLength,omitempty"`
}

// orderedSchema writes {"type":"object","properties":{…}} with the properties in the order given.
func orderedSchema(props []schemaProp) json.RawMessage {
	var b strings.Builder
	b.WriteString(`{"type":"object","properties":{`)
	for i, p := range props {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(p.Name)
		body, _ := json.Marshal(p)
		b.Write(name)
		b.WriteByte(':')
		b.Write(body)
	}
	b.WriteString(`}}`)
	return json.RawMessage(b.String())
}

func intp(n int) *int { return &n }

func (s *entrySettings) entry(l lang, space *core.Space, acct protocol.Account) entrySetting {
	models := space.SupportsModels(acct.Provider)
	var controls []schemaChoice
	for _, c := range controlChoices(l, "") {
		controls = append(controls, schemaChoice{Const: c.Value, Title: c.Title})
	}
	props := []schemaProp{
		{Name: fieldName, Type: "string", Title: l.t("名称", "Name"), MinLength: intp(1), MaxLength: intp(maxDisplayName)},
		{Name: fieldPaused, Type: "boolean", Title: l.t("暂停同步", "Paused"),
			Description: l.t("暂停后不再拉取它的新对话，也不能给它发消息", "Paused: no new chats are fetched and nothing can be sent")},
		{Name: fieldControl, Type: "string", Title: l.t("助手指挥", "Assistant control"), OneOf: controls,
			Description: l.t("Persona 助手能不能用这个账号：关闭（看不到）、只读、可代发（每次发之前在手机上问你）、持续跟进（有效租约内的对话）、直接放行（开启要在手机上确认两次；只有 Persona 明确允许自动确认时才免逐次询问；额度、未确认发送、单对话频率和仓库强制确认护栏仍然有效）。降到关闭、只读或可代发会撤销这个账号的跟进租约",
				"May the Persona assistant use this account: Off (it does not see it), Read, Confirm (asks you before each send), Follow (chats with an active lease), Auto (turning it on takes two confirmations on the phone; the per-write question is skipped only when Persona explicitly allows automatic confirmation; allowance, unconfirmed-send, burst-limit and repository confirmation guards stay on). Stepping down to Off, Read or Confirm revokes the account's follow leases")},
		{Name: fieldAssistantBackend, Type: "boolean", Title: l.t("主助手", "Main assistant"),
			Description: l.t("让这个账号自己当你的助手：开启后可以在 Persona 对话里选它来聊天", "Make the account itself your assistant: once on, you can pick it in Persona's chats")},
		{Name: fieldInbox, Type: "boolean", Title: l.t("进收件箱", "In the Inbox"),
			Description: l.t("这个账号的对话是否进 Persona 的收件箱", "Whether this account's chats go to Persona's Inbox")},
	}
	if acct.Quota != nil {
		var choices []schemaChoice
		for _, c := range quotaDisplayChoices(l, acct) {
			choices = append(choices, schemaChoice{Const: c.Value, Title: c.Title})
		}
		props = append(props, schemaProp{Name: fieldQuotaDisplay, Type: "string", Title: l.t("头像上的额度", "Allowance on the avatar"), OneOf: choices})
	}
	if models {
		props = append(props, schemaProp{Name: fieldDefaultModel, Type: "string", Title: l.t("默认模型", "Default model"), MaxLength: intp(128),
			Description: l.t("留空沿用页面当前模型", "Empty follows the page's current model")})
	}
	values := entryValues(acct, models)
	return entrySetting{ID: acct.AccountID, Title: clipRunes(accountTitle(l, acct), 120), Revision: entryRevision(values),
		Schema: orderedSchema(props), Values: values}
}

func entryError(code, msg string) error { return &ext.Error{Code: code, Message: msg} }

func (s *entrySettings) update(ctx context.Context, p entrySettingsUpdateParams) (map[string]any, error) {
	l := lang("")
	space, err := s.space(ctx)
	if err != nil {
		return nil, err
	}
	acct, err := space.Account(ctx, p.Entry)
	if err != nil {
		return nil, entryError(codeEntryNotFound, "no such account")
	}
	models := space.SupportsModels(acct.Provider)
	if entryRevision(entryValues(acct, models)) != p.Revision {
		return nil, entryError(codeEntryStale, "the account changed since it was read")
	}
	if len(p.Values) == 0 {
		return nil, entryError(codeEntryInvalid, "nothing to change")
	}
	patch := map[string]any{"account_id": acct.AccountID}
	// Decode through pointers so JSON null cannot silently become false or empty text.
	str := func(k string) (string, error) {
		var v *string
		if err := json.Unmarshal(p.Values[k], &v); err != nil || v == nil {
			return "", entryError(codeEntryInvalid, k+" must be text")
		}
		return strings.TrimSpace(*v), nil
	}
	boolean := func(k string) (bool, error) {
		var v *bool
		if err := json.Unmarshal(p.Values[k], &v); err != nil || v == nil {
			return false, entryError(codeEntryInvalid, k+" must be true or false")
		}
		return *v, nil
	}
	for k := range p.Values {
		switch k {
		case fieldName:
			name, err := str(k)
			if err != nil {
				return nil, err
			}
			if name == "" || len(utf16.Encode([]rune(name))) > maxDisplayName {
				return nil, entryError(codeEntryInvalid, fmt.Sprintf("the name must be 1 to %d characters", maxDisplayName))
			}
			patch["display_name"] = name
		case fieldPaused:
			v, err := boolean(k)
			if err != nil {
				return nil, err
			}
			patch["paused"] = v
		case fieldControl:
			v, err := str(k)
			if err != nil {
				return nil, err
			}
			level, err := core.ParseControl(v)
			if err != nil || v == "" {
				return nil, entryError(codeEntryInvalid, "assistant_control must be off, read, confirm, follow or auto")
			}
			if level == core.ControlAuto && core.Control(acct.AssistantControl) != core.ControlAuto && !slices.Contains(p.SecondConfirmed, fieldControl) {
				return nil, entryError(codeEntryInvalid, "Auto needs two confirmations on the phone, and this Persona server showed only one. Nothing was saved. Ask the user to update the Persona server, or to choose Auto on the account's own page, which asks twice")
			}
			patch["assistant_control"] = string(level)
		case fieldAssistantBackend:
			on, err := boolean(k)
			if err != nil {
				return nil, err
			}
			if on && !s.runtimeEnabled() {
				return nil, entryError(codeEntryInvalid, l.t("现在开不了：先在 Ensemble 的设置里打开「"+settingRuntime+"」",
					"Cannot be switched on: first switch on \""+settingRuntime+"\" in Ensemble's settings"))
			}
			patch["assistant_backend"] = on
		case fieldInbox:
			v, err := boolean(k)
			if err != nil {
				return nil, err
			}
			patch["inbox"] = v
		case fieldQuotaDisplay:
			v, err := str(k)
			if err != nil {
				return nil, err
			}
			ok := false
			for _, c := range quotaDisplayChoices(l, acct) {
				ok = ok || c.Value == v
			}
			if !ok {
				return nil, entryError(codeEntryInvalid, "quota_display must be one of the choices listed")
			}
			patch["quota_display"] = v
		case fieldDefaultModel:
			if !models {
				return nil, entryError(codeEntryInvalid, "this service does not support choosing a model")
			}
			v, err := str(k)
			if err != nil {
				return nil, err
			}
			m, err := core.ValidateModelName(v)
			if err != nil {
				return nil, entryError(codeEntryInvalid, "default_model must be a single-line name of at most 128 characters, or empty")
			}
			patch["default_model"] = m
		default:
			return nil, entryError(codeEntryInvalid, "there is no setting "+k)
		}
	}
	if err := call(core.WithOwnerConfirmedSetting(ctx), s.club, protocol.MethodClubAccountsUpdate, patch, nil); err != nil {
		return nil, err
	}
	after, err := space.Account(ctx, acct.AccountID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"entry": s.entry(l, space, after)}, nil
}
