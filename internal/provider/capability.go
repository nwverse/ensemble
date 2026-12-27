package provider

import (
	"regexp"
	"slices"
)

// Provider is the core interface every agent source implements: who an account is (Verify), its sessions
// (ListSessions), their messages (ListMessages) and a send into one (Send). Everything else an agent source can do
// is an optional capability: a small interface of its own (QuotaReader, SessionCreator, ModelLister, …) named by a
// Capability, which the core discovers with As. Adapter is the same interface under its older name.
//
// docs/plugins.md describes the interfaces, how a provider is registered (in-process, or as an out-of-process
// plugin through internal/plugin), and the security boundary between a provider and Ensemble's gates.
type Provider = Adapter

// Capability names one optional capability interface. The names are stable: they are what an out-of-process plugin
// declares in its handshake (pluginsdk), what docs/plugins.md lists, and what Describe reports.
type Capability string

// The capabilities. The comment after each is the interface that carries it.
const (
	CapQuota             Capability = "quota"              // QuotaReader
	CapBoxState          Capability = "box_state"          // BoxStater (+ BoxStateSupporter)
	CapComputer          Capability = "computer"           // ComputerRunner
	CapConfirmSend       Capability = "confirm_send"       // SendConfirmer
	CapLiveState         Capability = "live_state"         // LiveStater
	CapTurnState         Capability = "turn_state"         // TurnStater
	CapTools             Capability = "tools"              // ToolCaller
	CapInterrupt         Capability = "interrupt"          // Interrupter
	CapStart             Capability = "start"              // SessionCreator (+ StartSupporter)
	CapStartOptions      Capability = "start_options"      // SessionCreatorWithOptions
	CapModels            Capability = "models"             // ModelLister (+ ModelSupporter)
	CapPendingActions    Capability = "pending_actions"    // PendingActionHandler
	CapHistory           Capability = "history"            // HistoryWanter
	CapStoredTexts       Capability = "stored_texts"       // StoredTextsWanter
	CapCredentialRefresh Capability = "credential_refresh" // CredentialRefresher
	CapCredentialPin     Capability = "credential_pin"     // CredentialPinner
	CapCredentialForget  Capability = "credential_forget"  // CredentialForgetter
	CapWatch             Capability = "watch"              // Watcher
	CapDeviceLogin       Capability = "device_login"       // DeviceLogin
	CapMachine           Capability = "machine"            // MachineBound
	CapBrowserOpen       Capability = "browser_open"       // BrowserOpener
	CapBrowserMachines   Capability = "browser_machines"   // BrowserMachineLister
	CapIdleTabs          Capability = "idle_tabs"          // IdleTabCloser
	CapRepos             Capability = "repos"              // RepoMounter
	CapMCPRead           Capability = "mcp_read"           // MCPConnectorReader
	CapMCPSettings       Capability = "mcp_settings"       // MCPSettingsOpener
	CapMCPPair           Capability = "mcp_pair"           // MCPAutoPairer
	CapUnread            Capability = "unread"             // UnreadClearer (+ UnreadSupporter)
	CapSiblings          Capability = "entry_siblings"     // EntrySiblings
	CapMachines          Capability = "cloud_machines"     // MachineReader
)

// CapabilityInfo describes one capability.
type CapabilityInfo struct {
	Capability Capability
	// Interface is the Go interface that carries it, in this package.
	Interface string
	// InProcessOnly says only a provider compiled into Ensemble may have it: it drives the owner's browser or
	// computers, reaches the credential store, or decides a gate's key. An out-of-process plugin that declares it is
	// refused the capability (docs/plugins.md "Security boundary").
	InProcessOnly bool
	// implemented says whether a has the interface (a type assertion).
	implemented func(a Adapter) bool
}

func has[T any](a Adapter) bool { _, ok := a.(T); return ok }

