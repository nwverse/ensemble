package names

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// productHosts are the hosts each product's remote icon may come from: the site the provider's code talks to (its API,
// sign-in or the page it drives), its maker's branding path, the App Store's image server for its own app, or the
// image CDN of its own page; a provider missing here has no remote icon (it uses a bundled mark tile or letters).
var productHosts = map[string][]string{
	"claude_duet":  {"is1-ssl.mzstatic.com"},                   // the App Store artwork of its own app, com.anthropic.aibo
	"muse":         {"muse.ai"},                                // browser.SiteMuse: https://muse.ai/
	"cue":          {"manus.im"},                               // cue.Origin https://api.manus.ai, task_url https://manus.im/app/…
	"groq":         {"groq.com"},                               // groq.Origin https://api.groq.com
	"gemini_tasks": {"gemini.google.com", "www.gstatic.com"},   // browser.SiteGeminiTasks; Google's product branding
	"gemini_agent": {"gemini.google.com", "www.gstatic.com"},   // browser.SiteGeminiAgent; Google's product branding
	"aistudio":     {"aistudio.google.com", "www.gstatic.com"}, // browser.SiteAIStudio; the icon its own pages link
}

// Every service's avatar is, in order: its own picture when it has one (https, or an image data URL), else its
// product's official icon (https, from one of the product's own hosts), else its tile and letters. The letters are always
// there for while a picture loads and when it fails.
func TestAvatarOrderPerService(t *testing.T) {
	own := map[string]bool{"https://images.example.com/bot.png": true, "data:image/png;base64,iVBORw0KGgo=": true,
		"data:image/svg+xml;base64,PHN2Zy8+": true}
	refused := []string{"http://images.example.com/bot.png", "https://user:pw@images.example.com/bot.png",
		"javascript:alert(1)", "data:text/html;base64,PGI+", "https://images.example.com/" + strings.Repeat("a", 2100)}
	for p := range brands {
		for _, lang := range []string{"zh-Hans", "en"} {
			base := Avatar(lang, p, "")
			if base.Own != "" || base.Text != Letters(lang, p) || base.Text == "" || base.Ref != TileRef(lang, p) || base.Ref == "" {
				t.Errorf("%s %s: %+v", p, lang, base)
			}
			if base.Icon != Icon(p) {
				t.Errorf("%s: icon %q, table %q", p, base.Icon, Icon(p))
			}
			for o := range own {
				if got := Avatar(lang, p, o); got.Own != o || got.Icon != base.Icon || got.Ref != base.Ref || got.Text != base.Text {
					t.Errorf("%s: own %q gave %+v", p, o, got)
				}
			}
			for _, o := range refused {
				if got := Avatar(lang, p, o); got != base {
					t.Errorf("%s: refused own %q gave %+v", p, o, got)
				}
			}
		}
		icon := Icon(p)
		if icon == "" {
			continue
		}
		u, err := url.Parse(icon)
		if err != nil || !HTTPS(icon) || u.Fragment != "" || !imageQuery(u.RawQuery) {
			t.Errorf("%s: icon %q is not a plain https address", p, icon)
			continue
		}
		ok := false
		for _, h := range productHosts[p] {
			ok = ok || u.Hostname() == h || strings.HasSuffix(u.Hostname(), "."+h)
		}
		if !ok {
			t.Errorf("%s: icon %q is not on one of the product's own hosts %v", p, icon, productHosts[p])
		}
		// PNG only: the hub keeps an avatarUrl only when it answers image/*, and an ICO (image/vnd.microsoft.icon,
		// image/x-icon) is drawn unevenly by iOS's UIImage and the browsers' <img>, so every app could not show it.
		if ext := strings.ToLower(filepath.Ext(u.Path)); ext != ".png" {
			t.Errorf("%s: icon %q is not a PNG", p, icon)
		}
	}
}

