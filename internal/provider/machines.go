package provider

import "context"

// MachineState is what a service says of a cloud computer's power, in the words Persona's cloud_hosts point uses.
// MachineUnknown is the answer whenever the service does not say: a state is never inferred from a conversation.
type MachineState string

const (
	MachineRunning  MachineState = "running"
	MachineStarting MachineState = "starting"
	MachineStopping MachineState = "stopping"
	MachineStopped  MachineState = "stopped"
	MachineUnknown  MachineState = "unknown"
)

// MachineNote is why a machine has the state it has, for the shell to put into words. It never carries a service's
// own text.
type MachineNote string

const (
	MachineNoteWorking  MachineNote = "working"  // a turn is running on it
	MachineNoteIdle     MachineNote = "idle"     // the last turn ended: it may be up, hibernated or gone
	MachineNoteArchived MachineNote = "archived" // its agent is archived: what became of the machine is not said
	MachineNoteAsleep   MachineNote = "asleep"   // the service says it sleeps
	MachineNoteUnread   MachineNote = "unread"   // its state could not be read this time
)

// Machine is one computer in a service's cloud that belongs to an account. It holds nothing of a conversation: no
// title (services write those from the first message), no prompt and no reply.
type Machine struct {
	// ID names the machine at its service, the same for as long as it exists.
	ID    string
	State MachineState
	Note  MachineNote
	// Environment is the saved configuration it was started from, as its owner named it; "" when there is none.
	Environment string
	// OS is the system Environment asks for (macOS, Ubuntu, Windows), "" when it does not say. OSCurrent is false
	// when the environment changed after the machine was made, so the machine may run another one.
	OS        string
	OSCurrent bool
	// URL is its page at the service, built from ID, never taken from an answer.
	URL        string
	LastUsedMs int64
}

// Machines is an account's machines, the most recently used first. Partial says there may be more: the limit was
// reached, or part of the list could not be read.
type Machines struct {
	Machines []Machine
	Partial  bool
}

// MachineReader lists the cloud computers an account has. Both calls only read: they never send a message, start,
// wake, archive or delete anything, nor use the account's allowance.
type MachineReader interface {
	ListMachines(ctx context.Context, credential string, limit int) (Machines, error)
	// ReadMachine is one machine now; CodeNotFound when the account has no such machine (any more).
	ReadMachine(ctx context.Context, credential, id string) (Machine, error)
}
