package extension

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/mcpgw"
)

func gwStatusOf(t *testing.T, fx *gwFixture) gatewayStatusAnswer {
	t.Helper()
	res, err := (&tools{club: fx.club, handoffs: fx.watch}).gatewayStatus(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var out gatewayStatusAnswer
	if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The pairing window on the page: closed by default, opened for 5, 10 or 30 minutes behind a confirmation with a
// countdown, closed on demand; the status tool tells open or closed with the closing time.
func TestMCPGatewayPairingWindowPage(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	top := pageState{Page: pageMCPGateway}
	v := fx.render(t, "zh-Hans", HomeUI, top)
	sec := gwSection(v, "配对窗口")
	if !strings.Contains(text(v), "已关闭") || buttons(v)[actGWWindowOpen] == nil || buttons(v)[actGWWindowOpen][0].Confirm == "" {
		t.Fatalf("closed window section: %+v", sec)
	}
	if out := gwStatusOf(t, fx); out.Gateway.PairingWindow != "closed" || out.Gateway.PairingWindowCloses != "" {
		t.Fatalf("status: %+v", out.Gateway)
	}
	if r := fx.act(t, top, actGWWindowOpen, map[string]string{fieldGWMinutes: "7"}); !strings.Contains(r.Toast, "5、10 或 30") {
		t.Fatalf("7 minutes: %s", r.Toast)
	}
	before := time.Now()
	r := fx.act(t, top, actGWWindowOpen, map[string]string{fieldGWMinutes: "30", fieldGWCloseOn: "true"})
	w, _ := fx.st.PairingWindow(ctx, time.Now())
	if !w.Open || w.OpenedBy != mcpgw.WindowByOwner || !w.CloseOnPair || time.UnixMilli(w.OpenUntil).Sub(before) < 29*time.Minute ||
		!strings.Contains(r.Toast, "30 分钟") {
		t.Fatalf("opened: %+v %s", w, r.Toast)
	}
	v = fx.render(t, "zh-Hans", HomeUI, top)
	if !strings.Contains(text(v), "开放中") || !strings.Contains(text(v), "还剩") || buttons(v)[actGWWindowClose] == nil || v.RefreshAfter != 30 {
		t.Fatalf("open window section (refresh %d): %s", v.RefreshAfter, text(v))
	}
	out := gwStatusOf(t, fx)
	if out.Gateway.PairingWindow != "open" || out.Gateway.PairingWindowCloses == "" || out.Gateway.PairingWindowBy != "owner" {
		t.Fatalf("status open: %+v", out.Gateway)
	}
	fx.act(t, top, actGWWindowClose, nil)
	if w, _ := fx.st.PairingWindow(ctx, time.Now()); w.Open || w.CloseReason != mcpgw.WindowClosedOwner {
		t.Fatalf("closed: %+v", w)
	}
	out = gwStatusOf(t, fx)
	if out.Gateway.PairingWindow != "closed" || out.Gateway.PairingWindowClosed == "" || out.Gateway.PairingWindowReason != "owner" ||
		out.Gateway.Audit24h == nil || out.Gateway.Audit24h.Opened != 1 || out.Gateway.Audit24h.Closed != 1 {
		t.Fatalf("status closed: %+v", out.Gateway)
	}
	// An account's own page says the window is closed before a code by hand.
	if v := fx.render(t, "zh-Hans", HomeUI, pageState{Page: pageMCPGateway, Account: fx.duetID}); !strings.Contains(text(v), "配对窗口关着") {
		t.Fatalf("account page: %s", text(v))
	}
}

// The Funnel on the page: the switch asks the gateway (through the database) behind a confirmation, what is missing
// is spelled out as the owner's steps, and once on, making it the default names the accounts still paired at the old
// address; switching it off puts the default back. The status tool reports on/off and the addresses.
func TestMCPGatewayFunnelPage(t *testing.T) {
	fx := newGWFixture(t, true)
	ctx := context.Background()
	top := pageState{Page: pageMCPGateway}
	// One account paired at the old address.
	fx.act(t, top, actGWIssue, map[string]string{fieldGWAccount: fx.duetID})
	code, _ := fx.a.gwState.code(fx.duetID)
	fx.act(t, top, actGWWindowOpen, nil)
	if !signInWithCode(fx.gw.Handler(), code.Code) {
		t.Fatal("sign in")
	}
	v := fx.render(t, "zh-Hans", HomeUI, top)
	if !strings.Contains(text(v), "还没有检查过") || buttons(v)[actGWFunnelOn] == nil {
		t.Fatalf("funnel before any check: %s", text(v))
	}
	allConfirm(t, "funnel off", v)
	// The gateway found the attribute missing.
	_, _ = fx.st.DB().Exec(`UPDATE mcp_funnel SET checks = ? WHERE id = 1`, `{"installed":true,"logged_in":true,"https_certificates":true,"missing":["funnel_node_attr_missing"],"checked_at":1}`)
	if v := fx.render(t, "zh-Hans", HomeUI, top); !strings.Contains(text(v), "nodeAttrs") {
		t.Fatalf("missing steps: %s", text(v))
	}
	if out := gwStatusOf(t, fx); out.Gateway.Funnel.State != "off" || out.Gateway.Funnel.Ready || !slices.Contains(out.Gateway.Funnel.Missing, mcpgw.FunnelMissingAttr) {
		t.Fatalf("status missing: %+v", out.Gateway.Funnel)
	}
	r := fx.act(t, top, actGWFunnelOn, nil)
	if f, _ := fx.st.Funnel(ctx); !f.Desired || f.State != mcpgw.FunnelPending || !strings.Contains(r.Toast, "开启") {
		t.Fatalf("asked on: %+v %s", f, r.Toast)
	}
	// The gateway did it.
	funnel := "https://ens.tailnet-test.ts.net"
	_, _ = fx.st.DB().Exec(`UPDATE mcp_funnel SET state = 'on', url = ?, port = 443, checks = '{"checked_at":1}' WHERE id = 1`, funnel)
	v = fx.render(t, "zh-Hans", HomeUI, top)
	def := buttons(v)[actGWFunnelDefault]
	if len(def) != 1 || !strings.Contains(def[0].Confirm, "不会被断开") || !strings.Contains(text(v), "仍连在") ||
		!strings.Contains(text(v), gwTestIssuer+"/mcp") {
		t.Fatalf("funnel on, not default: %s", text(v))
	}
	allConfirm(t, "funnel on", v)
	out := gwStatusOf(t, fx)
	if out.Gateway.Funnel.State != "on" || out.Gateway.Funnel.IsDefault || out.Gateway.PublicURL != gwTestIssuer ||
		!slices.Contains(out.Gateway.Addresses, funnel) {
		t.Fatalf("status on: %+v", out.Gateway)
	}
	fx.act(t, top, actGWFunnelDefault, map[string]string{fieldGWIssuer: gwIssuerFunnel})
	out = gwStatusOf(t, fx)
	if !out.Gateway.Funnel.IsDefault || out.Gateway.PublicURL != funnel || out.Gateway.MCPURL != funnel+"/mcp" {
		t.Fatalf("status default: %+v", out.Gateway)
	}
	i := slices.IndexFunc(out.Accounts, func(a gatewayStatusAccount) bool { return a.AccountID == fx.duetID })
	if i < 0 || !out.Accounts[i].Paired || !out.Accounts[i].NeedsRepairForDefault || !slices.Contains(out.Accounts[i].PairedAtAddrs, gwTestIssuer+"/mcp") {
		t.Fatalf("paired account after the switch: %+v", out.Accounts)
	}
	// Switching off puts the default back; the old pairing never moved.
	fx.act(t, top, actGWFunnelOff, nil)
	if f, _ := fx.st.Funnel(ctx); f.Desired || f.DefaultIssuer != "" {
		t.Fatalf("asked off: %+v", f)
	}
	paired, _ := fx.st.PairedAccounts(ctx, time.Now())
	if len(paired) != 1 || paired[0].AccountID != fx.duetID {
		t.Fatalf("pairing touched: %+v", paired)
	}
}
