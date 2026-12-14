package gemininative

import (
	"encoding/binary"
	"errors"
	"io"
)

// The protobuf wire format, as much of it as ProcessQuery needs: no generated schema, no reflection. Ported from
// gemini-app2api's native-wire/protobuf.mjs (MIT, ShawTim) with the same bounds.

const (
	maxMessageBytes = 16 << 20 // one protobuf message, request or response
	maxFields       = 100_000  // fields in one parsed message
	maxGroupDepth   = 32
	maxFieldNumber  = 1<<29 - 1
)

const (
	wireVarint = iota
	wireFixed64
	wireBytes
	wireStartGroup
	wireEndGroup
	wireFixed32
)

var errMalformed = errors.New("gemininative: malformed protobuf")

// pbField is one parsed field. Varint fields carry their value in Uint; length-delimited ones their bytes in Bytes
// (a slice of the parsed input, never copied).
type pbField struct {
	Num   int
	Wire  int
	Uint  uint64
	Bytes []byte
}

func appendVarint(b []byte, v uint64) []byte { return binary.AppendUvarint(b, v) }

func appendTag(b []byte, num, wire int) []byte { return appendVarint(b, uint64(num)<<3|uint64(wire)) }

// appendMsg appends a length-delimited field (a nested message, bytes or a string).
func appendMsg(b []byte, num int, payload []byte) []byte {
	b = appendTag(b, num, wireBytes)
	b = appendVarint(b, uint64(len(payload)))
	return append(b, payload...)
}

func appendStr(b []byte, num int, s string) []byte { return appendMsg(b, num, []byte(s)) }

func appendUint(b []byte, num int, v uint64) []byte {
	b = appendTag(b, num, wireVarint)
	return appendVarint(b, v)
}

// readVarint reads a uint64 varint at b[i:], refusing one longer than ten bytes or overflowing 64 bits.
func readVarint(b []byte, i int) (uint64, int, error) {
	var v uint64
	for n := 0; n < 10; n++ {
		if i+n >= len(b) {
			return 0, 0, errMalformed
		}
		c := b[i+n]
		if n == 9 && c > 1 {
			return 0, 0, errMalformed
		}
		v |= uint64(c&0x7f) << (7 * n)
		if c&0x80 == 0 {
			return v, i + n + 1, nil
		}
	}
	return 0, 0, errMalformed
}

// parsePB parses one message's top-level fields. Unknown groups are skipped (bounded), never misread.
func parsePB(b []byte) ([]pbField, error) {
	if len(b) > maxMessageBytes {
		return nil, errMalformed
	}
	var out []pbField
	i := 0
	for i < len(b) {
		f, next, err := readField(b, i, 0)
		if err != nil {
			return nil, err
		}
		i = next
		if f.Wire == wireEndGroup {
			return nil, errMalformed
		}
		if f.Wire == wireStartGroup {
			continue
		}
		if len(out) >= maxFields {
			return nil, errMalformed
		}
		out = append(out, f)
	}
	return out, nil
}

func readField(b []byte, i, depth int) (pbField, int, error) {
	key, i, err := readVarint(b, i)
	if err != nil {
		return pbField{}, 0, err
	}
	num, wire := key>>3, int(key&7)
	if num < 1 || num > maxFieldNumber {
		return pbField{}, 0, errMalformed
	}
	f := pbField{Num: int(num), Wire: wire}
	switch wire {
	case wireVarint:
		f.Uint, i, err = readVarint(b, i)
		if err != nil {
			return pbField{}, 0, err
		}
	case wireFixed64:
		if i+8 > len(b) {
			return pbField{}, 0, errMalformed
		}
		f.Uint, i = binary.LittleEndian.Uint64(b[i:]), i+8
	case wireFixed32:
		if i+4 > len(b) {
			return pbField{}, 0, errMalformed
		}
		f.Uint, i = uint64(binary.LittleEndian.Uint32(b[i:])), i+4
	case wireBytes:
		n, j, err := readVarint(b, i)
		if err != nil || n > uint64(len(b)-j) {
			return pbField{}, 0, errMalformed
		}
		f.Bytes, i = b[j:j+int(n)], j+int(n)
	case wireStartGroup:
		if depth >= maxGroupDepth {
			return pbField{}, 0, errMalformed
		}
		for {
			if i >= len(b) {
				return pbField{}, 0, errMalformed
			}
			g, next, err := readField(b, i, depth+1)
			if err != nil {
				return pbField{}, 0, err
			}
			i = next
			if g.Wire == wireEndGroup {
				if g.Num != f.Num {
					return pbField{}, 0, errMalformed
				}
				break
			}
		}
	case wireEndGroup:
	default:
		return pbField{}, 0, errMalformed
	}
	return f, i, nil
}

// one is the only field num of the wire wanted; ok false when there is none. Two copies, or the wrong wire type, are
// malformed: ambiguous evidence is never resolved by a first-or-last rule.
func one(fields []pbField, num, wire int) (pbField, bool, error) {
	var found pbField
	n := 0
	for _, f := range fields {
		if f.Num == num {
			found = f
			n++
		}
	}
	switch {
	case n == 0:
		return pbField{}, false, nil
	case n > 1 || found.Wire != wire:
		return pbField{}, false, errMalformed
	}
	return found, true, nil
}

// gRPC message framing: a 5-byte header (compressed flag, big-endian length) before each message.

func frameGRPC(msg []byte) []byte {
	out := make([]byte, 5, 5+len(msg))
	binary.BigEndian.PutUint32(out[1:], uint32(len(msg)))
	return append(out, msg...)
}

var (
	errCompressedFrame = errors.New("gemininative: compressed gRPC frame")
	errFrameTooLarge   = errors.New("gemininative: gRPC frame over budget")
	errTruncatedFrame  = errors.New("gemininative: truncated gRPC frame")
)

// readFrame reads the next gRPC message from r: io.EOF exactly at a frame boundary, errTruncatedFrame inside one.
func readFrame(r io.Reader, maxBytes int) ([]byte, error) {
	var h [5]byte
	if n, err := io.ReadFull(r, h[:]); err != nil {
		if n == 0 && errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTruncatedFrame
		}
		return nil, err
	}
	if h[0] != 0 {
		return nil, errCompressedFrame
	}
	n := binary.BigEndian.Uint32(h[1:])
	if int64(n) > int64(maxBytes) {
		return nil, errFrameTooLarge
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTruncatedFrame
		}
		return nil, err
	}
	return buf, nil
}
