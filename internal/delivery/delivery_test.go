package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/browser/duettest"
)

func say(id, body string) provider.DeliveryText {
	return provider.DeliveryText{Source: provider.DeliveryChannel, MessageID: id, SHA256: duettest.Sum(body), Body: []byte(body)}
}

func shared(t provider.DeliveryText) provider.DeliveryText { t.Shared = true; return t }

func put(t *testing.T, items []Item, texts ...provider.DeliveryText) Found {
	t.Helper()
	items, err := CheckItems(items)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Assemble(context.Background(), items, texts)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.Files { // whatever the case: bytes only of what may be handed on, and only the right ones
		if f.Deliverable != (f.Body != nil) || f.Deliverable && (f.State != Verified || f.Withheld != "" || duettest.Sum(string(f.Body)) != f.SHA256) || f.Withheld != "" && f.State != Verified {
			t.Fatalf("%s: deliverable %v, withheld %q, %s, %d bytes", f.Name, f.Deliverable, f.Withheld, f.State, len(f.Body))
		}
	}
	return r
}

var counts = []int{5, 2, 3, 5, 16}

// five are five patches cut into 31 pieces, with the owner's list of them.
func five() (items []Item, files []string, pieces [][]string) {
	for i, n := range counts {
		f := duettest.Patch(fmt.Sprintf("p%d", i+1), n*3700)
		items = append(items, Item{Name: fmt.Sprintf("000%d-p%d.patch", i+1, i+1), SHA256: duettest.Sum(f), Segments: n})
		files = append(files, f)
		pieces = append(pieces, duettest.Split(f, n))
	}
	return items, files, pieces
}

// Five patches in 31 numbered pieces, the last first: all there is put together byte for byte, and of what is not, the
// numbers not found are told.
func TestFivePatches(t *testing.T) {
	items, files, pieces := five()
	var texts []provider.DeliveryText
	for i := range pieces {
		for j, p := range pieces[i] {
			texts = append(texts, say(fmt.Sprintf("%d-%d", i, j), duettest.Fence(fmt.Sprintf("补丁 %d · %d/%d", i+1, j+1, counts[i]), p)))
		}
	}
	slices.Reverse(texts)
	r := put(t, items, texts...)
	for i, f := range r.Files {
		if !f.Deliverable || string(f.Body) != files[i] {
			t.Errorf("%s: %+v", f.Name, f)
		}
	}
	lost := slices.DeleteFunc(slices.Clone(texts), func(x provider.DeliveryText) bool {
		return x.MessageID == "4-3" || x.MessageID == "4-15" || x.MessageID[0] == '1'
	})
	r = put(t, items, lost...)
	if f := r.Files[4]; f.State != Partial || !slices.Equal(f.SegmentsAbsent, []int{4, 16}) || len(f.SegmentsSeen) != 14 || f.SegmentsTotal != 16 {
		t.Errorf("two pieces not there: %+v", f)
	}
	if f := r.Files[1]; f.State != NotFound || !slices.Equal(f.SegmentsAbsent, []int{1, 2}) || len(f.SegmentsSeen) != 0 {
		t.Errorf("none there: %+v", f)
	}
	if !r.Files[0].Deliverable || !r.Files[2].Deliverable || !r.Files[3].Deliverable {
		t.Error("what lacks of one file holds back another")
	}
}

