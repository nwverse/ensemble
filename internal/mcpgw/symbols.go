package mcpgw

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// Code outlines for ensemble_gh_file_read (outline=true, symbol=<name>): a map of a source file's declarations with
// their 1-based line ranges, so an agent can read one function instead of a whole file. Standard library only: Go is
// parsed with go/parser (falling back to the scanner below when the file does not parse); TypeScript, JavaScript,
// Kotlin and Swift with a brace scanner that blanks comments and string literals first; Python by indentation. The
// scanners are heuristics over third-party text: they never execute or resolve anything, and every name and signature
// they return is redacted and clipped like any other text from GitHub.

// Symbol is one declaration of a source file.
type Symbol struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Parent    string `json:"parent,omitempty"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Signature string `json:"signature"`
}

// Outline limits.
const (
	maxOutlineSymbols  = 2000 // symbols one outline returns at most
	maxSignatureRunes  = 200
	maxSymbolNameBytes = 200
)

// Outline languages.
const (
	langGo     = "go"
	langTS     = "typescript"
	langJS     = "javascript"
	langPython = "python"
	langKotlin = "kotlin"
	langSwift  = "swift"
)

// outlineLanguages is what outline and symbol support, for messages.
const outlineLanguages = "Go, TypeScript, JavaScript, Python, Kotlin and Swift"

// languageOf names the outline language of a repository path by its extension ("" when not supported).
func languageOf(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".go":
		return langGo
	case ".ts", ".tsx", ".mts", ".cts":
		return langTS
	case ".js", ".jsx", ".mjs", ".cjs":
		return langJS
	case ".py", ".pyi":
		return langPython
	case ".kt", ".kts":
		return langKotlin
	case ".swift":
		return langSwift
	}
	return ""
}

// outline lists the declarations of src (UTF-8 source in lang), in source order, at most maxOutlineSymbols.
// Signatures have the file's credentials redacted (a line inside a private key does not show that it is one), and so
// have names that hold the start of a token cut at a character identifiers do not have. The caller redacts names that are
// whole tokens, and clips both.
func outline(lang string, src []byte) []Symbol {
	var syms []Symbol
	spans := safearchive.FindSecretSpans(src)
	lines := redactedLines(src, spans)
	switch lang {
	case langGo:
		var ok bool
		if syms, ok = outlineGo(src, lines); !ok {
			syms = outlineBraces(lang, src, lines)
		}
	case langPython:
		syms = outlinePython(src, lines)
	case langTS, langJS, langKotlin, langSwift:
		syms = outlineBraces(lang, src, lines)
	}
	sort.SliceStable(syms, func(i, j int) bool { return syms[i].StartLine < syms[j].StartLine })
	if len(syms) > maxOutlineSymbols {
		syms = syms[:maxOutlineSymbols]
	}
	starts := credentialStarts(src, spans)
	for i := range syms {
		syms[i].Name, syms[i].Parent = redactCutName(starts, syms[i].Name), redactCutName(starts, syms[i].Parent)
	}
	return syms
}

// cutNameLen is how many bytes of a credential's start tell that a name holds it: less than any credential has, and more
// than the fixed part every one of its kind starts with (github_pat_).
const cutNameLen = 12

// credentialStarts is the first cutNameLen bytes of each of src's credentials (at spans).
func credentialStarts(src []byte, spans []safearchive.SecretSpan) map[string]bool {
	starts := map[string]bool{}
	for _, s := range spans {
		starts[string(src[s.Start:min(s.End, s.Start+cutNameLen)])] = true
	}
	return starts
}

// redactCutName is name, or [redacted] when it holds the start of a credential.
func redactCutName(starts map[string]bool, name string) string {
	for i := 0; len(starts) > 0 && i+cutNameLen <= len(name); i++ {
		if starts[name[i:i+cutNameLen]] {
			return "[redacted]"
		}
	}
	return name
}

// findSymbols returns the symbols named name: by Name, or by Parent.Name for a member.
func findSymbols(syms []Symbol, name string) []Symbol {
	var out []Symbol
	for _, s := range syms {
		if s.Name == name || (s.Parent != "" && s.Parent+"."+s.Name == name) {
			out = append(out, s)
		}
	}
	return out
}

// sourceLines splits src into lines (without their \n); a final newline does not start another line.
func sourceLines(src []byte) []string {
	s := string(src)
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// redactedLines is sourceLines(src) with src's credentials (at spans) redacted.
func redactedLines(src []byte, spans []safearchive.SecretSpan) []string {
	lines := sourceLines(src)
	if len(spans) == 0 {
		return lines
	}
	at := 0
	for i, l := range lines {
		lines[i], _ = safearchive.RedactSpans(src, spans, at, at+len(l))
		at += len(l) + 1
	}
	return lines
}

// signatureAt is line n (1-based) of lines, trimmed, without an opening body brace at its end.
func signatureAt(lines []string, n int) string {
	if n < 1 || n > len(lines) {
		return ""
	}
	s := strings.TrimSpace(strings.TrimSuffix(lines[n-1], "\r"))
	s = strings.TrimSpace(strings.TrimSuffix(s, "{"))
	return s
}

// --- Go ---

func outlineGo(src []byte, lines []string) ([]Symbol, bool) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.SkipObjectResolution)
	if err != nil || f == nil {
		return nil, false
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	var out []Symbol
	add := func(name, kind, parent string, from, to token.Pos) {
		if name == "" || name == "_" {
			return
		}
		s, e := line(from), line(to)
		out = append(out, Symbol{Name: name, Kind: kind, Parent: parent, StartLine: s, EndLine: max(s, e), Signature: signatureAt(lines, s)})
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			kind, parent := "function", ""
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind, parent = "method", recvTypeName(d.Recv.List[0].Type)
			}
			add(d.Name.Name, kind, parent, d.Pos(), d.End())
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				from, to := sp.Pos(), sp.End()
				if !d.Lparen.IsValid() {
					from, to = d.Pos(), d.End()
				}
				switch sp := sp.(type) {
				case *ast.TypeSpec:
					kind := "type"
					switch t := sp.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
						for _, m := range t.Methods.List {
							for _, n := range m.Names {
								add(n.Name, "method", sp.Name.Name, m.Pos(), m.End())
							}
						}
					}
					add(sp.Name.Name, kind, "", from, to)
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, n := range sp.Names {
						add(n.Name, kind, "", from, to)
					}
				}
			}
		}
	}
	return out, true
}

func recvTypeName(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

// --- comment and string blanking ---

// blankCode returns src with every comment and string literal's content replaced by spaces (newlines kept), so the
// scanners count braces, parentheses and indentation of code only. It is a lexer for the languages here, not a
// parser: regular expression literals in JavaScript are left as they are.
func blankCode(lang string, src []byte) []byte {
	out := []byte(string(src))
	n := len(out)
	blank := func(i, j int) {
		for k := i; k < j && k < n; k++ {
			if out[k] != '\n' {
				out[k] = ' '
			}
		}
	}
	hashComment := lang == langPython
	slashComment := lang != langPython
	single := lang != langSwift // ' quotes a string or a character
	backtick := lang == langTS || lang == langJS || lang == langGo
	triple := lang == langPython || lang == langKotlin || lang == langSwift
	for i := 0; i < n; {
		c := out[i]
		switch {
		case slashComment && c == '/' && i+1 < n && out[i+1] == '/', hashComment && c == '#':
			j := i
			for j < n && out[j] != '\n' {
				j++
			}
			blank(i, j)
			i = j
		case slashComment && c == '/' && i+1 < n && out[i+1] == '*':
			j := i + 2
			depth := 1
			for j < n && depth > 0 {
				switch {
				case out[j] == '*' && j+1 < n && out[j+1] == '/':
					depth--
					j += 2
				case (lang == langKotlin || lang == langSwift) && out[j] == '/' && j+1 < n && out[j+1] == '*':
					depth++ // Kotlin and Swift nest block comments
					j += 2
				default:
					j++
				}
			}
			blank(i, j)
			i = j
		case triple && (c == '"' || (lang == langPython && c == '\'')) && i+2 < n && out[i+1] == c && out[i+2] == c:
			end := strings.Index(string(out[i+3:]), string([]byte{c, c, c}))
			j := n
			if end >= 0 {
				j = i + 3 + end + 3
			}
			blank(i+1, j-1)
			i = j
		case c == '"' || (single && c == '\'') || (backtick && c == '`'):
			j := i + 1
			for j < n && out[j] != c {
				if out[j] == '\\' && !(c == '`' && lang == langGo) { // Go raw strings have no escapes
					j++
				} else if out[j] == '\n' && c != '`' {
					break // an unterminated string ends at the line
				}
				j++
			}
			if j > n {
				j = n
			}
			blank(i+1, j)
			i = j + 1
		default:
			i++
		}
	}
	return out
}

