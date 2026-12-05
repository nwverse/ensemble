package extension

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	pac "github.com/nwverse/ensemble"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/names"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// withPicture is a provider whose one conversation carries avatar, as a roster would list it.
type withPicture struct {
	named
	avatar string
}

func (w withPicture) ListSessions(context.Context, string) ([]provider.RemoteSession, error) {
	return []provider.RemoteSession{{ExternalID: "main", Title: "Main", Kind: protocol.KindMain, CanSend: true, AvatarURL: w.avatar}}, nil
}

func pngDataURL(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
}

const ownPicture = "https://images.example.com/bot_alpha.png"

// startPictured pairs Grok Bot with a bot picture at an https address, Muse with one given as PNG data, Gemini with
// an SVG shape (no https address, and the hub takes no SVG from ui.image), and Claude Duet and ChatGPT Dots with none.
func startPictured(t *testing.T) (*exttest.Host, map[string]protocol.Account) {
	t.Helper()
	pngData := pngDataURL(t)
	reg := provider.NewRegistry(withPicture{named{grokBot}, ownPicture}, withPicture{named{"muse"}, pngData},
		withPicture{named{"gemini_tasks"}, "data:image/svg+xml;base64,PHN2Zy8+"}, named{"claude_duet"}, named{"dots"},
		named{"cue"}, named{"groq"})
	club := core.New(core.Options{Registry: reg, FollowUps: []time.Duration{}, WatchLimit: -1})
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"demo_echo":true}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	for _, p := range []string{grokBot, "muse", "gemini_tasks", "claude_duet", "dots"} {
		if _, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p, Credential: "fixture-credential-" + p}); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := space.Status(ctx)
	byID := map[string]protocol.Account{}
	for _, a := range st.Accounts {
		byID[a.AccountID] = a
	}
	return h, byID
}

// wantAvatar is the avatar names.Avatar's order gives an app of UI version: own picture, product icon, tile, letters.
func wantAvatar(version int, provider string, acct *protocol.Account) *wire.Avatar {
	if version > 0 && version < 3 {
		return nil
	}
	own := ""
	if acct != nil {
		own = acct.AvatarURL
	}
	p := names.Avatar("zh-Hans", provider, own)
	refs := version == 0 || version >= 6
	av := &wire.Avatar{Text: p.Text}
	switch {
	case strings.HasPrefix(p.Own, "https://"):
		av.URL = p.Own
	case refs && strings.HasPrefix(p.Own, "data:image/png"):
		av.Ref = "own/" + acct.AccountID
	case p.Icon != "":
		av.URL = p.Icon
	case refs:
		av.Ref = p.Ref
	}
	return av
}

