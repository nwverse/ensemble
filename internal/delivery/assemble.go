package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"hash"
	"math"
	"regexp"
	"slices"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
)

// Bounds of putting the pieces together. All of it ends at assembleTime, of which each file has an equal part of what
// is left, and a file that never fits ends at fileBytes hashed. A caller that goes away ends it at once. Tests change both.
var (
	assembleTime       = Longest - assembleGrace
	fileBytes    int64 = 256 << 20
)

// Longest is how long Assemble takes at the longest.
const Longest = 17 * time.Second

const (
	// assembleGrace is how much later an answer comes at the latest, when one step that cannot be stopped takes that long.
	assembleGrace = 2 * time.Second

	maxBlocks = 5000
)

// readBlocks is textBlocks; a test has it hang.
var readBlocks = textBlocks

// limit is what is left of a bound, and whether it was run into.
type limit struct {
	ctx   context.Context
	until time.Time
	bytes int64
	since int // bytes since the time was looked at
	out   bool
}

// spend takes n bytes' work, and says whether it may be done. The time is looked at about every mebibyte.
func (l *limit) spend(n int) bool {
	n += 64 // a step costs something by itself
	l.bytes -= int64(n)
	if l.since += n; l.since >= 1<<20 {
		l.since = 0
		l.out = l.out || l.ctx.Err() != nil || !time.Now().Before(l.until)
	}
	l.out = l.out || l.bytes < 0
	return !l.out
}

// write hashes b.
func (l *limit) write(h hash.Hash, b []byte) bool {
	for part := range slices.Chunk(b, 1<<20) {
		if !l.spend(len(part)) {
			return false
		}
		h.Write(part)
	}
	return true
}

// Found is what the messages make of a list.
type Found struct {
	Files []File
	Loose []Loose
	Other int // blocks whose headings name a file that is not on the list
}

// numbered is what was found of one file by its numbers.
type numbered struct {
	pieces map[int][]*block
	totals map[int]bool // the totals stated; those of messages that may be another task's only when there is no other
	others map[int]bool // those, until all is read
	named  bool         // a block names the file, and not which piece it is
}

// Assemble puts the texts' blocks together into items: a block that is a whole file, whatever its heading says, and the
// pieces whose headings name a file and number them. Its only error is ctx's, and comes at once: what cannot be stopped
// in the middle, reading a large card or looking for credentials, is left behind to end by itself.
func Assemble(ctx context.Context, items []Item, texts []provider.DeliveryText) (Found, error) {
	done := make(chan Found, 1)
	end := time.Now().Add(assembleTime)
	go func() { done <- assemble(ctx, end, items, texts) }()
	late := time.NewTimer(assembleTime + assembleGrace)
	defer late.Stop()
	select {
	case out := <-done:
		return out, ctx.Err()
	case <-ctx.Done():
		return Found{}, ctx.Err()
	case <-late.C:
	}
	out := Found{Files: make([]File, len(items))} // nothing is known of any
	for i, it := range items {
		out.Files[i] = File{Name: it.Name, SHA256: it.SHA256, State: Unproven, TriesExhausted: true}
	}
	return out, nil
}