func TestPlace(t *testing.T) {
	items, _, _ := five()
	for h, want := range map[string]string{
		"0001-p1.patch 2/5":         "0 2/5",
		"`0005-p5.patch`（第 3/16 段）": "4 3/16",
		"补丁 5/5 · 3/16":             "4 3/16",
		"Patch 2, part 1 of 2":      "1 1/2",
		"第 3 份 第 2 段，共 3 段":         "2 2/3",
		"第 18/31 段":                 noHeading,
		"0001-p1.patch 2/7":         "0 2/7", // the sender's count over the list's
		"0001-p1.patch 1/9999":      noNumber,
		"0001-p1.patch 18/31":       wholeNumbering,
		"0001-p1.patch 6/5":         noNumber,
		"0001-p1.patch 1/5 2/5":     ambiguousNumber,
		"接下来":                       noHeading,
		"0001-p1.patch":             noNumber,
		"other.patch 1/5":           otherFile,
		"x0001-p1.patch 1/5":        otherFile,
		"补丁 9 1/5":                  otherFile,
	} {
		item, n, of, got := place(h, items)
		if n > 0 {
			got += fmt.Sprintf("%d %d/%d", item, n, of)
		}
		if got != want {
			t.Errorf("%q: %s, want %s", h, got, want)
		}
	}
	if item, n, of, _ := place("Part 2/3", []Item{{Name: "x.patch"}}); item != 0 || n != 2 || of != 3 {
		t.Errorf("the only file there is: %d %d/%d", item, n, of)
	}
}

func TestStates(t *testing.T) {
	file := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n x  \n+y\n"
	item := Item{Name: "x.patch", SHA256: duettest.Sum(file)}
	half := duettest.Split(file, 2)
	one, two := duettest.Fence("x.patch 1/2", half[0]), duettest.Fence("x.patch 2/2", half[1])
	card := func(s string) string {
		b, _ := json.Marshal(map[string]any{"card": map[string]any{"type": "note", "markdown": s, "again": []any{s}}})
		return string(b)
	}
	type texts = []provider.DeliveryText
	for _, c := range []struct {
		name  string
		texts texts
		want  string
	}{
		{"whole", texts{say("1", duettest.Fence("x.patch", file))}, Verified},
		{"whole without a name", texts{say("1", duettest.Fence("", file))}, Verified},
		{"out of order, one twice", texts{say("2", two), say("1", one), say("3", one)}, Verified},
		{"summary, digest and link only", texts{say("1", "完成 x.patch "+item.SHA256+" https://claude.ai/code/task_1")}, NotFound},
		{"one piece", texts{say("1", one)}, Partial},
		{"one piece without a number", texts{say("1", duettest.Fence("x.patch", half[0]))}, Unproven},
		{"pieces without headings", texts{say("1", duettest.Fence("", half[0])), say("2", duettest.Fence("", half[1]))}, NotFound},
		{"in a list", texts{say("1", "- x.patch\n  "+strings.ReplaceAll("```diff\n"+file+"```", "\n", "\n  "))}, Verified},
		{"quoted", texts{say("1", "> x.patch\n> "+strings.ReplaceAll("```diff\n"+file+"```", "\n", "\n> "))}, Verified},
		{"in cards", texts{say("1", card(one)), say("2", card(two))}, Verified},
		{"no fence", texts{say("1", file)}, Verified},
		{"under another name", texts{say("1", duettest.Fence("renamed.patch 1/1", file))}, Verified},
		{"half of it under another name", texts{say("1", one), say("2", duettest.Fence("renamed.patch 2/2", half[1]))}, Partial},
		{"an edited piece", texts{say("1", one), say("2", two), say("2", duettest.Fence("x.patch 2/2", "+edited\n"))}, Verified},
		{"cut off", texts{say("1", one), say("2", strings.TrimSuffix(two, "+y\n```"))}, Truncated},
		{"two wrong versions", texts{say("1", one), say("2", duettest.Fence("x.patch 2/2", "+q\n")), say("3", duettest.Fence("x.patch 2/2", "+z\n"))}, Conflict},
		{"another task's beside its own", texts{shared(say("3", duettest.Fence("x.patch 2/2", "+z\n"))), say("1", one), say("2", two)}, Verified},
		{"totals that differ", texts{say("1", one), say("2", duettest.Fence("x.patch 2/3", half[1]))}, Verified}, // the bytes decide
		{"totals that differ, and no piece that fits", texts{say("1", one), say("2", duettest.Fence("x.patch 2/3", "+q\n"))}, Conflict},
		{"trailing spaces lost", texts{say("1", strings.ReplaceAll(one, "x  \n", "x\n")), say("2", strings.ReplaceAll(two, "x  \n", "x\n"))}, DigestMismatch},
		{"a word changed", texts{say("1", one), say("2", strings.Replace(two, "+y", "+Y", 1))}, DigestMismatch},
	} {
		if r := put(t, []Item{item}, c.texts...); r.Files[0].State != c.want {
			t.Errorf("%s: %+v, want %s", c.name, r.Files[0], c.want)
		}
	}
	r := put(t, []Item{item}, say("1", one), say("2", duettest.Fence("other.patch 2/2", half[1])), say("3", duettest.Fence("", "+?\n")), say("4", duettest.Fence("x.patch", "+?\n")))
	if r.Other != 1 || len(r.Loose) != 2 || r.Loose[0].MessageID != "3" || r.Loose[0].Names != "" || r.Loose[0].Reason != noHeading || r.Loose[1].Names != "x.patch" || r.Loose[1].SHA256 != duettest.Sum("+?\n") {
		t.Errorf("what nobody owns: %+v", r)
	}
	// Where a piece came from is told when it may be another task's, and only then.
	for name, c := range map[string]struct {
		texts texts
		want  bool
	}{"its own": {texts{say("1", one), say("2", two)}, false}, "one piece of the other's": {texts{say("1", one), shared(say("2", two))}, true},
		"a whole one": {texts{shared(say("1", duettest.Fence("", file)))}, true}, "both": {texts{shared(say("1", duettest.Fence("", file))), say("2", duettest.Fence("", file))}, false}} {
		if r := put(t, []Item{item}, c.texts...); !r.Files[0].Deliverable || r.Files[0].Shared != c.want {
			t.Errorf("%s: %+v", name, r.Files[0])
		}
	}
}