func sameAvatar(a, b *wire.Avatar) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Every picture the pages draw takes the resolver's order (TestAvatarOrderPerService): the account's own picture,
// else its product's official icon, else its tile, and the letters alone before UI version 6; the letters ride along
// with every picture, for while it loads and when it fails. That holds for the account rows of the home and of 账号,
// the add rows, and an account's page from both entries (which on 账号 still starts with the 服务 row, no header).
func TestAvatarsFollowTheResolver(t *testing.T) {
	h, accts := startPictured(t)
	check := func(where string, version int, c wire.Component, provider string, acct *protocol.Account) {
		t.Helper()
		want := wantAvatar(version, provider, acct)
		if !sameAvatar(c.Avatar, want) {
			t.Errorf("%s, UI version %d: %s avatar %+v, want %+v", where, version, provider, c.Avatar, want)
		}
		if c.Avatar != nil && c.Avatar.Text == "" {
			t.Errorf("%s: %s avatar without letters", where, provider)
		}
		if c.Avatar != nil && (strings.Contains(c.Avatar.URL, "x.ai") || strings.Contains(c.Avatar.URL, "grok.com")) {
			t.Errorf("%s: %s draws xAI's Grok: %s", where, provider, c.Avatar.URL)
		}
	}
	for _, version := range []int{0, 2, 3, 5, 6, 11} {
		for _, at := range []string{HomeUI, AccountsUI} {
			seen := 0
			for _, s := range renderVersion(t, h, at, version, pageState{}).Sections {
				for _, c := range s.Items {
					if id, ok := strings.CutPrefix(c.Key, "acct-"); ok {
						a := accts[id]
						check(at, version, c, a.Provider, &a)
						seen++
					}
				}
			}
			if seen != len(accts) {
				t.Errorf("%s, UI version %d: %d account rows", at, version, seen)
			}
			adds := 0
			for _, s := range renderVersion(t, h, at, version, pageState{Page: pageAdd}).Sections {
				for _, c := range s.Items {
					if p, ok := strings.CutPrefix(c.Key, "pair-"); ok {
						check(at+" add", version, c, p, nil)
						adds++
					}
				}
			}
			if adds < 6 {
				t.Errorf("%s, UI version %d: %d add rows", at, version, adds)
			}
		}
		for id, a := range accts {
			home := renderVersion(t, h, HomeUI, version, pageState{Page: pageAccount, Account: id})
			head := home.Sections[0].Items[0]
			check("account page (home)", version, head, a.Provider, &a)
			page := renderVersion(t, h, AccountsUI, version, pageState{Page: pageAccount, Account: id})
			first := page.Sections[0].Items[0]
			if first.Type != "row" || first.Title != "服务" {
				t.Errorf("账号, UI version %d: the account page starts with %+v", version, first)
			}
			check("account page (账号)", version, first, a.Provider, &a)
			if version >= 4 || version == 0 {
				if head.Type != "header" || !sameAvatar(head.Avatar, first.Avatar) {
					t.Errorf("UI version %d: the home's header %+v, 账号's row %+v", version, head, first)
				}
			}
		}
	}
}

// What the pages name by ref is served without any network: an own picture given as PNG data (decoded from the
// last sync) and the tiles; a ref never drawn, or an own picture that is no PNG, JPEG, WebP or GIF, is refused.
func TestPicturesServedByRef(t *testing.T) {
	h, accts := startPictured(t)
	refs := map[string]bool{}
	for _, st := range []pageState{{}, {Page: pageAdd}} {
		for _, s := range renderVersion(t, h, AccountsUI, 11, st).Sections {
			for _, c := range s.Items {
				if c.Avatar != nil && c.Avatar.Ref != "" {
					refs[c.Avatar.Ref] = true
				}
			}
		}
	}
	own := 0
	for ref := range refs {
		var img wire.UIImage
		if err := h.Call("ui.image", wire.UIImageParams{Contribution: AccountsUI, Ref: ref, Width: 320}, &img); err != nil {
			t.Fatalf("ui.image %s: %v", ref, err)
		}
		checked, err := wire.CheckImage(&img)
		if err != nil || checked.Mime != "image/png" {
			t.Errorf("ui.image %s: %+v %v", ref, checked, err)
		}
		if strings.HasPrefix(ref, ownRefPrefix) {
			own++
			if *img.MaxAge > 60 {
				t.Errorf("an own picture is kept %d s", *img.MaxAge)
			}
		}
	}
	// One own picture and at least two tiles (the demo account's and Grok Bot's bundled round logo tile).
	if own != 1 || len(refs) < 2 || !refs["tile/grok_bot"] {
		t.Errorf("refs drawn: %v", refs)
	}
	for id, a := range accts {
		if a.Provider == "gemini_tasks" {
			var img wire.UIImage
			if err := h.Call("ui.image", wire.UIImageParams{Contribution: AccountsUI, Ref: ownRef(id)}, &img); err == nil {
				t.Errorf("an SVG own picture was served")
			}
		}
	}
	var img wire.UIImage
	for _, ref := range []string{"tile/../../persona-extension.json", "own/nobody"} {
		if err := h.Call("ui.image", wire.UIImageParams{Contribution: HomeUI, Ref: ref}, &img); err == nil {
			t.Errorf("ui.image answered %s", ref)
		}
	}
	offline := &ext.ImageRequest{UIImageParams: wire.UIImageParams{Contribution: AccountsUI, Ref: names.TileRef("zh-Hans", "dots")}}
	if got, err := avatarTile(context.Background(), offline); err != nil || got.Data == "" {
		t.Errorf("avatarTile without a hub: %v", err)
	}
}

