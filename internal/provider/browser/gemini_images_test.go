package browser

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

func TestGeminiOriginalImageURL(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl-mn=s1024-rj", "https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl-mn=s0"},
		{"https://lh3.googleusercontent.com/gg-dl/AJfQ9KQx_abcdefghijkl=w512-h512", "https://lh3.googleusercontent.com/gg-dl/AJfQ9KQx_abcdefghijkl=s0"},
		{"https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl", "https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl=s0"},
		{"https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl=s0", "https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl=s0"},
		{"https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl=s2048?x=1#f", "https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl=s0"},
		// Not Gemini's generated pictures: never made into an attachment.
		{"http://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl", ""},
		{"https://lh3.googleusercontent.com/a/ACg8ocJ-avatar=s96-c", ""},
		{"https://evil.example/gg/AJfQ9KQx_abcdefghijkl", ""},
		{"https://user@lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijkl", ""},
		{"https://lh3.googleusercontent.com.evil.example/gg/x", ""},
		{"javascript:alert(1)", ""},
	} {
		if got := geminiOriginalImageURL(c.in); got != c.want {
			t.Errorf("%s = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestGeminiImageBlocks(t *testing.T) {
	var in []string
	for i := range 12 {
		in = append(in, "https://lh3.googleusercontent.com/gg/AJfQ9KQx_abcdefghijk"+string(rune('a'+i))+"=s512")
	}
	in = append([]string{in[0], "https://evil.example/x"}, in...)
	bs := geminiImageBlocks(in)
	if len(bs) != geminiMaxImages {
		t.Fatalf("%d blocks", len(bs))
	}
	if b := bs[0]; b.Type != "attachment" || b.Kind != "image" || b.Name != "Gemini 生成的图片 1" || !strings.HasSuffix(b.URL, "a=s0") {
		t.Fatalf("first = %+v", b)
	}
	if !strings.HasSuffix(bs[1].URL, "b=s0") || bs[1].Name != "Gemini 生成的图片 2" {
		t.Fatalf("duplicate kept or order lost: %+v", bs[1])
	}
}

// A record giving both a picture's preview and its download address lists the picture once.
func TestGeminiImageBlocksOnePerPicture(t *testing.T) {
	bs := geminiImageBlocks([]string{
		"https://lh3.googleusercontent.com/gg/AJfQ9KQxPREVIEWAAAAAAAAA=s1024",
		"https://lh3.googleusercontent.com/gg-dl/AJfQ9KQxDOWNLOADAAAAAAA",
		"https://lh3.googleusercontent.com/gg/AJfQ9KQxPREVIEWBBBBBBBBB=s1024",
		"https://lh3.googleusercontent.com/gg-dl/AJfQ9KQxDOWNLOADBBBBBBB",
	})
	if len(bs) != 2 || !strings.Contains(bs[0].URL, "/gg-dl/AJfQ9KQxDOWNLOADAAAAAAA=s0") || bs[1].Name != "Gemini 生成的图片 2" {
		t.Fatalf("blocks = %+v", bs)
	}
}

// With fewer download addresses than previews, some picture has only its preview: nothing is dropped.
func TestGeminiImageBlocksKeepsPreviewOnlyPictures(t *testing.T) {
	bs := geminiImageBlocks([]string{
		"https://lh3.googleusercontent.com/gg/AJfQ9KQxPREVIEWAAAAAAAAA",
		"https://lh3.googleusercontent.com/gg/AJfQ9KQxPREVIEWBBBBBBBBB",
		"https://lh3.googleusercontent.com/gg-dl/AJfQ9KQxDOWNLOADAAAAAAA",
	})
	if len(bs) != 3 {
		t.Fatalf("blocks = %+v", bs)
	}
}

// geminiTurnsJS keeps the generated pictures of an answer (an answer that is only pictures too) and replaces the
// answer's placeholders, while a user's turn and other googleusercontent addresses are left alone.
func TestGeminiTurnsJSKeepsGeneratedImages(t *testing.T) {
	img1 := "https://lh3.googleusercontent.com/gg/AJfQ9KQxAAAAAAAAAAAAAAAA=s1024-rj"
	img2 := "https://lh3.googleusercontent.com/gg-dl/AJfQ9KQxBBBBBBBBBBBBBBBB"
	avatar := "https://lh3.googleusercontent.com/a/ACg8ocJ-avatar=s96-c"
	turns := `[["c_task_1", "r_2"], null, [["只要图"]], [[["rc_2", [""], null, null, null, null, null, null, null, null, null, null, [null, null, null, null, null, null, null, [[[null, null, null, [null, null, null, "` + img2 + `"]]]]]]]], [200, 0]],
	[["c_task_1", "r_1"], null, [["画两只猫 https://lh3.googleusercontent.com/gg/AJfQ9KQxUSERUSERUSERUSER"]], [[["rc_1", ["这是猫：http://googleusercontent.com/image_generation_content/0 和 http://googleusercontent.com/image_generation_content/1"], [["` + avatar + `"]], [[["` + img1 + `"]], ["` + img1 + `"]]]]], [100, 0]]`
	r := runGeminiTurns(t, `{ task: "task_1", turns: 10, checkRunning: false, budget: 40000 }`, turns)
	if len(r.Messages) != 4 {
		t.Fatalf("messages = %+v", r.Messages)
	}
	if u := r.Messages[0]; len(u.Images) != 0 {
		t.Fatalf("user turn got images: %+v", u)
	}
	a := r.Messages[1]
	if a.Text != "这是猫：[图片 1] 和 [图片 2]" || len(a.Images) != 1 || a.Images[0] != img1 {
		t.Fatalf("answer = %+v", a)
	}
	if only := r.Messages[3]; only.ID != "rc_2" || only.Text != "" || len(only.Images) != 1 || only.Images[0] != img2 {
		t.Fatalf("picture-only answer = %+v", only)
	}
}

// Read through the adapter: an answer's pictures become full-size attachments after its text, and an answer that
// is only pictures is kept rather than dropped as empty.
func TestGeminiTasksListMessagesAttachesImages(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"messages": []map[string]any{
			{"id": "r_1:u", "at": 1, "owner": true, "text": "画猫"},
			{"id": "rc_1", "at": 2, "owner": false, "text": "好的：[图片 1]", "images": []string{"https://lh3.googleusercontent.com/gg/AJfQ9KQxAAAAAAAAAAAAAAAA=s1024"}},
			{"id": "rc_2", "at": 3, "owner": false, "text": "", "images": []string{"https://lh3.googleusercontent.com/gg/AJfQ9KQxBBBBBBBBBBBBBBBB=s512", "https://evil.example/x"}},
			{"id": "rc_3", "at": 4, "owner": false, "text": " ", "images": []string{"https://evil.example/x"}},
		}}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	pg, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "8857"}, provider.ListOptions{Limit: 20})
	if err != nil || len(pg.Messages) != 3 {
		t.Fatalf("ListMessages = %+v, %v", pg, err)
	}
	m := pg.Messages[1]
	if len(m.Blocks) != 2 || m.Blocks[0].Text != "好的：[图片 1]" || m.Blocks[1].Type != "attachment" ||
		m.Blocks[1].URL != "https://lh3.googleusercontent.com/gg/AJfQ9KQxAAAAAAAAAAAAAAAA=s0" {
		t.Fatalf("answer with picture = %+v", m.Blocks)
	}
	if m := pg.Messages[2]; m.ExternalID != "rc_2" || len(m.Blocks) != 1 || m.Blocks[0].Type != "attachment" {
		t.Fatalf("picture-only answer = %+v", m)
	}
}

