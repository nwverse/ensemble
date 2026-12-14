package browser

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
)

// geminiMaxImages bounds the pictures one Gemini answer lists.
const geminiMaxImages = 8

// geminiImageSizeOpts is the size and format options a googleusercontent image address ends with after its last "="
// (s1024, w512-h512-rj, s0-d…): the whole tail is options only when every dash-separated part is one.
var geminiImageSizeOpts = regexp.MustCompile(`^(?:[swh]\d+|[a-z]{1,3}\d*)(?:-(?:[swh]\d+|[a-z]{1,3}\d*))*$`)

// geminiOriginalImageURL is the full-size address of a picture Gemini generated: its googleusercontent address with
// the preview's size options replaced by =s0 (the original resolution). Anything that is not an https
// lh3.googleusercontent.com address answers "", so an attachment never points anywhere else.
func geminiOriginalImageURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host != "lh3.googleusercontent.com" || u.User != nil ||
		!(strings.HasPrefix(u.Path, "/gg/") || strings.HasPrefix(u.Path, "/gg-dl/")) {
		return ""
	}
	p := u.Path
	if i := strings.LastIndexByte(p, '='); i > strings.LastIndexByte(p, '/') && geminiImageSizeOpts.MatchString(p[i+1:]) {
		p = p[:i]
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = p+"=s0", "", "", ""
	return u.String()
}

// geminiImageBlocks are an answer's generated pictures as attachments at their original resolution, in the order
// the conversation's record lists them, duplicates and addresses that are not Gemini's left out. A record that gives
// both a picture's preview (/gg/) and its download (/gg-dl/) address would list each picture twice: when there are
// at least as many download addresses as previews, only the download addresses are kept, one per picture. With
// fewer, some picture has a preview alone, and both are kept: a picture listed twice rather than one lost.
func geminiImageBlocks(images []string) []protocol.Block {
	var out []protocol.Block
	seen := map[string]bool{}
	gg, ggdl := 0, 0
	for _, raw := range images {
		switch u := geminiOriginalImageURL(raw); {
		case strings.HasPrefix(u, "https://lh3.googleusercontent.com/gg-dl/"):
			ggdl++
		case u != "":
			gg++
		}
	}
	dl := ggdl > 0 && ggdl >= gg
	for _, raw := range images {
		u := geminiOriginalImageURL(raw)
		if dl && strings.HasPrefix(u, "https://lh3.googleusercontent.com/gg/") {
			continue
		}
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, protocol.Block{Type: "attachment", Kind: "image", Name: "Gemini 生成的图片 " + strconv.Itoa(len(out)+1), URL: u})
		if len(out) == geminiMaxImages {
			break
		}
	}
	return out
}
