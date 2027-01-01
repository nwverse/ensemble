// Package delivery turns the messages a background task left behind into the exact files the owner's list names
// (docs/duet-delivery.md). Nothing counts as a file until its bytes have the SHA-256 the list gives: headings only
// say where to try a piece, and a task that says it is done proves nothing. It keeps nothing.
package delivery

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/ensemble/internal/safearchive"
)

// Item is one file expected.
type Item struct {
	Name       string `json:"name"`
	SHA256     string `json:"sha256"`
	Segments   int    `json:"segments,omitempty"`    // how many pieces it was sent in, when known: a hint
	SizeBytes  int64  `json:"size_bytes,omitempty"`  // when known: a hint, the SHA-256 decides
	BaseCommit string `json:"base_commit,omitempty"` // the commit it must be made on, when asked for
}

// Limits.
const (
	MaxItems     = 64
	maxSegments  = 500
	maxNameBytes = 200
	maxFileBytes = 32 << 20
)

// States of a file.
const (
	Verified       = "verified"
	Partial        = "partial"   // some of its numbered pieces were found
	NotFound       = "not_found" // none was
	Truncated      = "truncated" // a piece's fence is not closed: the message may be cut off
	Conflict       = "conflict"  // a piece was posted more than once, and differs
	DigestMismatch = "digest_mismatch"
	// Unproven: not every way the pieces could fit was tried, or some say they are the file's and not which. It says
	// neither wrong nor missing.
	Unproven = "unproven"
)

// Why a verified file is not handed on (File.Withheld).
const (
	WithheldUndeclared = "baseline_not_declared"
	WithheldMismatch   = "baseline_mismatch"
	WithheldNeeds      = "baseline_needs_patches" // the asked commit, but with other patches applied first
	WithheldSecret     = "credential"
	WithheldArchive    = "archive"      // what is in it is not looked into
	WithheldBinary     = "binary_patch" // a git patch with binary content: it is compressed, and not looked into
	WithheldUnchecked  = "not_checked"  // the time was up before it was looked through for credentials
)

// File is what is known of one file.
type File struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"` // as the list gives it
	State  string `json:"state"`
	// Deliverable says the file has its SHA-256 and may be handed on; Withheld says why one that has it may not.
	Deliverable bool     `json:"deliverable"`
	Withheld    string   `json:"withheld,omitempty"`
	SecretKinds []string `json:"secret_kinds,omitempty"`
	SizeBytes   int      `json:"size_bytes,omitempty"`
	Baseline    string   `json:"baseline,omitempty"` // matched or not_requested, of a deliverable one
	// Shared says a piece of it is from a message that may be another task's, one that may have been at work then too: the
	// SHA-256 shows what it is, not whose.
	Shared bool `json:"may_be_another_tasks,omitempty"`

	// Of one that is not verified: the numbers found and not found. That says nothing about what was sent.
	SegmentsTotal  int   `json:"segments_total,omitempty"`
	SegmentsSeen   []int `json:"segments_seen,omitempty"`
	SegmentsAbsent []int `json:"segments_not_found,omitempty"`
	Unclosed       []int `json:"unclosed_segments,omitempty"`
	Conflicting    []int `json:"conflicting_segments,omitempty"`
	// TriesExhausted says the time or the tries ran out before every way the pieces could fit was tried.
	TriesExhausted bool `json:"tries_exhausted,omitempty"`

	Body []byte `json:"-"` // of a deliverable one only
}

// Loose is a block no file could be proven to own. It is shown, never guessed at.
type Loose struct {
	Source    string `json:"source"`
	MessageID string `json:"message_id"`
	Block     int    `json:"block"`
	Bytes     int    `json:"bytes"`
	SHA256    string `json:"sha256"`
	Reason    string `json:"reason"`
	Names     string `json:"heading_names,omitempty"` // the listed file its heading names, when it does
}

