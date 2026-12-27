package cursorcloud

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// Every cloud agent runs in a virtual machine of its own (https://cursor.com/docs/cloud-agent/security.md), so an
// agent is listed as one machine. A saved environment is a template: making one makes no machine. Only GET requests
// are made here, to routes that return stored metadata.

var _ provider.MachineReader = (*Adapter)(nil)

const (
	machineReaders = 4  // requests at once for one listing
	maxMachineEnvs = 10 // environments whose system is looked up for one listing
	// machineDetailTime bounds what is read after the list itself. What is not read by then is left unknown.
	machineDetailTime = 7 * time.Second
)

// ListMachines reads the account's agents and keeps the limit most recently used. The API lists the newest agents
// first, not the last used, so every page up to maxAgentPages is read before they are ordered.
func (a *Adapter) ListMachines(ctx context.Context, key string, limit int) (provider.Machines, error) {
	var out provider.Machines
	var rows []machineRow
	seen, cursors := map[string]bool{}, map[string]bool{}
	q := url.Values{"limit": {"100"}, "includeArchived": {"false"}}
	for page := 0; ; page++ {
		if page == maxAgentPages {
			out.Partial = true
			break
		}
		m, err := a.read(ctx, key, "/v1/agents?"+q.Encode())
		if err == nil && !web.IsArray(m["items"]) {
			err = badResponse()
		}
		if err != nil {
			if page == 0 {
				return provider.Machines{}, err
			}
			out.Partial = true // the pages already read are still true
			break
		}
		for _, item := range web.Records(m["items"]) {
			row, ok := machineRowOf(item)
			if !ok {
				out.Partial = true
				continue
			}
			if row.selfHosted || row.status == "ARCHIVED" || seen[row.ID] {
				continue
			}
			seen[row.ID] = true
			rows = append(rows, row)
		}
		cursor := field(m, "nextCursor")
		if cursor == "" {
			break
		}
		if cursors[cursor] || len(cursor) > 1024 {
			out.Partial = true
			break
		}
		cursors[cursor] = true
		q.Set("cursor", cursor)
	}
	slices.SortStableFunc(rows, func(x, y machineRow) int {
		return cmp.Or(cmp.Compare(y.LastUsedMs, x.LastUsedMs), cmp.Compare(x.ID, y.ID))
	})
	if limit > 0 && len(rows) > limit {
		rows, out.Partial = rows[:limit], true
	}
	a.fillMachines(ctx, key, rows)
	for _, r := range rows {
		out.Machines = append(out.Machines, r.Machine)
	}
	return out, nil
}

// ReadMachine reads one agent. An archived one is still answered, so that a computer linked to it can say why.
func (a *Adapter) ReadMachine(ctx context.Context, key, id string) (provider.Machine, error) {
	m, err := a.agent(ctx, key, id)
	if err != nil {
		return provider.Machine{}, err
	}
	row, ok := machineRowOf(m)
	if !ok {
		return provider.Machine{}, badResponse()
	}
	if row.selfHosted {
		return provider.Machine{}, &provider.Error{Code: provider.CodeNotFound}
	}
	rows := []machineRow{row}
	a.fillMachines(ctx, key, rows)
	return rows[0].Machine, nil
}

// machineRow is a machine with what is needed to read the rest of it.
type machineRow struct {
	provider.Machine
	status, run string
	createdMs   int64
	selfHosted  bool // runs on the user's own worker (env.type pool or machine): not a computer of Cursor's
}

func machineRowOf(m map[string]any) (machineRow, bool) {
	env := web.Record(m["env"])
	r := machineRow{status: field(m, "status"), run: field(m, "latestRunId"), createdMs: timestamp(field(m, "createdAt"))}
	r.ID, r.LastUsedMs, r.Environment = field(m, "id"), timestamp(field(m, "updatedAt")), field(env, "name")
	r.URL = AgentURL(r.ID)
	r.State = provider.MachineUnknown
	switch r.status {
	case "IDLE":
		// "The agent's machine may be hibernated or snapshotted": may be, so this is not a machine known to be off.
		r.Note = provider.MachineNoteIdle
	case "ARCHIVED":
		r.Note = provider.MachineNoteArchived
	default:
		r.Note = provider.MachineNoteUnread
	}
	switch field(env, "type") {
	case "cloud":
	case "pool", "machine":
		r.selfHosted = true
	default:
		return r, false
	}
	return r, r.URL != ""
}