// A file with its SHA-256 is not handed on for its baseline, for a credential in it, or as an archive.
func TestWithheld(t *testing.T) {
	base := strings.Repeat("ab", 20)
	plain := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n x\n+y\n"
	file := plain + "base-commit: " + base + "\n"
	token := "+token = ghp_" + strings.Repeat("A1b2", 10) + "\n"
	for name, c := range map[string]struct{ name, file, base, withheld string }{
		"the same baseline":    {"x.patch", file, base, ""},
		"another":              {"x.patch", file, strings.Repeat("cd", 20), WithheldMismatch},
		"with others first":    {"x.patch", file + "prerequisite-patch-id: " + strings.Repeat("12", 20) + "\n", base, WithheldNeeds},
		"the last one counts":  {"x.patch", file + "base-commit: " + strings.Repeat("cd", 20) + "\n", base, WithheldMismatch},
		"not declared":         {"x.patch", plain, base, WithheldUndeclared},
		"not asked":            {"x.patch", plain, "", ""},
		"a credential":         {"x.patch", plain + token, "", WithheldSecret},
		"and its own baseline": {"x.patch", plain + token + "base-commit: " + base + "\n", base, WithheldSecret},
		"an archive's name":    {"x.zip", plain, "", WithheldArchive},
		"an archive's bytes":   {"x.patch", plain + "PK\x03\x04\n", "", WithheldArchive},
	} {
		f := put(t, []Item{{Name: c.name, SHA256: duettest.Sum(c.file), BaseCommit: c.base}}, say("1", duettest.Fence(c.name, c.file))).Files[0]
		if f.State != Verified || f.Withheld != c.withheld || (len(f.SecretKinds) > 0) != (c.withheld == WithheldSecret) {
			t.Errorf("%s: %+v, want it withheld for %q", name, f, c.withheld)
		}
	}
	// A credential cut in two by the pieces is one in the file.
	whole := plain + token
	at := strings.Index(whole, "A1b2") + 9
	f := put(t, []Item{{Name: "x.patch", SHA256: duettest.Sum(whole)}}, say("1", duettest.Fence("x.patch 1/2", whole[:at])), say("2", duettest.Fence("x.patch 2/2", whole[at:]))).Files[0]
	if f.Withheld != WithheldSecret {
		t.Errorf("a credential over two pieces: %+v", f)
	}
}

