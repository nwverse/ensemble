package browser

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestGlobalMemoryPolicyDefaultAndExplicit(t *testing.T) {
	t.Setenv(EnvTabIdle, "")
	for _, site := range []Site{SiteGeminiTasks, SiteGeminiAgent, SiteMuse, SiteDots, SiteAIStudio, SiteClaudeCode} {
		a := New(site, nil)
		if !a.TabRecycle().CloseAfterRead {
			t.Fatalf("%s did not default to max savings", site.Provider)
		}
		for _, d := range []time.Duration{30 * time.Second, 90 * time.Second} {
			a.SetTabIdle(d)
			if p := a.TabRecycle(); p.CloseAfterRead || p.Idle != d {
				t.Fatalf("explicit %s: %+v", d, p)
			}
		}
		a.ResetTabIdle()
		if !a.TabRecycle().CloseAfterRead {
			t.Fatal("reset did not restore global default")
		}
	}
	t.Setenv(EnvTabIdle, "90s")
	if p := New(SiteGeminiTasks, nil).TabRecycle(); p.CloseAfterRead || p.Idle != 90*time.Second {
		t.Fatalf("env override lost: %+v", p)
	}
}

func TestGeminiCheckpointAndCloseReceipt(t *testing.T) {
	ctx := context.Background()
	c1, c2 := provider.WithBrowserCheckpoint(ctx), provider.WithBrowserCheckpoint(ctx)
	cred := EncodeCredential(Credential{MachineID: "test-mac", Backend: "ego"})
	var closes int
	d := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if req.Script == closeIdleTabScript {
			closes++
			return hubOutput(t, map[string]any{"tabClosed": closes > 2}), nil
		}
		return hubOutput(t, map[string]any{"ok": true}), nil
	}}
	a := New(SiteGeminiTasks, d)
	a.SetTabIdle(0)
	var out struct{ OK bool }
	if err := a.runSend(c1, cred, "send", &out); err != nil {
		t.Fatal(err)
	}
	if got := a.IdleTabs(time.Now()); len(got) != 0 {
		t.Fatal("send closed before checkpoint")
	}
	a.CloseAfterCheckpoint(c2, cred)
	if closes != 0 {
		t.Fatal("mismatched checkpoint closed the tab")
	}
	a.CloseAfterCheckpoint(c1, cred)
	if closes != 1 {
		t.Fatalf("after exact checkpoint got %d close attempts", closes)
	}
	tabs := a.IdleTabs(time.Now())
	if len(tabs) != 1 {
		t.Fatalf("failed closure erased slot: %+v", tabs)
	}
	if err := a.run(ctx, cred, "must not reopen", &out); provider.CodeOf(err) != provider.CodeBrowserBusy {
		t.Fatalf("could reopen with previous close receipt unresolved: %v", err)
	}
	if !a.CloseIdleTab(ctx, tabs[0].Key) || len(a.IdleTabs(time.Now())) != 0 {
		t.Fatal("Close did not finalize after positive receipt")
	}
}

func TestGeminiHealthyReadKeepsOwnerOpenedTab(t *testing.T) {
	t.Setenv(EnvTabIdle, "")
	d := &zeroResidentDriver{t: t}
	c := context.Background()
	a := New(SiteGeminiTasks, d)
	cred := EncodeCredential(Credential{MachineID: "test-mac", Backend: "ego"})
	if err := a.OpenForUser(c, cred); err != nil {
		t.Fatal(err)
	}
	for j := 0; j < 2; j++ {
		if _, err := a.Verify(c, cred); err != nil {
			t.Fatal(err)
		}
	}
	if d.recyc.Load() != 0 || len(a.IdleTabs(time.Now().Add(time.Hour))) != 0 {
		t.Fatal("successful reads discarded owner protection")
	}
}

