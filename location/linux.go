//go:build linux

package location

// GeoClue 2 over the system bus: the Manager gives a Client, which is told
// who asks (DesktopId) and how precisely (RequestedAccuracyLevel), and
// started; GeoClue then asks the desktop's agent whether the user allows
// it, and signals LocationUpdated with each new Location object.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shibukawa/hwsensor/internal/dbus"
)

const (
	gcService  = "org.freedesktop.GeoClue2"
	gcManager  = "/org/freedesktop/GeoClue2/Manager"
	gcIManager = "org.freedesktop.GeoClue2.Manager"
	gcIClient  = "org.freedesktop.GeoClue2.Client"
	gcILoc     = "org.freedesktop.GeoClue2.Location"
	propsIface = "org.freedesktop.DBus.Properties"
)

// GClueAccuracyLevel
const (
	gcAccuracyCity  = 4
	gcAccuracyExact = 8
)

func watch(ctx context.Context, o options, f func(Fix)) error {
	conn, err := dbus.Dial(ctx, dbus.SystemBusAddress())
	if err != nil {
		return fmt.Errorf("%w: the system bus: %v", ErrUnavailable, err)
	}
	defer conn.Close()
	out, err := conn.Call(ctx, gcService, gcManager, gcIManager, "GetClient", "")
	if err != nil {
		return gcWaiting(ctx, err)
	}
	client, _ := out[0].(dbus.ObjectPath)
	set := func(name, sig string, v any) error {
		_, err := conn.Call(ctx, gcService, client, propsIface, "Set", "ssv", gcIClient, name, dbus.Variant{Sig: dbus.Signature(sig), Value: v})
		return err
	}
	id := o.appID
	if id == "" {
		id = strings.TrimSuffix(filepath.Base(os.Args[0]), filepath.Ext(os.Args[0]))
	}
	level := uint32(gcAccuracyExact)
	if o.accuracy == Coarse {
		level = gcAccuracyCity
	}
	if err := set("DesktopId", "s", id); err != nil {
		return gcError(err)
	}
	if err := set("RequestedAccuracyLevel", "u", level); err != nil {
		return gcError(err)
	}
	signals := conn.Signals()
	rule := fmt.Sprintf("type='signal',sender='%s',interface='%s',member='LocationUpdated',path='%s'", gcService, gcIClient, client)
	if err := conn.AddMatch(ctx, rule); err != nil {
		return gcError(err)
	}
	if _, err := conn.Call(ctx, gcService, client, gcIClient, "Start", ""); err != nil {
		return gcWaiting(ctx, err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		conn.Call(stop, gcService, client, gcIClient, "Stop", "")
	}()

	report := func(path dbus.ObjectPath) error {
		if path == "" || path == "/" {
			return nil
		}
		out, err := conn.Call(ctx, gcService, path, propsIface, "GetAll", "s", gcILoc)
		if err != nil {
			return gcError(err)
		}
		if fx, ok := gcFix(out); ok {
			f(fx)
		}
		return nil
	}
	// A client that GeoClue already had a fix for has it at once.
	if out, err := conn.Call(ctx, gcService, client, propsIface, "Get", "ss", gcIClient, "Location"); err == nil && len(out) == 1 {
		if v, ok := out[0].(dbus.Variant); ok {
			p, _ := v.Value.(dbus.ObjectPath)
			if err := report(p); err != nil {
				return err
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case m, ok := <-signals:
			if !ok {
				return fmt.Errorf("%w: GeoClue's connection ended", ErrUnavailable)
			}
			if m.Member != "LocationUpdated" || m.Path != client || len(m.Body) != 2 {
				continue
			}
			p, _ := m.Body[1].(dbus.ObjectPath)
			if err := report(p); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
}

// gcError is a D-Bus error as the package's.
func gcError(err error) error {
	var de *dbus.Error
	if errors.As(err, &de) {
		switch de.Name {
		case "org.freedesktop.DBus.Error.AccessDenied":
			return fmt.Errorf("%w: %v", ErrDenied, de)
		case "org.freedesktop.DBus.Error.ServiceUnknown", "org.freedesktop.DBus.Error.NameHasNoOwner",
			"org.freedesktop.DBus.Error.UnknownObject":
			return fmt.Errorf("%w: no GeoClue: %v", ErrUnavailable, de)
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("location: GeoClue: %w", err)
}

// gcWaiting is gcError for GetClient and Start, which GeoClue answers only
// once the user's agent (the desktop's) has answered, or (2.7) appeared: a
// context that ends first says so, for a session without one (SSH, no
// desktop) waits for ever.
func gcWaiting(ctx context.Context, err error) error {
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return fmt.Errorf("location: GeoClue did not answer: it waits for the desktop's location agent, which there may not be (an SSH session, no desktop): %w", err)
	}
	return gcError(err)
}

// gcFix is a Location's properties (GetAll) as a Fix. GeoClue says "not
// known" with -DBL_MAX for the altitude and negative speeds and headings.
func gcFix(out []any) (Fix, bool) {
	if len(out) != 1 {
		return Fix{}, false
	}
	props := map[string]any{}
	entries, _ := out[0].([]any)
	for _, e := range entries {
		kv, _ := e.([]any)
		if len(kv) != 2 {
			continue
		}
		k, _ := kv[0].(string)
		if v, ok := kv[1].(dbus.Variant); ok {
			props[k] = v.Value
		}
	}
	num := func(k string) (float64, bool) {
		v, ok := props[k].(float64)
		return v, ok
	}
	lat, ok1 := num("Latitude")
	lon, ok2 := num("Longitude")
	if !ok1 || !ok2 {
		return Fix{}, false
	}
	f := Fix{Latitude: lat, Longitude: lon}
	if a, ok := num("Accuracy"); ok && a >= 0 {
		f.Accuracy = a
	}
	if a, ok := num("Altitude"); ok && a > -math.MaxFloat64/2 {
		f.Altitude, f.HasAltitude = a, true
	}
	if s, ok := num("Speed"); ok && s >= 0 {
		f.Speed, f.HasSpeed = s, true
	}
	if h, ok := num("Heading"); ok && h >= 0 {
		f.Course, f.HasCourse = h, true
	}
	if ts, ok := props["Timestamp"].([]any); ok && len(ts) == 2 {
		sec, _ := ts[0].(uint64)
		usec, _ := ts[1].(uint64)
		f.Time = time.Unix(int64(sec), int64(usec)*1000)
	}
	return f, true
}
