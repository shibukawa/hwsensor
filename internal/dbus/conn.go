package dbus

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var timeZero time.Time // no deadline

// Message types.
const (
	typeMethodCall   = 1
	typeMethodReturn = 2
	typeError        = 3
	typeSignal       = 4
)

// Header fields.
const (
	fieldPath        = 1
	fieldInterface   = 2
	fieldMember      = 3
	fieldErrorName   = 4
	fieldReplySerial = 5
	fieldDestination = 6
	fieldSender      = 7
	fieldSignature   = 8
)

const maxMessage = 128 << 20 // the specification's limit

// Message is a message that came: a reply, an error or a signal.
type Message struct {
	Type      byte
	Serial    uint32
	Path      ObjectPath
	Interface string
	Member    string
	ErrorName string
	Sender    string
	Signature Signature
	Body      []any
	replyTo   uint32
}

// Error is an error that a call was answered with.
type Error struct {
	Name    string // org.freedesktop.DBus.Error.AccessDenied...
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Name
	}
	return e.Name + ": " + e.Message
}

// Conn is a connection to a bus.
type Conn struct {
	c       net.Conn
	wmu     sync.Mutex
	mu      sync.Mutex
	serial  uint32
	calls   map[uint32]chan *Message
	signals []chan *Message
	err     error // why reading stopped
	done    chan struct{}
}

// SystemBusAddress is the system bus's address: DBUS_SYSTEM_BUS_ADDRESS, or
// the specification's default.
func SystemBusAddress() string {
	if a := os.Getenv("DBUS_SYSTEM_BUS_ADDRESS"); a != "" {
		return a
	}
	return "unix:path=/var/run/dbus/system_bus_socket"
}

// Dial connects to the bus at address (unix:path=... or unix:abstract=...;
// the first that works of a list separated by ;), authenticates as the
// process's user and says Hello.
func Dial(ctx context.Context, address string) (*Conn, error) {
	var lastErr error = fmt.Errorf("dbus: no address in %q", address)
	for _, a := range strings.Split(address, ";") {
		path, err := unixPath(a)
		if err != nil {
			lastErr = err
			continue
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", path)
		if err != nil {
			lastErr = err
			continue
		}
		conn, err := start(ctx, c)
		if err != nil {
			c.Close()
			lastErr = err
			continue
		}
		return conn, nil
	}
	return nil, lastErr
}

func unixPath(a string) (string, error) {
	kind, rest, ok := strings.Cut(a, ":")
	if !ok || kind != "unix" {
		return "", fmt.Errorf("dbus: address %q is not a Unix socket", a)
	}
	for _, kv := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(kv, "=")
		v = unescape(v)
		switch k {
		case "path":
			return v, nil
		case "abstract":
			return "@" + v, nil
		}
	}
	return "", fmt.Errorf("dbus: address %q has no path", a)
}

// unescape undoes the %xx of addresses.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func start(ctx context.Context, c net.Conn) (*Conn, error) {
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	r := bufio.NewReader(c)
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Getuid())))
	if _, err := io.WriteString(c, "\x00AUTH EXTERNAL "+uid+"\r\n"); err != nil {
		return nil, err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "OK ") {
		return nil, fmt.Errorf("dbus: the bus did not take us: %s", strings.TrimSpace(line))
	}
	if _, err := io.WriteString(c, "BEGIN\r\n"); err != nil {
		return nil, err
	}
	if r.Buffered() > 0 {
		return nil, errors.New("dbus: the bus spoke before BEGIN")
	}
	c.SetDeadline(timeZero)
	conn := &Conn{c: c, calls: map[uint32]chan *Message{}, done: make(chan struct{})}
	go conn.read()
	if _, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "Hello", ""); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// Close ends the connection.
func (c *Conn) Close() error { return c.c.Close() }

// Call calls a method and waits for its reply's values (an *Error if the
// reply is one).
func (c *Conn) Call(ctx context.Context, dest string, path ObjectPath, iface, member, sig string, args ...any) ([]any, error) {
	ch := make(chan *Message, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.serial++
	serial := c.serial
	c.calls[serial] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.calls, serial)
		c.mu.Unlock()
	}()
	b, err := marshal(typeMethodCall, serial, dest, path, iface, member, sig, args)
	if err != nil {
		return nil, err
	}
	c.wmu.Lock()
	_, err = c.c.Write(b)
	c.wmu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		c.mu.Lock()
		err := c.err
		c.mu.Unlock()
		return nil, err
	case m := <-ch:
		if m.Type == typeError {
			e := &Error{Name: m.ErrorName}
			if len(m.Body) > 0 {
				e.Message, _ = m.Body[0].(string)
			}
			return nil, e
		}
		return m.Body, nil
	}
}

