package extension

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/store"
)

func cloudPageFrom(t *testing.T, v *wire.View, key string) pageState {
	t.Helper()
	for _, section := range v.Sections {
		for _, item := range section.Items {
			if item.Action == nil || item.Action.Push == nil {
				continue
			}
			var st pageState
			if json.Unmarshal([]byte(item.Action.Push.State), &st) == nil && st.Page == pageCloud && st.CloudSession == key {
				return st
			}
		}
	}
	t.Fatalf("no cloud navigation for %q", key)
	return pageState{}
}

func cloudJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCloudAccountEntry(t *testing.T) {
	ctx := t.Context()
	club := core.New(core.Options{Registry: provider.NewRegistry(named{"dots"}, named{"chatgpt_work"}, named{"chatgpt_codex"}, named{"chatgpt_chat"}, named{grokBot}), FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{}`))
	sp, err := club.Space(ctx, core.DefaultSpace)
	if err != nil {
		t.Fatal(err)
	}
	var first pageState
	for _, tc := range []struct {
		p, url, tip string
		shell       bool
	}{
		{"dots", "https://chatgpt.com/dots/sample-1", "Dot 中选择", true},
		{"chatgpt_work", "https://chatgpt.com/c/sample-1", "Work Cloud", true},
		{"chatgpt_codex", "https://chatgpt.com/local/sample-1", "Codex", true},
		{"chatgpt_chat", "https://chatgpt.com/c/sample-1", "原对话提供浏览器", false},
		{grokBot, "", "共用文件", true},
	} {
		a, err := sp.AddAccount(ctx, protocol.AddAccountParams{Provider: tc.p, Credential: "fake-cloud-credential"})
		if err != nil {
			t.Fatal(err)
		}
		s := store.Session{AccountID: a.AccountID, Provider: tc.p, ExternalID: "sample-1", Title: "Review me", Kind: protocol.KindTask, RankTimeMs: 1788800000000, Ref: map[string]string{"url": "https://invalid.example/private"}}
		s.SessionKey = core.SessionKey(tc.p, a.AccountID, s.ExternalID)
		hidden := s
		hidden.ExternalID = "hidden"
		hidden.SessionKey = core.SessionKey(tc.p, a.AccountID, hidden.ExternalID)
		hidden.Title = "private-title"
		hidden.IsHidden = true
		if _, err = sp.Store().UpsertSessions(ctx, []store.Session{s, hidden}, 1); err != nil {
			t.Fatal(err)
		}
		list := cloudPageFrom(t, render(t, h, pageState{Page: pageAccount, Account: a.AccountID}), "")
		v := render(t, h, list)
		if strings.Contains(cloudJSON(t, v), "private-title") {
			t.Fatal("hidden task listed")
		}
		detail := cloudPageFrom(t, v, s.SessionKey)
		if first.Account != "" {
			forged := detail
			forged.CloudSession = first.CloudSession
			if strings.Contains(cloudJSON(t, render(t, h, forged)), "https://chatgpt.com/") {
				t.Fatal("foreign session")
			}
		} else {
			first = detail
		}
		if _, err = sp.Store().UpsertMessages(ctx, s.SessionKey, []store.Message{{ExternalID: "r", Role: protocol.RoleAssistant, Blocks: []protocol.Block{protocol.TextBlock("ENSEMBLE_OS_V1 Darwin arm64")}, CreateTimeMs: 1788800000000}}, 1); err != nil {
			t.Fatal(err)
		}
		data := cloudJSON(t, render(t, h, detail))
		if !strings.Contains(data, tc.tip) || !strings.Contains(data, tc.url) || strings.Contains(data, "Darwin arm64") != tc.shell || strings.Contains(data, actCloudInspect) || strings.Contains(data, "invalid.example") || strings.Contains(data, "fake-cloud-credential") || strings.Contains(data, actTakeover) {
			t.Fatalf("%s unexpected view %s", tc.p, data)
		}
		if act(t, h, detail, actCloudInspect, nil).Toast == "" {
			t.Fatal("forged read accepted")
		}
		if _, err = sp.Store().UpsertMessages(ctx, s.SessionKey, []store.Message{{ExternalID: "r2", Role: protocol.RoleUser, Blocks: []protocol.Block{protocol.TextBlock("ENSEMBLE_OS_V1 Darwin arm64")}, CreateTimeMs: 1788800000001}}, 1); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(cloudJSON(t, render(t, h, detail)), "Darwin arm64") {
			t.Fatal("old or user-provided report")
		}
		detail.CloudSession = hidden.SessionKey
		if strings.Contains(cloudJSON(t, render(t, h, detail)), "private-title") {
			t.Fatal("hidden task opened")
		}
		status := protocol.AccountError
		if err = sp.Store().UpdateAccount(ctx, a.AccountID, store.AccountPatch{Status: &status}, 2); err != nil {
			t.Fatal(err)
		}
		data = cloudJSON(t, render(t, h, list))
		if !strings.Contains(data, "重新登录") || strings.Contains(data, "Review me") {
			t.Fatal("account error should require sign-in")
		}
	}
}

func TestCloudRejectUntrustedInput(t *testing.T) {
	for _, id := range []string{"", "../x", "a?token=b", "a#fragment", "a%2Fb", "foo.bar", "http://example.com", strings.Repeat("a", 161)} {
		if cloudURL("dots", id) != "" || cloudURL("cursor_cloud", id) != "" {
			t.Fatal(id)
		}
	}
	for _, line := range []string{"Linux", "ENSEMBLE_OS_V1 Darwin arm64\nmore", "ENSEMBLE_OS_V1 Linux x86_64 extra", "ENSEMBLE_OS_V1 Other arch"} {
		if guestLine.MatchString(line) {
			t.Fatal(line)
		}
	}
}

func TestCloudOSReports(t *testing.T) {
	for _, line := range []string{"Ubuntu aarch64", "Ubuntu x86_64", "Windows x64", "Windows arm64", "Darwin arm64", "Linux x86_64"} {
		if !guestLine.MatchString("ENSEMBLE_OS_V1 " + line) {
			t.Fatal(line)
		}
	}
	for _, line := range []string{"Windows amd64", "Windows x64 more", "Ubuntu x64", "Windows x64\nUbuntu arm64", "Windows x64?token=a"} {
		if guestLine.MatchString("ENSEMBLE_OS_V1 " + line) {
			t.Fatal(line)
		}
	}
}
