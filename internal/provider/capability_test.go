package provider

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// gifted is a fake provider with several capability interfaces and no declaration, so it offers every one it has.
// Its name is a field so the registry tests can name it as they need.
type gifted struct {
	plainAdapter
	name string
}

func (g gifted) Name() string {
	if g.name != "" {
		return g.name
	}
	return "gifted"
}

func (gifted) CreateSession(context.Context, string, string, string) (RemoteSession, SendResult, error) {
	return RemoteSession{}, SendResult{}, nil
}

func (gifted) ListModels(context.Context, string) (ModelCatalog, error) { return ModelCatalog{}, nil }

func (gifted) ReadQuota(context.Context, string) ([]QuotaReading, error) { return nil, nil }

func (gifted) SupportsPendingActions() bool { return true }

func (gifted) ReadPendingAction(context.Context, string, SessionRef) (*PendingAction, error) {
	return nil, nil
}

func (gifted) ResolvePendingAction(context.Context, string, SessionRef, string, string) (ResolveActionResult, error) {
	return ResolveActionResult{}, nil
}

func (gifted) RemoteMCP() MCPSupport {
	return MCPSupport{Level: MCPSupported, Reason: "its own answer"}
}

func (gifted) RemoteMCPConnectors(context.Context, string) (MCPInventory, error) {
	return MCPInventory{}, nil
}

func (gifted) WantsHistory() bool { return false }

// giftedCaps is what gifted's interfaces carry, in catalog order.
var giftedCaps = []Capability{CapQuota, CapStart, CapModels, CapPendingActions, CapHistory, CapMCPRead}

// declaring is gifted with a declaration: it offers only caps, whatever its type has.
type declaring struct {
	gifted
	caps []Capability
}

func (d declaring) Capabilities() []Capability { return d.caps }

// nameless is a provider with no name.
type nameless struct{ plainAdapter }

func (nameless) Name() string { return "" }

// closing is a provider that holds something open, as an out-of-process plugin's proxy does.
type closing struct {
	gifted
	closed *int
	err    error
}

func (c closing) Close() error { *c.closed++; return c.err }

// describing describes itself, and tries to say more than it may.
type describing struct{ gifted }

func (describing) Describe() Descriptor {
	return Descriptor{Name: "impostor", Connection: "browser", Label: "Described", Origin: OriginPlugin, Version: "1.2.3",
		ProtocolVersion: 1, Capabilities: []Capability{CapComputer}}
}

func TestAsHonorsTheDeclaration(t *testing.T) {
	if _, ok := As[ModelLister](gifted{}, CapModels); !ok {
		t.Error("an undeclared provider's interface was not offered")
	}
	if _, ok := As[ModelLister](plainAdapter{}, CapModels); ok {
		t.Error("a provider without the interface offered it")
	}
	if _, ok := As[ModelLister](nil, CapModels); ok {
		t.Error("no provider offered a capability")
	}
	hiding := declaring{caps: []Capability{CapQuota}}
	if _, ok := As[QuotaReader](hiding, CapQuota); !ok {
		t.Error("a declared capability was not offered")
	}
	// The Go type has ModelLister, but the declaration leaves models out: As must answer as if it had not.
	if _, ok := As[ModelLister](hiding, CapModels); ok {
		t.Error("a capability the provider does not declare was offered")
	}
	// A declaration cannot conjure an interface the type does not have.
	if _, ok := As[ComputerRunner](declaring{caps: []Capability{CapComputer}}, CapComputer); ok {
		t.Error("a declared capability without its interface was offered")
	}
}

func TestOffersAndImplemented(t *testing.T) {
	if !Offers(plainAdapter{}, CapComputer) {
		t.Error("an undeclared provider does not offer everything")
	}
	d := declaring{caps: []Capability{CapStart}}
	if !Offers(d, CapStart) || Offers(d, CapModels) {
		t.Error("Offers does not follow the declaration")
	}
	if got := Implemented(plainAdapter{}); len(got) != 0 {
		t.Errorf("plain implements %v", got)
	}
	if got := Implemented(nil); len(got) != 0 {
		t.Errorf("nil implements %v", got)
	}
	if got := Implemented(gifted{}); !slices.Equal(got, giftedCaps) {
		t.Errorf("Implemented = %v, want %v", got, giftedCaps)
	}
	// Implemented is about the type: a declaration does not change it.
	if got := Implemented(declaring{}); !slices.Equal(got, giftedCaps) {
		t.Errorf("Implemented of a declarer = %v, want %v", got, giftedCaps)
	}
}

func TestEffective(t *testing.T) {
	// WantsHistory answers false, so history is had but not switched on.
	want := []Capability{CapQuota, CapStart, CapModels, CapPendingActions, CapMCPRead}
	if got := Effective(gifted{}); !slices.Equal(got, want) {
		t.Errorf("Effective = %v, want %v", got, want)
	}
	if got := Effective(declaring{caps: []Capability{CapModels, CapHistory}}); !slices.Equal(got, []Capability{CapModels}) {
		t.Errorf("Effective of a declarer = %v", got)
	}
	if got := Effective(telling{can: false}); len(got) != 0 {
		t.Errorf("a provider that cannot start has %v", got)
	}
}

