package mcpgw

import (
	"fmt"
	"strings"
	"testing"
)

// symKey is name/kind/parent@start-end, for compact assertions.
func symKey(s Symbol) string {
	k := s.Kind + " " + s.Name
	if s.Parent != "" {
		k = s.Kind + " " + s.Parent + "." + s.Name
	}
	return fmt.Sprintf("%s@%d-%d", k, s.StartLine, s.EndLine)
}

func wantOutline(t *testing.T, lang, src string, want ...string) []Symbol {
	t.Helper()
	syms := outline(lang, []byte(src))
	var got []string
	for _, s := range syms {
		got = append(got, symKey(s))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s outline:\n got: %q\nwant: %q", lang, got, want)
	}
	return syms
}

func TestLanguageOf(t *testing.T) {
	for p, want := range map[string]string{"a/b.go": langGo, "x.TS": langTS, "c.tsx": langTS, "d.mjs": langJS,
		"e.py": langPython, "f.kts": langKotlin, "g.swift": langSwift, "README.md": "", "Makefile": ""} {
		if got := languageOf(p); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
}

func TestOutlineGo(t *testing.T) {
	src := `package demo

// Server serves.
type Server struct {
	addr string
}

type Handler interface {
	Serve(x int) error
}

const (
	A = 1
	B = "}{"
)

var raw = ` + "`" + `{ not a brace` + "`" + `

func New(addr string) *Server {
	return &Server{addr: addr}
}

func (s *Server) Start() error {
	if s.addr == "" {
		return nil
	}
	return nil
}
`
	syms := wantOutline(t, langGo, src,
		"struct Server@4-6", "interface Handler@8-10", "method Handler.Serve@9-9", "const A@13-13", "const B@14-14",
		"var raw@17-17", "function New@19-21", "method Server.Start@23-28")
	if s := findSymbols(syms, "Server.Start"); len(s) != 1 || s[0].Signature != "func (s *Server) Start() error" {
		t.Fatalf("Server.Start: %+v", s)
	}
	// A file that does not parse still gets an outline from the scanner.
	wantOutline(t, langGo, "package x\nfunc A() {\n\tx := := 1\n}\nfunc (r *T) B() {\n}\ntype C struct {\n}\n",
		"function A@2-4", "method T.B@5-6", "struct C@7-8")
}

func TestOutlineTypeScript(t *testing.T) {
	src := `import x from "y";
/* class Fake { } */
export interface Props {
  name: string;
  run(): void;
}
export type ID = string | number;
export default class Widget extends Base {
  private count = 0;
  constructor(p: Props) {
    super();
    const s = "}";
  }
  async render(): Promise<void> {
    if (this.count) { return; }
  }
  onClick = (e: Event) => {
    console.log(e);
  };
}
export async function load(id: ID) {
  const inner = () => 1;
  return inner();
}
export const helper = (a: number): number => {
  return a * 2;
};
const LIMIT = 10;
enum Color { Red, Green }
`
	syms := wantOutline(t, langTS, src,
		"interface Props@3-6", "method Props.run@5-5", "type ID@7-7", "class Widget@8-20", "method Widget.constructor@10-13",
		"method Widget.render@14-16", "method Widget.onClick@17-19", "function load@21-24", "function helper@25-27",
		"variable LIMIT@28-28", "enum Color@29-29")
	if s := findSymbols(syms, "render"); len(s) != 1 || s[0].Signature != "async render(): Promise<void>" {
		t.Fatalf("render: %+v", s)
	}
	// JavaScript shares the rules; template literals are blanked.
	wantOutline(t, langJS, "function a() {\n  return `${x} }`;\n}\nclass B {\n  m() {}\n}\n",
		"function a@1-3", "class B@4-6", "method B.m@5-5")
}

func TestOutlinePython(t *testing.T) {
	src := `import os

DOC = """
def fake():
    pass
"""

@decorator
class Repo(Base):
    """A repo."""

    def __init__(self, path):
        self.path = path

    @property
    def name(
        self,
    ):
        def inner():
            return 1
        return inner()

async def fetch(url):
    # def commented():
    return url


def name():
    pass
`
	syms := wantOutline(t, langPython, src,
		"class Repo@8-21", "method Repo.__init__@12-13", "method Repo.name@15-21", "function fetch@23-25", "function name@28-29")
	if s := findSymbols(syms, "name"); len(s) != 2 {
		t.Fatalf("name matches: %+v", s)
	}
	if s := findSymbols(syms, "Repo.name"); len(s) != 1 || s[0].Signature != "def name(" {
		t.Fatalf("Repo.name: %+v", s)
	}
}

func TestOutlineKotlin(t *testing.T) {
	src := `package demo

/* fun hidden() { } */
data class User(val id: Int, val name: String)

sealed interface Shape {
    fun area(): Double
}

class Repo(
    private val db: Db,
) : Base() {
    companion object {
        const val MAX = 10
    }

    suspend fun load(id: Int): User {
        val s = "}"
        return db.get(id)
    }

    fun size() = db.count()
}

enum class Color { RED, GREEN }

fun String.shout(): String {
    return uppercase()
}
typealias Users = List<User>
`
	wantOutline(t, langKotlin, src,
		"class User@4-4", "interface Shape@6-8", "method Shape.area@7-7", "class Repo@10-23", "object Repo.Companion@13-15",
		"property Companion.MAX@14-14", "method Repo.load@17-20", "method Repo.size@22-22", "enum Color@25-25",
		"function shout@27-29", "type Users@30-30")
}

func TestOutlineSwift(t *testing.T) {
	src := `import Foundation

/* struct Hidden { } */
public struct Point: Equatable {
    var x: Double
    let label = "}"

    init(x: Double) {
        self.x = x
    }

    mutating func move(by d: Double) {
        x += d
    }
}

protocol Drawable {
    func draw()
}

extension Point: Drawable {
    func draw() {
        print(x)
    }
}

final class View {
    @objc private func tap(_ sender: Any) {
    }
    class func make() -> View { View() }
}

func free(_ a: Int) -> Int {
    return a
}
`
	syms := wantOutline(t, langSwift, src,
		"struct Point@4-15", "property Point.x@5-5", "property Point.label@6-6", "method Point.init@8-10",
		"method Point.move@12-14", "protocol Drawable@17-19", "method Drawable.draw@18-18", "extension Point@21-25",
		"method Point.draw@22-24", "class View@27-31", "method View.tap@28-29", "method View.make@30-30", "function free@33-35")
	if s := findSymbols(syms, "draw"); len(s) != 2 {
		t.Fatalf("draw matches: %+v", s)
	}
}

func TestOutlineUnsupportedAndBounded(t *testing.T) {
	if s := outline("", []byte("anything")); len(s) != 0 {
		t.Fatalf("unsupported: %v", s)
	}
	var b strings.Builder
	b.WriteString("package x\n")
	for i := 0; i < maxOutlineSymbols+50; i++ {
		fmt.Fprintf(&b, "func F%d() {}\n", i)
	}
	if s := outline(langGo, []byte(b.String())); len(s) != maxOutlineSymbols {
		t.Fatalf("bounded: %d", len(s))
	}
	// Garbage never panics.
	for _, lang := range []string{langGo, langTS, langJS, langPython, langKotlin, langSwift} {
		for _, src := range []string{"", "}", "{{{{", "\"unterminated", "/* open", "'''", "class", "def", "func (", "\x00\xff"} {
			_ = outline(lang, []byte(src))
		}
	}
}