// --- brace languages (TypeScript, JavaScript, Kotlin, Swift, and Go when it does not parse) ---

type declRule struct {
	re     *regexp.Regexp
	kind   string // "" takes the kind from submatch "kind"
	member bool   // only inside a container's body
	top    bool   // only at the top level
	holder bool   // its body holds members
}

const ident = `[A-Za-z_$][A-Za-z0-9_$]*`

var (
	tsMods     = `(?:(?:export|default|declare|abstract|public|private|protected|static|readonly|async|override|accessor)\s+)*`
	ktMods     = `(?:(?:public|private|internal|protected|open|abstract|sealed|data|enum|annotation|inner|value|inline|expect|actual|final|override|companion|suspend|operator|infix|tailrec|external|const|lateinit)\s+|@` + ident + `(?:\([^)]*\))?\s+)*`
	swiftMods  = `(?:(?:public|private|fileprivate|internal|open|final|static|class|mutating|nonmutating|override|indirect|convenience|required|nonisolated|lazy|weak|unowned|dynamic|optional|package)\s+|@` + ident + `(?:\([^)]*\))?\s+)*`
	notKeyword = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true,
		"function": true, "new": true, "else": true, "do": true, "try": true, "throw": true, "typeof": true, "await": true,
		"super": true, "this": true, "yield": true, "with": true, "when": true, "guard": true, "repeat": true}
)

