package geminiapp

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The pool keeps Gemini.app conversations Ensemble dispatched tasks into, so a new task reuses an idle one instead of
// opening a new conversation each time (GeminiDock's conv_pool.json). Every change happens under an exclusive lock
// on conv_pool.lock (flock) held across the helper call it guards, so two processes (the extension and a standalone
// serve) never drive Gemini.app's window at once nor pick the same conversation.
const (
	poolFileName = "conv_pool.json"
	poolLockName = "conv_pool.lock"

	// Entry statuses.
	statusBusy = "busy"
	statusIdle = "idle"

	// DefaultLeaseTTL is how long a conversation stays bound to the task last dispatched into it while that task is
	// not seen done: then it may be offered again (still behind the live busy check).
	DefaultLeaseTTL = 6 * time.Hour
	// DefaultReserve is how long a conversation whose task finished is kept for that task's follow-ups before another
	// task may reuse it (GeminiDock's RESERVE_SECONDS).
	DefaultReserve = 2 * time.Hour
	// DefaultMaxIdle is the most idle conversations kept per folder and account (GeminiDock's
	// MAX_IDLE_CONVS_PER_MOUNT); older ones are forgotten (they stay in Gemini.app).
	DefaultMaxIdle = 3
)

// PoolEntry is one pooled conversation, by its Gemini.app sidebar id.
type PoolEntry struct {
	MountDir string `json:"mount_dir"`
	// Alias is the Gemini.app account (account_config alias) the conversation belongs to: a conversation is never
	// offered to another account's task.
	Alias  string `json:"alias,omitempty"`
	Status string `json:"status"`
	// LeasePID and LeaseToken name the process and the task binding that holds the conversation while Status is
	// busy; LeaseUntilMs is when the binding lapses if its task is never seen done.
	LeasePID      int    `json:"lease_pid,omitempty"`
	LeaseToken    string `json:"lease_token,omitempty"`
	LeaseUntilMs  int64  `json:"lease_until_ms,omitempty"`
	TaskID        string `json:"task_id,omitempty"`
	Turns         int    `json:"turns"`
	LastUsedMs    int64  `json:"last_used_ms"`
	LastDone      bool   `json:"last_done"`
	LastOutcome   string `json:"last_outcome,omitempty"`
	ReservedUntil int64  `json:"reserved_until_ms,omitempty"`
}

// TaskBinding is which conversation a task owns, kept here in the state directory (not in the task's directory,
// which Gemini writes in): the only record a follow-up, a stop or a turn's state is acted on by.
type TaskBinding struct {
	Conv  string `json:"conv,omitempty"`
	Alias string `json:"alias,omitempty"`
	Mount string `json:"mount"`
	// Turns is the task's last turn number; AtMs when it was last dispatched or continued.
	Turns int   `json:"turns"`
	AtMs  int64 `json:"at_ms"`
	// Live is the task's run state as last read from Gemini.app ("running", "waiting", "idle"), LastError why its
	// last turn ended unfinished (TurnStoppedEarly, TurnConversationLost) and CheckedMs when: what a list shows of a
	// task it did not read live this time.
	Live      string `json:"live,omitempty"`
	LastError string `json:"last_error,omitempty"`
	CheckedMs int64  `json:"checked_ms,omitempty"`
}

// maxTaskBindings bounds the tasks the pool remembers; the oldest are forgotten (their follow-ups are then refused).
const maxTaskBindings = 1000

type poolFile struct {
	Conversations map[string]*PoolEntry `json:"conversations"`
	// Tasks are the task bindings by taskKey.
	Tasks map[string]*TaskBinding `json:"tasks,omitempty"`
}

func taskKey(dir, task string) string { return dir + "#" + task }

// Pool is the conversation pool in a state directory.
type Pool struct {
	Dir      string
	LeaseTTL time.Duration
	Reserve  time.Duration
	MaxIdle  int
	Now      func() time.Time

	mu sync.Mutex // in-process half of the lock; flock covers other processes
}

func (p *Pool) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// PoolTx is the pool's state inside one locked change.
type PoolTx struct {
	p     *Pool
	f     *poolFile
	dirty bool
	nowMs int64
}