// catalog is every capability, in a stable order.
var catalog = []CapabilityInfo{
	{CapQuota, "QuotaReader", false, has[QuotaReader]},
	{CapBoxState, "BoxStater", false, has[BoxStater]},
	{CapComputer, "ComputerRunner", true, has[ComputerRunner]},
	{CapConfirmSend, "SendConfirmer", false, has[SendConfirmer]},
	{CapLiveState, "LiveStater", false, has[LiveStater]},
	{CapTurnState, "TurnStater", false, has[TurnStater]},
	{CapTools, "ToolCaller", false, has[ToolCaller]},
	{CapInterrupt, "Interrupter", false, has[Interrupter]},
	{CapStart, "SessionCreator", false, has[SessionCreator]},
	{CapStartOptions, "SessionCreatorWithOptions", false, has[SessionCreatorWithOptions]},
	{CapModels, "ModelLister", false, has[ModelLister]},
	{CapPendingActions, "PendingActionHandler", true, has[PendingActionHandler]},
	{CapHistory, "HistoryWanter", false, has[HistoryWanter]},
	{CapStoredTexts, "StoredTextsWanter", true, has[StoredTextsWanter]},
	{CapCredentialRefresh, "CredentialRefresher", false, has[CredentialRefresher]},
	{CapCredentialPin, "CredentialPinner", true, has[CredentialPinner]},
	{CapCredentialForget, "CredentialForgetter", true, has[CredentialForgetter]},
	{CapWatch, "Watcher", true, has[Watcher]},
	{CapDeviceLogin, "DeviceLogin", true, has[DeviceLogin]},
	{CapMachine, "MachineBound", true, has[MachineBound]},
	{CapBrowserOpen, "BrowserOpener", true, has[BrowserOpener]},
	{CapBrowserMachines, "BrowserMachineLister", true, has[BrowserMachineLister]},
	{CapIdleTabs, "IdleTabCloser", true, has[IdleTabCloser]},
	{CapRepos, "RepoMounter", true, has[RepoMounter]},
	{CapMCPRead, "MCPConnectorReader", false, has[MCPConnectorReader]},
	{CapMCPSettings, "MCPSettingsOpener", true, has[MCPSettingsOpener]},
	{CapMCPPair, "MCPAutoPairer", true, has[MCPAutoPairer]},
	{CapUnread, "UnreadClearer", false, has[UnreadClearer]},
	// A sibling entry is another provider's account the club adds on its own, bound to this account's credential.
	{CapSiblings, "EntrySiblings", true, has[EntrySiblings]},
	// Its answers become rows of Persona's cloud servers, so which services give them is the manifest's to say.
	{CapMachines, "MachineReader", true, has[MachineReader]},
}

// Catalog is every capability Ensemble knows, in a stable order.
func Catalog() []CapabilityInfo { return slices.Clone(catalog) }

// Lookup is the capability named c.
func Lookup(c Capability) (CapabilityInfo, bool) {
	i := slices.IndexFunc(catalog, func(ci CapabilityInfo) bool { return ci.Capability == c })
	if i < 0 {
		return CapabilityInfo{}, false
	}
	return catalog[i], true
}

// CapabilityDeclarer is a provider that says which capabilities it offers. The core then uses only those, even when
// the provider's Go type has more interfaces: an out-of-process plugin's proxy has every interface a plugin may have
// and declares the ones the plugin's handshake named. A provider that does not declare offers every interface it
// has (the built-in providers declare exactly those, checked by their tests).
type CapabilityDeclarer interface {
	Capabilities() []Capability
}

// As is a's capability c as the interface T, when a has the interface and offers c (CapabilityDeclarer). It is how
// the core discovers a capability: never a bare type assertion, so that a declaration is always honored.
func As[T any](a Adapter, c Capability) (T, bool) {
	var zero T
	if a == nil {
		return zero, false
	}
	t, ok := a.(T)
	if !ok {
		return zero, false
	}
	if !Offers(a, c) {
		return zero, false
	}
	return t, true
}

// Offers says whether a offers c: always, unless a declares its capabilities and c is not among them. It does not
// look at whether a has the interface (As does both).
func Offers(a Adapter, c Capability) bool {
	if d, ok := a.(CapabilityDeclarer); ok {
		return slices.Contains(d.Capabilities(), c)
	}
	return true
}

// Implemented is every capability whose interface a's Go type has, in catalog order.
func Implemented(a Adapter) []Capability {
	var out []Capability
	if a == nil {
		return out
	}
	for _, ci := range catalog {
		if ci.implemented(a) {
			out = append(out, ci.Capability)
		}
	}
	return out
}