// imageQueryValues are the only parameters an icon's query may have, each once, and the values each may take.
var imageQueryValues = map[string]*regexp.Regexp{
	"w":   regexp.MustCompile(`^[0-9]{1,4}$`),
	"h":   regexp.MustCompile(`^[0-9]{1,4}$`),
	"fit": regexp.MustCompile(`^(pad|fill|scale|crop|thumb)$`),
	"bg":  regexp.MustCompile(`^rgb:[0-9a-f]{6}$`),
	"fm":  regexp.MustCompile(`^(png|jpg|webp)$`),
	"v":   regexp.MustCompile(`^[0-9]{1,4}$`), // the asset version the product's own manifest names (Muse's ?v=3)
}

// imageQuery says whether an icon's query is only an image server's fixed size, fit, ground and format (empty for
// most): nothing else, and so nothing of an account, may ride on it.
func imageQuery(q string) bool {
	v, err := url.ParseQuery(q)
	if err != nil {
		return false
	}
	for k, vs := range v {
		re, ok := imageQueryValues[k]
		if !ok || len(vs) != 1 || !re.MatchString(vs[0]) {
			return false
		}
	}
	return true
}

// Claude Duet keeps its own App Store artwork (never claude.ai's site icon), while ChatGPT entries (dots, chatgpt_work,
// chatgpt_chat) ship bundled ChatGPT favicon mark tiles served offline by ref and as PNG data URLs via ProductAvatar,
// with custom own pictures still taking precedence.
func TestDuetAndChatGPTIcons(t *testing.T) {
	duet, err := url.Parse(Icon("claude_duet"))
	if err != nil || duet.Hostname() != "is1-ssl.mzstatic.com" || !strings.HasSuffix(duet.Path, "/180x180ib.png") {
		t.Errorf("Claude Duet's icon is not its own app's whole artwork: %s", Icon("claude_duet"))
	}
	for _, maker := range []string{"claude.ai", "claude.com", "anthropic.com"} {
		if h := strings.ToLower(duet.Hostname()); h == maker || strings.HasSuffix(h, "."+maker) {
			t.Errorf("claude_duet: icon %s is its maker's", Icon("claude_duet"))
		}
	}
	for _, p := range []string{"dots", "chatgpt_work", "chatgpt_chat"} {
		if Icon(p) != "" {
			t.Errorf("%s should use a bundled favicon tile, not remote URL %q", p, Icon(p))
		}
		for _, lang := range []string{"zh-Hans", "en"} {
			got := Avatar(lang, p, "")
			wantRef := "tile/" + p
			if got.Own != "" || got.Icon != "" || got.Ref != wantRef || got.Text == "" {
				t.Errorf("%s (%s) without own picture = %+v, want Ref %q", p, lang, got, wantRef)
			}
			custom := Avatar(lang, p, "https://cdn.example.com/puppy.png")
			if custom.Own != "https://cdn.example.com/puppy.png" {
				t.Errorf("%s (%s) dropped custom picture: %+v", p, lang, custom)
			}
		}
		pa := ProductAvatar(p)
		rawB64, ok := strings.CutPrefix(pa, "data:image/png;base64,")
		if !ok || DataType(pa) != "png" {
			t.Fatalf("ProductAvatar(%s) is not a valid PNG data URL: %.48q", p, pa)
		}
		decoded, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil {
			t.Fatalf("ProductAvatar(%s) base64: %v", p, err)
		}
		tileBytes, ok := Tile("tile/" + p)
		if !ok || !bytes.Equal(decoded, tileBytes) {
			t.Fatalf("ProductAvatar(%s) bytes do not match tile/%s", p, p)
		}
	}
	// Work and Chat carry distinct corner-badge PNG bytes from plain Dots and from each other.
	dotsPNG, _ := Tile("tile/dots")
	workPNG, _ := Tile("tile/chatgpt_work")
	chatPNG, _ := Tile("tile/chatgpt_chat")
	if bytes.Equal(workPNG, chatPNG) || bytes.Equal(workPNG, dotsPNG) || bytes.Equal(chatPNG, dotsPNG) {
		t.Errorf("ChatGPT tiles should distinguish dots, chatgpt_work and chatgpt_chat")
	}
}