// dotWebp is a Dot's own picture as the page's canvas encodes it (browser.dotsAvatarJS): a 4x4 WebP data URL.
const dotWebp = "data:image/webp;base64,UklGRgACAABXRUJQVlA4WAoAAAAgAAAAAwAAAwAASUNDUMgBAAAAAAHIAAAAAAQwAABtbnRyUkdCIFhZWiAH4AABAAEAAAAAAABhY3NwAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAA9tYAAQAAAADTLQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAlkZXNjAAAA8AAAACRyWFlaAAABFAAAABRnWFlaAAABKAAAABRiWFlaAAABPAAAABR3dHB0AAABUAAAABRyVFJDAAABZAAAAChnVFJDAAABZAAAAChiVFJDAAABZAAAAChjcHJ0AAABjAAAADxtbHVjAAAAAAAAAAEAAAAMZW5VUwAAAAgAAAAcAHMAUgBHAEJYWVogAAAAAAAAb6IAADj1AAADkFhZWiAAAAAAAABimQAAt4UAABjaWFlaIAAAAAAAACSgAAAPhAAAts9YWVogAAAAAAAA9tYAAQAAAADTLXBhcmEAAAAAAAQAAAACZmYAAPKnAAANWQAAE9AAAApbAAAAAAAAAABtbHVjAAAAAAAAAAEAAAAMZW5VUwAAACAAAAAcAEcAbwBvAGcAbABlACAASQBuAGMALgAgADIAMAAxADZWUDhMEQAAAC8DwAAAB1DVztSs/4GI6H8AAA=="