func TestCheckItems(t *testing.T) {
	sum := duettest.Sum("x")
	for _, name := range []string{"", "../x", "/x", "a/b", `a\b`, "c:x", ".git", ".mcp.json", "x.quarantined", "a\nb", "a\u202eb", "a\u0085b", "a\u2028b", strings.Repeat("x", 201), ".", ".."} {
		if _, err := CheckItems([]Item{{Name: name, SHA256: sum}}); err == nil {
			t.Errorf("name %q passed", name)
		}
	}
	for _, items := range [][]Item{nil, make([]Item, MaxItems+1), {{Name: "x", SHA256: "abc"}}, {{Name: "x", SHA256: sum}, {Name: "X", SHA256: duettest.Sum("y")}},
		{{Name: "x", SHA256: sum}, {Name: "y", SHA256: sum}}, {{Name: "x", SHA256: sum, SizeBytes: maxFileBytes + 1}}, {{Name: "x", SHA256: sum, Segments: -1}}, {{Name: "x", SHA256: sum, BaseCommit: "main"}}} {
		if _, err := CheckItems(items); err == nil {
			t.Errorf("%d items passed", len(items))
		}
	}
	if got, err := CheckItems([]Item{{Name: "x", SHA256: " " + strings.ToUpper(sum), BaseCommit: strings.Repeat("AB", 20)}}); err != nil || got[0].SHA256 != sum || got[0].BaseCommit != strings.Repeat("ab", 20) {
		t.Errorf("%+v %v", got, err)
	}
}

// Breaks that the fences need and the file has not, where the next piece looks like a line of a patch: whatever the hints
// say, the bytes decide.
func TestWrongHintsDoNotHoldAFile(t *testing.T) {
	pieces := []string{"+one\n", "+two", " three\n+t", " x\n+u", " y\n", "+end\n"}
	file := strings.Join(pieces, "")
	for _, head := range []string{"x.patch %d/6", "x.patch 第 %d 段"} {
		var texts []provider.DeliveryText
		for i, p := range pieces {
			texts = append(texts, say(fmt.Sprint(i), duettest.Fence(fmt.Sprintf(head, i+1), p)))
		}
		for _, segments := range []int{0, 3, 6, 9} {
			for _, size := range []int64{0, int64(len(file)), int64(len(file)) + 1, 7} {
				if r := put(t, []Item{{Name: "x.patch", SHA256: duettest.Sum(file), Segments: segments, SizeBytes: size}}, texts...); !r.Files[0].Deliverable {
					t.Errorf("%q, %d segments, %d bytes: %+v", head, segments, size, r.Files[0])
				}
			}
		}
	}
}

