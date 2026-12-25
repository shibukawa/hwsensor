// Package dbus is as much of a D-Bus client as the module needs: a
// connection to a bus over a Unix socket (SASL EXTERNAL), method calls with
// their replies, and signals, in the little-endian wire format of the D-Bus
// specification. No library: the module stays free of dependencies.
package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

// ObjectPath is a value of type o.
type ObjectPath string

// Signature is a value of type g.
type Signature string

// Variant is a value of type v: the signature of its value, and the value.
type Variant struct {
	Sig   Signature
	Value any
}

// Go values of the types: y byte, b bool, n int16, q uint16, i int32,
// u uint32, x int64, t uint64, d float64, s string, o ObjectPath,
// g Signature, v Variant; arrays and structs are []any (a dict entry is a
// []any of its key and value). Decoding gives the same.

var le = binary.LittleEndian

// encoder appends values in the wire format; offsets count from the start
// of the message, for alignment.
type encoder struct{ b []byte }

func (e *encoder) align(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}

func (e *encoder) u32(v uint32) { e.align(4); e.b = le.AppendUint32(e.b, v) }

// encode appends the values of the signature sig.
func (e *encoder) encode(sig string, vals []any) error {
	for len(sig) > 0 {
		if len(vals) == 0 {
			return fmt.Errorf("dbus: too few values for %q", sig)
		}
		t, rest, err := next(sig)
		if err != nil {
			return err
		}
		if err := e.value(t, vals[0]); err != nil {
			return err
		}
		sig, vals = rest, vals[1:]
	}
	if len(vals) != 0 {
		return fmt.Errorf("dbus: too many values")
	}
	return nil
}

func typeErr(t string, v any) error { return fmt.Errorf("dbus: %T is not of type %s", v, t) }

func (e *encoder) value(t string, v any) error {
	switch t[0] {
	case 'y':
		x, ok := v.(byte)
		if !ok {
			return typeErr(t, v)
		}
		e.b = append(e.b, x)
	case 'b':
		x, ok := v.(bool)
		if !ok {
			return typeErr(t, v)
		}
		var u uint32
		if x {
			u = 1
		}
		e.u32(u)
	case 'n', 'q':
		var u uint16
		switch x := v.(type) {
		case int16:
			u = uint16(x)
		case uint16:
			u = x
		default:
			return typeErr(t, v)
		}
		e.align(2)
		e.b = le.AppendUint16(e.b, u)
	case 'i', 'u':
		var u uint32
		switch x := v.(type) {
		case int32:
			u = uint32(x)
		case uint32:
			u = x
		default:
			return typeErr(t, v)
		}
		e.u32(u)
	case 'x', 't', 'd':
		var u uint64
		switch x := v.(type) {
		case int64:
			u = uint64(x)
		case uint64:
			u = x
		case float64:
			u = math.Float64bits(x)
		default:
			return typeErr(t, v)
		}
		e.align(8)
		e.b = le.AppendUint64(e.b, u)
	case 's', 'o':
		var s string
		switch x := v.(type) {
		case string:
			s = x
		case ObjectPath:
			s = string(x)
		default:
			return typeErr(t, v)
		}
		e.u32(uint32(len(s)))
		e.b = append(append(e.b, s...), 0)
	case 'g':
		var s string
		switch x := v.(type) {
		case Signature:
			s = string(x)
		case string:
			s = x
		default:
			return typeErr(t, v)
		}
		e.b = append(append(append(e.b, byte(len(s))), s...), 0)
	case 'v':
		x, ok := v.(Variant)
		if !ok {
			return typeErr(t, v)
		}
		if err := e.value("g", x.Sig); err != nil {
			return err
		}
		return e.value(string(x.Sig), x.Value)
	case 'a':
		x, ok := v.([]any)
		if !ok {
			return typeErr(t, v)
		}
		elem := t[1:]
		e.u32(0)
		at := len(e.b) - 4
		e.align(alignOf(elem[0]))
		start := len(e.b)
		for _, el := range x {
			if err := e.value(elem, el); err != nil {
				return err
			}
		}
		le.PutUint32(e.b[at:], uint32(len(e.b)-start))
	case '(', '{':
		x, ok := v.([]any)
		if !ok {
			return typeErr(t, v)
		}
		e.align(8)
		return e.encode(t[1:len(t)-1], x)
	default:
		return fmt.Errorf("dbus: unknown type %q", t)
	}
	return nil
}

func alignOf(c byte) int {
	switch c {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 'x', 't', 'd', '(', '{':
		return 8
	}
	return 4 // b i u s o a
}