// With runs fn with the pool locked and loaded, then saves it when fn changed it. The lock is waited for within ctx.
// Before fn, leases whose process died or whose time ran out are released (GeminiDock's reap_dead_pool_leases): such
// a conversation's task is left unfinished, so it is offered again only once its binding lapses.
func (p *Pool) With(ctx context.Context, fn func(tx *PoolTx) error) error {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	lf, err := os.OpenFile(filepath.Join(p.Dir, poolLockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := lockWithin(ctx, lf); err != nil {
		return err
	}
	defer unlockFile(lf)
	f, err := p.load()
	if err != nil {
		return err
	}
	tx := &PoolTx{p: p, f: f, nowMs: p.now().UnixMilli()}
	tx.reap()
	if err := fn(tx); err != nil {
		if tx.dirty {
			_ = p.save(f)
		}
		return err
	}
	if tx.dirty {
		return p.save(f)
	}
	return nil
}

// lockWithin takes the file lock, trying again every lockPoll until it is had or ctx ends: never a blocked call
// left behind on a file that is then closed.
func lockWithin(ctx context.Context, f *os.File) error {
	for {
		got, err := tryLockFile(f)
		if err != nil || got {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// lockPoll is how often a held pool lock is tried again.
const lockPoll = 50 * time.Millisecond

func (p *Pool) load() (*poolFile, error) {
	b, err := os.ReadFile(filepath.Join(p.Dir, poolFileName))
	f := &poolFile{Conversations: map[string]*PoolEntry{}, Tasks: map[string]*TaskBinding{}}
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, f); err != nil {
		// A broken pool file is started over: it is only a cache of reusable conversations.
		return &poolFile{Conversations: map[string]*PoolEntry{}, Tasks: map[string]*TaskBinding{}}, nil
	}
	if f.Conversations == nil {
		f.Conversations = map[string]*PoolEntry{}
	}
	if f.Tasks == nil {
		f.Tasks = map[string]*TaskBinding{}
	}
	return f, nil
}

// save writes the pool atomically (a temporary file renamed over it), readable by this user only.
func (p *Pool) save(f *poolFile) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(p.Dir, ".conv_pool-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(p.Dir, poolFileName))
}

func (p *Pool) leaseTTL() time.Duration { return cmp.Or(p.LeaseTTL, DefaultLeaseTTL) }
func (p *Pool) reserve() time.Duration  { return cmp.Or(p.Reserve, DefaultReserve) }
func (p *Pool) maxIdle() int            { return cmp.Or(p.MaxIdle, DefaultMaxIdle) }

func (tx *PoolTx) reap() {
	for _, e := range tx.f.Conversations {
		if e.Status != statusBusy {
			continue
		}
		if e.LeaseUntilMs <= tx.nowMs || !processAlive(e.LeasePID) {
			e.Status, e.LeasePID, e.LeaseToken = statusIdle, 0, ""
			if !e.LastDone && e.LastOutcome == "" {
				e.LastOutcome = "lost"
			}
			tx.dirty = true
		}
	}
}

// Entry is conversation conv's entry (a copy), ok false when it is not pooled.
func (tx *PoolTx) Entry(conv string) (PoolEntry, bool) {
	e, ok := tx.f.Conversations[conv]
	if !ok {
		return PoolEntry{}, false
	}
	return *e, true
}

// Candidates are the pooled conversations a new task in mount for account alias may reuse, best first (fewest turns,
// then least recently used), and every other pooled conversation, which the helper must not pick: busy, reserved
// for a finished task's follow-ups, still bound to an unfinished task, or another folder's or account's.
func (tx *PoolTx) Candidates(mount, alias string) (preferred, excluded []string) {
	type cand struct {
		id string
		e  *PoolEntry
	}
	var cs []cand
	ttl := tx.p.leaseTTL().Milliseconds()
	for id, e := range tx.f.Conversations {
		usable := e.MountDir == mount && e.Alias == alias && e.Status == statusIdle && e.ReservedUntil <= tx.nowMs &&
			(e.LastDone || e.LastUsedMs+ttl <= tx.nowMs)
		if usable {
			cs = append(cs, cand{id, e})
		} else {
			excluded = append(excluded, id)
		}
	}
	slices.SortFunc(cs, func(a, b cand) int {
		return cmp.Or(cmp.Compare(a.e.Turns, b.e.Turns), cmp.Compare(a.e.LastUsedMs, b.e.LastUsedMs), cmp.Compare(a.id, b.id))
	})
	for _, c := range cs {
		preferred = append(preferred, c.id)
	}
	slices.Sort(excluded)
	return preferred, excluded
}

// Bind leases conversation conv to task (a new task dispatched into it, or a follow-up of the task it holds) for
// this process, and answers the lease's token. A conversation another live process holds is refused.
func (tx *PoolTx) Bind(conv, mount, alias, task string) (string, error) {
	e := tx.f.Conversations[conv]
	if e == nil {
		e = &PoolEntry{}
		tx.f.Conversations[conv] = e
	}
	if e.Status == statusBusy && e.LeasePID != os.Getpid() && e.TaskID != task {
		return "", errLeaseHeld
	}
	token := newToken()
	*e = PoolEntry{MountDir: mount, Alias: alias, Status: statusBusy, LeasePID: os.Getpid(), LeaseToken: token,
		LeaseUntilMs: tx.nowMs + tx.p.leaseTTL().Milliseconds(), TaskID: task, Turns: e.Turns + 1, LastUsedMs: tx.nowMs,
		LastOutcome: "running"}
	tx.dirty = true
	return token, nil
}

// errLeaseHeld: another live process holds the conversation for another task.
var errLeaseHeld = errors.New("geminiapp: conversation leased")

// Done marks task finished in conversation conv: the conversation is idle again and reserved for the task's
// follow-ups for a while. A conversation bound to another task since is left as it is.
func (tx *PoolTx) Done(conv, task, outcome string) {
	e := tx.f.Conversations[conv]
	if e == nil || e.TaskID != task || (e.Status == statusIdle && e.LastDone) {
		return
	}
	e.Status, e.LeasePID, e.LeaseToken, e.LeaseUntilMs = statusIdle, 0, "", 0
	e.LastDone, e.LastOutcome = outcome == "done", outcome
	if e.LastDone {
		e.ReservedUntil = tx.nowMs + tx.p.reserve().Milliseconds()
	}
	tx.dirty = true
	tx.prune(e.MountDir, e.Alias)
}

// Task is task's binding in folder dir, ok false when the pool does not know it.
func (tx *PoolTx) Task(dir, task string) (TaskBinding, bool) {
	b, ok := tx.f.Tasks[taskKey(dir, task)]
	if !ok {
		return TaskBinding{}, false
	}
	return *b, true
}

// SetTask records task's binding, forgetting the oldest once more than maxTaskBindings are kept.
func (tx *PoolTx) SetTask(dir, task string, b TaskBinding) {
	tx.f.Tasks[taskKey(dir, task)] = &b
	tx.dirty = true
	if len(tx.f.Tasks) <= maxTaskBindings {
		return
	}
	keys := make([]string, 0, len(tx.f.Tasks))
	for k := range tx.f.Tasks {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(tx.f.Tasks[a].AtMs, tx.f.Tasks[b].AtMs), cmp.Compare(a, b))
	})
	for _, k := range keys[:len(keys)-maxTaskBindings] {
		delete(tx.f.Tasks, k)
	}
}

// NoteLive records what was just read of task's turn (TurnState as Live / LastError).
func (tx *PoolTx) NoteLive(dir, task, live, lastError string) {
	b, ok := tx.f.Tasks[taskKey(dir, task)]
	if !ok || (b.Live == live && b.LastError == lastError && tx.nowMs-b.CheckedMs < 60_000) {
		return
	}
	b.Live, b.LastError, b.CheckedMs = live, lastError, tx.nowMs
	tx.dirty = true
}

// Owned says whether task (in dir) still owns its conversation: its binding names one, and the pool entry of that
// conversation is bound to this task (guard 1). It answers the conversation when it does.
func (tx *PoolTx) Owned(dir, task string) (string, bool) {
	b, ok := tx.Task(dir, task)
	if !ok || b.Conv == "" {
		return "", false
	}
	e, ok := tx.Entry(b.Conv)
	if !ok || e.TaskID != task || e.MountDir != b.Mount || e.Alias != b.Alias {
		return "", false
	}
	return b.Conv, true
}

// Forget drops conversation conv (the helper no longer finds it).
func (tx *PoolTx) Forget(conv string) {
	if _, ok := tx.f.Conversations[conv]; ok {
		delete(tx.f.Conversations, conv)
		tx.dirty = true
	}
}

// prune keeps at most MaxIdle idle conversations of one folder and account, forgetting the oldest. A conversation
// still reserved for its task's follow-ups, or bound to an unfinished task whose binding has not lapsed, is never
// forgotten: its task would lose it, and another task could be given it.
func (tx *PoolTx) prune(mount, alias string) {
	var idle []string
	ttl := tx.p.leaseTTL().Milliseconds()
	for id, e := range tx.f.Conversations {
		if e.MountDir != mount || e.Alias != alias || e.Status != statusIdle || e.ReservedUntil > tx.nowMs ||
			(!e.LastDone && e.LastUsedMs+ttl > tx.nowMs) {
			continue
		}
		idle = append(idle, id)
	}
	if len(idle) <= tx.p.maxIdle() {
		return
	}
	slices.SortFunc(idle, func(a, b string) int {
		return cmp.Compare(tx.f.Conversations[a].LastUsedMs, tx.f.Conversations[b].LastUsedMs)
	})
	for _, id := range idle[:len(idle)-tx.p.maxIdle()] {
		delete(tx.f.Conversations, id)
	}
	tx.dirty = true
}

func newToken() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
