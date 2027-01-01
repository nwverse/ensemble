package delivery

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// block is one fenced block of a message, or a diff that stands in it without a fence.
type block struct {
	source, message string
	ordinal         int    // in its message, from 1
	heading         string // "" of a diff without a fence
	body            []byte // everything between the fence lines, its last line break included
	sum             string // its SHA-256
	closed          bool
	shared          bool // its message may be another task's
}

// fenceRe is a fence line: what it is indented or quoted by, the fence, and the rest.
var fenceRe = regexp.MustCompile("^([ \\t>]{0,24})(`{3,}|~{3,})([^`\r\n]*)\r?$")

var diffRe = regexp.MustCompile(`(?m)^[ \t>]{0,24}(?:diff --git |@@ -\d|--- a/|From [0-9a-f]{40} )`)

// maxHeading is how long a heading's line may be: a longer one is prose.
const maxHeading = 300

// blocks are a text's blocks. A block closes at a fence set in exactly as its opening one: a context line of a diff
// begins with a space, so a fence quoted in one does not close it. What sets the block in is taken off its lines. It
// stops early when l is over.
func blocks(text string, ordinal int, l *limit) (out []block) {
	var fence, in string
	var cur block
	var body []byte
	between := 0
	outside := func(s string) {
		if (strings.Contains(s, "diff --git ") || strings.Contains(s, "@@ -") || strings.Contains(s, "--- a/") || strings.Contains(s, "From ")) && diffRe.MatchString(s) {
			ordinal++
			out = append(out, block{ordinal: ordinal, body: []byte(s), closed: true})
		}
	}
	for pos := 0; pos < len(text); {
		next := len(text)
		if end := strings.IndexByte(text[pos:], '\n'); end >= 0 {
			next = pos + end + 1
		}
		full := text[pos:next]
		if !l.spend(len(full)) {
			return out
		}
		var m []string
		if len(full) <= 1024 && (strings.Contains(full, "```") || strings.Contains(full, "~~~")) {
			m = fenceRe.FindStringSubmatch(strings.TrimSuffix(full, "\n"))
		}
		switch {
		case fence == "" && m != nil:
			outside(text[between:pos])
			in, fence, body = m[1], m[2], []byte{}
			ordinal++
			cur = block{ordinal: ordinal, heading: heading(text[between:pos]) + "\n" + strings.TrimSpace(m[3])}
		case fence != "" && m != nil && m[1] == in && m[2][0] == fence[0] && len(m[2]) >= len(fence) && strings.TrimSpace(m[3]) == "":
			if cur.body, cur.closed = body, true; len(body) > 0 {
				out = append(out, cur)
			}
			fence, between = "", next
		case fence != "":
			switch cut, ok := strings.CutPrefix(full, in); {
			case ok:
				full = cut
			case strings.TrimRight(full, " \t\r\n") == strings.TrimRight(in, " \t"):
				full = "\n" // an empty line, its indent trimmed
			}
			body = append(body, full...)
		}
		pos = next
	}
	if fence != "" {
		cur.body = body
		out = append(out, cur)
	} else {
		outside(text[between:])
	}
	return out
}

// heading is the last two lines that say something before a fence.
func heading(s string) string {
	var out []string
	for len(out) < 2 && s != "" {
		i := strings.LastIndexByte(s, '\n')
		if l := strings.TrimSpace(s[i+1:]); len(l) > maxHeading {
			break
		} else if l != "" {
			out = append([]string{l}, out...)
		}
		s = s[:max(i, 0)]
	}
	return strings.Join(out, "\n")
}

// textBlocks are the blocks of a message: its own, or for a JSON card those of its strings.
func textBlocks(body []byte, l *limit) (out []block) {
	var v any
	if s := strings.TrimSpace(string(body)); !strings.HasPrefix(s, "{") || json.Unmarshal(body, &v) != nil {
		return blocks(string(body), 0, l)
	}
	seen := map[string]bool{}
	walkStrings(v, 0, func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, blocks(s, len(out), l)...)
		}
	})
	return out
}

// walkStrings gives f every string in v that does not lie too deep.
func walkStrings(v any, depth int, f func(s string)) {
	if depth > 8 {
		return
	}
	switch v := v.(type) {
	case string:
		f(v)
	case []any:
		for _, x := range v {
			walkStrings(x, depth+1, f)
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			walkStrings(v[k], depth+1, f)
		}
	}
}

