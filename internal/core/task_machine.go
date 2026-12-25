package core

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

const settingTaskMachines = "taskMachineBindings"

// ErrMachineBoundElsewhere refuses one computer for the tasks of two accounts.
var ErrMachineBoundElsewhere = errors.New("this computer is already bound under another account")

// taskMachine is the hub computer an owner chose for a task scope. It is a routing choice, never an access credential:
// the hub decides on every use whether the computer exists, is confirmed and may be opened.
type taskMachine struct {
	Account string `json:"account"`
	Machine string `json:"machine"`
}

var hubMachineIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidHubMachineID says whether id can be a hub machine id: one plain word, so a pairing link or a command never is.
func ValidHubMachineID(id string) bool { return hubMachineIDPattern.MatchString(id) }

func (s *Space) readTaskMachines(ctx context.Context) (map[string]taskMachine, error) {
	m := map[string]taskMachine{}
	raw, ok, err := s.store.Setting(ctx, settingTaskMachines)
	if err != nil || !ok || raw == "" {
		return m, err
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]taskMachine{}
	}
	return m, nil
}

func (s *Space) writeTaskMachines(ctx context.Context, m map[string]taskMachine) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.store.PutSetting(ctx, settingTaskMachines, string(b))
}

// TaskMachine is the computer bound to scope for this account, "" when there is none. scope must identify the provider
// account and task, so that a changed identity finds no binding instead of the previous one's computer.
func (s *Space) TaskMachine(ctx context.Context, accountID, scope string) (string, error) {
	if _, err := s.requireAccount(ctx, accountID); err != nil {
		return "", err
	}
	s.taskMachineMu.Lock()
	defer s.taskMachineMu.Unlock()
	m, err := s.readTaskMachines(ctx)
	if err != nil {
		return "", err
	}
	if b := m[scope]; b.Account == accountID && ValidHubMachineID(b.Machine) {
		return b.Machine, nil
	}
	return "", nil
}

// SetTaskMachine binds scope to a hub computer, or forgets the binding when machineID is empty. The caller has checked
// the computer with the hub and has the owner's confirmation.
func (s *Space) SetTaskMachine(ctx context.Context, accountID, scope, machineID string) error {
	if _, err := s.requireAccount(ctx, accountID); err != nil {
		return err
	}
	machineID = strings.TrimSpace(machineID)
	if scope == "" || (machineID != "" && !ValidHubMachineID(machineID)) {
		return badInput("invalid machine binding")
	}
	s.taskMachineMu.Lock()
	defer s.taskMachineMu.Unlock()
	m, err := s.readTaskMachines(ctx)
	if err != nil {
		return err
	}
	if machineID == "" {
		if m[scope].Account != accountID {
			return nil
		}
		delete(m, scope)
		return s.writeTaskMachines(ctx, m)
	}
	for held, b := range m {
		if b.Machine != machineID || b.Account == accountID {
			continue
		}
		if _, paired, err := s.store.Account(ctx, b.Account); err != nil {
			return err
		} else if paired {
			return ErrMachineBoundElsewhere
		}
		delete(m, held) // left by a removed account whose bindings could not be cleared (RemoveAccount)
	}
	m[scope] = taskMachine{Account: accountID, Machine: machineID}
	return s.writeTaskMachines(ctx, m)
}

// TaskMachineCount is how many bindings an account holds, those of tasks no longer shown included.
func (s *Space) TaskMachineCount(ctx context.Context, accountID string) (int, error) {
	s.taskMachineMu.Lock()
	defer s.taskMachineMu.Unlock()
	m, err := s.readTaskMachines(ctx)
	n := 0
	for _, b := range m {
		if b.Account == accountID {
			n++
		}
	}
	return n, err
}

// ClearTaskMachines forgets every binding of an account and says how many there were. It needs neither the account nor
// its tasks to be usable: a binding left behind would keep the computer from every other account.
func (s *Space) ClearTaskMachines(ctx context.Context, accountID string) (int, error) {
	s.taskMachineMu.Lock()
	defer s.taskMachineMu.Unlock()
	m, err := s.readTaskMachines(ctx)
	if err != nil {
		return 0, err
	}
	n := len(m)
	for scope, b := range m {
		if b.Account == accountID {
			delete(m, scope)
		}
	}
	if len(m) == n {
		return 0, nil
	}
	return n - len(m), s.writeTaskMachines(ctx, m)
}
