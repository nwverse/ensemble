package extension

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/gemininative"
	"github.com/nwverse/persona/sdk/go/wire"
)

// gemini_native is a pasted-key provider whose pairing page warns before anything is pasted.
func TestGeminiNativePairingWarnsAndTakesASecret(t *testing.T) {
	if !slices.Contains(keyProviders, gemininative.Name) {
		t.Fatal("gemini_native is paired by pasting")
	}
	for _, l := range []lang{"zh", "en"} {
		var text []string
		for _, c := range geminiNativeIntro(l) {
			text = append(text, c.Text)
		}
		all := strings.Join(text, " ") + geminiNativeRow(l)
		for _, w := range map[lang][]string{"zh": {"副号", "家庭组", "临时对话", "风控"}, "en": {"secondary", "family-group", "temporary chat", "Risk"}}[l] {
			if !strings.Contains(all, w) {
				t.Errorf("%s: lacks %q", l, w)
			}
		}
	}
	a := &accounts{}
	v := a.pairViewFor(t, "zh", gemininative.Name)
	var secret bool
	var warned bool
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == "field" && c.Name == fieldCredential && c.Kind == wire.FieldKindSecret && strings.Contains(c.Detail, "state.json") {
				secret = true
			}
			if strings.Contains(c.Text, "副号") {
				warned = true
			}
		}
		if !strings.Contains(s.Footer, "robinfrontend-pa.googleapis.com") {
			t.Errorf("footer says where it goes: %q", s.Footer)
		}
	}
	if !secret || !warned {
		t.Fatalf("pair view %+v", v)
	}
}

// pairViewFor draws the pairing page as if the provider were registered.
func (a *accounts) pairViewFor(t *testing.T, l lang, p string) *wire.View {
	t.Helper()
	club := core.New(core.Options{Registry: provider.NewRegistry(gemininative.New(gemininative.Options{})), FollowUps: []time.Duration{}})
	t.Cleanup(func() { club.Close() })
	a.club = club
	return a.pairView(l, pageState{Page: pagePair, Provider: p})
}

func TestGeminiNativeProblems(t *testing.T) {
	for code, want := range map[string]string{
		provider.CodeAuthFailed:       "Google 登录凭据失效了",
		"INVALID_CREDENTIAL":          "移除后，用新的凭据重新添加",
		provider.CodeRateLimited:      "都在歇着",
		provider.CodeModelUnavailable: "不是来自所选模型",
		"HTTP2_UNAVAILABLE":           "HTTP/2",
	} {
		p, ok := problemOf("zh", code, place{Provider: gemininative.Name})
		if !ok || !strings.Contains(p.Short+p.What+p.Do, want) || p.Code != code {
			t.Errorf("%s = %+v", code, p)
		}
	}
}

func TestManifestCarriesGeminiNative(t *testing.T) {
	var m struct {
		Contributes struct {
			AgentSources []struct {
				Providers []string `json:"providers"`
			} `json:"agent_sources"`
		} `json:"contributes"`
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(pac.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(m.Contributes.AgentSources[0].Providers, gemininative.Name) {
		t.Error("agent source lacks gemini_native")
	}
	for _, h := range []string{"oauth2.googleapis.com", "www.googleapis.com", "robinfrontend-pa.googleapis.com", "lh3.googleusercontent.com"} {
		if !slices.Contains(m.Permissions.Network, h) {
			t.Errorf("network lacks %s", h)
		}
	}
	var descs []string
	for _, tl := range slices.Concat(readTools.Tools, writeTools.Tools) {
		descs = append(descs, tl.Description, string(tl.InputSchema))
	}
	tools := strings.Join(descs, " ")
	for _, w := range []string{"gemini_native", "nano-banana", "gemini-neon-search"} {
		if !strings.Contains(tools, w) {
			t.Errorf("tools lack %q", w)
		}
	}
}
