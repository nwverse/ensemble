package extension

import (
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/wire"
)

// club_agent_read lists a message's pictures and files: a Gemini answer's generated pictures with their full-size
// https address, a Gemini.app task's saved picture by its path; nothing but https is passed on as url.
func TestReadAttachments(t *testing.T) {
	blocks := []protocol.Block{
		protocol.TextBlock("好的：[图片 1]"),
		{Type: "attachment", Kind: "image", Name: "Gemini 生成的图片 1", URL: "https://lh3.googleusercontent.com/gg/x=s0"},
		{Type: "attachment", Kind: "image/png", Name: "/Users/ada/work/proj/.gemini-task/T/cat.png"},
		{Type: "attachment", Kind: "image", Name: "bad", URL: "javascript:alert(1)"},
	}
	got := readAttachments(blocks)
	if len(got) != 3 || got[0].URL != "https://lh3.googleusercontent.com/gg/x=s0" || got[1].Name != "/Users/ada/work/proj/.gemini-task/T/cat.png" ||
		got[1].URL != "" || got[2].URL != "" {
		t.Fatalf("attachments = %+v", got)
	}
	var many []protocol.Block
	for range 20 {
		many = append(many, protocol.Block{Type: "attachment", Name: "x"})
	}
	if n := len(readAttachments(many)); n != maxReadAttachments {
		t.Fatalf("%d attachments listed", n)
	}
	if readAttachments([]protocol.Block{protocol.TextBlock("t")}) != nil {
		t.Fatal("a text-only message lists attachments")
	}
}

// gemini_app's pairing page asks for a folder (not a secret key) and says what is checked before anything is added.
func TestGeminiAppPairView(t *testing.T) {
	for _, l := range []lang{"zh-CN", "en"} {
		v := geminiAppPairView(l, "Add", "Gemini for Mac", "")
		var field *wire.Component
		for i, c := range v.Sections[0].Items {
			if c.Type == "field" && c.Name == fieldCredential {
				field = &v.Sections[0].Items[i]
			}
		}
		if field == nil || field.Kind != wire.FieldKindText || !strings.Contains(field.Detail, "@/Users/you/work/project") {
			t.Fatalf("%s: credential field = %+v", l, field)
		}
		if !strings.Contains(v.Sections[0].Footer, "Gemini.app") {
			t.Fatalf("%s: footer = %q", l, v.Sections[0].Footer)
		}
	}
}