var braceRules = map[string][]declRule{
	langTS: tsRules(),
	langJS: tsRules(),
	langKotlin: {
		{re: regexp.MustCompile(`^` + ktMods + `fun\s+(?:<[^>]*>\s*)?(?:[A-Za-z_][\w.<>?, ]*\.)?(?P<name>` + ident + `)\s*\(`), kind: "function"},
		{re: regexp.MustCompile(`^` + ktMods + `companion\s+object(?:\s+(?P<name>` + ident + `))?`), kind: "object", holder: true},
		{re: regexp.MustCompile(`^` + ktMods + `enum\s+class\s+(?P<name>` + ident + `)`), kind: "enum", holder: true},
		{re: regexp.MustCompile(`^` + ktMods + `(?:fun\s+)?(?P<kind>class|interface|object)\s+(?P<name>` + ident + `)`), holder: true},
		{re: regexp.MustCompile(`^` + ktMods + `typealias\s+(?P<name>` + ident + `)`), kind: "type"},
		{re: regexp.MustCompile(`^` + ktMods + `(?:val|var)\s+(?:<[^>]*>\s*)?(?P<name>` + ident + `)`), kind: "property"},
	},
	langSwift: {
		{re: regexp.MustCompile(`^` + swiftMods + `func\s+(?P<name>` + ident + `|[^\s(<]+)\s*[(<]`), kind: "function"},
		{re: regexp.MustCompile(`^` + swiftMods + `(?P<name>init|deinit)\b`), kind: "function"},
		{re: regexp.MustCompile(`^` + swiftMods + `subscript\s*[(<]`), kind: "function"},
		{re: regexp.MustCompile(`^` + swiftMods + `(?P<kind>class|struct|enum|protocol|extension|actor)\s+(?P<name>` + ident + `(?:\.` + ident + `)*)`), holder: true},
		{re: regexp.MustCompile(`^` + swiftMods + `typealias\s+(?P<name>` + ident + `)`), kind: "type"},
		{re: regexp.MustCompile(`^` + swiftMods + `(?:let|var)\s+(?P<name>` + ident + `)`), kind: "property"},
	},
	langGo: {
		{re: regexp.MustCompile(`^func\s+\(\s*(?:` + ident + `\s+)?\*?(?P<parent>` + ident + `)[^)]*\)\s*(?P<name>` + ident + `)`), kind: "method", top: true},
		{re: regexp.MustCompile(`^func\s+(?P<name>` + ident + `)`), kind: "function", top: true},
		{re: regexp.MustCompile(`^type\s+(?P<name>` + ident + `)\s+(?P<kind>struct|interface)\b`), top: true},
		{re: regexp.MustCompile(`^type\s+(?P<name>` + ident + `)`), kind: "type", top: true},
	},
}

