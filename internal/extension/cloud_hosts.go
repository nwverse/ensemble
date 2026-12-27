package extension

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/cursorcloud"
	"github.com/nwverse/ensemble/internal/provider/grokbot"
	"github.com/nwverse/ensemble/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The cloud_hosts extension point (docs/cloud-hosts.md): the computers some services run for an account, as rows of
// Persona's cloud servers. It lists them, says how each is and opens its page. It starts, wakes and stops nothing, and
// an answer holds no credential, no link with one, and nothing of a conversation.

// cloudHostProviders are the manifest's cloud_hosts contributions and the provider each speaks for. A provider is
// listed only when it is named here and in the manifest.
var cloudHostProviders = map[string]string{
	"cursor":   cursorcloud.Name,
	"grok-bot": grokBot,
}

const (
	cloudHostsMost    = 50 // rows of one contribution, the most recently used first
	cloudHostsFresh   = 30 * time.Second
	cloudHostsAtOnce  = 4                // accounts read at once
	cloudHostsTime    = 17 * time.Second // the hub waits 20 s for a list
	cloudHostTime     = 12 * time.Second // and 15 s for one
	cloudHostsBackoff = time.Minute      // after a 429 that does not say how long
	cloudHostsHoldTop = 10 * time.Minute
)

type cloudHosts struct {
	club *core.Club
	now  func() time.Time

	mu       sync.Mutex
	accounts map[string]*cloudHostCache
}

// cloudHostCache is what was last read of one account, in memory only. Its lock is held while the account is read, so
// that two screens opened together ask the service once.
type cloudHostCache struct {
	mu   sync.Mutex
	held time.Time // the service asked to slow down: nothing is asked before, a refresh included
	list cloudRead[provider.Machines]
	one  map[string]cloudRead[provider.Machine]
}

type cloudRead[T any] struct {
	at    time.Time
	value T
	err   error
}

func newCloudHosts(club *core.Club) *cloudHosts {
	return &cloudHosts{club: club, now: time.Now, accounts: map[string]*cloudHostCache{}}
}

func (c *cloudHosts) handler() ext.Handler {
	ids := make([]string, 0, len(cloudHostProviders))
	for id := range cloudHostProviders {
		ids = append(ids, id)
	}
	return ext.Methods{
		"instances": ext.Method(c.instances),
		"instance":  ext.Method(c.instance),
		"action":    ext.Method(c.action),
	}.For(ids...)
}

func (c *cloudHosts) cache(accountID string) *cloudHostCache {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.accounts[accountID]
	if e == nil {
		e = &cloudHostCache{one: map[string]cloudRead[provider.Machine]{}}
		c.accounts[accountID] = e
	}
	return e
}

// readCloud answers old while it is fresh, else read's answer, which it keeps. Called with e.mu held.
func readCloud[T any](ctx context.Context, c *cloudHosts, e *cloudHostCache, old cloudRead[T], refresh bool, read func() (T, error)) cloudRead[T] {
	now := c.now()
	if !refresh && !old.at.IsZero() && now.Sub(old.at) < cloudHostsFresh {
		return old
	}
	if now.Before(e.held) {
		return cloudRead[T]{at: now, err: &provider.Error{Code: provider.CodeRateLimited}}
	}
	v, err := read()
	if ctx.Err() != nil && err != nil {
		return cloudRead[T]{err: err} // says nothing of the account: not kept
	}
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Code == provider.CodeRateLimited {
		e.held = now.Add(min(cmp.Or(pe.RetryAfter, cloudHostsBackoff), cloudHostsHoldTop))
	}
	return cloudRead[T]{at: now, value: v, err: err}
}

func (c *cloudHosts) instances(ctx context.Context, p wire.CloudInstancesParams) (wire.CloudInstanceList, error) {
	l := lang(p.Locale)
	ctx, cancel := context.WithTimeout(ctx, cloudHostsTime)
	defer cancel()
	space, err := c.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return wire.CloudInstanceList{}, cloudHostError(l, err)
	}
	accounts, err := space.CloudMachineAccounts(ctx, cloudHostProviders[p.Contribution])
	if err != nil {
		return wire.CloudInstanceList{}, cloudHostError(l, err)
	}
	reads := make([]cloudRead[provider.Machines], len(accounts))
	slots := make(chan struct{}, cloudHostsAtOnce)
	var wg sync.WaitGroup
	for i, a := range accounts {
		if a.Status == protocol.AccountPaused {
			continue // the owner paused it: it is not asked, nor is an older answer shown
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			e := c.cache(a.AccountID)
			e.mu.Lock()
			defer e.mu.Unlock()
			e.list = readCloud(ctx, c, e, e.list, p.Refresh, func() (provider.Machines, error) {
				return space.CloudMachines(ctx, a.AccountID, cloudHostsMost)
			})
			reads[i] = e.list
		}()
	}
	wg.Wait()
	return cloudHostList(l, accounts, reads)
}

