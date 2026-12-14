package gemininative

import (
	"sync"
	"time"
)

// How long a Google account of a pool rests after Google said no. Quota is per model (Neon's allowance says
// nothing of Hydrogen's); a refused sign-in is the whole account's, until the owner pastes a new credential (a new
// refresh token is a new slot).
const (
	CoolQuotaExhausted = time.Hour        // QUOTA_EXHAUSTED and its GXU / fast-flash kin (downgrade reasons 2, 3, 6)
	CoolQuotaLow       = 5 * time.Minute  // GXU_BUDGET_LOW (8): transient
	CoolRateLimited    = 10 * time.Minute // HTTP 429 / gRPC RESOURCE_EXHAUSTED without a Retry-After
	CoolAuth           = 30 * time.Minute // the refresh was refused or the token was not accepted
)

// pool is the multi-account state of every credential this process has used, in memory only: which Google
// account rests until when, and where each credential's rotation stands. Nothing of it is a secret (slots are
// named by hashes) and losing it on restart only means one more refusal per resting account.
type pool struct {
	mu     sync.Mutex
	until  map[string]time.Time // slot id + "\x00" + model id ("" for the whole account)
	cursor map[string]int       // credential fingerprint -> next slot to start from
}

func newPool() *pool { return &pool{until: map[string]time.Time{}, cursor: map[string]int{}} }

func coolKey(s Slot, model string) string { return s.id() + "\x00" + model }

// order is the credential's slots to try for model, round-robin from where the last turn started, without those
// resting; wait is how long until the first resting one is back when none is free (0 when one is).
func (p *pool) order(c Credential, model string, now time.Time) (slots []Slot, wait time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(c.Accounts)
	if n == 0 {
		return nil, 0
	}
	fp := c.fingerprint()
	start := p.cursor[fp] % n
	p.cursor[fp] = (start + 1) % n
	for i := 0; i < n; i++ {
		s := c.Accounts[(start+i)%n]
		rest := max(p.restLocked(coolKey(s, ""), now), p.restLocked(coolKey(s, model), now))
		if rest <= 0 {
			slots = append(slots, s)
			continue
		}
		if wait == 0 || rest < wait {
			wait = rest
		}
	}
	if len(slots) > 0 {
		wait = 0
	}
	return slots, wait
}

// wait is how long until the first of the credential's slots is free for model again (0 when one is now), without
// moving the rotation.
func (p *pool) wait(c Credential, model string, now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	var wait time.Duration
	for _, s := range c.Accounts {
		rest := max(p.restLocked(coolKey(s, ""), now), p.restLocked(coolKey(s, model), now))
		if rest <= 0 {
			return 0
		}
		if wait == 0 || rest < wait {
			wait = rest
		}
	}
	return wait
}

func (p *pool) restLocked(key string, now time.Time) time.Duration {
	u, ok := p.until[key]
	if !ok {
		return 0
	}
	if !u.After(now) {
		delete(p.until, key)
		return 0
	}
	return u.Sub(now)
}

// rest puts a slot to rest for model ("" for every model) until now+d, never shortening a longer rest.
func (p *pool) rest(s Slot, model string, now time.Time, d time.Duration) {
	if d <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	key := coolKey(s, model)
	if u := now.Add(d); u.After(p.until[key]) {
		p.until[key] = u
	}
}

// clear ends a slot's rest for model after it answered.
func (p *pool) clear(s Slot, model string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.until, coolKey(s, model))
}

// SlotState is one Google account of a credential as the pool sees it now (for an owner's page: no secret).
type SlotState struct {
	Label     string
	ID        string
	RestUntil time.Time // zero when it is not resting for any model
	Reason    string    // "auth" when its sign-in was refused, "quota" when a model's allowance ran out
}

// states is every slot's rest.
func (p *pool) states(c Credential, models []string, now time.Time) []SlotState {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]SlotState, 0, len(c.Accounts))
	for _, s := range c.Accounts {
		st := SlotState{Label: s.Label, ID: s.id()}
		if r := p.restLocked(coolKey(s, ""), now); r > 0 {
			st.RestUntil, st.Reason = now.Add(r), "auth"
		}
		for _, m := range models {
			if r := p.restLocked(coolKey(s, m), now); r > 0 && now.Add(r).After(st.RestUntil) {
				st.RestUntil = now.Add(r)
				if st.Reason == "" {
					st.Reason = "quota"
				}
			}
		}
		out = append(out, st)
	}
	return out
}