func tsRules() []declRule {
	return []declRule{
		{re: regexp.MustCompile(`^` + tsMods + `class\s+(?P<name>` + ident + `)`), kind: "class", holder: true},
		{re: regexp.MustCompile(`^` + tsMods + `interface\s+(?P<name>` + ident + `)`), kind: "interface", holder: true},
		{re: regexp.MustCompile(`^` + tsMods + `(?:const\s+)?enum\s+(?P<name>` + ident + `)`), kind: "enum"},
		{re: regexp.MustCompile(`^` + tsMods + `(?:namespace|module)\s+(?P<name>` + ident + `(?:\.` + ident + `)*)`), kind: "namespace", holder: true},
		{re: regexp.MustCompile(`^` + tsMods + `type\s+(?P<name>` + ident + `)\s*(?:<[^=]*>)?\s*=`), kind: "type"},
		{re: regexp.MustCompile(`^` + tsMods + `function\s*\*?\s*(?P<name>` + ident + `)`), kind: "function"},
		{re: regexp.MustCompile(`^` + tsMods + `(?:const|let|var)\s+(?P<name>` + ident + `)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*(?::[^=]+)?=>|` + ident + `\s*=>)`), kind: "function", top: true},
		{re: regexp.MustCompile(`^` + tsMods + `(?:const|let|var)\s+(?P<name>` + ident + `)`), kind: "variable", top: true},
		{re: regexp.MustCompile(`^` + tsMods + `(?:get\s+|set\s+)?\*?\s*(?P<name>#?` + ident + `)\s*(?:<[^>]*>)?\s*\(`), kind: "method", member: true},
		{re: regexp.MustCompile(`^` + tsMods + `(?P<name>#?` + ident + `)\s*[?!]?\s*[:=]\s*(?:async\s+)?(?:\([^)]*\)\s*(?::[^=]+)?=>|` + ident + `\s*=>)`), kind: "method", member: true},
	}
}

// braceScan is the brace structure of blanked source.
type braceScan struct {
	code      []byte
	lineStart []int // byte offset of each line (0-based index = line-1)
	match     map[int]int
	// open is, for each line, the innermost brace open at the line's start (-1 at the top level).
	open []int
	// paren is, for each line, how many parentheses and brackets are open at its start (a continuation when > 0).
	paren []int
}