// cloudHostList puts the accounts' answers together. One account that cannot be read leaves the others listed and
// makes the list partial; when none of them can be, that is the answer.
func cloudHostList(l lang, accounts []store.Account, reads []cloudRead[provider.Machines]) (wire.CloudInstanceList, error) {
	type row struct {
		account string
		at      time.Time
		m       provider.Machine
	}
	var rows []row
	var errs []error
	paused, more := 0, false
	for i, a := range accounts {
		switch r := reads[i]; {
		case a.Status == protocol.AccountPaused:
			paused++
		case r.err != nil:
			errs = append(errs, cloudHostError(l, r.err))
		default:
			more = more || r.value.Partial
			for _, m := range r.value.Machines {
				rows = append(rows, row{a.AccountID, r.at, m})
			}
		}
	}
	if len(errs) > 0 && len(errs)+paused == len(accounts) {
		for _, err := range errs[1:] {
			if cloudCode(err) != cloudCode(errs[0]) {
				return wire.CloudInstanceList{}, cloudHostError(l, nil)
			}
		}
		return wire.CloudInstanceList{}, errs[0]
	}
	slices.SortStableFunc(rows, func(x, y row) int { return cmp.Compare(y.m.LastUsedMs, x.m.LastUsedMs) })
	if len(rows) > cloudHostsMost {
		rows, more = rows[:cloudHostsMost], true
	}
	out := wire.CloudInstanceList{Instances: []wire.CloudInstance{}, Partial: more || paused+len(errs) > 0}
	for _, r := range rows {
		out.Instances = append(out.Instances, cloudHostInstance(l, r.account, r.m, r.at))
	}
	var why []string
	if len(errs) > 0 {
		why = append(why, fmt.Sprintf(l.t("%d 个账号这次没读到", "%d account(s) could not be read"), len(errs)))
	}
	if paused > 0 {
		why = append(why, fmt.Sprintf(l.t("%d 个账号已暂停", "%d account(s) paused"), paused))
	}
	if more {
		why = append(why, fmt.Sprintf(l.t("可能没有列全，最多列最近使用的 %d 台", "there may be more: at most the %d most recently used are listed"), cloudHostsMost))
	}
	out.Detail = strings.Join(why, l.t("；", "; "))
	return out, nil
}

func (c *cloudHosts) instance(ctx context.Context, p wire.CloudInstanceParams) (wire.CloudInstance, error) {
	return c.read(ctx, lang(p.Locale), p.Contribution, p.Instance, p.Refresh)
}

func (c *cloudHosts) read(ctx context.Context, l lang, contribution string, ref wire.CloudInstanceRef, refresh bool) (wire.CloudInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, cloudHostTime)
	defer cancel()
	account, id := string(ref.Account), string(ref.ID)
	space, err := c.club.Space(ctx, core.DefaultSpace)
	if err != nil {
		return wire.CloudInstance{}, cloudHostError(l, err)
	}
	acct, err := space.Account(ctx, account)
	if err != nil {
		return wire.CloudInstance{}, cloudHostError(l, err)
	}
	if acct.Provider != cloudHostProviders[contribution] {
		return wire.CloudInstance{}, cloudHostError(l, &provider.Error{Code: provider.CodeNotFound})
	}
	if acct.Status == protocol.AccountPaused {
		return wire.CloudInstance{}, cloudHostError(l, protocol.Conflict("").Because(protocol.ReasonAccountPaused))
	}
	e := c.cache(account)
	e.mu.Lock()
	defer e.mu.Unlock()
	old := e.one[id]
	if i := slices.IndexFunc(e.list.value.Machines, func(m provider.Machine) bool { return m.ID == id }); i >= 0 && e.list.at.After(old.at) {
		old = cloudRead[provider.Machine]{at: e.list.at, value: e.list.value.Machines[i]}
	}
	r := readCloud(ctx, c, e, old, refresh, func() (provider.Machine, error) { return space.CloudMachine(ctx, account, id) })
	if len(e.one) >= cloudHostsMost {
		clear(e.one)
	}
	e.one[id] = r
	if r.err != nil {
		return wire.CloudInstance{}, cloudHostError(l, r.err)
	}
	return cloudHostInstance(l, account, r.value, r.at), nil
}

// action opens the machine's page: the only action offered. Nothing else is passed on to a service.
func (c *cloudHosts) action(ctx context.Context, p wire.CloudActionParams) (wire.CloudActionResult, error) {
	l := lang(p.Locale)
	if p.Action != wire.CloudActionKindConsole {
		return wire.CloudActionResult{}, &ext.Error{Code: string(wire.CloudErrorCodeUnsupported),
			Message: l.t("Ensemble 只能查看这台机器和打开它的页面", "Ensemble can only show this computer and open its page")}
	}
	inst, err := c.read(ctx, l, p.Contribution, p.Instance, false)
	if err != nil {
		return wire.CloudActionResult{}, err
	}
	return wire.CloudActionResult{Status: wire.CloudActionStatusDone, URL: inst.ConsoleURL}, nil
}