// Signals gives the signals that come from now on (AddMatch says which the
// bus sends). The channel is closed when the connection ends.
func (c *Conn) Signals() <-chan *Message {
	ch := make(chan *Message, 16)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		close(ch)
		return ch
	}
	c.signals = append(c.signals, ch)
	return ch
}

// AddMatch asks the bus for the signals that rule matches.
func (c *Conn) AddMatch(ctx context.Context, rule string) error {
	_, err := c.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", "s", rule)
	return err
}

func (c *Conn) read() {
	r := bufio.NewReader(c.c)
	var err error
	for {
		var m *Message
		if m, err = readMessage(r); err != nil {
			break
		}
		c.mu.Lock()
		switch m.Type {
		case typeMethodReturn, typeError:
			if ch := c.calls[m.replyTo]; ch != nil {
				ch <- m
			}
		case typeSignal:
			for _, ch := range c.signals {
				select {
				case ch <- m:
				default: // a reader that does not keep up loses signals
				}
			}
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	c.err = fmt.Errorf("dbus: the connection ended: %w", err)
	for _, ch := range c.signals {
		close(ch)
	}
	c.signals = nil
	c.mu.Unlock()
	close(c.done)
}

func marshal(typ byte, serial uint32, dest string, path ObjectPath, iface, member, sig string, args []any) ([]byte, error) {
	var body encoder
	if err := body.encode(sig, args); err != nil {
		return nil, err
	}
	fields := []any{}
	add := func(code byte, t Signature, v any) { fields = append(fields, []any{code, Variant{t, v}}) }
	add(fieldPath, "o", path)
	if iface != "" {
		add(fieldInterface, "s", iface)
	}
	add(fieldMember, "s", member)
	if dest != "" {
		add(fieldDestination, "s", dest)
	}
	if sig != "" {
		add(fieldSignature, "g", Signature(sig))
	}
	h := encoder{b: []byte{'l', typ, 0, 1}}
	h.u32(uint32(len(body.b)))
	h.u32(serial)
	if err := h.value("a(yv)", fields); err != nil {
		return nil, err
	}
	h.align(8)
	return append(h.b, body.b...), nil
}

func readMessage(r *bufio.Reader) (*Message, error) {
	fixed := make([]byte, 16)
	if _, err := io.ReadFull(r, fixed); err != nil {
		return nil, err
	}
	if fixed[0] != 'l' {
		return nil, errors.New("dbus: a big-endian message") // a bus answers in our order
	}
	bodyLen, fieldsLen := le.Uint32(fixed[4:]), le.Uint32(fixed[12:])
	pad := (8 - (16+int(fieldsLen))%8) % 8
	total := 16 + int(fieldsLen) + pad + int(bodyLen)
	if fieldsLen > maxMessage || bodyLen > maxMessage || total > maxMessage {
		return nil, errors.New("dbus: message too long")
	}
	b := make([]byte, total)
	copy(b, fixed)
	if _, err := io.ReadFull(r, b[16:]); err != nil {
		return nil, err
	}
	d := decoder{b: b[:16+int(fieldsLen)], off: 12}
	fv, err := d.value("a(yv)", 0)
	if err != nil {
		return nil, err
	}
	m := &Message{Type: fixed[1], Serial: le.Uint32(fixed[8:])}
	for _, f := range fv.([]any) {
		kv := f.([]any)
		v := kv[1].(Variant).Value
		switch kv[0].(byte) {
		case fieldPath:
			m.Path, _ = v.(ObjectPath)
		case fieldInterface:
			m.Interface, _ = v.(string)
		case fieldMember:
			m.Member, _ = v.(string)
		case fieldErrorName:
			m.ErrorName, _ = v.(string)
		case fieldReplySerial:
			m.replyTo, _ = v.(uint32)
		case fieldSender:
			m.Sender, _ = v.(string)
		case fieldSignature:
			m.Signature, _ = v.(Signature)
		}
	}
	bd := decoder{b: b, off: 16 + int(fieldsLen) + pad}
	if m.Body, err = bd.decode(string(m.Signature)); err != nil {
		return nil, err
	}
	return m, nil
}
