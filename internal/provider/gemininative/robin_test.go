package gemininative

import (
	"bytes"
	"slices"
	"testing"
)

// splitFrames is a request body's gRPC messages.
func splitFrames(t *testing.T, body []byte) [][]byte {
	t.Helper()
	r := bytes.NewReader(body)
	var out [][]byte
	for r.Len() > 0 {
		f, err := readFrame(r, maxMessageBytes)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

func field(t *testing.T, b []byte, path ...int) pbField {
	t.Helper()
	var f pbField
	for i, n := range path {
		fs, err := parsePB(b)
		if err != nil {
			t.Fatalf("parse at %v: %v", path[:i], err)
		}
		var ok bool
		f, ok, err = one(fs, n, -1)
		if !ok {
			for _, x := range fs {
				if x.Num == n {
					f, ok = x, true
				}
			}
		}
		if !ok {
			t.Fatalf("no field %v", path[:i+1])
		}
		b = f.Bytes
	}
	return f
}

func has(b []byte, num int) bool {
	fs, _ := parsePB(b)
	return slices.ContainsFunc(fs, func(f pbField) bool { return f.Num == num })
}

func TestBuildTurnLocksModeThinkingAndTemporaryChat(t *testing.T) {
	body, err := buildTurn(turnRequest{Text: "hello", Mode: Mode{Category: 8, Thinking: 2}, InstanceID: "id-1"})
	if err != nil {
		t.Fatal(err)
	}
	frames := splitFrames(t, body)
	if len(frames) != 3 {
		t.Fatalf("frames %d", len(frames))
	}
	if field(t, frames[0], 1).Uint != 1 {
		t.Fatal("turn sequence")
	}
	tmpl := field(t, frames[0], 1000, 1001, 1).Bytes
	if got := string(field(t, tmpl, 1, 1).Bytes); got != "hello" {
		t.Fatalf("text %q", got)
	}
	for num, want := range map[int]uint64{47: 8, 48: 2, 31: 1, 15: 1, 56: 0, 5: 1} {
		if got := field(t, tmpl, num).Uint; got != want {
			t.Errorf("field %d = %d, want %d", num, got, want)
		}
	}
	if has(tmpl, 8) {
		t.Error("no message tree without image generation")
	}
	meta := field(t, frames[0], 1000, 1).Bytes
	if field(t, meta, 4).Uint != clientType || string(field(t, meta, 3, 1).Bytes) != nativeVersion ||
		string(field(t, meta, 23).Bytes) != "id-1" || has(meta, 6) {
		t.Error("metadata")
	}
	if !has(field(t, frames[0], 1000).Bytes, 1004) {
		t.Error("1004 marker")
	}
	if string(field(t, frames[1], 1007, 1).Bytes) != "hello" {
		t.Error("text update")
	}
	if f := field(t, frames[2], 1007, 2); len(f.Bytes) != 0 {
		t.Error("half-close marker")
	}
}

func TestBuildTurnForImagesAndSearch(t *testing.T) {
	body, err := buildTurn(turnRequest{Text: "draw", Mode: Mode{Category: 1}, ImageGen: true, InstanceID: "x",
		Images: []attachment{{BlobID: "blob-1", MIMEType: "image/png"}}})
	if err != nil {
		t.Fatal(err)
	}
	f0 := splitFrames(t, body)[0]
	tmpl := field(t, f0, 1000, 1001, 1).Bytes
	if field(t, tmpl, 15).Uint != 0 || field(t, tmpl, 8, 1).Uint != 1 {
		t.Fatal("image generation enables native tools and the message tree")
	}
	caps := field(t, f0, 1000, 1, 6, 2).Bytes
	var got []uint64
	for i := 0; i < len(caps); {
		v, n, err := readVarint(caps, i)
		if err != nil {
			t.Fatal(err)
		}
		got, i = append(got, v), n
	}
	if !slices.Equal(got, imageGenerationCapabilities) {
		t.Fatalf("caps %v", got)
	}
	att := field(t, tmpl, 1, 3)
	if string(field(t, att.Bytes, 1, 1).Bytes) != "blob-1" || string(field(t, att.Bytes, 2).Bytes) != "image-1.png" {
		t.Fatal("attachment")
	}
	body, _ = buildTurn(turnRequest{Text: "q", Mode: Mode{Category: 3, Thinking: 2}, NativeTools: true, InstanceID: "x"})
	if tmpl := field(t, splitFrames(t, body)[0], 1000, 1001, 1).Bytes; field(t, tmpl, 15).Uint != 0 || has(tmpl, 8) {
		t.Fatal("search turns native tools on without a message tree")
	}
}

func TestBuildTurnRefusesBadInput(t *testing.T) {
	for name, r := range map[string]turnRequest{
		"empty":    {InstanceID: "x"},
		"utf8":     {Text: "\xff", InstanceID: "x"},
		"no id":    {Text: "a"},
		"mime":     {Text: "a", InstanceID: "x", Images: []attachment{{BlobID: "b", MIMEType: "text/html"}}},
		"blob id":  {Text: "a", InstanceID: "x", Images: []attachment{{BlobID: "a b", MIMEType: "image/png"}}},
		"too long": {Text: string(make([]byte, maxPromptBytes+1)), InstanceID: "x"},
	} {
		if _, err := buildTurn(r); err == nil {
			t.Errorf("%s: built", name)
		}
	}
}

// resp is a synthetic ClientGenerateResponse frame.
type resp struct {
	text        *string
	responseID  string
	completed   bool
	mode        uint64
	attribution string
	downgrade   uint64
	fallback    uint64
	refused     bool
	toolOps     bool
	images      []string
	convID      string
}

func ptr(s string) *string { return &s }

func (r resp) frame() []byte {
	var model []byte
	if r.responseID != "" {
		model = appendStr(model, 1, r.responseID)
	}
	if r.text != nil {
		model = appendMsg(model, 2, appendStr(nil, 1, *r.text))
	}
	if len(r.images) > 0 {
		var node []byte
		for _, u := range r.images {
			img := appendStr(nil, 1, u)
			img = appendMsg(img, 8, appendStr(nil, 12, "image/png"))
			node = appendMsg(node, 21, appendMsg(nil, 1, img))
		}
		model = appendMsg(model, 5, appendMsg(nil, 1, node))
	}
	var b []byte
	if model != nil {
		b = appendMsg(b, 1, model)
	}
	if r.convID != "" {
		b = appendMsg(b, 2, appendStr(nil, 1, r.convID))
	}
	if r.completed {
		b = appendUint(b, 9, 1)
	}
	if r.fallback != 0 {
		b = appendUint(b, 11, r.fallback)
	}
	if r.attribution != "" {
		b = appendStr(b, 30, r.attribution)
	}
	if r.downgrade != 0 {
		b = appendUint(b, 31, r.downgrade)
	}
	if r.mode != 0 {
		b = appendUint(b, 41, r.mode)
	}
	if r.refused {
		b = appendMsg(b, 13, []byte{})
	}
	if r.toolOps {
		b = appendMsg(b, 7, []byte{})
	}
	return appendMsg(nil, 1003, appendMsg(nil, 1, b))
}

func TestDecodeFrame(t *testing.T) {
	info, ok, err := decodeFrame(resp{text: ptr("hi"), responseID: "r1", completed: true, mode: 3, attribution: "Gemini 4 Neon",
		convID: "c_1", images: []string{"https://lh3.googleusercontent.com/gg-dl/abcdefghijklmnopqrst"}}.frame())
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if !info.HasText || info.Text != "hi" || info.ResponseID != "r1" || !info.Completed || info.Mode != 3 || !info.HasMode ||
		info.Attribution != "Gemini 4 Neon" || info.ConversationID != "c_1" || len(info.Images) != 1 || info.Images[0].MIMEType != "image/png" {
		t.Fatalf("%+v", info)
	}
	if _, ok, err := decodeFrame(appendMsg(nil, 1014, []byte("x"))); ok || err != nil {
		t.Fatal("a continuation-only frame is skipped")
	}
	if _, _, err := decodeFrame(resp{toolOps: true}.frame()); err == nil {
		t.Fatal("tool operations are not understood")
	}
	dup := appendMsg(nil, 1003, appendMsg(nil, 1, appendUint(appendUint(nil, 41, 3), 41, 8)))
	if _, _, err := decodeFrame(dup); err == nil {
		t.Fatal("a duplicated mode is ambiguous")
	}
	bad := appendMsg(nil, 1003, appendMsg(nil, 1, appendUint(nil, 9, 2)))
	if _, _, err := decodeFrame(bad); err == nil {
		t.Fatal("a completed flag above 1 is malformed")
	}
}

func TestCheckMode(t *testing.T) {
	neon := Mode{Category: 3, Thinking: 2, Attribution: "neon"}
	cases := []struct {
		info  frameInfo
		class string
	}{
		{frameInfo{HasMode: true, Mode: 3, HasText: true, Attribution: "Gemini 4 Neon"}, ""},
		{frameInfo{HasMode: true, Mode: 0}, ""},
		{frameInfo{HasMode: true, Mode: 1, HasText: true}, failDowngrade},
		{frameInfo{Fallback: 1}, failDowngrade},
		{frameInfo{DowngradeReason: 4}, failDowngrade},
		{frameInfo{DowngradeReason: 2}, failQuota},
		{frameInfo{DowngradeReason: 8}, failQuotaLow},
		{frameInfo{HasText: true, Attribution: "Gemini 4 Hydrogen"}, failDowngrade},
		{frameInfo{Refused: true}, failRefused},
	}
	for i, c := range cases {
		got := ""
		if e := checkMode(c.info, neon, true); e != nil {
			got = e.Class
		}
		if got != c.class {
			t.Errorf("%d: %q, want %q", i, got, c.class)
		}
	}
	if e := checkMode(frameInfo{HasMode: true, Mode: 1, HasText: true}, Mode{Category: 3}, false); e != nil {
		t.Error("image generation does not check the mode")
	}
}