// heavy are the inputs that cost the most in one way or another, all within what a read brings: 8 MiB of each source.
func heavy() map[string]func() ([]Item, []provider.DeliveryText) {
	items := func(n int) (out []Item) {
		for i := range n {
			out = append(out, Item{Name: fmt.Sprintf("f%d.patch", i), SHA256: duettest.Sum(fmt.Sprint("nothing has this", i))})
		}
		return out
	}
	return map[string]func() ([]Item, []provider.DeliveryText){
		"every way tried for 64 files": func() ([]Item, []provider.DeliveryText) {
			var texts []provider.DeliveryText
			for i := range 64 {
				for p := range 15 {
					texts = append(texts, say(fmt.Sprintf("%d-%d", i, p), duettest.Fence(fmt.Sprintf("f%d.patch %d/15", i, p+1), strings.Repeat(" context\n", 1900))))
				}
			}
			return items(64), texts
		},
		"one file of large pieces": func() ([]Item, []provider.DeliveryText) {
			var texts []provider.DeliveryText
			for p := range 32 {
				texts = append(texts, say(fmt.Sprint(p), duettest.Fence(fmt.Sprintf("f0.patch %d/32", p+1), strings.Repeat(" context\n", 58000))))
			}
			return items(1), texts
		},
		"many versions of a piece": func() ([]Item, []provider.DeliveryText) {
			var texts []provider.DeliveryText
			for p := range 2000 {
				texts = append(texts, say(fmt.Sprint(p), duettest.Fence(fmt.Sprintf("f0.patch %d/3", p%3+1), strings.Repeat("+", 8000)+fmt.Sprint(p))))
			}
			return items(1), texts
		},
		"short lines and fences that do not close": func() ([]Item, []provider.DeliveryText) {
			return items(64), []provider.DeliveryText{say("1", strings.Repeat("\n", 8<<20)), say("2", strings.Repeat(" ```x\n", 8<<20/6))}
		},
		"a card of a million strings": func() ([]Item, []provider.DeliveryText) {
			return items(64), []provider.DeliveryText{say("1", `{"a":["`+strings.Repeat("~~~a\",\"", 8<<20/7)+`"]}`), say("2", strings.Repeat("f1.patch 1/2\n```\nx\n```\n", 8<<20/24))}
		},
	}
}

// Whatever is put in, putting it together ends in time, and a file whose ways were not all tried is not said to be wrong
// or missing.
func TestAssemblingEndsInTime(t *testing.T) {
	limit := assembleTime
	if testing.Short() {
		limit = 2 * time.Second
	}
	defer func(d time.Duration) { assembleTime = d }(assembleTime)
	assembleTime = limit
	for name, input := range heavy() {
		items, texts := input()
		start := time.Now()
		r, err := Assemble(context.Background(), items, texts)
		took := time.Since(start)
		t.Logf("%s: %v", name, took.Round(time.Millisecond))
		if err != nil || took > limit+4*time.Second {
			t.Errorf("%s: %v %v", name, took, err)
		}
		for _, f := range r.Files { // of what was not looked at no number is said not to be there
			if f.TriesExhausted && len(f.SegmentsSeen) == 0 && len(f.SegmentsAbsent) > 0 {
				t.Errorf("%s: %+v", name, f)
			}
		}
		if strings.HasPrefix(name, "every way") || strings.HasPrefix(name, "one file") {
			for _, f := range r.Files {
				if f.State != Unproven || !f.TriesExhausted {
					t.Errorf("%s: %+v", name, f)
				}
			}
		}
	}
}

// A caller that goes away is answered within a second, wherever it was.
func TestAssemblingIsCancelled(t *testing.T) {
	for name, input := range heavy() {
		items, texts := input()
		for _, after := range []time.Duration{0, 30 * time.Millisecond, 300 * time.Millisecond, time.Second} {
			ctx, cancel := context.WithCancel(context.Background())
			var at time.Time
			stopped := later(func() { at = time.Now(); cancel() }, after)
			_, err := Assemble(ctx, items, texts)
			ended := time.Now()
			if early := stopped(); early {
				if err != nil {
					t.Errorf("%s: %v before it was cancelled", name, err)
				}
			} else if late := ended.Sub(at); late > time.Second || !errors.Is(err, context.Canceled) {
				t.Errorf("%s, cancelled after %v: ended %v later, %v", name, after, late, err)
			}
			cancel()
		}
	}
}

// later runs f after d; the answer stops it, says whether that came first, and waits for f otherwise.
func later(f func(), d time.Duration) func() bool {
	done := make(chan struct{})
	timer := time.AfterFunc(d, func() { f(); close(done) })
	return func() bool {
		if timer.Stop() {
			return true
		}
		<-done
		return false
	}
}

