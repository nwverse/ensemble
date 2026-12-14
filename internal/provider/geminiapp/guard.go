package geminiapp

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
)

// The four guards that keep a turn in its own task, conversation and account (GeminiDock's 四重防串话护栏, as
// Ensemble applies them):
//
//  1. Lease under the lock (pool.go): a conversation is bound to one task under conv_pool.lock, by this process,
//     until the task is seen done (then reserved a while for its follow-ups) or the binding lapses. Which
//     conversation a task owns is kept in the pool (TaskBinding), never read from the task's directory, which
//     Gemini writes in. A new task is never typed into a conversation another task holds (the helper is told to
//     exclude every one that is not a free candidate, and an answer naming an excluded one is not trusted: the task
//     then owns none), and a follow-up, a stop or a turn's state acts only on a conversation its task still owns
//     (PoolTx.Owned), all under the lock so no two helper calls ever drive the window at once.
//  2. Live check (liveRefusal): before a pooled conversation is reused or a task continued, the helper reads it in
//     Gemini.app's sidebar; one working (进行中 / stop button) or waiting on a confirmation (需要注意) is skipped or
//     refused, never typed into.
//  3. Account and folder (checkAccount, checkTaskAccount): the active Gemini.app account (account_config alias,
//     cross-checked with the helper's reading) must be the one the credential is pinned to, and the one and folder
//     the task was started in; the pool offers a conversation only to its own folder and account.
//  4. Isolation (tasks.go): each task has its own directory, each turn its own brief and result file, and every
//     prompt ends with the isolation note; an answer is read only from that turn's own file, never from the window.

// errSendUnknown: the helper may have typed the prompt, but did not confirm it (cut off, or GeminiDock's code 14).
var errSendUnknown = errors.New("geminiapp: send not confirmed")

func sendUnknown(err error) bool { return errors.Is(err, errSendUnknown) }

// checkAccount is guard 3 for an account: pinned to alias want, Gemini.app must be signed in as want now. An
// account that is not pinned takes whichever is active (each task then keeps the one it started in).
func checkAccount(want, active string) error {
	if want == "" || want == active {
		return nil
	}
	return &provider.Error{Code: provider.CodeAuthFailed, Cause: causeAccount}
}

// checkTaskAccount is guard 3 for a task: it continues only under the account and in the connected folder it was
// started in (as the pool's binding records them, not the task's own directory, which Gemini writes in).
func checkTaskAccount(b TaskBinding, alias, mount string) error {
	if b.Alias != alias {
		return &provider.Error{Code: provider.CodeAuthFailed, Cause: causeAccount}
	}
	if b.Mount != mount {
		return &provider.Error{Code: provider.CodeNotFound, Cause: causeNotConnected}
	}
	return nil
}

// liveRefusal is guard 2: why a conversation must not be typed into now, nil when it may.
func liveRefusal(st HelperResult) error {
	switch {
	case st.ConvFound != nil && !*st.ConvFound:
		return &provider.Error{Code: provider.CodeNotFound, Cause: causeConvLost}
	case st.NeedsAttention:
		// Paused on a confirmation in Gemini.app: the owner answers it there first.
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true, Cause: causeNeedsAttention}
	case st.InProgress:
		return &provider.Error{Code: provider.CodeBrowserBusy, Retryable: true, Cause: causeConvBusy}
	}
	return refusal(st)
}

// bestMount is the folder connected in Gemini.app that dir lies in (the deepest one), "" when none.
func bestMount(dir string, connected []string) string {
	best := ""
	for _, c := range connected {
		c = strings.TrimSpace(c)
		if c == "" || !filepath.IsAbs(c) {
			continue
		}
		c = filepath.Clean(c)
		if r, err := filepath.EvalSymlinks(c); err == nil {
			c = r
		}
		if within(dir, c) && len(c) > len(best) {
			best = c
		}
	}
	return best
}

// within says whether dir is root or inside it.
func within(dir, root string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}