// Grok Bot is its own product (its API is api2.cursor.sh, its sign-in cursor.com), not xAI's Grok: its icon is the
// bundled round grokbot.svg mark (from lobehub/lobe-icons, MIT) in tiles/grok_bot.png, served by ref on pages and as
// a PNG data URL by ProductAvatar. No remote icon ever resolves to grok.com, x.ai or an App Store hash for Grok Bot.
func TestGrokBotIsNotGrok(t *testing.T) {
	for _, lang := range []string{"zh-Hans", "en"} {
		got := Avatar(lang, "grok_bot", "")
		if got.Icon != "" || got.Ref != TileRef(lang, "grok_bot") || got.Ref != "tile/grok_bot" || got.Text != "GB" {
			t.Errorf("Grok Bot without a picture: %+v", got)
		}
	}
	pa := ProductAvatar("grok_bot")
	rawB64, ok := strings.CutPrefix(pa, "data:image/png;base64,")
	if !ok || DataType(pa) != "png" {
		t.Fatalf("ProductAvatar(grok_bot) is not a valid PNG data URL: %.48q", pa)
	}
	decoded, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		t.Fatalf("ProductAvatar(grok_bot) base64: %v", err)
	}
	tileBytes, ok := Tile("tile/grok_bot")
	if !ok || !bytes.Equal(decoded, tileBytes) {
		t.Fatalf("ProductAvatar(grok_bot) bytes do not match tile/grok_bot")
	}
	if ProductAvatar("echo") != "" || ProductAvatar("muse2api") != "" {
		t.Errorf("letter-only tiles must not emit ProductAvatar: echo=%q muse2api=%q", ProductAvatar("echo"), ProductAvatar("muse2api"))
	}
	for p, icon := range icons {
		h := strings.ToLower(icon)
		if strings.Contains(h, "x.ai") || strings.Contains(h, "grok") || strings.Contains(h, "twitter") {
			t.Errorf("%s: icon %s is xAI's", p, icon)
		}
	}
}

// The self-hosted Muse relay is not the Muse app: it has no product icon and shows its own letters on its own tile,
// so it does not look like Muse (web) on the same page.
func TestMuseRelayShowsItsLetters(t *testing.T) {
	if Icon("muse2api") != "" {
		t.Errorf("the Muse relay borrows an icon: %s", Icon("muse2api"))
	}
	for _, lang := range []string{"zh-Hans", "en"} {
		relay, web := Avatar(lang, "muse2api", ""), Avatar(lang, "muse", "")
		if relay.Icon != "" || relay.Ref == "" || relay.Ref == web.Ref || relay.Text == "" || relay.Text == web.Text {
			t.Errorf("%s: relay %+v, web %+v", lang, relay, web)
		}
	}
}

// pictureRuleDocsExempt reports whether a tracked image path is an intentional
// documentation screenshot under docs/assets/, the one directory exempted from
// TestNoPictureButTheTiles besides the generated tiles (which the caller maps
// separately). The exemption is deliberately narrow: images anywhere else in
// the tree still fail the rule (#82). docs/assets/ holds the README's
// screenshots (#79): documentation only, never packaged or embedded in the
// program.
func pictureRuleDocsExempt(path string) bool {
	return strings.HasPrefix(filepath.ToSlash(path), "docs/assets/")
}