// fillMachines reads what the agents themselves do not say: whether an active one's latest run is going on, and the
// system of the environments. A failure here never fails the list: that state stays unknown, that system unsaid.
func (a *Adapter) fillMachines(ctx context.Context, key string, rows []machineRow) {
	ctx, cancel := context.WithTimeout(ctx, machineDetailTime)
	defer cancel()
	var limited atomic.Bool // one 429 stops the rest of these reads
	read := func(f func() error) {
		if limited.Load() || ctx.Err() != nil {
			return
		}
		var pe *provider.Error
		if err := f(); errors.As(err, &pe) && pe.HTTPStatus == http.StatusTooManyRequests {
			limited.Store(true)
		}
	}
	var jobs []func()
	for i := range rows {
		// The API reference and its OpenAPI file disagree on ACTIVE (a turn is going on; not archived), so the run
		// has to say so too. Only its status is looked at, never its result.
		if r := &rows[i]; r.status == "ACTIVE" && runID(r.run) {
			jobs = append(jobs, func() {
				read(func() error {
					run, err := a.run(ctx, key, r.ID, r.run)
					if err == nil {
						r.State, r.Note = runMachine(field(run, "status"))
					}
					return err
				})
			})
		}
	}
	jobs = append(jobs, func() { read(func() error { return a.fillSystems(ctx, key, rows) }) })
	slots := make(chan struct{}, machineReaders)
	var wg sync.WaitGroup
	for _, job := range jobs {
		slots <- struct{}{}
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { <-slots }(); job() }()
	}
	wg.Wait()
}

// runMachine is the machine of an active agent whose latest run has this status.
func runMachine(status string) (provider.MachineState, provider.MachineNote) {
	switch status {
	case "CREATING":
		return provider.MachineStarting, ""
	case "RUNNING", "WAITING_FOR_BACKGROUND_WORK":
		return provider.MachineRunning, provider.MachineNoteWorking
	case "FINISHED", "ERROR", "CANCELLED", "EXPIRED":
		return provider.MachineUnknown, provider.MachineNoteIdle
	}
	return provider.MachineUnknown, provider.MachineNoteUnread
}

// fillSystems reads the platform of the environments rows were started from. A name two environments share, or one
// whose configuration is a repository's file, says nothing.
func (a *Adapter) fillSystems(ctx context.Context, key string, rows []machineRow) error {
	var names []string
	for i := range rows { // by index: the runs' reads write the rows' states meanwhile
		if env := rows[i].Environment; env != "" && !slices.Contains(names, env) && len(names) < maxMachineEnvs {
			names = append(names, env)
		}
	}
	if len(names) == 0 {
		return nil
	}
	ids := map[string]string{}
	err := a.walkNames(ctx, key, "", func(name, id string) error {
		if !slices.Contains(names, name) {
			return nil
		}
		if _, twice := ids[name]; twice || !typedID(id, "") {
			id = ""
		}
		ids[name] = id
		return nil
	})
	if err != nil {
		return err // an unfinished walk cannot tell that a name is the only one
	}
	for _, name := range names {
		if ids[name] == "" {
			continue
		}
		m, err := a.read(ctx, key, "/v1/environments/"+ids[name])
		if err != nil {
			return err
		}
		// environmentJson may hold setup scripts: only its platform is read.
		var config struct {
			Platform string `json:"platform"`
		}
		_, file := m["repoFile"]
		if file || field(m, "id") != ids[name] || json.Unmarshal([]byte(field(m, "environmentJson")), &config) != nil {
			continue
		}
		changed := timestamp(field(m, "updatedAt"))
		for i := range rows {
			if r := &rows[i]; r.Environment == name {
				r.OS = PlatformLabel(config.Platform)
				r.OSCurrent = r.OS != "" && changed > 0 && changed <= r.createdMs
			}
		}
	}
	return nil
}