// The look for credentials cannot be stopped: when it takes too long the file is withheld, and a caller that goes away
// does not wait for it. A file that fits is handed on though the one before it took all its time.
func TestTheLookForCredentialsIsBounded(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	old := findSecrets
	defer func() { findSecrets = old }()
	findSecrets = func([]byte) []string { <-release; return nil }
	defer func(d time.Duration) { assembleTime = d }(assembleTime)
	assembleTime = 200 * time.Millisecond
	item := []Item{{Name: "x.patch", SHA256: duettest.Sum("+x\n")}}
	start := time.Now()
	r, err := Assemble(context.Background(), item, []provider.DeliveryText{say("1", duettest.Fence("", "+x\n"))})
	if f := r.Files[0]; err != nil || f.Deliverable || f.Withheld != WithheldUnchecked || f.Body != nil || time.Since(start) > 2*time.Second {
		t.Errorf("%+v %v after %v", f, err, time.Since(start))
	}
	assembleTime = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := Assemble(ctx, item, []provider.DeliveryText{say("1", duettest.Fence("", "+x\n"))}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

// One file that never fits leaves the next one its time.
func TestEachFileHasItsTime(t *testing.T) {
	defer func(d time.Duration) { assembleTime = d }(assembleTime)
	assembleTime = 20 * time.Second // reading it all takes some of them with -race
	items, texts := heavy()["one file of large pieces"]()
	file := duettest.Patch("good", 9000)
	items = append(items, Item{Name: "good.patch", SHA256: duettest.Sum(file)})
	for i, p := range duettest.Split(file, 3) {
		texts = append(texts, say(fmt.Sprint("g", i), duettest.Fence(fmt.Sprintf("good.patch %d/3", i+1), p)))
	}
	if r := put(t, items, texts...); !r.Files[1].Deliverable || r.Files[0].State != Unproven {
		t.Errorf("%+v", r.Files)
	}
}

// A step that cannot be stopped and does not end: the answer comes all the same, and says that nothing is known.
func TestAStepThatHangsIsLeftBehind(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	old := readBlocks
	readBlocks = func([]byte, *limit) []block { close(started); <-release; return nil }
	defer func(d time.Duration) { readBlocks, assembleTime = old, d }(assembleTime)
	assembleTime = 100*time.Millisecond - assembleGrace
	got := make(chan Found, 1)
	go func() {
		r, _ := Assemble(context.Background(), []Item{{Name: "x.patch", SHA256: duettest.Sum("x")}}, []provider.DeliveryText{say("1", "x")})
		got <- r
	}()
	<-started
	select {
	case r := <-got:
		if f := r.Files[0]; f.Name != "x.patch" || f.State != Unproven || !f.TriesExhausted || f.Deliverable || len(f.SegmentsAbsent) != 0 {
			t.Errorf("%+v", f)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
}

// The time is up before every message was looked at: no number is said not to be there.
func TestWhatWasNotLookedAtIsNotSaidToBeAbsent(t *testing.T) {
	defer func(d time.Duration) { assembleTime = d }(assembleTime)
	assembleTime = 0
	f := put(t, []Item{{Name: "x.patch", SHA256: duettest.Sum("x"), Segments: 3}}, say("1", strings.Repeat("words\n", 1<<19))).Files[0]
	if f.State != Unproven || !f.TriesExhausted || len(f.SegmentsAbsent) != 0 {
		t.Errorf("%+v", f)
	}
}

// A file that would go on for ever has its share of the time and no more: the one after it is put together all the same.
func TestAFileThatNeverFitsEndsWithItsShare(t *testing.T) {
	defer func(d time.Duration, n int64) { assembleTime, fileBytes = d, n }(assembleTime, fileBytes)
	assembleTime, fileBytes = 4*time.Second, 1<<60
	var texts []provider.DeliveryText
	for p := range 32 {
		texts = append(texts, say(fmt.Sprint(p), duettest.Fence(fmt.Sprintf("bad.patch %d/32", p+1), strings.Repeat(" context\n", 1000)+fmt.Sprintf("+%d\n", p))))
	}
	good := duettest.Patch("good", 9000)
	for i, p := range duettest.Split(good, 3) {
		texts = append(texts, say(fmt.Sprint("g", i), duettest.Fence(fmt.Sprintf("good.patch %d/3", i+1), p)))
	}
	r := put(t, []Item{{Name: "bad.patch", SHA256: duettest.Sum("nothing has this")}, {Name: "good.patch", SHA256: duettest.Sum(good)}}, texts...)
	if r.Files[0].State != Unproven || !r.Files[0].TriesExhausted || !r.Files[1].Deliverable {
		t.Errorf("%+v", r.Files)
	}
}

// Hashing is counted by the mebibyte, so that a long piece ends at the bound and not after it.
func TestHashingStopsInTheMiddle(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	far := time.Now().Add(time.Hour)
	for name, l := range map[string]*limit{"bytes": {ctx: context.Background(), until: far, bytes: 1 << 20}, "time": {ctx: context.Background(), until: time.Now(), bytes: 1 << 60}, "cancelled": {ctx: gone, until: far, bytes: 1 << 60}} {
		if l.write(sha256.New(), make([]byte, 4<<20)) || !l.out {
			t.Errorf("%s: hashed to the end", name)
		}
	}
}

// What a git patch has of a binary file is compressed: it is not looked into, and so not handed on. The words in a line
// of a text file are no such thing.
func TestBinaryPatchIsNotHandedOver(t *testing.T) {
	const head = "diff --git a/x.bin b/x.bin\nnew file mode 100644\nindex 0000000..1111111\n"
	for name, c := range map[string]struct{ file, withheld string }{
		"a binary file":             {head + "GIT binary patch\nliteral 4\nLcmZQzU|?V{0RjL3\n\nliteral 0\nHcmV?d00001\n\n", "binary_patch"},
		"with line ends of Windows": {head + "GIT binary patch\r\nliteral 4\r\nLcmZQzU|?V{0RjL3\r\n", "binary_patch"},
		"after a text file":         {"diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n x\n+y\n" + head + "GIT binary patch\ndelta 4\nLcmZQzU|?V{0RjL3\n", "binary_patch"},
		"the words in a text file":  {"diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n GIT binary patch\n-y\n+GIT binary patch\n", ""},
		"a file git says differs":   {head + "Binary files /dev/null and b/x.bin differ\n", ""},
	} {
		f := put(t, []Item{{Name: "x.patch", SHA256: duettest.Sum(c.file)}}, say("1", duettest.Fence("x.patch", c.file))).Files[0]
		if f.State != Verified || f.Withheld != c.withheld || f.Deliverable != (c.withheld == "") || (f.Body != nil) != f.Deliverable {
			t.Errorf("%s: %+v, want it withheld for %q", name, f, c.withheld)
		}
	}
}

// When every message may be another task's, all the totals they state are tried, as they are of messages that may not.
func TestTotalsOfMessagesThatMayBeAnothers(t *testing.T) {
	file := duettest.Patch("x", 3000)
	var texts []provider.DeliveryText
	for i := range 5 {
		texts = append(texts, shared(say(fmt.Sprint("old", i), duettest.Fence(fmt.Sprintf("x.patch %d/5", i+1), fmt.Sprintf("+an earlier version %d\n", i)))))
	}
	for i, p := range duettest.Split(file, 3) {
		texts = append(texts, shared(say(fmt.Sprint("new", i), duettest.Fence(fmt.Sprintf("x.patch %d/3", i+1), p))))
	}
	if f := put(t, []Item{{Name: "x.patch", SHA256: duettest.Sum(file)}}, texts...).Files[0]; !f.Deliverable || !f.Shared {
		t.Errorf("%+v", f)
	}
}