// A ChatGPT Dot's own picture is drawn on the pages in the ChatGPT favicon's place: given as WebP data (the page
// scaled it, its address being signed and short-lived), the list and the account's page name it by ref and ui.image
// serves the WebP; given at a public address, they draw the address. A Dot without one, or with one past 64 KB, falls
// back to the bundled ChatGPT favicon tile (tile/dots), served as PNG offline via ui.image. Every view passes
// wire.CheckView (renderVersion).
func TestDotOwnPictureOnThePages(t *testing.T) {
	for _, tc := range []struct {
		name, own string
		ownRef    bool   // drawn by own/<id>, served as WebP
		tileRef   string // else drawn by tile/dots, served as PNG
		url       string // else drawn from this https address
	}{
		{"scaled", dotWebp, true, "", ""},
		{"public", "https://cdn.example.com/dot.png", false, "", "https://cdn.example.com/dot.png"},
		{"none", "", false, "tile/dots", ""},
		{"oversized", "data:image/webp;base64," + strings.Repeat("A", 64*1024), false, "tile/dots", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			club := core.New(core.Options{Registry: provider.NewRegistry(withPicture{named{"dots"}, tc.own}), FollowUps: []time.Duration{}, WatchLimit: -1})
			defer club.Close()
			h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"demo_echo":true}`))
			ctx := context.Background()
			space, _ := club.Space(ctx, core.DefaultSpace)
			acct, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: "dots", Credential: "fixture-credential-dots"})
			if err != nil {
				t.Fatal(err)
			}
			id := acct.AccountID
			check := func(where string, av *wire.Avatar) {
				t.Helper()
				if av == nil || av.Text == "" {
					t.Fatalf("%s: avatar %+v", where, av)
				}
				switch {
				case tc.ownRef:
					if av.Ref != ownRef(id) || av.URL != "" {
						t.Errorf("%s: avatar %+v, want own ref", where, av)
					}
				case tc.tileRef != "":
					if av.Ref != tc.tileRef || av.URL != "" {
						t.Errorf("%s: avatar %+v, want ref %q", where, av, tc.tileRef)
					}
				default:
					if av.URL != tc.url || av.Ref != "" {
						t.Errorf("%s: avatar %+v, want url %q", where, av, tc.url)
					}
				}
			}
			rows := 0
			for _, s := range renderVersion(t, h, AccountsUI, 11, pageState{}).Sections {
				for _, c := range s.Items {
					if c.Key == "acct-"+id {
						check("list", c.Avatar)
						rows++
					}
				}
			}
			if rows != 1 {
				t.Fatalf("%d rows for the Dot's account", rows)
			}
			check("account page", renderVersion(t, h, AccountsUI, 11, pageState{Page: pageAccount, Account: id}).Sections[0].Items[0].Avatar)
			var img wire.UIImage
			err = h.Call("ui.image", wire.UIImageParams{Contribution: AccountsUI, Ref: ownRef(id)}, &img)
			if !tc.ownRef {
				if err == nil {
					t.Errorf("ui.image served an own picture the Dot has not")
				}
				if tc.tileRef != "" {
					var tileImg wire.UIImage
					if err := h.Call("ui.image", wire.UIImageParams{Contribution: AccountsUI, Ref: tc.tileRef}, &tileImg); err != nil {
						t.Fatalf("ui.image %s: %v", tc.tileRef, err)
					}
					checked, err := wire.CheckImage(&tileImg)
					if err != nil || checked.Mime != "image/png" {
						t.Errorf("ui.image %s: %+v %v", tc.tileRef, checked, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("ui.image: %v", err)
			}
			checked, err := wire.CheckImage(&img)
			if err != nil || checked.Mime != "image/webp" {
				t.Errorf("ui.image: %+v %v", checked, err)
			}
		})
	}
}

// agentsrc.status carries each account's own picture when it has one, else its product's official icon (so Persona
// can proxy account avatars even when an account has no single shared bot picture).
func TestAgentSourceStatusAccountAvatarFallsBackToProductIcon(t *testing.T) {
	reg := provider.NewRegistry(
		withPicture{named{"grok_bot"}, ""},
		withPicture{named{"dots"}, "https://cdn.example.com/dot.png"},
		withPicture{named{"echo"}, ""},
	)
	club := core.New(core.Options{Registry: reg, FollowUps: []time.Duration{}, WatchLimit: -1})
	defer club.Close()
	h := startHub(t, exttest.Serve(t, Program(club, pac.Version())))
	info := &wire.ExtensionInfo{ID: ID, Version: pac.Version(), Dir: t.TempDir(), DataDir: t.TempDir()}
	if err := h.call("initialize", wire.InitializeParams{Protocol: ext.Protocol, Extension: info, Plugin: info,
		Config: json.RawMessage(`{"demo_echo":true}`)}, nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	for _, p := range []string{"grok_bot", "dots", "echo"} {
		if _, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p, Credential: "fixture-credential-" + p}); err != nil {
			t.Fatal(err)
		}
	}
	var st protocol.StatusResult
	if err := h.call("agentsrc.status", map[string]any{"contribution": Contribution}, &st); err != nil {
		t.Fatalf("agentsrc.status: %v", err)
	}
	got := map[string]string{}
	for _, a := range st.Accounts {
		got[a.Provider] = a.AvatarURL
	}
	if got["grok_bot"] != names.ProductAvatar("grok_bot") || !strings.HasPrefix(got["grok_bot"], "data:image/png;base64,") {
		t.Errorf("grok_bot account avatar = %.48q, want bundled PNG data URL", got["grok_bot"])
	}
	if got["dots"] != "https://cdn.example.com/dot.png" {
		t.Errorf("dots own picture = %q, want custom URL", got["dots"])
	}
	if got["echo"] != "" {
		t.Errorf("echo account avatar = %q, want empty", got["echo"])
	}
}

// ChatGPT's three entries (chatgpt_work, chatgpt_chat, and dots without a custom avatar) use bundled ChatGPT favicon
// tiles offline (preserving custom own avatars when present), and distinguish Work / Chat / Dots via row.Value next to
// the account status badge on account lists and native wire.Badge on detail headers, service rows, and add-account rows.
func TestChatGPTFaviconAndModeBadges(t *testing.T) {
	reg := provider.NewRegistry(
		withPicture{named{"dots"}, dotWebp},
		named{"chatgpt_work"},
		named{"chatgpt_chat"},
		named{"claude_duet"},
	)
	club := core.New(core.Options{Registry: reg, FollowUps: []time.Duration{}, WatchLimit: -1})
	defer club.Close()
	h := startHost(t, pac.Manifest, exttest.Serve(t, Program(club, pac.Version())), json.RawMessage(`{"demo_echo":true}`))
	ctx := context.Background()
	space, _ := club.Space(ctx, core.DefaultSpace)
	ids := map[string]string{}
	for _, p := range []string{"dots", "chatgpt_work", "chatgpt_chat", "claude_duet"} {
		a, err := space.AddAccount(ctx, protocol.AddAccountParams{Provider: p, Credential: "fixture-credential-" + p})
		if err != nil {
			t.Fatal(err)
		}
		ids[p] = a.AccountID
	}

	type wantMode struct {
		labelZh, labelEn, color, ref string
	}
	want := map[string]wantMode{
		"dots":         {"Dots", "Dots", wire.ColorTeal, ownRef(ids["dots"])},
		"chatgpt_work": {"工作", "Work", wire.ColorAmber, "tile/chatgpt_work"},
		"chatgpt_chat": {"聊天", "Chat", wire.ColorBlue, "tile/chatgpt_chat"},
		"claude_duet":  {"", "", "", ""},
	}

	for _, locale := range []string{"zh-Hans", "en"} {
		for _, at := range []string{HomeUI, AccountsUI} {
			placement := wire.PlacementNavPage
			if at == AccountsUI {
				placement = wire.PlacementPluginPage
			}
			var v wire.View
			if err := h.Call("ui.render", wire.UIParams{Contribution: at, Placement: placement, Size: "full",
				UIVersion: 11, Locale: locale, State: stateOf(pageState{})}, &v); err != nil {
				t.Fatalf("ui.render %s %s: %v", at, locale, err)
			}
			checkView(t, &v)
			found := map[string]wire.Component{}
			for _, s := range v.Sections {
				for _, c := range s.Items {
					if id, ok := strings.CutPrefix(c.Key, "acct-"); ok {
						found[id] = c
					}
				}
			}
			for p, w := range want {
				c, ok := found[ids[p]]
				if !ok {
					t.Fatalf("%s %s: missing row for %s", at, locale, p)
				}
				wantVal := w.labelZh
				if locale == "en" {
					wantVal = w.labelEn
				}
				if c.Value != wantVal {
					t.Errorf("%s %s %s: Value = %q, want %q", at, locale, p, c.Value, wantVal)
				}
				if c.Badge == nil || c.Badge.Text == "" {
					t.Errorf("%s %s %s: status Badge missing", at, locale, p)
				}
				if w.ref != "" {
					if c.Avatar == nil || c.Avatar.Ref != w.ref || c.Avatar.URL != "" {
						t.Errorf("%s %s %s: Avatar = %+v, want Ref %q", at, locale, p, c.Avatar, w.ref)
					}
				}
			}
		}

		// Detail page from Home (header.Badges) and 账号 (服务 row Badge)
		for p, w := range want {
			wantLabel := w.labelZh
			if locale == "en" {
				wantLabel = w.labelEn
			}
			var hv, av wire.View
			if err := h.Call("ui.render", wire.UIParams{Contribution: HomeUI, Placement: wire.PlacementNavPage, Size: "full",
				UIVersion: 11, Locale: locale, State: stateOf(pageState{Page: pageAccount, Account: ids[p]})}, &hv); err != nil {
				t.Fatalf("home detail %s %s: %v", p, locale, err)
			}
			checkView(t, &hv)
			head := hv.Sections[0].Items[0]
			if wantLabel == "" {
				if len(head.Badges) != 0 {
					t.Errorf("home detail %s: unexpected badges %+v", p, head.Badges)
				}
			} else if len(head.Badges) != 1 || head.Badges[0].Text != wantLabel || head.Badges[0].Color != w.color || head.Badges[0].Tone != "" {
				t.Errorf("home detail %s %s: Badges = %+v, want [{Text:%q Color:%q}]", p, locale, head.Badges, wantLabel, w.color)
			}
			if w.ref != "" && (head.Avatar == nil || head.Avatar.Ref != w.ref) {
				t.Errorf("home detail %s: Avatar = %+v, want Ref %q", p, head.Avatar, w.ref)
			}

			if err := h.Call("ui.render", wire.UIParams{Contribution: AccountsUI, Placement: wire.PlacementPluginPage, Size: "full",
				UIVersion: 11, Locale: locale, State: stateOf(pageState{Page: pageAccount, Account: ids[p]})}, &av); err != nil {
				t.Fatalf("accounts detail %s %s: %v", p, locale, err)
			}
			checkView(t, &av)
			svc := av.Sections[0].Items[0]
			if wantLabel == "" {
				if svc.Badge != nil {
					t.Errorf("accounts detail %s: unexpected badge %+v", p, svc.Badge)
				}
			} else if svc.Badge == nil || svc.Badge.Text != wantLabel || svc.Badge.Color != w.color || svc.Badge.Tone != "" {
				t.Errorf("accounts detail %s %s: Badge = %+v, want {Text:%q Color:%q}", p, locale, svc.Badge, wantLabel, w.color)
			}
			if w.ref != "" && (svc.Avatar == nil || svc.Avatar.Ref != w.ref) {
				t.Errorf("accounts detail %s: Avatar = %+v, want Ref %q", p, svc.Avatar, w.ref)
			}
		}

		// Older UI version (< 6) uses ToneNeutral instead of Color on detail badges and passes wire.CheckView.
		var oldV wire.View
		if err := h.Call("ui.render", wire.UIParams{Contribution: HomeUI, Placement: wire.PlacementNavPage, Size: "full",
			UIVersion: 5, Locale: locale, State: stateOf(pageState{Page: pageAccount, Account: ids["chatgpt_work"]})}, &oldV); err != nil {
			t.Fatalf("home detail v5 %s: %v", locale, err)
		}
		checkView(t, &oldV)
		oldHead := oldV.Sections[0].Items[0]
		if len(oldHead.Badges) != 1 || oldHead.Badges[0].Color != "" || oldHead.Badges[0].Tone != wire.ToneNeutral {
			t.Errorf("home detail v5 %s: Badges = %+v, want ToneNeutral", locale, oldHead.Badges)
		}
	}

	// Add-account rows carry bundled favicon tiles and colored mode badges when browser providers are available.
	addView := renderVersion(t, h, HomeUI, 11, pageState{Page: pageAdd})
	addRows := map[string]wire.Component{}
	for _, s := range addView.Sections {
		for _, c := range s.Items {
			if p, ok := strings.CutPrefix(c.Key, "pair-"); ok {
				addRows[p] = c
			}
		}
	}
	for _, tc := range []struct{ p, text, color string }{
		{"dots", "Dots", wire.ColorTeal},
		{"chatgpt_work", "工作", wire.ColorAmber},
		{"chatgpt_chat", "聊天", wire.ColorBlue},
	} {
		c, ok := addRows[tc.p]
		if !ok {
			t.Fatalf("add page missing %s", tc.p)
		}
		if c.Avatar == nil || c.Avatar.Ref != "tile/"+tc.p || c.Avatar.URL != "" {
			t.Errorf("add %s: Avatar = %+v, want tile/%s", tc.p, c.Avatar, tc.p)
		}
		if c.Badge == nil || c.Badge.Text != tc.text || c.Badge.Color != tc.color {
			t.Errorf("add %s: Badge = %+v, want {Text:%q Color:%q}", tc.p, c.Badge, tc.text, tc.color)
		}
	}

	// ui.image serves chatgpt_work and chatgpt_chat bundled PNG favicon tiles offline.
	for _, ref := range []string{"tile/dots", "tile/chatgpt_work", "tile/chatgpt_chat"} {
		var img wire.UIImage
		if err := h.Call("ui.image", wire.UIImageParams{Contribution: HomeUI, Ref: ref}, &img); err != nil {
			t.Fatalf("ui.image %s: %v", ref, err)
		}
		checked, err := wire.CheckImage(&img)
		if err != nil || checked.Mime != "image/png" {
			t.Errorf("ui.image %s: %+v %v", ref, checked, err)
		}
	}
}