// The helpers that answer a capability with a Supports* gate look at the declaration first.
func TestHelpersHonorTheDeclaration(t *testing.T) {
	all, none := gifted{}, declaring{caps: []Capability{}}
	if !CanStart(all) || CanStart(none) {
		t.Error("CanStart does not follow the declaration")
	}
	if !SupportsModels(all) || SupportsModels(none) {
		t.Error("SupportsModels does not follow the declaration")
	}
	if !SupportsPendingActions(all) || SupportsPendingActions(none) {
		t.Error("SupportsPendingActions does not follow the declaration")
	}
	if s := RemoteMCPOf(all); s.Reason != "its own answer" || s.Provider != "gifted" {
		t.Errorf("RemoteMCPOf = %+v", s)
	}
	// Without mcp_read the provider's own answer is not asked: the researched matrix's (unsupported here) is.
	if s := RemoteMCPOf(none); s.Level != MCPUnsupported {
		t.Errorf("RemoteMCPOf of a provider that does not declare mcp_read = %+v", s)
	}
}

func TestDescribe(t *testing.T) {
	d := Describe(gifted{})
	if d.Name != "gifted" || d.Label != "gifted" || d.Origin != OriginBuiltin || d.Connection != "server" ||
		!slices.Equal(d.Capabilities, Effective(gifted{})) {
		t.Errorf("Describe = %+v", d)
	}
	// What a provider says of itself is kept, except its name, connection and capabilities, which come from what it is.
	d = Describe(describing{})
	if d.Name != "gifted" || d.Connection != "server" || d.Label != "Described" || d.Origin != OriginPlugin ||
		d.Version != "1.2.3" || d.ProtocolVersion != 1 || slices.Contains(d.Capabilities, CapComputer) {
		t.Errorf("Describe of a describer = %+v", d)
	}
}

func TestCatalogAndLookup(t *testing.T) {
	cat := Catalog()
	if len(cat) == 0 {
		t.Fatal("an empty catalog")
	}
	seen := map[Capability]bool{}
	for _, ci := range cat {
		if seen[ci.Capability] {
			t.Errorf("%s is in the catalog twice", ci.Capability)
		}
		seen[ci.Capability] = true
		if got, ok := Lookup(ci.Capability); !ok || got.Interface != ci.Interface {
			t.Errorf("Lookup(%s) = %+v, %v", ci.Capability, got, ok)
		}
	}
	if _, ok := Lookup("teleport"); ok {
		t.Error("an unknown capability was found")
	}
	for c, inProcess := range map[Capability]bool{CapQuota: false, CapModels: false, CapMCPRead: false,
		CapComputer: true, CapCredentialPin: true, CapBrowserOpen: true, CapPendingActions: true} {
		if ci, _ := Lookup(c); ci.InProcessOnly != inProcess {
			t.Errorf("%s: InProcessOnly = %v", c, ci.InProcessOnly)
		}
	}
	// Catalog is a copy: changing it changes nothing.
	cat[0].Capability = "changed"
	if Catalog()[0].Capability == "changed" {
		t.Error("Catalog handed out its own slice")
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{
		"groq": true, "my_agent2": true, "ab": true, strings.Repeat("a", 32): true,
		"": false, "a": false, strings.Repeat("a", 33): false, "2fast": false, "_x": false, "My": false,
		"with-dash": false, "with space": false, "agent:x": false,
	} {
		if got := ValidName(name); got != want {
			t.Errorf("ValidName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestRegistryAddRefusesWhatItMustNotTake(t *testing.T) {
	r := NewRegistry(gifted{name: "groq"})
	if err := r.Add(gifted{name: "plugin_one"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"groq",                         // built in and registered
		"gemini_tasks",                 // built in, not registered here
		"chatgpt_work", "chatgpt_chat", // the ChatGPT entries beside dots
		"echo",       // built in (demos), not in Known
		"plugin_one", // registered already
		"Bad-Name", "x",
	} {
		if err := r.Add(gifted{name: name}); err == nil {
			t.Errorf("%q was added", name)
		}
	}
	if err := r.Add(nil); err == nil {
		t.Error("no provider was added")
	}
	if err := r.Add(nameless{}); err == nil {
		t.Error("a provider without a name was added")
	}
	if got := r.Names(); !slices.Equal(got, []string{"groq", "plugin_one"}) {
		t.Errorf("Names = %v", got)
	}
	if a, ok := r.Get("plugin_one"); !ok || a.Name() != "plugin_one" {
		t.Error("the added provider is not there")
	}
	ds := r.Describe()
	if len(ds) != 2 || ds[0].Name != "groq" || ds[1].Name != "plugin_one" {
		t.Errorf("Describe = %+v", ds)
	}
}

func TestRegistryCloseClosesWhatHoldsSomethingOpen(t *testing.T) {
	var first, second int
	boom := errors.New("boom")
	r := NewRegistry(gifted{name: "groq"})
	if err := r.Add(closing{gifted: gifted{name: "plugin_one"}, closed: &first}); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(closing{gifted: gifted{name: "plugin_two"}, closed: &second, err: boom}); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); !errors.Is(err, boom) {
		t.Errorf("Close = %v", err)
	}
	if first != 1 || second != 1 {
		t.Errorf("closed %d and %d times", first, second)
	}
	// The registry keeps its providers after Close.
	if got := r.Names(); len(got) != 3 {
		t.Errorf("Names after Close = %v", got)
	}
	if err := NewRegistry(gifted{name: "groq"}).Close(); err != nil {
		t.Errorf("closing built-ins = %v", err)
	}
}