func cloudHostInstance(l lang, account string, m provider.Machine, at time.Time) wire.CloudInstance {
	inst := wire.CloudInstance{
		Account: wire.CloudAccountID(account), ID: wire.CloudInstanceID(m.ID), DisplayName: cloudHostName(l, m),
		State: cloudHostState(m.State), StateDetail: cloudHostDetail(l, m),
		ConsoleURL: m.URL, Actions: []wire.CloudActionKind{wire.CloudActionKindConsole},
		ObservedAt: at.UTC().Truncate(time.Second),
	}
	if m.OS != "" {
		os := m.OS
		if !m.OSCurrent {
			os += l.t("（环境现在的设置）", " (the environment's setting now)")
		}
		inst.Spec = &wire.CloudSpec{OS: os}
	}
	return inst
}

// cloudHostName is the environment, its system and the end of the id. The task's title is left out: Cursor writes it
// from the prompt when none was given, which would put the conversation in the hub's records.
func cloudHostName(l lang, m provider.Machine) string {
	if m.ID == grokbot.MachineID {
		return l.t("Grok Bot 的电脑", "Grok Bot computer")
	}
	env := clipRunes(strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, m.Environment)), 80)
	parts := []string{cmp.Or(env, l.t("未命名环境", "Unnamed environment"))}
	if m.OSCurrent {
		parts = append(parts, m.OS)
	}
	return strings.Join(append(parts, m.ID[max(0, len(m.ID)-8):]), " · ")
}

func cloudHostState(s provider.MachineState) wire.CloudInstanceState {
	switch s {
	case provider.MachineRunning:
		return wire.CloudInstanceStateRunning
	case provider.MachineStarting:
		return wire.CloudInstanceStateStarting
	case provider.MachineStopping:
		return wire.CloudInstanceStateStopping
	case provider.MachineStopped:
		return wire.CloudInstanceStateStopped
	}
	return wire.CloudInstanceStateUnknown
}

func cloudHostDetail(l lang, m provider.Machine) string {
	why := ""
	switch m.Note {
	case provider.MachineNoteWorking:
		why = l.t("任务正在运行", "A task is running")
	case provider.MachineNoteIdle:
		why = l.t("上一轮任务已结束，机器可能已休眠。继续追问会让它恢复，并占用套餐用量", "The last run ended and the machine may be hibernated. A follow-up resumes it and uses your plan")
	case provider.MachineNoteArchived:
		why = l.t("任务已归档，机器可能已被清理", "The task is archived and its machine may have been removed")
	case provider.MachineNoteAsleep:
		why = l.t("机器已休眠", "The computer is asleep")
	case provider.MachineNoteUnread:
		why = l.t("这次没读到机器状态", "Its state could not be read this time")
	}
	if m.LastUsedMs > 0 {
		used := l.t("上次使用 ", "Last used ") + cloudTime(m.LastUsedMs)
		if why == "" {
			return used
		}
		why += l.t("。", ". ") + used
	}
	return why
}

func cloudCode(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// cloudHostError is err in the point's codes, in our words only: a service's own message is never passed on.
func cloudHostError(l lang, err error) error {
	code, msg := wire.CloudErrorCodeFailed, l.t("没读到机器，请稍后再试", "The computers could not be read. Try again later")
	var reason *protocol.Error
	switch {
	case errors.As(err, &reason) && reason.Reason == protocol.ReasonAccountPaused:
		code, msg = wire.CloudErrorCodeNotSignedIn, l.t("这个账号在 Ensemble 里已暂停", "This account is paused in Ensemble")
	case errors.As(err, &reason) && reason.Reason == protocol.ReasonAccountNotFound:
		code, msg = wire.CloudErrorCodeNotFound, l.t("Ensemble 里已没有这个账号", "Ensemble has no such account any more")
	default:
		switch provider.CodeOf(err) {
		case provider.CodeAuthFailed:
			code, msg = wire.CloudErrorCodeNotSignedIn, l.t("登录已失效或没有权限，请在 Ensemble 的账号页重新登录", "The sign-in expired or has no access. Sign in again on Ensemble's accounts page")
		case provider.CodeRateLimited:
			code, msg = wire.CloudErrorCodeRateLimited, l.t("服务商限制了读取次数，请稍后再试", "The service limits how often it is read. Try again later")
		case provider.CodeNotFound:
			code, msg = wire.CloudErrorCodeNotFound, l.t("这台机器已不存在，或这个账号看不到它", "This computer is gone, or this account cannot see it")
		}
	}
	return &ext.Error{Code: string(code), Message: msg}
}
