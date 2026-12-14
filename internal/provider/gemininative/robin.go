package gemininative

import (
	"crypto/rand"
	"errors"
	"fmt"
	"unicode/utf8"
)

// The Gemini App's native ProcessQuery request and response, as gemini-app2api (MIT, ShawTim, v1.15.0) documents
// them in native-wire/robin-current.mjs, consumer-tool-codec.mjs and src/gateway/native-transport.mjs. Only the
// subset a plain turn needs is here: no caller tools, no device ids, no hardware attestation, no saved history.

const (
	// RPCPath is the ProcessQuery method on the Gemini App's own front end.
	RPCPath = "/assistant.mobile.robin.RobinService/ProcessQuery"
	// nativeVersion is the client version the protocol snapshot was taken at: a protocol constant, not a copied
	// device identity.
	nativeVersion = "1.135.1.1291"
	// clientType 21, triggerType 1 and uiSource 1 are what the native client declares; omitting the source is
	// refused upstream.
	clientType  = 21
	triggerType = 1
	uiSource    = 1
	// maxPromptBytes bounds one turn's text (gemini-app2api's PROMPT_MAX_BYTES).
	maxPromptBytes = 4 << 20
	// maxBlobIDBytes bounds an uploaded attachment's id.
	maxBlobIDBytes = 4096
)

// Metadata CapabilityType values (RequestMetadata field 6.2): IMAGE_GENERATION, IMAGE_GENERATION_ASPECT_RATIO,
// IMAGE_GENERATION_GEMPIX2.
var imageGenerationCapabilities = []uint64{1, 374, 579}

// Mode is a native ModeCategory and thinking level, with what the answer's attribution must name.
type Mode struct {
	Category    uint64
	Thinking    uint64
	Attribution string // the word the answer's model attribution must hold ("" checks nothing)
}

// attachment is a blob already uploaded to the Gemini App's storage, referenced by id: bytes are never inlined.
type attachment struct {
	BlobID   string
	MIMEType string
}

var attachmentExt = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/webp": "webp", "image/gif": "gif"}

// turnRequest is one ProcessQuery turn.
type turnRequest struct {
	Text        string
	Mode        Mode
	Images      []attachment
	NativeTools bool // Google Search / YouTube grounding (ClientGenerate field 15 = 0)
	ImageGen    bool // Nano Banana image generation: implies NativeTools
	InstanceID  string
}

func newInstanceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// requestMetadata is ROBINRequestMetadata: language, client version and type, trigger and UI source, and the
// capabilities asked for (image generation only).
func requestMetadata(r turnRequest) []byte {
	var b []byte
	b = appendMsg(b, 1, appendUint(nil, 1, triggerType))
	b = appendMsg(b, 2, appendStr(nil, 1, "en"))
	b = appendMsg(b, 3, appendStr(nil, 1, nativeVersion))
	b = appendUint(b, 4, clientType)
	b = appendStr(b, 7, "en")
	b = appendUint(b, 5, uiSource)
	if r.ImageGen {
		var packed []byte
		for _, c := range imageGenerationCapabilities {
			packed = appendVarint(packed, c)
		}
		b = appendMsg(b, 6, appendMsg(nil, 2, packed))
	}
	return appendStr(b, 23, r.InstanceID)
}

// clientGenerate is the ClientGenerateRequest template: the query (text and attachments), the metadata, native
// tools off unless asked, a temporary chat (nothing kept in the account's history), smart model selection off, and
// the mode and thinking level locked.
func clientGenerate(r turnRequest, meta []byte) []byte {
	query := appendStr(nil, 1, r.Text)
	for i, img := range r.Images {
		blob := appendStr(nil, 1, img.BlobID)
		blob = appendUint(blob, 2, 1)
		blob = appendStr(blob, 3, img.MIMEType)
		blob = appendUint(blob, 4, 1)
		item := appendMsg(nil, 1, blob)
		item = appendStr(item, 2, fmt.Sprintf("image-%d.%s", i+1, attachmentExt[img.MIMEType]))
		query = appendMsg(query, 3, item)
	}
	b := appendMsg(nil, 1, query)
	b = appendUint(b, 5, 1)
	if r.ImageGen {
		b = appendMsg(b, 8, appendUint(nil, 1, 1)) // generate the message tree generated images live in
	}
	b = appendMsg(b, 13, meta)
	disable := uint64(1)
	if r.NativeTools || r.ImageGen {
		disable = 0
	}
	b = appendUint(b, 15, disable)
	b = appendUint(b, 31, 1) // temporary chat
	b = appendUint(b, 55, 0)
	b = appendUint(b, 56, 0) // smart model selection off: the mode asked is the mode answered, or nothing
	b = appendUint(b, 47, r.Mode.Category)
	return appendUint(b, 48, r.Mode.Thinking)
}

