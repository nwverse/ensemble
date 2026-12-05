package names

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io/fs"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

// The tiles in tiles/ are the brands table's: tiles.json is TileSpecs (UPDATE_TILES=1 writes it), every spec has its
// PNG and no PNG is left over, each a 128 px square of its color whose middle has white foreground (letters, or the
// bundled official mark for Grok Bot). The colors differ from each other and carry white foregrounds in both themes.
func TestTilesFollowTheTable(t *testing.T) {
	specs := TileSpecs()
	want, _ := json.MarshalIndent(specs, "", "  ")
	want = append(want, '\n')
	if os.Getenv("UPDATE_TILES") != "" {
		if err := os.WriteFile("tiles/tiles.json", want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile("tiles/tiles.json")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("tiles/tiles.json is not the brands table's (UPDATE_TILES=1 go test ./internal/names, then python3 -I scripts/avatar-tiles.py): %v\n%s", err, want)
	}
	files := map[string]bool{}
	for _, s := range specs {
		files[s.File+".png"] = true
		data, ok := Tile(tileRefPrefix + s.File)
		if !ok {
			t.Errorf("%s: no tile", s.File)
			continue
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: %v", s.File, err)
			continue
		}
		if b := img.Bounds(); b.Dx() != 128 || b.Dy() != 128 || len(data) > 8<<10 {
			t.Errorf("%s: %dx%d, %d bytes", s.File, b.Dx(), b.Dy(), len(data))
		}
		if c := rgb(img, 2, 2); c != hexColor(s.Color) {
			t.Errorf("%s: corner %v, the table's %s", s.File, c, s.Color)
		}
		if !hasWhite(img) {
			t.Errorf("%s: no white foreground", s.File)
		}
		if s.Mark == "grokbot" {
			checkGrokBotMark(t, img, hexColor(s.Color))
		}
		if s.Mark == "chatgpt" || s.Mark == "chatgpt_work" || s.Mark == "chatgpt_chat" {
			checkChatGPTMark(t, img, hexColor(s.Color), s.Mark)
		}
	}
	entries, _ := fs.ReadDir(tileFiles, "tiles")
	for _, e := range entries {
		if !files[e.Name()] {
			t.Errorf("tiles/%s is in no spec", e.Name())
		}
	}

	seen := map[string]string{}
	for p, b := range brands {
		if b.color == "" {
			t.Errorf("%s has no color", p)
			continue
		}
		c := hexColor(b.color)
		if r := (1.05) / (luminance(c) + 0.05); r < 4.5 {
			t.Errorf("%s: white on %s is %.1f:1, under 4.5:1", p, b.color, r)
		}
		if b.mark != "" {
			// Bundled vector mark tiles (Grok Bot, ChatGPT entries) are told apart by their official silhouettes and
			// corner badges rather than letter-tile ground colors, and ChatGPT entries intentionally share #0D0D0D.
			continue
		}
		if other, dup := seen[b.color]; dup {
			t.Errorf("%s and %s share %s", p, other, b.color)
		}
		seen[b.color] = p
		for q, o := range brands {
			if q > p && o.color != "" && o.mark == "" {
				if d := deltaE(c, hexColor(o.color)); d < 25 {
					t.Errorf("%s %s and %s %s look alike (ΔE %.0f)", p, b.color, q, o.color, d)
				}
			}
		}
	}
}

// A tile's ref names the tile with the letters the same language shows; anything else names none, and nothing is
// fetched: the tiles are in the program.
func TestTileRefs(t *testing.T) {
	for _, c := range []struct{ lang, provider, ref string }{
		{"zh-Hans", "dots", "tile/dots"}, {"en", "dots", "tile/dots"},
		{"zh-Hans", "chatgpt_work", "tile/chatgpt_work"}, {"en", "chatgpt_work", "tile/chatgpt_work"},
		{"zh-Hans", "chatgpt_chat", "tile/chatgpt_chat"}, {"en", "chatgpt_chat", "tile/chatgpt_chat"},
		{"zh-Hans", "muse2api", "tile/muse2api.zh"}, {"en", "muse2api", "tile/muse2api"},
		{"", "echo", "tile/echo.zh"}, {"en", "echo", "tile/echo"},
		{"zh-Hans", "my_site", ""},
	} {
		if got := TileRef(c.lang, c.provider); got != c.ref {
			t.Errorf("TileRef(%q, %q) = %q, want %q", c.lang, c.provider, got, c.ref)
		}
	}
	for _, s := range TileSpecs() {
		if !strings.HasSuffix(s.File, ".zh") && Letters("en", s.File) != s.Letters {
			t.Errorf("%s: tile %q, letters %q", s.File, s.Letters, Letters("en", s.File))
		}
		if base, ok := strings.CutSuffix(s.File, ".zh"); ok && Letters("zh", base) != s.Letters {
			t.Errorf("%s: tile %q, letters %q", s.File, s.Letters, Letters("zh", base))
		}
	}
	for _, ref := range []string{"", "tile/", "tile/nope", "dots", "tile/../names.go", "tile/tiles/dots", "https://example.com/a.png"} {
		if _, ok := Tile(ref); ok {
			t.Errorf("Tile(%q) answered", ref)
		}
	}
}

func rgb(img image.Image, x, y int) [3]uint8 {
	r, g, b, _ := img.At(x, y).RGBA()
	return [3]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
}

// checkGrokBotMark verifies tiles/grok_bot.png carries the centered circular grokbot.svg mark (from lobehub/lobe-icons)
// with a uniform dark margin on all four sides (unclipped in circular and rounded-square avatars), a solid white body,
// and both slanted eye cutouts in the upper-right quadrant.
func checkGrokBotMark(t *testing.T, img image.Image, bg [3]uint8) {
	t.Helper()
	white := [3]uint8{255, 255, 255}
	// Outer margin on all four corners and cardinal edges (circle radius is ~55.1 px around 64,64, leaving ~8.9 px margin).
	for _, pt := range [][2]int{{2, 2}, {125, 2}, {2, 125}, {125, 125}, {64, 4}, {64, 123}, {4, 64}, {123, 64}} {
		if got := rgb(img, pt[0], pt[1]); got != bg {
			t.Errorf("grok_bot margin (%d,%d) = %v, want %v", pt[0], pt[1], got, bg)
		}
	}
	// Solid white body inside the circular silhouette (away from the two eye cutouts).
	for _, pt := range [][2]int{{64, 64}, {44, 80}, {64, 100}, {30, 64}, {98, 76}} {
		if got := rgb(img, pt[0], pt[1]); got != white {
			t.Errorf("grok_bot body (%d,%d) = %v, want %v", pt[0], pt[1], got, white)
		}
	}
	// Both slanted oval eye cutouts in the upper-right quadrant (centers ~69.5,46.1 and ~94.9,34.2 in 128x128).
	for _, pt := range [][2]int{{70, 46}, {95, 34}} {
		if got := rgb(img, pt[0], pt[1]); got != bg {
			t.Errorf("grok_bot eye cutout (%d,%d) = %v, want %v", pt[0], pt[1], got, bg)
		}
	}
}

// checkChatGPTMark verifies the bundled ChatGPT favicon tiles (dots, chatgpt_work, chatgpt_chat): uniform dark margin
// on all four corners/edges, hollow center hexagon of the OpenAI blossom surrounded by white petals, and the
// circular-safe corner badge (amber briefcase for Work, blue bubble for Chat, none for plain Dots).
func checkChatGPTMark(t *testing.T, img image.Image, bg [3]uint8, mark string) {
	t.Helper()
	// Outer margin on all four corners and cardinal edges so circular and rounded-square avatars never clip.
	for _, pt := range [][2]int{{2, 2}, {125, 2}, {2, 125}, {125, 125}, {64, 4}, {64, 123}, {4, 64}, {123, 64}} {
		if got := rgb(img, pt[0], pt[1]); got != bg {
			t.Errorf("%s margin (%d,%d) = %v, want %v", mark, pt[0], pt[1], got, bg)
		}
	}
	// Hollow center hexagon of the ChatGPT blossom is dark background.
	if got := rgb(img, 64, 64); got != bg {
		t.Errorf("%s blossom center (64,64) = %v, want %v", mark, got, bg)
	}
	// Check corner badge circle (centered at 93,93, r_inner=19): ring pixel at (93,78) is badge color for Work/Chat,
	// and center glyph pixel at (93,93) is white for Work/Chat.
	badgeRing := rgb(img, 93, 78)
	switch mark {
	case "chatgpt_work":
		want := hexColor("#D97706")
		if badgeRing != want {
			t.Errorf("%s corner badge color at (93,78) = %v, want %v", mark, badgeRing, want)
		}
		if got := rgb(img, 93, 94); got != ([3]uint8{255, 255, 255}) {
			t.Errorf("%s briefcase glyph at (93,94) = %v, want white", mark, got)
		}
	case "chatgpt_chat":
		want := hexColor("#2563EB")
		if badgeRing != want {
			t.Errorf("%s corner badge color at (93,78) = %v, want %v", mark, badgeRing, want)
		}
		if got := rgb(img, 93, 91); got != ([3]uint8{255, 255, 255}) {
			t.Errorf("%s chat bubble glyph at (93,91) = %v, want white", mark, got)
		}
	case "chatgpt":
		// Plain ChatGPT favicon has monochrome pixels only (R == G == B).
		if badgeRing[0] != badgeRing[1] || badgeRing[1] != badgeRing[2] {
			t.Errorf("%s plain favicon has colored pixel at (93,78): %v", mark, badgeRing)
		}
	}
}

func hasWhite(img image.Image) bool {
	b := img.Bounds()
	for y := b.Min.Y + b.Dy()/4; y < b.Max.Y-b.Dy()/4; y++ {
		for x := b.Min.X + b.Dx()/4; x < b.Max.X-b.Dx()/4; x++ {
			if c := rgb(img, x, y); c[0] > 245 && c[1] > 245 && c[2] > 245 {
				return true
			}
		}
	}
	return false
}

func hexColor(s string) [3]uint8 {
	v, _ := strconv.ParseUint(strings.TrimPrefix(s, "#"), 16, 32)
	return [3]uint8{uint8(v >> 16), uint8(v >> 8), uint8(v)}
}

func linear(c uint8) float64 {
	v := float64(c) / 255
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

func luminance(c [3]uint8) float64 {
	return 0.2126*linear(c[0]) + 0.7152*linear(c[1]) + 0.0722*linear(c[2])
}

// deltaE is the CIE76 distance of two sRGB colors.
func deltaE(a, b [3]uint8) float64 {
	lab := func(c [3]uint8) [3]float64 {
		r, g, bl := linear(c[0]), linear(c[1]), linear(c[2])
		x := (0.4124*r + 0.3576*g + 0.1805*bl) / 0.95047
		y := 0.2126*r + 0.7152*g + 0.0722*bl
		z := (0.0193*r + 0.1192*g + 0.9505*bl) / 1.08883
		f := func(t float64) float64 {
			if t > 0.008856 {
				return math.Cbrt(t)
			}
			return 7.787*t + 16.0/116
		}
		return [3]float64{116*f(y) - 16, 500 * (f(x) - f(y)), 200 * (f(y) - f(z))}
	}
	p, q := lab(a), lab(b)
	return math.Sqrt((p[0]-q[0])*(p[0]-q[0]) + (p[1]-q[1])*(p[1]-q[1]) + (p[2]-q[2])*(p[2]-q[2]))
}