func scanBraces(code []byte) braceScan {
	s := braceScan{code: code, match: map[int]int{}}
	s.lineStart = append(s.lineStart, 0)
	s.open = append(s.open, -1)
	s.paren = append(s.paren, 0)
	var stack []int
	paren := 0
	for i, c := range code {
		switch c {
		case '(', '[':
			paren++
		case ')', ']':
			if paren > 0 {
				paren--
			}
		case '{':
			stack = append(stack, i)
		case '}':
			if len(stack) > 0 {
				s.match[stack[len(stack)-1]] = i
				stack = stack[:len(stack)-1]
			}
		case '\n':
			s.lineStart = append(s.lineStart, i+1)
			top := -1
			if len(stack) > 0 {
				top = stack[len(stack)-1]
			}
			s.open = append(s.open, top)
			s.paren = append(s.paren, paren)
		}
	}
	return s
}

// lineOf is the 1-based line of byte offset i.
func (s braceScan) lineOf(i int) int {
	return sort.Search(len(s.lineStart), func(k int) bool { return s.lineStart[k] > i })
}

// bodyBrace finds the brace that opens the body of a declaration starting at byte from: the first { outside
// parentheses and brackets before a ; or the end of a header that does not continue on the next line (at most 20
// lines). -1 when the declaration has no body.
func (s braceScan) bodyBrace(lang string, from int) int {
	depth, lines := 0, 0
	for i := from; i < len(s.code); i++ {
		switch c := s.code[i]; c {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case '{':
			if depth == 0 {
				return i
			}
		case ';':
			if depth == 0 {
				return -1
			}
		case '=':
			// Kotlin and Swift expression bodies and property initializers: no brace body follows an = at the top.
			if depth == 0 && (lang == langKotlin || lang == langSwift || lang == langGo) && i+1 < len(s.code) && s.code[i+1] != '=' && s.code[i+1] != '>' {
				return -1
			}
		case '\n':
			lines++
			if lines > 20 {
				return -1
			}
			if depth > 0 {
				continue
			}
			prev := strings.TrimRight(string(s.code[from:i]), " \t\r")
			next := strings.TrimLeft(string(s.code[i+1:min(len(s.code), i+1+200)]), " \t\r")
			if strings.HasPrefix(next, "{") || strings.HasPrefix(next, ":") || strings.HasPrefix(next, "where") ||
				strings.HasPrefix(next, "->") || strings.HasPrefix(next, "extends") || strings.HasPrefix(next, "implements") ||
				strings.HasPrefix(next, "throws") || strings.HasPrefix(next, "async") || strings.HasPrefix(next, "|") ||
				strings.HasPrefix(next, "&") {
				continue
			}
			if strings.HasSuffix(prev, ",") || strings.HasSuffix(prev, ":") || strings.HasSuffix(prev, "=>") ||
				strings.HasSuffix(prev, "->") || strings.HasSuffix(prev, "<") || strings.HasSuffix(prev, "|") ||
				strings.HasSuffix(prev, "&") {
				continue
			}
			return -1
		}
	}
	return -1
}

func outlineBraces(lang string, src []byte, srcLines []string) []Symbol {
	rules := braceRules[lang]
	if rules == nil {
		return nil
	}
	code := blankCode(lang, src)
	sc := scanBraces(code)
	codeLines := sourceLines(code)
	type holder struct {
		name string
		kind string
	}
	holders := map[int]holder{} // body brace offset -> the container it belongs to
	var out []Symbol
	for li, line := range codeLines {
		n := li + 1
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" || sc.paren[li] > 0 {
			continue // blank, or a continuation inside a header's parentheses
		}
		open := sc.open[li]
		var parent holder
		inHolder := false
		if open >= 0 {
			parent, inHolder = holders[open]
			if !inHolder {
				continue // inside a function or a literal: not a declaration of the file's outline
			}
		}
		for _, r := range rules {
			if (r.member && !inHolder) || (r.top && open >= 0) {
				continue
			}
			m := r.re.FindStringSubmatch(trimmed)
			if m == nil {
				continue
			}
			name, kind := "", r.kind
			for i, sub := range r.re.SubexpNames() {
				switch sub {
				case "name":
					name = m[i]
				case "kind":
					kind = m[i]
				case "parent":
					parent = holder{name: m[i]}
				}
			}
			if name == "" && kind == "object" {
				name = "Companion"
			}
			if name == "" && strings.Contains(m[0], "subscript") {
				name = "subscript"
			}
			if name == "" || notKeyword[name] {
				break
			}
			if inHolder && (kind == "function") {
				kind = "method"
			}
			if inHolder && kind == "variable" {
				kind = "property"
			}
			start := sc.lineStart[li] + (len(line) - len(trimmed))
			end := n
			if b := sc.bodyBrace(lang, start); b >= 0 {
				if r.holder {
					holders[b] = holder{name: name, kind: kind}
				}
				if e, ok := sc.match[b]; ok {
					end = sc.lineOf(e)
				} else {
					end = len(codeLines)
				}
			}
			out = append(out, Symbol{Name: name, Kind: kind, Parent: parent.name, StartLine: n, EndLine: max(n, end),
				Signature: signatureAt(srcLines, n)})
			break
		}
	}
	return out
}