var (
	fileNameRe = regexp.MustCompile(`[A-Za-z0-9_][A-Za-z0-9._+-]*\.(?:patch|diff)\b`)
	itemNumRe  = regexp.MustCompile(`(?i)(?:补丁包?|\bpatch|\bfile|文件)\s*[#＃]?\s*(\d{1,3})(?:\s*/\s*\d{1,3})?|第\s*(\d{1,3})\s*(?:份|个补丁)`)
	partWordRe = regexp.MustCompile(`(?i)第\s*(\d{1,4})\s*(?:/\s*(\d{1,4})\s*)?段(?:[^\d\n]{0,8}共\s*(\d{1,4})\s*段)?|\bpart\s*(\d{1,4})(?:\s*(?:of|/)\s*(\d{1,4}))?`)
	pairRe     = regexp.MustCompile(`(\d{1,4})\s*/\s*(\d{1,4})`)
)

// Why a block belongs to no piece of a file (Loose.Reason).
const (
	otherFile       = "other_file"       // its heading names a file that is not on the list
	noHeading       = "no_heading"       // no file is named
	noNumber        = "no_number"        // no number is
	ambiguousNumber = "ambiguous_number" // more than one is
	wholeNumbering  = "counts_all_files" // its number counts the pieces of all the files
)

// place is where a heading puts a block: item, an index in items or -1, and piece number n of of (0: not said). n is 0
// when the heading does not say that much, and reason then says why.
func place(h string, items []Item) (item, n, of int, reason string) {
	item = -1
	rest, best := h, 0
	for i, it := range items {
		if len(it.Name) > best && indexName(h, it.Name) >= 0 {
			item, best = i, len(it.Name)
		}
	}
	if item >= 0 {
		rest = strings.ReplaceAll(rest, items[item].Name, " ")
	} else if fileNameRe.MatchString(rest) {
		return -1, 0, 0, otherFile
	}
	if m := itemNumRe.FindStringSubmatchIndex(rest); m != nil {
		g := m[2:4]
		if g[0] < 0 {
			g = m[4:6]
		}
		if k, _ := strconv.Atoi(rest[g[0]:g[1]]); item < 0 && (k < 1 || k > len(items)) {
			return -1, 0, 0, otherFile
		} else if item < 0 {
			item = k - 1
		}
		rest = rest[:m[0]] + " " + rest[m[1]:]
	}
	type part struct{ n, of int }
	var parts []part
	add := func(n, of string) {
		a, _ := strconv.Atoi(n)
		b, _ := strconv.Atoi(of)
		if q := (part{a, b}); a > 0 && a <= maxSegments && b <= maxSegments && (b == 0 || a <= b) && !slices.Contains(parts, q) {
			parts = append(parts, q)
		}
	}
	for _, m := range partWordRe.FindAllStringSubmatch(rest, -1) {
		add(m[1]+m[4], m[2]+m[3]+m[5])
	}
	for _, m := range pairRe.FindAllStringSubmatch(partWordRe.ReplaceAllString(rest, " "), -1) {
		add(m[1], m[2])
	}
	all := 0 // the pieces the list says there are, when it says so of every file
	for _, it := range items {
		if all += it.Segments; it.Segments == 0 {
			all = 0
			break
		}
	}
	if item < 0 && len(items) == 1 && len(parts) > 0 {
		item = 0 // there is one file it can be of
	}
	switch {
	case item < 0:
		return -1, 0, 0, noHeading
	case len(parts) == 0:
		return item, 0, 0, noNumber
	case len(parts) > 1:
		return item, 0, 0, ambiguousNumber
	case len(items) > 1 && parts[0].of > 0 && parts[0].of == all && parts[0].of != items[item].Segments:
		return item, 0, 0, wholeNumbering
	}
	return item, parts[0].n, parts[0].of, ""
}

// indexName is where name stands in h as a whole word, -1 when it does not.
func indexName(h, name string) int {
	word := func(b byte) bool {
		return b == '.' || b == '_' || b == '-' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for from := 0; ; {
		i := strings.Index(h[from:], name)
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(name)
		if (i == 0 || !word(h[i-1])) && (end == len(h) || !word(h[end])) {
			return i
		}
		from = i + 1
	}
}
