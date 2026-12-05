package names

import (
	"embed"
	"slices"
	"strings"
)

// A service's avatar tile: its letters (Letters) or bundled mark (Grok Bot's official round grokbot.svg from
// lobehub/lobe-icons, MIT License, Copyright (c) 2023 LobeHub; ChatGPT's official blossom favicon from chatgpt.com,
// with circular-safe corner badges for Work and Chat) in white on its own color (the brands table), a small
// square PNG the pages serve themselves by ref (ui.image, UI version 6), so every service's avatar has a look of its
// own where an app draws every letter avatar alike. The tiles are drawn from TileSpecs by scripts/avatar-tiles.py into
// tiles/ (tiles.json is TileSpecs as the script reads it); TestTilesFollowTheTable holds them to the table.

//go:embed tiles/*.png
var tileFiles embed.FS

// tileRefPrefix starts a tile's ref, the extension's own name for the picture.
const tileRefPrefix = "tile/"

// TileSpec is one tile: its file in tiles/ (without .png), its letters, its color and an optional bundled mark name.
type TileSpec struct {
	File    string `json:"file"`
	Letters string `json:"letters"`
	Color   string `json:"color"`
	Mark    string `json:"mark,omitempty"`
}

// TileSpecs are the tiles the brands table asks for: one per service with a color, and one more for the Chinese
// letters of a letter-tile service that has them, by file. Mark tiles are language-independent visual marks.
func TileSpecs() []TileSpec {
	var specs []TileSpec
	for p, b := range brands {
		if b.color == "" {
			continue
		}
		specs = append(specs, TileSpec{File: p, Letters: b.letters, Color: b.color, Mark: b.mark})
		if b.lettersZh != "" && b.mark == "" {
			specs = append(specs, TileSpec{File: p + ".zh", Letters: b.lettersZh, Color: b.color})
		}
	}
	slices.SortFunc(specs, func(x, y TileSpec) int { return strings.Compare(x.File, y.File) })
	return specs
}

// TileRef is the ref of provider's tile in lang (its bundled mark, or the letter tile for lang), "" for a provider
// without one.
func TileRef(lang, provider string) string {
	b, ok := brands[provider]
	if !ok || b.color == "" {
		return ""
	}
	if isZh(lang) && b.lettersZh != "" && b.mark == "" {
		return tileRefPrefix + provider + ".zh"
	}
	return tileRefPrefix + provider
}

// Tile is the PNG a TileRef names; false for any other ref.
func Tile(ref string) ([]byte, bool) {
	file, ok := strings.CutPrefix(ref, tileRefPrefix)
	if !ok || file == "" || strings.ContainsAny(file, "/\\") {
		return nil, false
	}
	data, err := tileFiles.ReadFile("tiles/" + file + ".png")
	if err != nil {
		return nil, false
	}
	return data, true
}
