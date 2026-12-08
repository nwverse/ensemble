package extension

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

// The emergency write freeze on the page: a destructive, confirmed switch with an optional reason, a confirmed resume,
// a warning while the running gateway predates the freeze, and the last day's calls; the status tool reports it.
func TestMCPGatewayFreezePage(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	top := pageState{Page: pageMCPGateway}
	v := fx.render(t, "zh-Hans", HomeUI, top)
	sec := gwSection(v, "紧急冻结写入")
	if sec == nil {
		t.Fatalf("no freeze section: %s", text(v))
	}
	freeze, _ := actionIn(sec.Items, actGWFreeze)
	if early, _ := actionIn(sec.Items, actGWUnfreeze); freeze == nil || freeze.Confirm == "" || !freeze.Submit || early != nil {
		t.Fatalf("not frozen section: %+v", sec)
	}
	allConfirm(t, "freeze off", v)
	// The fixture's gateway never recorded that it enforces the freeze: the page says it is too old.
	if !strings.Contains(text(v), "旧版本") {
		t.Fatalf("no outdated-gateway warning: %s", text(v))
	}
	if _, err := fx.st.DB().Exec(`UPDATE mcp_gateway_freeze SET enforcer_at = ? WHERE id = 1`, time.Now().Add(time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if v := fx.render(t, "zh-Hans", HomeUI, top); strings.Contains(text(v), "旧版本") {
		t.Fatalf("warning with a current gateway: %s", text(v))
	}
	out := gwStatusOf(t, fx)
	if wf := out.Gateway.WriteFreeze; wf.State != "not_frozen" || !wf.Supported || wf.RunningGatewayOutdated {
		t.Fatalf("status not frozen: %+v", wf)
	}
	if c := out.Gateway.Calls24h; c == nil || !c.Available || c.Total != 0 {
		t.Fatalf("status calls: %+v", c)
	}

	r := fx.act(t, top, actGWFreeze, map[string]string{fieldGWFreezeReason: "  可能泄露  "})
	f, err := fx.st.GatewayFreeze(ctx)
	if err != nil || !f.Frozen || f.Reason != "可能泄露" || f.FrozenBy != mcpgw.FreezeByOwner || !strings.Contains(r.Toast, "已冻结") {
		t.Fatalf("frozen: %+v %v %s", f, err, r.Toast)
	}
	if r := fx.act(t, top, actGWFreeze, nil); !strings.Contains(r.Toast, "本来就已冻结") {
		t.Fatalf("freeze twice: %s", r.Toast)
	}
	// Calls the gateway counted: one visible account, one not on this club.
	for _, row := range []struct {
		acct, tool, code string
		n                int
	}{{fx.duetID, "ensemble_report_status", mcpgw.CallFrozen, 2}, {fx.duetID, "ensemble_inbox_pull", mcpgw.CallOK, 3}, {"acct_elsewhere", "ensemble_inbox_pull", mcpgw.CallOK, 7}} {
		if _, err := fx.st.DB().Exec(`INSERT INTO mcp_call_audit (minute_bucket, account_id, tool, code, repo, count) VALUES (?, ?, ?, ?, '', ?)`,
			time.Now().Truncate(time.Minute).UnixMilli(), row.acct, row.tool, row.code, row.n); err != nil {
			t.Fatal(err)
		}
	}
	v = fx.render(t, "zh-Hans", HomeUI, top)
	sec = gwSection(v, "紧急冻结写入")
	unfreeze, _ := actionIn(sec.Items, actGWUnfreeze)
	if unfreeze == nil || unfreeze.Confirm == "" || !strings.Contains(text(v), "已冻结写入") || !strings.Contains(text(v), "可能泄露") ||
		!strings.Contains(text(v), "冻结拦截 2") {
		t.Fatalf("frozen section: %s", text(v))
	}
	allConfirm(t, "freeze on", v)
	out = gwStatusOf(t, fx)
	wf := out.Gateway.WriteFreeze
	if wf.State != "frozen" || wf.FrozenAt == "" || wf.Reason != "可能泄露" {
		t.Fatalf("status frozen: %+v", wf)
	}
	// Only the accounts the answer may show are summed.
	if c := out.Gateway.Calls24h; c == nil || c.Total != 5 || c.Frozen != 2 || c.OK != 3 || len(c.ByTool) != 2 {
		t.Fatalf("status calls: %+v", c)
	}
	if r := fx.act(t, top, actGWUnfreeze, nil); !strings.Contains(r.Toast, "已恢复写入") {
		t.Fatalf("resume: %s", r.Toast)
	}
	if f, _ := fx.st.GatewayFreeze(ctx); f.Frozen || f.UnfrozenAt == 0 {
		t.Fatalf("resumed: %+v", f)
	}
	if out := gwStatusOf(t, fx); out.Gateway.WriteFreeze.State != "not_frozen" || out.Gateway.WriteFreeze.UnfrozenAt == "" {
		t.Fatalf("status resumed: %+v", out.Gateway.WriteFreeze)
	}
}

// A gateway database without the freeze table (an older gateway): the page reads not frozen and says why, offers no
// switch, and the status tool says it is unsupported.
func TestMCPGatewayFreezeOldDatabase(t *testing.T) {
	fx := newGWFixture(t, true)
	top := pageState{Page: pageMCPGateway}
	if _, err := fx.st.DB().Exec(`DROP TABLE mcp_gateway_freeze; DROP TABLE mcp_call_audit`); err != nil {
		t.Fatal(err)
	}
	v := fx.render(t, "zh-Hans", HomeUI, top)
	sec := gwSection(v, "紧急冻结写入")
	if sec == nil || !strings.Contains(text(v), "不可用") || !strings.Contains(text(v), "旧版网关") {
		t.Fatalf("old database section: %s", text(v))
	}
	if a, _ := actionIn(sec.Items, actGWFreeze); a != nil {
		t.Fatal("a freeze switch on a database that cannot freeze")
	}
	out := gwStatusOf(t, fx)
	if wf := out.Gateway.WriteFreeze; wf.State != "not_frozen" || wf.Supported {
		t.Fatalf("status: %+v", wf)
	}
	if c := out.Gateway.Calls24h; c == nil || c.Available {
		t.Fatalf("status calls: %+v", c)
	}
	// An action sent anyway (an old page) is refused in words.
	if r := fx.act(t, top, actGWFreeze, nil); !strings.Contains(r.Toast, "不支持冻结") {
		t.Fatalf("freeze on an old database: %s", r.Toast)
	}
	// The English page says the same.
	if v := fx.render(t, "en", HomeUI, top); !strings.Contains(text(v), "older gateway") {
		t.Fatalf("english: %s", text(v))
	}
}