var (
	sumRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// CheckItems normalises the owner's list, or says what is wrong with it.
func CheckItems(items []Item) ([]Item, error) {
	if len(items) == 0 || len(items) > MaxItems {
		return nil, fmt.Errorf("files 要有 1 到 %d 份", MaxItems)
	}
	out := slices.Clone(items)
	seen := map[string]bool{}
	for i := range out {
		it := &out[i]
		it.SHA256, it.BaseCommit = strings.ToLower(strings.TrimSpace(it.SHA256)), strings.ToLower(strings.TrimSpace(it.BaseCommit))
		rel, err := safearchive.SafeRel(it.Name)
		name := strings.ToLower(it.Name)
		switch {
		case err != nil, rel != it.Name, strings.Contains(it.Name, "/"), len(it.Name) > maxNameBytes, !utf8.ValidString(it.Name),
			strings.ContainsFunc(it.Name, func(r rune) bool { return unicode.In(r, unicode.C, unicode.Zl, unicode.Zp) }),
			safearchive.IsToolchainConfig(it.Name), safearchive.HasQuarantineName(it.Name):
			return nil, fmt.Errorf("第 %d 份的 name 不能用：只能是单个文件名，不能带目录，也不能是编辑器、Agent 或 git 的配置名", i+1)
		case seen[name]:
			return nil, fmt.Errorf("第 %d 份的 name 重复（不区分大小写）", i+1)
		case !sumRe.MatchString(it.SHA256):
			return nil, fmt.Errorf("第 %d 份的 sha256 要是 64 位十六进制", i+1)
		case seen[it.SHA256+"/"]:
			return nil, fmt.Errorf("第 %d 份的 sha256 和前面的重复", i+1)
		case it.BaseCommit != "" && !commitRe.MatchString(it.BaseCommit):
			return nil, fmt.Errorf("第 %d 份的 base_commit 要是 40 位提交号", i+1)
		case it.Segments < 0, it.Segments > maxSegments, it.SizeBytes < 0, it.SizeBytes > maxFileBytes:
			return nil, fmt.Errorf("第 %d 份的 segments（最多 %d）或 size_bytes（最多 %d）超出范围", i+1, maxSegments, maxFileBytes)
		}
		seen[name], seen[it.SHA256+"/"] = true, true
	}
	return out, nil
}

// findSecrets is safearchive.FindSecrets; a test makes it slow.
var findSecrets = safearchive.FindSecrets

// check decides whether a file with these bytes, which have its SHA-256, may be handed on. Looking for credentials cannot
// be stopped on the way: it is left behind when it takes longer than until, and the file is withheld then.
func (f *File) check(ctx context.Context, until time.Time, it Item, b []byte) {
	f.State, f.SizeBytes = Verified, len(b)
	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	found := make(chan []string, 1)
	find := findSecrets
	go func() { found <- find(b) }()
	select {
	case f.SecretKinds = <-found:
	case <-ctx.Done():
		f.Withheld = WithheldUnchecked
		return
	}
	switch base := baseline(it.BaseCommit, b); {
	case len(f.SecretKinds) > 0:
		f.Withheld = WithheldSecret
	case safearchive.IsArchive(it.Name) || holdsArchive(b):
		f.Withheld = WithheldArchive
	case binaryPatchRe.Match(b):
		f.Withheld = WithheldBinary
	case base != "matched" && base != "not_requested":
		f.Withheld = base
	default:
		f.Deliverable, f.Baseline, f.Body = true, base, b
	}
}

// archiveMarks are the marks of an archive or a compressed file anywhere in a file, as programs open one with something
// put before it too; archiveStarts are too short to look for anywhere but at the start.
var (
	archiveMarks  = []string{"PK\x03\x04", "PK\x05\x06", "PK\x07\x08", "\x1f\x8b\x08", "\xfd7zXZ\x00", "7z\xbc\xaf\x27\x1c", "Rar!\x1a\x07", "\x28\xb5\x2f\xfd", "\x04\x22\x4d\x18", "ustar\x00", "ustar  \x00"}
	archiveStarts = []string{"\x1f\x8b", "BZh"}
)

// binaryPatchRe is the line git begins a file's binary content with (git diff --binary, format-patch). What follows is
// compressed and written in letters, so neither a credential nor an archive in it is seen. In a line of a text file's
// patch a mark comes before it.
var binaryPatchRe = regexp.MustCompile(`(?m)^GIT binary patch\r?$`)

func holdsArchive(b []byte) bool {
	return slices.ContainsFunc(archiveMarks, func(m string) bool { return bytes.Contains(b, []byte(m)) }) ||
		slices.ContainsFunc(archiveStarts, func(m string) bool { return bytes.HasPrefix(b, []byte(m)) })
}

var (
	baseCommitRe   = regexp.MustCompile(`(?m)^base-commit: ([0-9a-f]{40})\r?$`)
	prerequisiteRe = regexp.MustCompile(`(?m)^prerequisite-patch-id: [0-9a-f]{40}`)
)

// baseline compares the commit a git format-patch file says it was made on (--base) with the one asked for. One that
// names prerequisite patches as well was made on that commit with those applied: not on the commit itself.
func baseline(want string, body []byte) string {
	if want == "" {
		return "not_requested"
	}
	ms := baseCommitRe.FindAllSubmatch(body, -1)
	switch {
	case len(ms) == 0:
		return WithheldUndeclared
	case string(ms[len(ms)-1][1]) != want:
		return WithheldMismatch
	case prerequisiteRe.Match(body):
		return WithheldNeeds
	}
	return "matched"
}