// --- Python ---

var (
	pyDef   = regexp.MustCompile(`^(?:async\s+)?def\s+(` + ident + `)`)
	pyClass = regexp.MustCompile(`^class\s+(` + ident + `)`)
)

func outlinePython(src []byte, srcLines []string) []Symbol {
	code := blankCode(langPython, src)
	codeLines := sourceLines(code)
	// cont[i]: line i+1 starts inside parentheses (a continuation, not a statement of its own).
	cont := make([]bool, len(codeLines))
	depth := 0
	for i, l := range codeLines {
		cont[i] = depth > 0
		for _, c := range l {
			switch c {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				if depth > 0 {
					depth--
				}
			}
		}
		if strings.HasSuffix(strings.TrimRight(l, " \t\r"), "\\") {
			depth = max(depth, 1) // an explicit continuation; the next line resets it
		} else if depth == 1 && strings.TrimSpace(l) == "" {
			depth = 0
		}
	}
	indentOf := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	type scope struct {
		name   string
		indent int
		kind   string
	}
	var stack []scope
	var out []Symbol
	for i, l := range codeLines {
		t := strings.TrimSpace(l)
		if t == "" || cont[i] {
			continue
		}
		ind := indentOf(l)
		for len(stack) > 0 && stack[len(stack)-1].indent >= ind {
			stack = stack[:len(stack)-1]
		}
		kind, name := "", ""
		if m := pyDef.FindStringSubmatch(t); m != nil {
			kind, name = "function", m[1]
		} else if m := pyClass.FindStringSubmatch(t); m != nil {
			kind, name = "class", m[1]
		}
		if kind == "" {
			continue
		}
		parent := ""
		if len(stack) > 0 {
			top := stack[len(stack)-1]
			if top.kind != "class" {
				// A function nested in a function is part of its body, not the outline.
				stack = append(stack, scope{name: name, indent: ind, kind: "nested"})
				continue
			}
			parent = top.name
			if kind == "function" {
				kind = "method"
			}
		}
		start := i + 1
		for start > 1 && strings.HasPrefix(strings.TrimSpace(codeLines[start-2]), "@") && indentOf(codeLines[start-2]) == ind {
			start-- // decorators belong to the definition
		}
		end := i + 1
		for j := i + 1; j < len(codeLines); j++ {
			if strings.TrimSpace(codeLines[j]) == "" {
				continue
			}
			if !cont[j] && indentOf(codeLines[j]) <= ind {
				break
			}
			end = j + 1
		}
		out = append(out, Symbol{Name: name, Kind: kind, Parent: parent, StartLine: start, EndLine: end,
			Signature: signatureAt(srcLines, i+1)})
		stack = append(stack, scope{name: name, indent: ind, kind: map[bool]string{true: "class", false: "function"}[kind == "class"]})
	}
	return out
}
