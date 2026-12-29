package grokbot

import (
	"context"
	"net/http"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// MachineID is the id of an account's computer. Every Bot of an account uses the same one, with a screen each
// (https://docs.grok.com/grok-bot/computer-and-apps), so an account has one machine however many Bots it has.
const MachineID = "computer"

// MachineURL is Grok Bot's page in the Grok dashboard. The computer itself is seen only in the Grok Bot apps.
const MachineURL = "https://grok.com/dashboard/grok-bot"

var _ provider.MachineReader = (*Adapter)(nil)

// ListMachines is the account's one computer.
func (a *Adapter) ListMachines(ctx context.Context, credential string, _ int) (provider.Machines, error) {
	m, err := a.ReadMachine(ctx, credential, MachineID)
	if err != nil {
		return provider.Machines{}, err
	}
	return provider.Machines{Machines: []provider.Machine{m}}, nil
}

// ReadMachine reads the computer's run state with the one request BoxState makes, which does not wake it. Unlike
// BoxState it says when the state could not be read, and takes only the words it knows for a state.
func (a *Adapter) ReadMachine(ctx context.Context, credential, id string) (provider.Machine, error) {
	if id != MachineID {
		return provider.Machine{}, &provider.Error{Code: provider.CodeNotFound}
	}
	r := a.rpc(ctx, credential, "SandBoxService", "GetSandBoxRunState", map[string]any{})
	if !r.OK {
		err := web.ReadError(r)
		err.ReadLimit = r.Status == http.StatusTooManyRequests // of this read, not of the account's messages
		return provider.Machine{}, err
	}
	m := provider.Machine{ID: MachineID, URL: MachineURL}
	m.State, m.Note = machineState(web.Text(web.Record(r.Data)["state"]))
	return m, nil
}

// machineState reads a run state. The service documents none of them, so a word that is not known is unknown, never
// the nearest one.
func machineState(raw string) (provider.MachineState, provider.MachineNote) {
	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "sandbox_run_state_") {
	case "running", "ready", "active":
		return provider.MachineRunning, ""
	case "starting", "booting", "creating", "resuming":
		return provider.MachineStarting, ""
	case "pausing", "suspending", "stopping":
		return provider.MachineStopping, ""
	case "paused", "sleeping", "suspended", "hibernated":
		return provider.MachineStopped, provider.MachineNoteAsleep
	case "stopped", "off":
		return provider.MachineStopped, ""
	}
	return provider.MachineUnknown, provider.MachineNoteUnread
}