var errBadRequest = errors.New("gemininative: invalid turn")

// buildTurn is the whole request body: the initial request, the text update and the half-close marker, each a gRPC
// message.
func buildTurn(r turnRequest) ([]byte, error) {
	if r.Text == "" || len(r.Text) > maxPromptBytes || !utf8.ValidString(r.Text) || r.InstanceID == "" {
		return nil, errBadRequest
	}
	for _, img := range r.Images {
		if attachmentExt[img.MIMEType] == "" || img.BlobID == "" || len(img.BlobID) > maxBlobIDBytes || !printable(img.BlobID) {
			return nil, errBadRequest
		}
	}
	meta := requestMetadata(r)
	initial := appendMsg(nil, 1, meta)
	initial = appendMsg(initial, 1001, appendMsg(nil, 1, clientGenerate(r, meta)))
	initial = appendMsg(initial, 1004, nil)
	first := appendUint(nil, 1, 1)
	first = appendMsg(first, 1000, initial)
	update := appendUint(nil, 1, 1)
	update = appendMsg(update, 1007, appendStr(nil, 1, r.Text))
	end := appendUint(nil, 1, 1)
	end = appendMsg(end, 1007, appendMsg(nil, 2, nil))
	if len(first) > maxMessageBytes || len(update) > maxMessageBytes {
		return nil, errBadRequest
	}
	out := frameGRPC(first)
	out = append(out, frameGRPC(update)...)
	return append(out, frameGRPC(end)...), nil
}

func printable(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return utf8.ValidString(s)
}

// frameInfo is what one response frame said.
type frameInfo struct {
	HasText         bool
	Text            string // the answer so far: every frame repeats the whole text, never a delta
	ResponseID      string
	ConversationID  string
	Completed       bool
	Fallback        uint64
	Attribution     string
	DowngradeReason uint64
	Mode            uint64
	HasMode         bool
	Refused         bool
	Images          []generatedImage
}

// generatedImage is one picture Nano Banana made, as the answer's message tree names it.
type generatedImage struct {
	URL      string
	MIMEType string
	Width    uint64
	Height   uint64
}

