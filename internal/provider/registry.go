package provider

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/nwverse/ensemble/internal/protocol"
)

// Known are the providers club knows by name, whether or not this build can reach them. A known provider without a
// registered adapter is listed as unavailable.
var Known = []protocol.Provider{
	{Provider: "cue", Connection: protocol.ConnectionServer},
	{Provider: "cursor_cloud", Connection: protocol.ConnectionServer},
	{Provider: "grok_bot", Connection: protocol.ConnectionServer},
	{Provider: "groq", Connection: protocol.ConnectionServer},
	{Provider: "gemini_native", Connection: protocol.ConnectionServer},
	{Provider: "muse2api", Connection: protocol.ConnectionServer},
	{Provider: "muse", Connection: protocol.ConnectionBrowser},
	{Provider: "dots", Connection: protocol.ConnectionBrowser},
	{Provider: "claude_duet", Connection: protocol.ConnectionBrowser},
}

// Builtin are the names of every provider compiled into Ensemble, registered in this build or not (Known lists only
// those the owner is shown before they are available). No out-of-process plugin may take one of these names: the
// accounts paired with that provider, and their credentials, would go to the plugin.
var Builtin = []string{"cue", "cursor_cloud", "grok_bot", "groq", "muse2api", "muse", "dots", "claude_duet", "gemini_tasks", "gemini_agent", "chatgpt_work", "chatgpt_chat", "chatgpt_codex", "aistudio", "claude_chat", "claude_work", "claude_code", "gemini_app", "gemini_native", "echo"}

// Registry holds the adapters of one club.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
	order    []string
}

// NewRegistry is a registry with adapters.
func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{adapters: map[string]Adapter{}}
	for _, a := range adapters {
		r.Register(a)
	}
	return r
}

// Register adds or replaces an adapter. It is for the providers compiled into Ensemble, which the shells register at
// start (a later one of the same name replaces an earlier one, as the extension does with muse2api's configured
// address). An out-of-process plugin is added with Add, which never replaces.
func (r *Registry) Register(a Adapter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.adapters[a.Name()]; !ok {
		r.order = append(r.order, a.Name())
	}
	r.adapters[a.Name()] = a
}

// Add adds a provider that must not take the place of another: one whose name is not a valid provider name, is a
// provider built into Ensemble (Builtin or Known, whether or not this build registered it), or is registered already, is refused.
// It is how an out-of-process plugin is registered: a plugin never stands in for a built-in provider, so it can
// never receive the credentials of an account paired with one.
func (r *Registry) Add(a Adapter) error {
	if a == nil {
		return errors.New("provider: no provider")
	}
	name := a.Name()
	if !ValidName(name) {
		return fmt.Errorf("provider: %q is not a valid provider name", name)
	}
	if slices.Contains(Builtin, name) || slices.ContainsFunc(Known, func(p protocol.Provider) bool { return p.Provider == name }) {
		return fmt.Errorf("provider: %q is a provider Ensemble has built in", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.adapters[name]; ok {
		return fmt.Errorf("provider: %q is registered already", name)
	}
	r.adapters[name] = a
	r.order = append(r.order, name)
	return nil
}

// Names is every registered provider's name, in the order they were registered.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.order)
}

// Describe is every registered provider's descriptor, in the order they were registered.
func (r *Registry) Describe() []Descriptor {
	r.mu.RLock()
	adapters := make([]Adapter, 0, len(r.order))
	for _, name := range r.order {
		adapters = append(adapters, r.adapters[name])
	}
	r.mu.RUnlock()
	out := make([]Descriptor, 0, len(adapters))
	for _, a := range adapters {
		out = append(out, Describe(a))
	}
	return out
}

// Close closes every registered provider that holds something open (an io.Closer: an out-of-process plugin's
// program). The registry keeps them; a closed plugin starts its program again if it is called.
func (r *Registry) Close() error {
	r.mu.RLock()
	var closers []io.Closer
	for _, name := range r.order {
		if c, ok := r.adapters[name].(io.Closer); ok {
			closers = append(closers, c)
		}
	}
	r.mu.RUnlock()
	var errs []error
	for _, c := range closers {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

// Get is the adapter of a provider.
func (r *Registry) Get(name string) (Adapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[name]
	return a, ok
}

// IsKnown says whether name is a provider club knows, with or without an adapter.
func (r *Registry) IsKnown(name string) bool {
	if _, ok := r.Get(name); ok {
		return true
	}
	return slices.ContainsFunc(Known, func(p protocol.Provider) bool { return p.Provider == name })
}

// List is every known provider, then every other registered one, each marked available when it has an adapter.
func (r *Registry) List() []protocol.Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]protocol.Provider, 0, len(Known)+len(r.order))
	seen := map[string]bool{}
	for _, k := range Known {
		p := k
		if a, ok := r.adapters[k.Provider]; ok {
			p.Available, p.Connection = true, a.Connection()
		}
		out = append(out, p)
		seen[k.Provider] = true
	}
	for _, name := range r.order {
		if seen[name] {
			continue
		}
		out = append(out, protocol.Provider{Provider: name, Connection: r.adapters[name].Connection(), Available: true})
	}
	return out
}

// Adapters returns all registered adapters in registration order.
func (r *Registry) Adapters() []Adapter {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Adapter, 0, len(r.order))
	for _, name := range r.order {
		if a, ok := r.adapters[name]; ok {
			out = append(out, a)
		}
	}
	return out
}

// HasBrowser says whether any registered adapter is browser-driven (ConnectionBrowser).
func (r *Registry) HasBrowser() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, a := range r.adapters {
		if a.Connection() == protocol.ConnectionBrowser {
			return true
		}
	}
	return false
}
