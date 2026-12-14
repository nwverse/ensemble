package gemininative

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestVarintsRoundTripAndRefuseOverflow(t *testing.T) {
	for _, v := range []uint64{0, 1, 127, 128, 300, 1 << 35, 1<<64 - 1} {
		b := appendVarint(nil, v)
		got, n, err := readVarint(b, 0)
		if err != nil || got != v || n != len(b) {
			t.Fatalf("%d: got %d n %d err %v", v, got, n, err)
		}
	}
	over := bytes.Repeat([]byte{0xff}, 9)
	over = append(over, 0x02)
	if _, _, err := readVarint(over, 0); err == nil {
		t.Fatal("a varint past 64 bits must be refused")
	}
	if _, _, err := readVarint([]byte{0x80}, 0); err == nil {
		t.Fatal("a truncated varint must be refused")
	}
}

func TestParseReadsEveryWireTypeAndSkipsGroups(t *testing.T) {
	var b []byte
	b = appendUint(b, 1, 42)
	b = appendStr(b, 2, "hi")
	b = appendTag(b, 3, wireFixed64)
	b = append(b, 1, 0, 0, 0, 0, 0, 0, 0)
	b = appendTag(b, 4, wireFixed32)
	b = append(b, 2, 0, 0, 0)
	b = appendTag(b, 5, wireStartGroup)
	b = appendUint(b, 1, 9)
	b = appendTag(b, 5, wireEndGroup)
	b = appendUint(b, 6, 7)
	fs, err := parsePB(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 5 || fs[0].Uint != 42 || string(fs[1].Bytes) != "hi" || fs[2].Uint != 1 || fs[3].Uint != 2 || fs[4].Num != 6 {
		t.Fatalf("fields %+v", fs)
	}
}

func TestParseRefusesMalformedInput(t *testing.T) {
	cases := map[string][]byte{
		"length past end":     {0x0a, 0x05, 'a'},
		"field number zero":   {0x00, 0x01},
		"unmatched end group": appendTag(nil, 3, wireEndGroup),
		"unterminated group":  appendTag(nil, 3, wireStartGroup),
		"bad wire type":       {0x0e},
		"truncated fixed64":   append(appendTag(nil, 1, wireFixed64), 1, 2),
	}
	for name, b := range cases {
		if _, err := parsePB(b); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestOneRefusesDuplicatesAndWrongWire(t *testing.T) {
	fs, _ := parsePB(appendStr(appendStr(nil, 1, "a"), 1, "b"))
	if _, _, err := one(fs, 1, wireBytes); err == nil {
		t.Fatal("a duplicated singular field must be ambiguous")
	}
	fs, _ = parsePB(appendUint(nil, 1, 1))
	if _, _, err := one(fs, 1, wireBytes); err == nil {
		t.Fatal("a wrong wire type must be refused")
	}
	if _, ok, err := one(fs, 2, wireBytes); ok || err != nil {
		t.Fatal("an absent field is absent")
	}
}

func TestFramesRoundTripAndBounds(t *testing.T) {
	stream := append(frameGRPC([]byte("one")), frameGRPC(nil)...)
	r := bytes.NewReader(stream)
	if f, err := readFrame(r, 16); err != nil || string(f) != "one" {
		t.Fatalf("%q %v", f, err)
	}
	if f, err := readFrame(r, 16); err != nil || len(f) != 0 {
		t.Fatalf("%q %v", f, err)
	}
	if _, err := readFrame(r, 16); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	if _, err := readFrame(bytes.NewReader(frameGRPC([]byte("toolong"))), 3); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("budget: %v", err)
	}
	c := frameGRPC([]byte("x"))
	c[0] = 1
	if _, err := readFrame(bytes.NewReader(c), 16); !errors.Is(err, errCompressedFrame) {
		t.Fatalf("compressed: %v", err)
	}
	if _, err := readFrame(bytes.NewReader(frameGRPC([]byte("abc"))[:6]), 16); !errors.Is(err, errTruncatedFrame) {
		t.Fatalf("truncated body: %v", err)
	}
	if _, err := readFrame(bytes.NewReader([]byte{0, 0}), 16); !errors.Is(err, errTruncatedFrame) {
		t.Fatalf("truncated header: %v", err)
	}
}