// decodeFrame reads one response frame: the ClientGenerateResponse inside extension 1003, or ok false for a frame
// without one (a continuation handle, a keepalive). Ambiguous duplicates are malformed.
func decodeFrame(frame []byte) (frameInfo, bool, error) {
	outer, err := parsePB(frame)
	if err != nil {
		return frameInfo{}, false, err
	}
	wrap, ok, err := one(outer, 1003, wireBytes)
	if err != nil || !ok {
		return frameInfo{}, false, err
	}
	inner, err := parsePB(wrap.Bytes)
	if err != nil {
		return frameInfo{}, false, err
	}
	resp, ok, err := one(inner, 1, wireBytes)
	if err != nil || !ok {
		return frameInfo{}, false, err
	}
	fields, err := parsePB(resp.Bytes)
	if err != nil {
		return frameInfo{}, false, err
	}
	var info frameInfo
	for _, f := range fields {
		if f.Num == 7 {
			// Tool operations: a plain turn declares no tools, so a frame asking for one is not one we understand.
			return frameInfo{}, false, errMalformed
		}
	}
	scalar := func(num int) (uint64, bool, error) {
		f, ok, err := one(fields, num, wireVarint)
		return f.Uint, ok, err
	}
	var c uint64
	if c, _, err = scalar(9); err != nil {
		return frameInfo{}, false, err
	}
	if c > 1 {
		return frameInfo{}, false, errMalformed
	}
	info.Completed = c == 1
	if info.Fallback, _, err = scalar(11); err != nil {
		return frameInfo{}, false, err
	}
	if info.DowngradeReason, _, err = scalar(31); err != nil {
		return frameInfo{}, false, err
	}
	if info.Mode, info.HasMode, err = scalar(41); err != nil {
		return frameInfo{}, false, err
	}
	if f, ok, err := one(fields, 30, wireBytes); err != nil {
		return frameInfo{}, false, err
	} else if ok {
		if len(f.Bytes) > 4096 || !utf8.Valid(f.Bytes) {
			return frameInfo{}, false, errMalformed
		}
		info.Attribution = string(f.Bytes)
	}
	for _, f := range fields {
		if f.Num == 13 || f.Num == 17 {
			info.Refused = true
		}
	}
	if f, ok, err := one(fields, 2, wireBytes); err != nil {
		return frameInfo{}, false, err
	} else if ok {
		if ids, err := parsePB(f.Bytes); err == nil {
			if c, ok, _ := one(ids, 1, wireBytes); ok && utf8.Valid(c.Bytes) && len(c.Bytes) <= 256 {
				info.ConversationID = string(c.Bytes)
			}
		}
	}
	model, ok, err := one(fields, 1, wireBytes)
	if err != nil {
		return frameInfo{}, false, err
	}
	if ok {
		mf, err := parsePB(model.Bytes)
		if err != nil {
			return frameInfo{}, false, err
		}
		if id, ok, err := one(mf, 1, wireBytes); err != nil {
			return frameInfo{}, false, err
		} else if ok {
			if len(id.Bytes) > 4096 || !utf8.Valid(id.Bytes) {
				return frameInfo{}, false, errMalformed
			}
			info.ResponseID = string(id.Bytes)
		}
		if d, ok, err := one(mf, 2, wireBytes); err != nil {
			return frameInfo{}, false, err
		} else if ok {
			df, err := parsePB(d.Bytes)
			if err != nil {
				return frameInfo{}, false, err
			}
			if t, ok, err := one(df, 1, wireBytes); err != nil {
				return frameInfo{}, false, err
			} else if ok {
				if !utf8.Valid(t.Bytes) {
					return frameInfo{}, false, errMalformed
				}
				info.HasText, info.Text = true, string(t.Bytes)
			}
		}
		info.Images = decodeImages(mf)
	}
	return info, true, nil
}

// decodeImages reads ModelResponse.message_tree (5) -> MessageNode (1) -> ImageGenerationBlock (21) ->
// GeneratedImage (1): its URL (field 1, or the asset's 3.1.1.4.4), MIME type and size. A malformed branch is
// skipped; only an https URL that passes safeImageURL is ever fetched later.
func decodeImages(model []pbField) []generatedImage {
	var out []generatedImage
	seen := map[string]bool{}
	sub := func(fs []pbField, path ...int) []pbField {
		for _, n := range path {
			f, ok, err := one(fs, n, wireBytes)
			if err != nil || !ok {
				return nil
			}
			if fs, err = parsePB(f.Bytes); err != nil {
				return nil
			}
		}
		return fs
	}
	str := func(fs []pbField, n int) string {
		f, ok, err := one(fs, n, wireBytes)
		if err != nil || !ok || !utf8.Valid(f.Bytes) || len(f.Bytes) > 2048 {
			return ""
		}
		return string(f.Bytes)
	}
	num := func(fs []pbField, n int) uint64 {
		f, ok, err := one(fs, n, wireVarint)
		if err != nil || !ok {
			return 0
		}
		return f.Uint
	}
	each := func(fs []pbField, n int, fn func([]pbField)) {
		for _, f := range fs {
			if f.Num == n && f.Wire == wireBytes {
				if sub, err := parsePB(f.Bytes); err == nil {
					fn(sub)
				}
			}
		}
	}
	each(model, 5, func(tree []pbField) {
		each(tree, 1, func(node []pbField) {
			each(node, 21, func(block []pbField) {
				each(block, 1, func(img []pbField) {
					asset := sub(img, 3, 1, 1, 4)
					u := str(img, 1)
					if u == "" {
						u = str(asset, 4)
					}
					if u == "" || seen[u] || len(out) >= maxGeneratedImages {
						return
					}
					seen[u] = true
					mime := str(sub(img, 8), 12)
					if mime == "" {
						mime = str(asset, 12)
					}
					dims := sub(asset, 16)
					out = append(out, generatedImage{URL: u, MIMEType: mime, Width: num(dims, 1), Height: num(dims, 2)})
				})
			})
		})
	})
	return out
}
