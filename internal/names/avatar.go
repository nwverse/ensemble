package names

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
)

// An avatar is chosen in this order, for every picture club supplies (account rows, add rows, an account's page, the
// accounts and sessions handed to Persona):
//
//  1. Own: the account's or agent's own picture, when its service gives one (a Grok Bot's avatar from its roster).
//  2. Product: the icon of the product the account is at, either by the https address the app loads it from (Icon) or
//     by its bundled mark tile (Grok Bot's official round grokbot.svg mark from lobehub/lobe-icons, MIT, and
//     ChatGPT's official blossom favicon from chatgpt.com for dots, chatgpt_work and chatgpt_chat, served via
//     ui.image and as a PNG data URL via ProductAvatar). Only a product whose own icon could be established has one;
//     the label's words never decide it (Grok Bot is not xAI's Grok, nor Claude Duet Claude).
//  3. Tile: the service's bundled tile (TileRef, served by the pages), and the letters alone for an app that draws no
//     ref.
//
// Nothing is fetched or stored by club for remote icons: on the pages the app loads Icon from its address itself,
// without credentials, and draws the letters while it loads or when it fails (web, Android and iOS alike, given the
// letters); on the Agents page the hub fetches it (or decodes a bundled PNG data URL) as it does any conversation's
// avatarUrl. The address carries nothing of the owner's accounts.

// icons are the products' remote official icons: a PNG the product itself publishes (its own site, its maker's
// branding path named by the product, its own app's App Store artwork, or the image its own page shows), for the
// product the provider's code talks to (see each provider's package). An address's query, when it has one, is only
// the image server's fixed size, fit, ground and format.
// Should one go away, every app draws the letters in its place. A product with no entry here either ships its own
// bundled mark tile or shows its letters:
//   - grok_bot: uses its bundled round logo tile (tiles/grok_bot.png, generated from lobehub/lobe-icons's official
//     grokbot.svg, MIT License, Copyright (c) 2023 LobeHub) rendered in white on #191919 for crisp circular and
//     light/dark adaptation without relying on an expiring App Store content-hash URL. Neither xAI's Grok nor Cursor's
//     icon is ever used.
//   - dots, chatgpt_work, chatgpt_chat: use bundled ChatGPT favicon mark tiles (tiles/dots.png, tiles/chatgpt_work.png,
//     tiles/chatgpt_chat.png, generated from chatgpt.com's official blossom favicon.svg in white on #0D0D0D, with
//     circular-safe corner badges for Work and Chat) so every ChatGPT entry renders offline without fetching external
//     URLs; a Dot's own custom picture always takes precedence over the bundled favicon.
//   - echo: the demo, no product.
//   - muse2api: the owner's own relay, which drives muse.ai but is not the Muse app; it draws its letters, so it is
//     not mistaken for Muse (web) next to it.
var icons = map[string]string{
	// Muse (muse.ai, the site the provider drives): the 180x180 "maskable" PNG its own web app manifest
	// (muse.ai/manifest.json) lists, drawn inside the manifest's safe zone so a circle shows all of it. Not
	// muse.ai/favicon.ico: an ICO (image/vnd.microsoft.icon) that the hub's image decoding, iOS's UIImage and some
	// browsers' <img> handle unevenly, and whose largest frame is 128px. The query is the manifest's own version.
	"muse": "https://muse.ai/images/pwa_icons/maskable/180.png?v=3",
	"cue":  "https://manus.im/apple-icon.png",       // Manus: api.manus.ai, tasks at manus.im/app
	"groq": "https://groq.com/apple-touch-icon.png", // Groq: api.groq.com
	// Claude Duet (claude.ai/duet, the page the provider drives): the artwork of its own app in the App Store (Claude
	// Duet by Anthropic, bundle id com.anthropic.aibo, seller Anthropic PBC), as the iTunes lookup for that bundle id
	// gives it, at 180x180 in the image server's "ib" variant (the whole icon, a rounded square on a transparent
	// margin, so the apps' circle shows all of it). Not claude.ai's icon, which is Claude's. The address carries a
	// content hash, so an app update may drop it: the url then fails and the apps draw the letters until this address
	// is updated.
	"claude_duet": "https://is1-ssl.mzstatic.com/image/thumb/Purple221/v4/f9/f7/bd/f9f7bda3-9da4-78a7-8fe0-f2fd3e41f134/AppIcon-0-0-1x_U007epad-0-1-85-220.png/180x180ib.png",
	// Gemini (gemini.google.com/app): Google's product-branding path, named by product, not by release.
	"gemini_tasks": "https://www.gstatic.com/images/branding/product/2x/gemini_96dp.png",
	// Gemini Agent (gemini.google.com/agent): Gemini's own product icon, as gemini_tasks.
	"gemini_agent": "https://www.gstatic.com/images/branding/product/2x/gemini_96dp.png",
	// Google AI Studio (aistudio.google.com): the 192px PNG its own pages link as their icon, on Google's
	// product-logo branding path named by the product.
	"aistudio": "https://www.gstatic.com/images/branding/productlogos/ai_studio/v1/web-96dp/logo_ai_studio_color_2x_web_96dp.png",
}

// Icon is the remote https official icon of provider's product, "" when none is set (including products that ship a
// bundled mark tile instead, such as Grok Bot).
func Icon(provider string) string { return icons[provider] }

// ProductAvatar is the avatar URL of provider's product for endpoints that accept both https URLs and PNG data URLs
// (agentsrc.sessions, agentsrc.status): its remote Icon when it has one, else its bundled mark tile encoded as a PNG
// data URL (Grok Bot), else "" for letter-only tiles.
func ProductAvatar(provider string) string {
	if u := Icon(provider); u != "" {
		return u
	}
	if b, ok := brands[provider]; ok && b.mark != "" {
		if data, ok := Tile(tileRefPrefix + provider); ok {
			return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
		}
	}
	return ""
}

// Picture is an avatar's candidates as Avatar found them, best first: the own picture (an https URL, or a data URL a
// roster gave), the product's icon (https), the tile's ref and the letters (always set). A consumer takes the first it
// can draw, keeping the letters for while a picture loads or when it fails.
type Picture struct {
	Own  string
	Icon string
	Ref  string
	Text string
}

// ownPictureMax bounds an own picture's data URL, as the roster's are bounded where they are read.
const ownPictureMax = 64 * 1024

var dataPicture = regexp.MustCompile(`^data:image/(png|jpeg|webp|gif|svg\+xml);base64,[A-Za-z0-9+/]+=*$`)

// HTTPS says whether v is an https picture an app may load: a host, no user or password, not overlong.
func HTTPS(v string) bool {
	if len(v) > 2048 {
		return false
	}
	u, err := url.Parse(v)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

// DataType is v's image type when it is a base64 data URL of a picture ("png", "svg+xml"), "" otherwise.
func DataType(v string) string {
	if len(v) > ownPictureMax {
		return ""
	}
	if m := dataPicture.FindStringSubmatch(v); m != nil {
		return m[1]
	}
	return ""
}

// Avatar is the avatar of an account (own: its own picture, "" for none) or of a way to add one (own ""), at
// provider, in lang. An own picture that is neither https nor an image data URL is dropped.
func Avatar(lang, provider, own string) Picture {
	own = strings.TrimSpace(own)
	if !HTTPS(own) && DataType(own) == "" {
		own = ""
	}
	return Picture{Own: own, Icon: Icon(provider), Ref: TileRef(lang, provider), Text: Letters(lang, provider)}
}
