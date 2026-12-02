package store

import (
	"encoding/json"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/nwverse/ensemble/internal/protocol"
)

const (
	// indexTextLimit is how many characters of a message its CJK tokens are cut from.
	indexTextLimit = 20_000
	// substringScan is how many of the most recent messages a substring search reads.
	substringScan = 5000
	// echoWindowMs is how far before a send a stored user message may be to count as the agent's echo of it.
	echoWindowMs = 60_000
)

// BlocksText is the searchable text of blocks, one block per line: text, tool-result and error texts and
// attachment names, as the Lark gateway indexes them.
func BlocksText(blocks []protocol.Block) string {
	if len(blocks) == 0 {
		return ""
	}
	if len(blocks) == 1 {
		switch blocks[0].Type {
		case "text", "tool-result", "error":
			return blocks[0].Text
		case "attachment":
			return blocks[0].Name
		default:
			return ""
		}
	}
	var b strings.Builder
	first := true
	for _, blk := range blocks {
		var t string
		switch blk.Type {
		case "text", "tool-result", "error":
			t = blk.Text
		case "attachment":
			t = blk.Name
		}
		if t != "" {
			if !first {
				b.WriteByte('\n')
			}
			b.WriteString(t)
			first = false
		}
	}
	return b.String()
}

func isCJK(r rune) bool { return r >= 0x3400 && r <= 0x9fff }

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func cjkRunes(s string) []rune {
	if !hasNonASCII(s) {
		return nil
	}
	var out []rune
	var iter norm.Iter
	iter.InitString(norm.NFKC, s)
	for !iter.Done() {
		chunk := iter.Next()
		for _, r := range string(chunk) {
			if isCJK(r) {
				out = append(out, r)
			}
		}
	}
	return out
}

func indexText(text string) string {
	n := 0
	for i := range text {
		if n == indexTextLimit {
			return text[:i]
		}
		n++
	}
	return text
}

// CJKTokens are the 2- and 3-grams of a message's CJK characters (cjk_tokens), from its first 20,000 characters,
// written in a single pre-sized Builder without allocating intermediate per-gram strings.
func CJKTokens(text string) string {
	cjk := cjkRunes(indexText(text))
	n := len(cjk)
	if n < 2 {
		return ""
	}
	count2 := n - 1
	count3 := max(0, n-2)
	// Each CJK rune in 0x3400..0x9fff encodes to 3 UTF-8 bytes.
	totalBytes := count2*6 + count3*9 + (count2 + count3 - 1)
	var b strings.Builder
	b.Grow(totalBytes)
	first := true
	for size := 2; size <= 3; size++ {
		for i := 0; i+size <= n; i++ {
			if !first {
				b.WriteByte(' ')
			}
			first = false
			for j := 0; j < size; j++ {
				b.WriteRune(cjk[i+j])
			}
		}
	}
	return b.String()
}

// queryCJK are the n-grams of a query's CJK characters: 3-grams when it has three or more, else 2-grams.
func queryCJK(q string) []string {
	cjk := cjkRunes(q)
	size := 2
	if len(cjk) >= 3 {
		size = 3
	}
	var out []string
	for i := 0; i+size <= len(cjk); i++ {
		out = append(out, string(cjk[i:i+size]))
	}
	return out
}

func tokenRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) ||
		unicode.Is(unicode.Co, r)
}

// words splits text into lower-case words as SQLite's unicode61 tokenizer does.
func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !tokenRune(r) })
}

// query is a search: the words of q, its CJK n-grams, and q itself for the substring match.
type query struct {
	words []string
	cjk   []string
	text  string
}

func parseQuery(q string) query {
	q = strings.TrimSpace(q)
	return query{words: words(q), cjk: queryCJK(q), text: q}
}

// fts is the query as FTS5 syntax: all its words, or all its CJK n-grams; "" when it has neither.
func (q query) fts() string {
	quote := func(ts []string) string {
		parts := make([]string, len(ts))
		for i, t := range ts {
			parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
		}
		return "(" + strings.Join(parts, " AND ") + ")"
	}
	var alts []string
	if len(q.words) > 0 {
		alts = append(alts, quote(q.words))
	}
	if len(q.cjk) > 0 {
		alts = append(alts, quote(q.cjk))
	}
	return strings.Join(alts, " OR ")
}

// matches is what fts() matches, for the in-memory store: a message's index holds the words of its text and its
// CJK n-grams.
func (q query) matches(text string) bool {
	if len(q.words) == 0 && len(q.cjk) == 0 {
		return false
	}
	index := map[string]bool{}
	for _, w := range words(text) {
		index[w] = true
	}
	for _, w := range words(CJKTokens(text)) {
		index[w] = true
	}
	all := func(ts []string) bool {
		for _, t := range ts {
			if !index[strings.ToLower(t)] {
				return false
			}
		}
		return len(ts) > 0
	}
	return all(q.words) || all(q.cjk)
}

// asciiLower lower-cases ASCII letters only, as SQLite's lower() does.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// containsText is the substring match: q in text, ASCII case-insensitively, % and _ taken literally.
func (q query) containsText(text string) bool {
	return q.text != "" && strings.Contains(asciiLower(text), asciiLower(q.text))
}

// echoText is a text as an echo is compared: spaces trimmed at both ends.
func echoText(s string) string { return strings.Trim(s, " ") }

// blocksJSON is blocks as stored (blocks_json).
func blocksJSON(b []protocol.Block) string {
	if b == nil {
		return "[]"
	}
	out, err := json.Marshal(b)
	if err != nil {
		return "[]"
	}
	return string(out)
}