func TestGeminiAcknowledgedTaskReopensExactlyOncePerRead(t *testing.T) {
	ctx := provider.WithBrowserCheckpoint(context.Background())
	cred := EncodeCredential(Credential{MachineID: "test-mac", Backend: "ego"})
	var sends, reads, closes int
	var slot string
	d := &fakeDriver{answer: func(req RunRequest) (RunResult, error) {
		if slot == "" {
			slot = req.Slot
		}
		if req.Slot != slot {
			t.Fatalf("opened an unrelated slot: %q", req.Slot)
		}
		switch {
		case req.Script == closeIdleTabScript:
			closes++
			return hubOutput(t, map[string]any{"tabClosed": true}), nil
		case req.Script == "fixture send":
			sends++
			return hubOutput(t, map[string]any{"ok": true}), nil
		default:
			reads++
			if !strings.Contains(req.Script, `"task":"8857"`) || !strings.Contains(req.Script, "__v.tabRecycled = true") {
				t.Fatalf("poll did not use exact task or recycle")
			}
			if reads == 1 {
				closes++
				return hubOutput(t, map[string]any{"error": "http 429", "tabRecycled": true}), nil
			}
			closes++
			return hubOutput(t, map[string]any{"tabRecycled": true, "messages": []map[string]any{{"id": "rc_1", "at": 1001, "text": "done"}}}), nil
		}
	}}
	a := New(SiteGeminiTasks, d)
	a.SetTabIdle(0)
	var ack struct{ OK bool }
	if err := a.runSend(ctx, cred, "fixture send", &ack); err != nil || !ack.OK {
		t.Fatalf("send: %v", err)
	}
	a.CloseAfterCheckpoint(ctx, cred)
	ref := provider.SessionRef{ExternalID: "8857"}
	if _, err := a.ListMessages(ctx, cred, ref, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeRateLimited {
		t.Fatalf("outage became success: %v", err)
	}
	pg, err := a.ListMessages(ctx, cred, ref, provider.ListOptions{})
	if err != nil || len(pg.Messages) != 1 || sends != 1 || reads != 2 || closes != 3 || len(a.IdleTabs(time.Now())) != 0 {
		t.Fatalf("send=%d reads=%d closes=%d page=%+v err=%v", sends, reads, closes, pg, err)
	}
}

func TestGlobalSharedLifecycle(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "fixture", Backend: "ego"})
	d := &zeroResidentDriver{t: t}
	group := NewChatGPTGroup(d)
	group[0].SetTabIdle(0)
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(a *Adapter) {
			defer wg.Done()
			var out struct{}
			if err := a.run(ctx, cred, "fixture", &out); err != nil {
				t.Error(err)
			}
		}(group[i%len(group)])
	}
	wg.Wait()
	if d.recyc.Load() != 64 {
		t.Fatalf("recycled %d", d.recyc.Load())
	}
	if err := group[0].OpenForUser(ctx, cred); err != nil {
		t.Fatal(err)
	}
	for _, a := range group {
		var out struct{}
		if err := a.run(ctx, cred, "fixture", &out); err != nil {
			t.Fatal(err)
		}
	}
	if d.recyc.Load() != 64 {
		t.Fatal("sibling closed owner tab")
	}
}

func TestGlobalCheckpointCapabilities(t *testing.T) {
	for _, tc := range []struct {
		site  Site
		close bool
	}{{SiteDots, true}, {SiteClaudeCode, true}, {SiteChatGPTWork, true}, {SiteAIStudio, false}, {SiteMuse, false}, {SiteClaudeChat, false}} {
		t.Run(tc.site.Provider, func(t *testing.T) {
			d := &zeroResidentDriver{t: t}
			a := New(tc.site, d)
			a.SetTabIdle(0)
			cred := EncodeCredential(Credential{MachineID: "fixture", Backend: "ego"})
			ctx := provider.WithBrowserCheckpoint(context.Background())
			var out struct{}
			if err := a.runSend(ctx, cred, "fixture", &out); err != nil {
				t.Fatal(err)
			}
			if len(a.IdleTabs(time.Now().Add(time.Hour))) != 0 {
				t.Fatal("uncommitted send exposed to reaper")
			}
			a.CloseAfterCheckpoint(ctx, cred)
			if (d.closes.Load() == 1) != tc.close {
				t.Fatal("wrong recovery capability")
			}
			if !tc.close && len(a.IdleTabs(time.Now().Add(time.Hour))) != 0 {
				t.Fatal("nonresumable tab exposed")
			}
		})
	}
}

func TestGlobalCloseFailureAndProtectedReads(t *testing.T) {
	script := `const assert = require("node:assert/strict");
async function read(value, task) {` + recycleScript("return value;") + `}
(async()=>{
let n=0;
const task={finish:async()=>{n++;return {tabClosed:true}}};
for(const state of [{busy:true},{card:{}},{signedIn:false},{error:"auth"},{live:true},{needsApproval:true},{tabUntouched:true}]) {
 await read(state,task);
}
assert.equal(n,0);
for(const finish of [undefined,async()=>false,async()=>({tabClosed:false}),async()=>{throw Error()}]){
 const r=await read({}, {finish});
 assert.equal(r.tabCloseFailed,true);
 assert.equal(r.tabRecycled,undefined);
}
assert.equal((await read({error:"http 429"},task)).tabRecycled,true);
assert.equal(n,1);
})().catch(e=>{ console.error(e);process.exitCode=1; });`
	if out, err := exec.Command("node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestGlobalUnknownSendNeverRotates(t *testing.T) {
	var slots []string
	a := New(SiteDots, &fakeDriver{answer: func(r RunRequest) (RunResult, error) {
		slots = append(slots, r.Slot)
		return RunResult{}, errors.New("ego-browser 没有给出结果")
	}})
	a.SetTabIdle(0)
	cred := EncodeCredential(Credential{MachineID: "fixture", Backend: "ego"})
	ctx := provider.WithBrowserCheckpoint(context.Background())
	var out struct{}
	if err := a.runSend(ctx, cred, "fixture", &out); err == nil {
		t.Fatal("uncertain send reported success")
	}
	if len(slots) != 1 || len(a.IdleTabs(time.Now().Add(time.Hour))) != 0 {
		t.Fatal("unconfirmed send retried or reaped")
	}
	_ = a.run(ctx, cred, "read", &out)
	if len(slots) != 2 || slots[0] != slots[1] {
		t.Fatal("uncertain slot rotated")
	}
}
