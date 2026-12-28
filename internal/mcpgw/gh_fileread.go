package mcpgw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// ensemble_gh_file_read: byte pages, line ranges, outlines and symbol slices of repository files, with conditional
// reads. The checks keep their order (arguments, the account, the allowlist, the read rate, then the GET); a
// conditional read is still one counted GitHub read, but an unchanged file comes back as not_modified=true with no
// content, so a client that already holds it does not pay for it again.
//
// The entity tag is the gateway's own, stable across calls: "sha:<blob sha>" from GitHub's contents API, or, when
// GitHub gives no usable blob sha, "sha256:<hex>" of the content. A sha: tag is also sent upstream as If-None-Match, so
// GitHub may answer 304 itself; whatever GitHub answers, the gateway compares the tag with the file it got.

// etagRe is a tag the gateway hands out.
var (
	etagRe    = regexp.MustCompile(`^(sha:([0-9a-f]{40}|[0-9a-f]{64})|sha256:[0-9a-f]{64})$`)
	blobSHARe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`) // git SHA-1 or SHA-256
)

// fileETag is the tag of a file with GitHub blob sha and content.
func fileETag(sha string, content []byte) string {
	if blobSHARe.MatchString(sha) {
		return "sha:" + sha
	}
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func checkETag(field, tag string) error {
	if !etagRe.MatchString(tag) {
		return invalid("%s must be an etag this tool returned (sha:<hex> or sha256:<hex>)", field)
	}
	return nil
}

// readMode is what a read returns of a file.
type readMode struct {
	kind       string // "bytes", "lines", "outline" or "symbol"
	off        int64
	start, end int // lines; end 0: to the end of the file
	symbol     string
}

type ghFileArgs struct {
	Repo              string             `json:"repo"`
	Path              *string            `json:"path"`
	Paths             *[]string          `json:"paths"`
	Ref               string             `json:"ref"`
	Offset            *int64             `json:"offset"`
	MaxBytes          *int               `json:"max_bytes"`
	MaxTotalBytes     *int               `json:"max_total_bytes"`
	IfNoneMatch       *string            `json:"if_none_match"`
	IfNoneMatchByPath *map[string]string `json:"if_none_match_by_path"`
	StartLine         *int               `json:"start_line"`
	EndLine           *int               `json:"end_line"`
	Outline           *bool              `json:"outline"`
	Symbol            *string            `json:"symbol"`
}

// mode checks the selectors (offset, start_line/end_line, outline, symbol: at most one) and returns the read mode.
func (a ghFileArgs) mode() (readMode, error) {
	n := 0
	m := readMode{kind: "bytes"}
	if a.Offset != nil {
		n++
		if *a.Offset < 0 {
			return m, invalid("offset must be >= 0")
		}
		m.off = *a.Offset
	}
	if a.StartLine != nil || a.EndLine != nil {
		n++
		if a.StartLine == nil {
			return m, invalid("end_line needs start_line")
		}
		m.kind, m.start = "lines", *a.StartLine
		if m.start < 1 {
			return m, invalid("start_line must be >= 1 (lines count from 1)")
		}
		if a.EndLine != nil {
			if *a.EndLine < m.start {
				return m, invalid("end_line must be >= start_line")
			}
			m.end = *a.EndLine
		}
	}
	if a.Outline != nil && *a.Outline {
		n++
		m.kind = "outline"
	}
	if a.Symbol != nil {
		n++
		s := *a.Symbol
		if s == "" || len(s) > maxSymbolNameBytes || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool {
			return r < 0x20 || r == 0x7f || r == ' '
		}) {
			return m, invalid("symbol must be a declaration name (or Parent.name), at most %d bytes, no spaces or control characters", maxSymbolNameBytes)
		}
		m.kind, m.symbol = "symbol", s
	}
	if n > 1 {
		return m, invalid("offset, start_line/end_line, outline and symbol are exclusive: give at most one")
	}
	return m, nil
}

func (g *Gateway) ghFileRead(ctx context.Context, c caller, raw json.RawMessage) (any, error) {
	var a ghFileArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if (a.Path == nil) == (a.Paths == nil) {
		return nil, invalid("give exactly one of path (one file) or paths (up to %d files)", maxGHBatchPaths)
	}
	if err := checkRef(a.Ref); err != nil {
		return nil, err
	}
	max := defaultFileBytes
	if a.MaxBytes != nil {
		max = *a.MaxBytes
	}
	if max < 1 || max > maxFileBytes {
		return nil, invalid("max_bytes must be 1..%d", maxFileBytes)
	}
	m, err := a.mode()
	if err != nil {
		return nil, err
	}
	if a.Paths != nil {
		if a.IfNoneMatch != nil {
			return nil, invalid("if_none_match is for a single path; with paths use if_none_match_by_path")
		}
		return g.ghFileReadBatch(ctx, c, a, m, max)
	}
	if a.MaxTotalBytes != nil {
		return nil, invalid("max_total_bytes is for paths (a batch); a single path is bounded by max_bytes")
	}
	if a.IfNoneMatchByPath != nil {
		return nil, invalid("if_none_match_by_path is for paths (a batch); a single path uses if_none_match")
	}
	cond := ""
	if a.IfNoneMatch != nil {
		cond = *a.IfNoneMatch
		if err := checkETag("if_none_match", cond); err != nil {
			return nil, err
		}
	}
	clean, escaped, err := checkRepoFilePath(*a.Path)
	if err != nil {
		return nil, err
	}
	if clean == "" {
		return nil, invalid("path is required (a file in the repository)")
	}
	if m.kind == "outline" || m.kind == "symbol" {
		if languageOf(clean) == "" {
			return nil, invalid("outline and symbol read %s source files (by extension); read this file with offset or start_line", outlineLanguages)
		}
	}
	repo, err := g.ghRepo(ctx, c, a.Repo, false)
	if err != nil {
		return nil, err
	}
	f, err := g.ghFetchFile(ctx, repo, a.Ref, escaped, cond)
	if err != nil {
		return nil, err
	}
	if f.notModified {
		return notModifiedOut(repo, a.Ref, clean, f), nil
	}
	out, _, err := renderFile(repo, a.Ref, clean, f, m, max)
	return out, err
}

// ghFile is a file as GitHub gave it.
type ghFile struct {
	sha, etag   string
	content     []byte
	notModified bool
}

func notModifiedOut(repo, ref, clean string, f ghFile) map[string]any {
	return map[string]any{"untrusted_agent_output": true, "source": ghSource(repo, ref, clean), "not_modified": true,
		"etag": f.etag, "sha": f.sha}
}

// ghFetchFile sends the one GET for a file (the caller has counted it). With cond (a checked etag) an unchanged file
// comes back notModified, without content: GitHub's own 304 to a sha: tag, or the gateway's comparison.
func (g *Gateway) ghFetchFile(ctx context.Context, repo, ref, escaped, cond string) (ghFile, error) {
	q := url.Values{}
	if ref != "" {
		q.Set("ref", ref)
	}
	upstream := ""
	if sha, ok := strings.CutPrefix(cond, "sha:"); ok {
		upstream = `"` + sha + `"`
	}
	var rawDoc json.RawMessage
	nm, err := g.gh.getIfNoneMatch(ctx, repoPath(repo)+"/contents/"+escaped, q, upstream, &rawDoc)
	if err != nil {
		return ghFile{}, err
	}
	if nm {
		return ghFile{sha: strings.TrimPrefix(cond, "sha:"), etag: cond, notModified: true}, nil
	}
	if bytes.HasPrefix(bytes.TrimSpace(rawDoc), []byte("[")) {
		return ghFile{}, invalid("path is a directory; use %s", ToolGHRepoTree)
	}
	var doc struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Size     int64  `json:"size"`
		SHA      string `json:"sha"`
	}
	if err := json.Unmarshal(rawDoc, &doc); err != nil {
		return ghFile{}, &toolError{Code: toolErrUnavailabe, Message: "GitHub's answer was not the expected JSON"}
	}
	if doc.Type != "file" {
		return ghFile{}, &toolError{Code: toolErrBlocked, Message: "only regular files are read (not links or submodules)"}
	}
	if doc.Size > maxGHFileSize || (doc.Encoding != "base64" && doc.Size > 0) {
		return ghFile{}, &toolError{Code: toolErrQuota, Message: "the file is over 1 MiB; this tool reads files up to 1 MiB"}
	}
	content, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\r", "").Replace(doc.Content))
	if err != nil || len(content) > maxGHFileSize {
		return ghFile{}, &toolError{Code: toolErrUnavailabe, Message: "GitHub's file content could not be decoded"}
	}
	sha := clip(doc.SHA, 64)
	f := ghFile{sha: sha, etag: fileETag(sha, content), content: content}
	if cond != "" && cond == f.etag {
		f.content, f.notModified = nil, true
	}
	return f, nil
}

func isText(b []byte) bool { return utf8.Valid(b) && !bytes.ContainsRune(b, 0) }

// redactChunk is content[from:to] with credentials redacted, and their kinds. They are looked for in the whole file, so
// that one the chunk cuts in two is not returned in halves. The chunk is then checked by itself as well: cutting can
// also make something look like a credential that does not in the file.
func redactChunk(content []byte, from, to int) (string, []string) {
	text, kinds := safearchive.RedactSpans(content, safearchive.FindSecretSpans(content), from, to)
	for _, k := range safearchive.FindSecrets(content[from:to]) {
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) > 0 {
		text = safearchive.RedactSecrets(text)
	}
	return text, kinds
}

// putText sets the text of out: content[from:to], credentials redacted (and their kinds named).
func putText(out map[string]any, content []byte, from, to int) {
	text, kinds := redactChunk(content, from, to)
	out["encoding"], out["text"] = "utf-8", text
	if len(kinds) > 0 {
		out["redacted_secret_kinds"] = kinds
	}
}

// renderFile is the answer for file f read in mode m, at most max bytes of content (an outline: of its JSON). It
// returns how many bytes of the budget the answer used.
func renderFile(repo, ref, clean string, f ghFile, m readMode, max int) (map[string]any, int, error) {
	content := f.content
	total := int64(len(content))
	out := map[string]any{"untrusted_agent_output": true, "source": ghSource(repo, ref, clean), "sha": f.sha,
		"etag": f.etag, "total_bytes": total}
	text := isText(content)
	if m.kind != "bytes" && !text {
		return nil, 0, invalid("start_line, outline and symbol are for UTF-8 text files; read this file with offset")
	}
	switch m.kind {
	case "lines":
		used := putLines(out, content, m.start, m.end, max)
		return out, used, nil
	case "outline":
		lang := languageOf(clean)
		syms := outline(lang, content)
		list, used, cut := renderSymbols(syms, max)
		out["language"], out["symbols"], out["symbol_count"], out["total_lines"] = lang, list, len(syms), len(sourceLines(content))
		if cut {
			out["outline_truncated"] = true
			out["hint"] = fmt.Sprintf("the outline was cut at max_bytes after %d of %d symbols; ask with a larger max_bytes, or read one with symbol", len(list), len(syms))
		}
		return out, used, nil
	case "symbol":
		lang := languageOf(clean)
		matches := findSymbols(outline(lang, content), m.symbol)
		if len(matches) == 0 {
			return nil, 0, &toolError{Code: toolErrNotFound, Message: "no declaration of that name in this file; list them with outline=true"}
		}
		s := matches[0]
		out["language"], out["symbol"] = lang, renderSymbol(s)
		if len(matches) > 1 {
			cands, _, _ := renderSymbols(matches, maxFileBytes)
			out["matches"], out["ambiguous"] = cands, true
			out["hint"] = fmt.Sprintf("%d declarations match; this is the first: read another with its start_line/end_line, or name it Parent.name", len(matches))
		}
		used := putLines(out, content, s.StartLine, s.EndLine, max)
		return out, used, nil
	}
	off := m.off
	if off > total {
		off = total
	}
	end := off + int64(max)
	if end > total {
		end = total
	}
	if text {
		for end < total && end > off && !utf8.RuneStart(content[end]) {
			end--
		}
	}
	out["offset"], out["next_offset"], out["eof"] = off, end, end >= total
	if text {
		putText(out, content, int(off), int(end))
	} else {
		if _, kinds := redactChunk(content, int(off), int(end)); len(kinds) > 0 {
			return nil, 0, &toolError{Code: toolErrBlocked, Message: "this binary chunk carries credentials (" + strings.Join(kinds, ", ") + "); it is not returned"}
		}
		out["encoding"], out["data"], out["binary"] = "base64", encodeB64(content[off:end]), true
	}
	return out, int(end - off), nil
}

func renderSymbol(s Symbol) map[string]any {
	v := map[string]any{"name": clipText(s.Name, maxSymbolNameBytes), "kind": s.Kind, "start_line": s.StartLine,
		"end_line": s.EndLine, "signature": clipText(s.Signature, maxSignatureRunes)}
	if s.Parent != "" {
		v["parent"] = clipText(s.Parent, maxSymbolNameBytes)
	}
	return v
}

// renderSymbols renders syms (names and signatures redacted and clipped) until their JSON would pass max bytes.
func renderSymbols(syms []Symbol, max int) (list []map[string]any, used int, cut bool) {
	list = []map[string]any{}
	used = 2 // []
	for _, s := range syms {
		v := renderSymbol(s)
		b, _ := json.Marshal(v)
		if used+len(b)+1 > max {
			return list, used, true
		}
		used += len(b) + 1
		list = append(list, v)
	}
	return list, used, false
}

// putLines puts lines start..end (1-based; end 0 or past the file: to its end) of content into out, at most max bytes:
// whole lines while they fit, or, when the first line alone is longer, its first max bytes (line_truncated, with the
// offset to continue it). It returns the bytes of content returned.
func putLines(out map[string]any, content []byte, start, end, max int) int {
	starts := []int{}
	for i := 0; i < len(content); {
		starts = append(starts, i)
		j := bytes.IndexByte(content[i:], '\n')
		if j < 0 {
			break
		}
		i += j + 1
	}
	total := len(starts)
	lineEnd := func(k int) int { // byte after line k (1-based), its newline included
		if k < total {
			return starts[k]
		}
		return len(content)
	}
	out["start_line"], out["total_lines"] = start, total
	if start > total {
		out["end_line"], out["eof"], out["text"], out["encoding"] = total, true, "", "utf-8"
		out["offset"], out["next_offset"] = len(content), len(content)
		return 0
	}
	if end == 0 || end > total {
		end = total
	}
	from := starts[start-1]
	to, last, cut := from, start-1, false
	for k := start; k <= end; k++ {
		e := lineEnd(k)
		if e-from > max {
			if k == start {
				to, last, cut = from+max, start, true
				for to > from && to < len(content) && !utf8.RuneStart(content[to]) {
					to--
				}
			}
			break
		}
		to, last = e, k
	}
	putText(out, content, from, to)
	out["end_line"], out["offset"], out["next_offset"] = last, from, to
	eof := !cut && last >= total
	out["eof"] = eof
	switch {
	case cut:
		out["line_truncated"] = true
		out["next_start_line"] = start + 1
		out["hint"] = fmt.Sprintf("line %d is longer than max_bytes; continue it with offset=%d, or go on with start_line=%d", start, to, start+1)
	case !eof:
		out["next_start_line"] = last + 1
		if last < end {
			out["hint"] = fmt.Sprintf("max_bytes cut the range after line %d; continue with start_line=%d", last, last+1)
		}
	}
	return to - from
}

// ghFileReadBatch reads up to maxGHBatchPaths files of one repository at one ref (from their start, or their
// outlines). Each path is checked on its own (a bad one fails alone and sends nothing); each GET is counted against
// the read rate before it is sent; each file comes back in its own untrusted envelope, credentials redacted. The files
// share max_total_bytes of content, in order: a file the budget cuts short (or never reaches) is marked truncated with
// how to read the rest. A file unchanged since its if_none_match_by_path etag comes back not_modified and uses none
// of the budget.
func (g *Gateway) ghFileReadBatch(ctx context.Context, c caller, a ghFileArgs, m readMode, max int) (any, error) {
	paths := *a.Paths
	if len(paths) < 1 || len(paths) > maxGHBatchPaths {
		return nil, invalid("paths must hold 1..%d paths", maxGHBatchPaths)
	}
	switch m.kind {
	case "bytes":
		if a.Offset != nil {
			return nil, invalid("offset is for a single path; read the rest of a file with path and its next_offset")
		}
	case "outline":
	default:
		return nil, invalid("start_line, end_line and symbol are for a single path; a batch reads files from their start or, with outline=true, their outlines")
	}
	maxTotal := defaultTotalBytes
	if a.MaxTotalBytes != nil {
		maxTotal = *a.MaxTotalBytes
	}
	if maxTotal < 1 || maxTotal > maxTotalBytes {
		return nil, invalid("max_total_bytes must be 1..%d", maxTotalBytes)
	}
	var conds map[string]string
	if a.IfNoneMatchByPath != nil {
		conds = *a.IfNoneMatchByPath
		if len(conds) > maxGHBatchPaths {
			return nil, invalid("if_none_match_by_path holds at most %d paths", maxGHBatchPaths)
		}
		named := map[string]bool{}
		for _, p := range paths {
			named[p] = true
		}
		for p, tag := range conds {
			if !named[p] {
				return nil, invalid("if_none_match_by_path names a path that is not in paths")
			}
			if err := checkETag("each if_none_match_by_path value", tag); err != nil {
				return nil, err
			}
		}
	}
	repo, err := g.ghRepoAccess(ctx, c, a.Repo, false)
	if err != nil {
		return nil, err
	}
	ref := a.Ref
	itemErr := func(p string, err error) map[string]any {
		var te *toolError
		if !errors.As(err, &te) {
			g.log.Warn("mcp gateway: GitHub batch read failed", "err", err)
			te = &toolError{Code: toolErrUnavailabe, Message: "the read failed; try again later"}
		}
		return map[string]any{"untrusted_agent_output": true, "source": ghSource(repo, ref, p), "error": te}
	}
	files := make([]map[string]any, 0, len(paths))
	seen := map[string]bool{}
	used, reads, failed, unchanged := 0, 0, 0, 0
	truncated := false
	var limited error
	for _, p := range paths {
		clean, escaped, err := checkRepoFilePath(p)
		if err == nil && clean == "" {
			err = invalid("each path must name a file in the repository")
		}
		if err == nil && seen[clean] {
			err = invalid("path %s is already in this batch", clean)
		}
		if err == nil && m.kind == "outline" && languageOf(clean) == "" {
			err = invalid("outline reads %s source files (by extension)", outlineLanguages)
		}
		if err != nil {
			failed++
			files = append(files, itemErr(clip(p, maxRepoPathLen), err))
			continue
		}
		seen[clean] = true
		cond := conds[p]
		left := maxTotal - used
		if left <= 0 && cond == "" {
			truncated = true
			files = append(files, map[string]any{"untrusted_agent_output": true, "source": ghSource(repo, ref, clean),
				"truncated": true, "skipped": true, "next_offset": 0,
				"hint": "max_total_bytes was used up before this file; read it with path (offset 0) or in a smaller batch"})
			continue
		}
		if limited == nil {
			limited = g.allowGHRead(c)
		}
		if limited != nil {
			failed++
			files = append(files, itemErr(clean, limited))
			continue
		}
		reads++
		f, err := g.ghFetchFile(ctx, repo, ref, escaped, cond)
		if err != nil {
			failed++
			files = append(files, itemErr(clean, err))
			continue
		}
		if f.notModified {
			unchanged++
			files = append(files, notModifiedOut(repo, ref, clean, f))
			continue
		}
		if left <= 0 {
			// Changed since the client's etag, but there is no budget left for its content.
			truncated = true
			files = append(files, map[string]any{"untrusted_agent_output": true, "source": ghSource(repo, ref, clean),
				"etag": f.etag, "sha": f.sha, "not_modified": false, "truncated": true, "skipped": true, "next_offset": 0,
				"hint": "this file changed, but max_total_bytes was used up before it; read it with path (offset 0) or in a smaller batch"})
			continue
		}
		n := min(max, left)
		out, u, err := renderFile(repo, ref, clean, f, m, n)
		if err != nil {
			failed++
			files = append(files, itemErr(clean, err))
			continue
		}
		used += u
		if n < max {
			switch {
			case m.kind == "bytes" && out["eof"] == false:
				next, _ := out["next_offset"].(int64)
				truncated = true
				out["truncated"] = true
				out["hint"] = fmt.Sprintf("max_total_bytes cut this file short; continue with path=%q offset=%d, or read it in a smaller batch", clean, next)
			case m.kind == "outline" && out["outline_truncated"] == true:
				truncated = true
				out["truncated"] = true
				out["hint"] = fmt.Sprintf("max_total_bytes cut this outline short; read it with path=%q outline=true, or in a smaller batch", clean)
			}
		}
		files = append(files, out)
	}
	res := map[string]any{"untrusted_agent_output": true, "source": ghSource(repo, ref, ""), "files": files,
		"count": len(files), "errors": failed, "github_reads": reads, "max_total_bytes": maxTotal,
		"returned_bytes": used, "truncated": truncated, "not_modified": unchanged}
	if truncated {
		res["hint"] = "some files did not fit in max_total_bytes: continue each truncated file with path and its next_offset, or split the batch"
	}
	return res, nil
}