// Effective is every capability a can use now: implemented, offered, and switched on by its Supports* answer where
// the capability has one (SupportsStart, SupportsModels, SupportsBoxState, SupportsComputer,
// SupportsPendingActions, MountsRepos, WantsHistory, WantsStoredTexts, a remote MCP level). It is for listing
// (Describe); the core keeps asking the capability itself when it uses it.
func Effective(a Adapter) []Capability {
	var out []Capability
	for _, c := range Implemented(a) {
		if !Offers(a, c) || !switchedOn(a, c) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func switchedOn(a Adapter, c Capability) bool {
	switch c {
	case CapStart:
		return CanStart(a)
	case CapStartOptions:
		return CanStart(a)
	case CapModels:
		return SupportsModels(a)
	case CapBoxState:
		if s, ok := a.(BoxStateSupporter); ok {
			return s.SupportsBoxState()
		}
	case CapComputer:
		if r, ok := a.(ComputerRunner); ok {
			return r.SupportsComputer()
		}
	case CapPendingActions:
		return SupportsPendingActions(a)
	case CapRepos:
		if m, ok := a.(RepoMounter); ok {
			return m.MountsRepos()
		}
	case CapHistory:
		if h, ok := a.(HistoryWanter); ok {
			return h.WantsHistory()
		}
	case CapStoredTexts:
		if w, ok := a.(StoredTextsWanter); ok {
			return w.WantsStoredTexts()
		}
	case CapUnread:
		return CanClearUnread(a) || ReportsUnread(a)
	case CapSiblings:
		if s, ok := a.(EntrySiblings); ok {
			return len(s.Siblings()) > 0
		}
	case CapMCPRead:
		if r, ok := a.(MCPConnectorReader); ok {
			return r.RemoteMCP().Level != ""
		}
	case CapMCPPair:
		if s, ok := a.(MCPPairSupporter); ok {
			return s.SupportsMCPPair()
		}
	}
	return true
}

// Origin is where a provider comes from.
type Origin string

const (
	// OriginBuiltin: compiled into Ensemble (an in-process provider).
	OriginBuiltin Origin = "builtin"
	// OriginPlugin: an out-of-process plugin, a separate program Ensemble runs and talks to (internal/plugin).
	OriginPlugin Origin = "plugin"
)

// Descriptor is what a provider says about itself.
type Descriptor struct {
	Name       string `json:"name"`
	Label      string `json:"label,omitempty"`
	Connection string `json:"connection"`
	Origin     Origin `json:"origin"`
	// Version is the plugin program's own version ("" for a built-in provider).
	Version string `json:"version,omitempty"`
	// ProtocolVersion is the plugin protocol version agreed in the handshake (0 for a built-in provider).
	ProtocolVersion int `json:"protocol_version,omitempty"`
	// Capabilities are the capabilities it can use now (Effective).
	Capabilities []Capability `json:"capabilities"`
	// Sandbox is how an out-of-process plugin's program is confined: "landlock" (Linux: it can read only the system's
	// own directories and its plugin directory, never Ensemble's data, keys or the Persona sockets' directory),
	// or "none" when this system cannot confine it (it then runs with the extension's own OS rights). "" for a
	// built-in provider, which is part of Ensemble.
	Sandbox string `json:"sandbox,omitempty"`
}

// Describer is a provider that describes itself (label, origin, version). Describe fills in what it leaves out.
type Describer interface {
	Describe() Descriptor
}

// Describe is a's descriptor: its own (Describer) with the name, connection and capabilities always taken from a
// itself, or a built-in's.
func Describe(a Adapter) Descriptor {
	var d Descriptor
	if ds, ok := a.(Describer); ok {
		d = ds.Describe()
	}
	d.Name, d.Connection = a.Name(), a.Connection()
	if d.Origin == "" {
		d.Origin = OriginBuiltin
	}
	if d.Label == "" {
		d.Label = d.Name
	}
	d.Capabilities = Effective(a)
	return d
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

// ValidName says whether name can name a provider: lower-case letters, digits and underscores, starting with a
// letter, 2 to 32 characters (it is part of every session key, agent:<provider>:<account>:<session>).
func ValidName(name string) bool { return namePattern.MatchString(name) }