// next splits the first complete type off a signature.
func next(sig string) (t, rest string, err error) {
	if sig == "" {
		return "", "", errors.New("dbus: empty signature")
	}
	switch sig[0] {
	case 'a':
		t, rest, err := next(sig[1:])
		return "a" + t, rest, err
	case '(', '{':
		closeC := map[byte]byte{'(': ')', '{': '}'}[sig[0]]
		depth := 0
		for i := 0; i < len(sig); i++ {
			switch sig[i] {
			case '(', '{':
				depth++
			case ')', '}':
				depth--
				if depth == 0 {
					if sig[i] != closeC {
						return "", "", fmt.Errorf("dbus: bad signature %q", sig)
					}
					return sig[:i+1], sig[i+1:], nil
				}
			}
		}
		return "", "", fmt.Errorf("dbus: bad signature %q", sig)
	}
	if !strings.ContainsRune("ybnqiuxtdsogvh", rune(sig[0])) {
		return "", "", fmt.Errorf("dbus: unknown type %q", sig[:1])
	}
	return sig[:1], sig[1:], nil
}

// decoder reads values; off counts from the start of the message.
type decoder struct {
	b   []byte
	off int
}

var errShort = errors.New("dbus: message too short")

func (d *decoder) align(n int) error {
	for d.off%n != 0 {
		d.off++
	}
	if d.off > len(d.b) {
		return errShort
	}
	return nil
}

func (d *decoder) take(n int) ([]byte, error) {
	if d.off+n > len(d.b) || n < 0 {
		return nil, errShort
	}
	p := d.b[d.off : d.off+n]
	d.off += n
	return p, nil
}

func (d *decoder) u32() (uint32, error) {
	if err := d.align(4); err != nil {
		return 0, err
	}
	p, err := d.take(4)
	if err != nil {
		return 0, err
	}
	return le.Uint32(p), nil
}

// decode reads the values of a signature.
func (d *decoder) decode(sig string) ([]any, error) {
	var out []any
	for len(sig) > 0 {
		t, rest, err := next(sig)
		if err != nil {
			return nil, err
		}
		v, err := d.value(t, 0)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		sig = rest
	}
	return out, nil
}

func (d *decoder) value(t string, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("dbus: values nested too deep")
	}
	switch t[0] {
	case 'y':
		p, err := d.take(1)
		if err != nil {
			return nil, err
		}
		return p[0], nil
	case 'b':
		u, err := d.u32()
		return u != 0, err
	case 'n', 'q':
		if err := d.align(2); err != nil {
			return nil, err
		}
		p, err := d.take(2)
		if err != nil {
			return nil, err
		}
		if t[0] == 'n' {
			return int16(le.Uint16(p)), nil
		}
		return le.Uint16(p), nil
	case 'i':
		u, err := d.u32()
		return int32(u), err
	case 'u', 'h':
		return d.u32()
	case 'x', 't', 'd':
		if err := d.align(8); err != nil {
			return nil, err
		}
		p, err := d.take(8)
		if err != nil {
			return nil, err
		}
		u := le.Uint64(p)
		switch t[0] {
		case 'x':
			return int64(u), nil
		case 'd':
			return math.Float64frombits(u), nil
		}
		return u, nil
	case 's', 'o':
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		p, err := d.take(int(n) + 1)
		if err != nil {
			return nil, err
		}
		if t[0] == 'o' {
			return ObjectPath(p[:n]), nil
		}
		return string(p[:n]), nil
	case 'g':
		p, err := d.take(1)
		if err != nil {
			return nil, err
		}
		q, err := d.take(int(p[0]) + 1)
		if err != nil {
			return nil, err
		}
		return Signature(q[:p[0]]), nil
	case 'v':
		s, err := d.value("g", depth+1)
		if err != nil {
			return nil, err
		}
		sig := string(s.(Signature))
		if t, rest, err := next(sig); err != nil || rest != "" || t == "" {
			return nil, fmt.Errorf("dbus: bad variant signature %q", sig)
		}
		v, err := d.value(sig, depth+1)
		return Variant{Sig: Signature(sig), Value: v}, err
	case 'a':
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		elem := t[1:]
		if err := d.align(alignOf(elem[0])); err != nil {
			return nil, err
		}
		end := d.off + int(n)
		if end > len(d.b) {
			return nil, errShort
		}
		out := []any{}
		for d.off < end {
			v, err := d.value(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case '(', '{':
		if err := d.align(8); err != nil {
			return nil, err
		}
		inner := t[1 : len(t)-1]
		var out []any
		for len(inner) > 0 {
			et, rest, err := next(inner)
			if err != nil {
				return nil, err
			}
			v, err := d.value(et, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			inner = rest
		}
		return out, nil
	}
	return nil, fmt.Errorf("dbus: unknown type %q", t)
}
