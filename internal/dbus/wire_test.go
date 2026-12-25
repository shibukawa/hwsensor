package dbus

import (
	"bufio"
	"bytes"
	"reflect"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	args := []any{
		byte(7), true, int16(-2), uint16(3), int32(-4), uint32(5), int64(-6), uint64(7), 1.5,
		"text", ObjectPath("/org/x"), Signature("a{sv}"),
		Variant{"s", "in a variant"},
		[]any{[]any{"Latitude", Variant{"d", 35.68}}, []any{"Timestamp", Variant{"(tt)", []any{uint64(10), uint64(20)}}}},
		[]any{},
	}
	sig := "ybnqiuxtdsogva{sv}ai"
	b, err := marshal(typeSignal, 9, "dest", "/p", "i.f", "M", sig, args)
	if err != nil {
		t.Fatal(err)
	}
	if b[0] != 'l' {
		t.Fatalf("%x", b)
	}
	m, err := readMessage(bufio.NewReader(bytes.NewReader(b)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Type != typeSignal || m.Serial != 9 || m.Path != "/p" || m.Interface != "i.f" || m.Member != "M" || m.Signature != Signature(sig) {
		t.Fatalf("header %+v", m)
	}
	if !reflect.DeepEqual(m.Body, args) {
		t.Errorf("body\n%#v\nwant\n%#v", m.Body, args)
	}
}

// TestEncoding: a byte, a uint32 and a string, little endian, aligned as
// the specification says.
func TestEncoding(t *testing.T) {
	var e encoder
	if err := e.encode("yus", []any{byte(1), uint32(2), "ab"}); err != nil {
		t.Fatal(err)
	}
	want := []byte{1, 0, 0, 0, 2, 0, 0, 0, 2, 0, 0, 0, 'a', 'b', 0}
	if !bytes.Equal(e.b, want) {
		t.Errorf("%v, want %v", e.b, want)
	}
	// An empty array of 8-aligned elements still pads to them.
	e = encoder{}
	e.encode("a(tt)", []any{[]any{}})
	if !bytes.Equal(e.b, []byte{0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Errorf("empty array: %v", e.b)
	}
}

func TestBadInput(t *testing.T) {
	for _, b := range [][]byte{
		{'l', 2, 0, 1, 0xff, 0xff, 0xff, 0x7f, 1, 0, 0, 0, 0, 0, 0, 0}, // too long
		{'B', 2, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},             // big endian
	} {
		if _, err := readMessage(bufio.NewReader(bytes.NewReader(b))); err == nil {
			t.Errorf("%x: no error", b)
		}
	}
	d := decoder{b: []byte{3, 0, 0, 0, 'a'}}
	if _, err := d.decode("s"); err == nil {
		t.Error("a short string")
	}
}
