package core

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/ensemble/internal/provider/browser"
)

const lifecycleSetting = "browser_tab_idle"

// One registry owns the physical slots shared by all spaces. Only the standalone
// default space persists this setting. The extension host supplies its own config.
func (c *Club) ApplyBrowserLifecycle(raw string) error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	return c.applyLifecycle(raw)
}
func (c *Club) applyLifecycle(raw string) error {
	value := strings.TrimSpace(raw)
	if value == "" {
		value = "auto"
	}
	d, env := browser.TabIdleFromEnv()
	if !env && value != "auto" {
		var err error
		d, err = browser.ParseTabIdle(value)
		if err != nil {
			return err
		}
	}
	if env {
		value = d.String()
	}
	for _, ad := range c.Registry().Adapters() {
		if b, ok := ad.(interface{ SetTabIdle(time.Duration) }); ok {
			b.SetTabIdle(d)
		}
	}
	c.lifecycle = value
	return nil
}
func (s *Space) lifecycleStatus() (string, bool) {
	c := s.club
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	_, env := browser.TabIdleFromEnv()
	return c.lifecycle, env || !c.opts.StandaloneLifecycle || s.name != DefaultSpace
}
func (s *Space) saveLifecycle(ctx context.Context, v string) error {
	switch v {
	case "auto", "0s", "30s", "90s":
	default:
		return badInput("invalid browser_tab_idle")
	}
	if _, locked := s.lifecycleStatus(); locked {
		return badInput("browser_tab_idle managed by host")
	}
	c := s.club
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if err := s.store.PutSetting(ctx, lifecycleSetting, v); err != nil {
		return err
	}
	return c.applyLifecycle(v)
}

// Background retries share a budget per account. Interactive calls bypass it.
type pollFailure struct {
	failures uint
	until    int64
}

func (s *Space) recordPoll(id string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.pollFailures, id)
		return
	}
	if s.pollFailures == nil {
		s.pollFailures = map[string]pollFailure{}
	}
	p := s.pollFailures[id]
	p.failures = min(p.failures+1, 7)
	p.until = s.now() + (10 * time.Second << (p.failures - 1)).Milliseconds()
	s.pollFailures[id] = p
}