func assemble(ctx context.Context, end time.Time, items []Item, texts []provider.DeliveryText) Found {
	all := &limit{ctx: ctx, until: end, bytes: math.MaxInt64}
	wanted := map[string]int{}
	for i, it := range items {
		wanted[it.SHA256] = i
	}
	files := make([]numbered, len(items))
	whole := make([]*block, len(items))
	wholeBody := make([][]byte, len(items))
	type spot struct {
		item, n int
		sum     string
		closed  bool
	}
	type stray struct {
		b      *block
		item   int
		reason string
	}
	seen := map[spot]bool{}
	var loose []stray
	// The messages known to be the task's come first: another's piece only stands beside theirs.
	texts = slices.Clone(texts)
	slices.SortStableFunc(texts, func(a, b provider.DeliveryText) int { return btoi(a.Shared) - btoi(b.Shared) })
	count := 0
	for _, t := range texts {
		for _, b := range readBlocks(t.Body, all) {
			if count++; count > maxBlocks {
				all.out = true
			}
			cut, had := bytes.CutSuffix(b.body, []byte("\n"))
			h := sha256.New()
			if !all.write(h, cut) {
				break
			}
			without := hex.EncodeToString(h.Sum(nil))
			if b.sum = without; had {
				h.Write([]byte("\n"))
				b.sum = hex.EncodeToString(h.Sum(nil))
			}
			b.source, b.message, b.shared = t.Source, t.MessageID, t.Shared
			is := false
			if i, ok := wanted[b.sum]; ok {
				is = true
				if whole[i] == nil {
					whole[i], wholeBody[i] = &b, b.body
				}
			}
			// The line break before a closing fence may be the fence's alone.
			if i, ok := wanted[without]; ok && had && b.closed {
				is = true
				if whole[i] == nil {
					whole[i], wholeBody[i] = &b, cut
				}
			}
			if is {
				continue
			}
			item, n, of, reason := place(b.heading, items)
			if n == 0 {
				if item >= 0 {
					files[item].named = true
				}
				loose = append(loose, stray{&b, item, reason})
				continue
			}
			f := &files[item]
			if f.pieces == nil {
				f.pieces, f.totals, f.others = map[int][]*block{}, map[int]bool{}, map[int]bool{}
			}
			if of > 0 && b.shared {
				f.others[of] = true
			} else if of > 0 {
				f.totals[of] = true
			}
			if s := (spot{item, n, b.sum, b.closed}); !seen[s] {
				seen[s] = true
				f.pieces[n] = append(f.pieces[n], &b)
			}
		}
		if all.out {
			break
		}
	}
	for i := range files {
		if len(files[i].totals) == 0 {
			files[i].totals = files[i].others
		}
	}
	out := Found{Files: make([]File, len(items))}
	for i, it := range items {
		if ctx.Err() != nil {
			return Found{}
		}
		f := &out.Files[i]
		f.Name, f.SHA256 = it.Name, it.SHA256
		if whole[i] != nil {
			f.Shared = whole[i].shared
			f.check(ctx, end, it, wholeBody[i])
			continue
		}
		left := time.Until(end)
		l := &limit{ctx: ctx, until: time.Now().Add(left / time.Duration(len(items)-i)), bytes: fileBytes, out: left <= 0}
		body, picked := files[i].fit(it, l)
		if body != nil {
			f.Shared = slices.ContainsFunc(picked, func(b *block) bool { return b.shared })
			f.check(ctx, end, it, body)
			continue
		}
		f.TriesExhausted = l.out || all.out
		if all.out { // some messages were not looked at: which numbers are not there is not known
			f.State = Unproven
			continue
		}
		files[i].tell(f, it)
	}
	for _, s := range loose {
		if s.reason == otherFile { // counted, and nothing of it told: it is not what was asked for
			out.Other++
			continue
		}
		l := Loose{Source: s.b.source, MessageID: s.b.message, Block: s.b.ordinal, Bytes: len(s.b.body), SHA256: s.b.sum, Reason: s.reason}
		if s.item >= 0 {
			l.Names = items[s.item].Name
		}
		out.Loose = append(out.Loose, l)
	}
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// last is the highest number found.
func (f numbered) last() (n int) {
	for k := range f.pieces {
		n = max(n, k)
	}
	return n
}

// tell says what was found of a file that is not there whole.
func (f numbered) tell(r *File, it Item) {
	total, last := it.Segments, f.last()
	if len(f.totals) > 0 { // the sender's count over the list's hint
		total = 0
		for of := range f.totals {
			total = max(total, of)
		}
	}
	for n := 1; n <= max(total, last); n++ {
		bs := f.pieces[n]
		if len(bs) == 0 {
			r.SegmentsAbsent = append(r.SegmentsAbsent, n)
			continue
		}
		r.SegmentsSeen = append(r.SegmentsSeen, n)
		own := 0
		for _, b := range bs {
			own += btoi(!b.shared)
		}
		if own > 1 || (own == 0 && len(bs) > 1) {
			r.Conflicting = append(r.Conflicting, n)
		}
		if !bs[0].closed {
			r.Unclosed = append(r.Unclosed, n)
		}
	}
	if total >= last {
		r.SegmentsTotal = total
	}
	switch {
	case r.TriesExhausted:
		r.State = Unproven
	case len(r.Conflicting) > 0 || len(f.totals) > 1:
		r.State = Conflict
	case len(r.Unclosed) > 0:
		r.State = Truncated
	case len(r.SegmentsAbsent) == 0 && r.SegmentsTotal > 0:
		r.State = DigestMismatch
	case f.named:
		r.State = Unproven
	case len(r.SegmentsSeen) > 0:
		r.State = Partial
	default:
		r.State = NotFound
	}
}

// fit finds the pieces whose bytes, put together in order, have the file's SHA-256. How many there are is as the sender,
// the list or the last number says: the bytes decide.
func (f numbered) fit(it Item, l *limit) ([]byte, []*block) {
	want, err := hex.DecodeString(it.SHA256)
	if err != nil {
		return nil, nil
	}
	counts := []int{it.Segments, f.last()}
	for of := range f.totals {
		counts = append(counts, of)
	}
	slices.Sort(counts)
	counts = slices.Compact(counts)
	slices.Reverse(counts)
	for _, n := range counts {
		choices := make([][]*block, n)
		for i := range choices {
			choices[i] = f.pieces[i+1]
		}
		if n == 0 || slices.ContainsFunc(choices, func(bs []*block) bool { return len(bs) == 0 }) {
			continue
		}
		if it.SizeBytes > 0 { // a hint: half of what is left is kept for its being wrong
			part := *l
			part.bytes, part.until = l.bytes/2, time.Now().Add(time.Until(l.until)/2)
			body, picked := search(want, it.SizeBytes, choices, &part)
			if body != nil {
				return body, picked
			}
			l.bytes -= l.bytes/2 - max(part.bytes, 0)
		}
		if body, picked := search(want, 0, choices, l); body != nil {
			return body, picked
		}
	}
	return nil, nil
}

// ways of a search: every line break kept, every one but the last dropped, or each as the next piece suggests but for
// at most so many.
const (
	keepAll = -1
	dropAll = -2
)

// search tries the ways in which one block for each number can make the file. The line break before a closing fence
// belongs to the file or only to the fence (a piece cut inside a line), which the text cannot say for sure. The likely
// ways come first; then more and more breaks are taken against the likelihood. size, when not 0, rules ways out before
// they are hashed.
func search(want []byte, size int64, choices [][]*block, l *limit) ([]byte, []*block) {
	// What the pieces from n on can come to, for the size.
	least, most := make([]int64, len(choices)+1), make([]int64, len(choices)+1)
	for n := len(choices) - 1; n >= 0; n-- {
		lo, hi := int64(math.MaxInt64), int64(0)
		for _, b := range choices[n] {
			hi = max(hi, int64(len(b.body)))
			lo = min(lo, int64(len(bytes.TrimSuffix(b.body, []byte("\n")))))
		}
		least[n], most[n] = least[n+1]+lo, most[n+1]+hi
	}
	bodies, picked := make([][]byte, len(choices)), make([]*block, len(choices))
	h := sha256.New()
	var walk func(n int, sum int64, against, way int) bool
	walk = func(n int, sum int64, against, way int) bool {
		if !l.spend(0) || (size > 0 && (sum+least[n] > size || sum+most[n] < size)) {
			return false
		}
		if n == len(choices) {
			return bytes.Equal(h.Sum(nil), want)
		}
		state, _ := h.(encoding.BinaryMarshaler).MarshalBinary()
		for _, b := range choices[n] {
			cut, had := bytes.CutSuffix(b.body, []byte("\n"))
			had = had && b.closed
			likely := n+1 == len(choices) || lineRe.Match(choices[n+1][0].body)
			for _, keep := range []bool{likely, !likely} {
				cost := 0
				switch {
				case !keep && !had: // there is no break to drop
					continue
				case n == len(choices)-1: // a file's own last break is usually written once, as the fence's: either is likely
				case way == keepAll && !keep, way == dropAll && keep && had:
					continue
				case way >= 0 && had && keep != likely:
					cost = 1
				}
				if way >= 0 && against+cost > way {
					continue
				}
				bodies[n], picked[n] = b.body, b
				if !keep {
					bodies[n] = cut
				}
				_ = h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state)
				if !l.write(h, bodies[n]) {
					return false
				}
				if walk(n+1, sum+int64(len(bodies[n])), against+cost, way) {
					return true
				}
				if l.out {
					return false
				}
			}
		}
		return false
	}
	ways := []int{0, keepAll, dropAll}
	for way := 1; way < len(choices); way++ {
		ways = append(ways, way)
	}
	for _, way := range ways {
		h.Reset()
		if walk(0, 0, 0, way) {
			return bytes.Join(bodies, nil), picked
		}
		if l.out {
			break
		}
	}
	return nil, nil
}

// lineRe is how a line of a git patch or a mail around one begins: the break before it is likely the file's.
var lineRe = regexp.MustCompile(`^(?:[ +\-@\\]|\r?\n|diff |index |new |old |deleted |similarity |rename |copy |From |Subject:|Date:|base-commit:)`)