// No file in the repository is a picture except (a) the generated tiles tiles.json lists (letter tiles and Grok
// Bot's MIT-licensed lobehub/lobe-icons grokbot.svg mark tile) and (b) the intentional README/documentation
// screenshots under docs/assets/ (added with the standalone Web Hub docs in #79; the base exemption landed in #83):
// no other image file or embedded image data URL is committed. The exemption is limited to that documentation
// directory; product/avatar imagery outside the generated tiles and docs/assets is still rejected (#82).
func TestNoPictureButTheTiles(t *testing.T) {
	out, err := exec.Command("git", "-C", "../..", "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("no git checkout: %v", err)
	}
	tiles := map[string]bool{}
	for _, s := range TileSpecs() {
		tiles["internal/names/tiles/"+s.File+".png"] = true
	}
	magic := [][]byte{{0x89, 'P', 'N', 'G'}, {0xFF, 0xD8, 0xFF}, []byte("GIF8"), {0, 0, 1, 0}, []byte("RIFF")}
	for _, f := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		data, err := os.ReadFile(filepath.Join("../..", f))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatal(err)
		}
		if tiles[f] {
			continue
		}
		ext := strings.ToLower(filepath.Ext(f))
		switch ext {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".svg", ".icns", ".bmp":
			if pictureRuleDocsExempt(f) {
				continue // intentional README screenshots; see the rule comment above (#82, base exemption in #83)
			}
			t.Errorf("%s is a picture", f)
			continue
		}
		for _, m := range magic {
			if bytes.HasPrefix(data, m) && ext != ".go" {
				t.Errorf("%s holds a picture", f)
			}
		}
		if strings.HasSuffix(f, "_test.go") {
			continue // tests carry tiny made-up data URLs
		}
		if i := bytes.Index(data, []byte("data:image/")); i >= 0 && bytes.Contains(data[i:min(len(data), i+40)], []byte(";base64,")) &&
			bytes.Contains(data[i:min(len(data), i+400)], []byte("iVBOR")) {
			t.Errorf("%s embeds a picture", f)
		}
	}
}

// TestPictureRuleDocsExempt pins the narrow docs/assets exemption boundary so
// the #82 fix cannot silently widen into a blanket image allowance.
func TestPictureRuleDocsExempt(t *testing.T) {
	exempt := []string{
		"docs/assets/standalone-hub-en.png",
		"docs/assets/standalone-fleet-gates.png",
		"docs/assets/sub/diagram.jpg",
	}
	for _, p := range exempt {
		if !pictureRuleDocsExempt(p) {
			t.Errorf("expected %q to be exempt", p)
		}
	}
	notExempt := []string{
		"docs/other.png",  // docs/ but not docs/assets/
		"docs/assets.png", // same prefix segment, not a directory
		"internal/names/tiles/x.png",
		"web/public/logo.svg",
		"assets/shot.png",
	}
	for _, p := range notExempt {
		if pictureRuleDocsExempt(p) {
			t.Errorf("expected %q to remain rejected by the picture rule", p)
		}
	}
}

// TestLiveIconsAreImages fetches every official icon, as the hub fetches a conversation's avatarUrl (no credentials),
// and checks it answers 200 with a PNG: Content-Type image/png and PNG bytes, at least 96px wide. It reaches the
// products' servers, so it runs only with PAC_LIVE_ICONS=1.
func TestLiveIconsAreImages(t *testing.T) {
	if os.Getenv("PAC_LIVE_ICONS") == "" {
		t.Skip("set PAC_LIVE_ICONS=1 to fetch the products' icons")
	}
	client := &http.Client{Timeout: 20 * time.Second}
	for p, icon := range icons {
		resp, err := client.Get(icon)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		ct := resp.Header.Get("Content-Type")
		if err != nil || resp.StatusCode != http.StatusOK || !strings.HasPrefix(ct, "image/png") {
			t.Errorf("%s: %s answered %d %q (%v)", p, icon, resp.StatusCode, ct, err)
			continue
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
		if err != nil || format != "png" || cfg.Width < 96 || cfg.Height < 96 {
			t.Errorf("%s: %s is not a PNG of at least 96px: %s %dx%d %v", p, icon, format, cfg.Width, cfg.Height, err)
			continue
		}
		t.Logf("%s: %d %s %dx%d %d bytes", p, resp.StatusCode, ct, cfg.Width, cfg.Height, len(body))
	}
}