func TestGeminiQuotaLimited(t *testing.T) {
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	if q := geminiQuotaLimited(now, "You've reached your limit for Pro. Try again in 3 hours.", ""); len(q) != 1 || !q[0].Exhausted ||
		q[0].ResetsAt != now.Add(3*time.Hour).UnixMilli() || q[0].Limit <= 0 || q[0].SourceNote != provider.QuotaLimitedSource {
		t.Fatalf("answer refusal = %+v", q)
	}
	if q := geminiQuotaLimited(now, "", "已达到今日的使用上限"); len(q) != 1 || q[0].ResetsAt != 0 {
		t.Fatalf("notice refusal = %+v", q)
	}
	if q := geminiQuotaLimited(now, "这是关于 API 速率限制的说明……", ""); q != nil {
		t.Fatalf("an ordinary answer = %+v", q)
	}
}

// The send script reports the beginning of the turn's answer and a page notice, and the adapter turns a quota
// refusal there into an exhausted reading on an otherwise sent message.
func TestGeminiSendReportsQuotaLimited(t *testing.T) {
	if s := geminiSendScript("main", "hi"); !strings.Contains(s, "out.answer = found.answer") || !strings.Contains(s, "mat-snack-bar-container") {
		t.Fatal("send script does not report the answer or the page's notice")
	}
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-1", Backend: "ego"})
	fd := &fakeDriver{name: "ego", answer: func(req RunRequest) (RunResult, error) {
		return hubOutput(t, map[string]any{"sent": true, "answered": true, "id": "r_9", "answer": "You've reached your limit. Try again later."}), nil
	}}
	a := New(SiteGeminiTasks, fd)
	sr, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if err != nil || sr.Status != provider.Sent || len(sr.Quota) != 1 || !sr.Quota[0].Exhausted {
		t.Fatalf("Send = %+v, %v", sr, err)
	}
}
