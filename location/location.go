// Package location tells where the computer is, without cgo, through each
// operating system's own location service:
//
//   - macOS: Core Location (CLLocationManager), through purego.
//   - Linux: GeoClue 2, over the system bus (a D-Bus client of the module's
//     own: no library).
//   - Windows: Windows.Devices.Geolocation (Geolocator), through raw COM
//     vtables.
//
// Elsewhere Watch returns ErrUnsupported.
//
//	err := location.Watch(ctx, func(f location.Fix) {
//		fmt.Println(f.Latitude, f.Longitude, f.Accuracy)
//	})
//
// The systems ask the user before they tell an app where the computer is.
// macOS asks for the program that is responsible for the process (the
// terminal, or an app), and only if that program's Info.plist has
// NSLocationUsageDescription (and NSLocationWhenInUseUsageDescription):
// a bare command-line tool gets ErrDenied without a question. GeoClue asks
// through the desktop's agent, for the desktop file that WithAppID names.
// Windows asks nothing of desktop programs: they follow the Privacy &
// Security > Location settings ("Let desktop apps access your location").
package location

import (
	"context"
	"errors"
	"time"
)

// Fix is where the computer is.
type Fix struct {
	Latitude, Longitude float64   // degrees (WGS 84)
	Accuracy            float64   // meters, the radius of the horizontal uncertainty; 0 if not known
	Altitude            float64   // meters above the sea, if HasAltitude
	AltitudeAccuracy    float64   // meters, if HasAltitude; 0 if not known
	Speed               float64   // meters per second, if HasSpeed
	Course              float64   // degrees clockwise from true north, if HasCourse
	HasAltitude         bool      //
	HasSpeed, HasCourse bool      //
	Time                time.Time // when it was measured
}

var (
	// ErrUnsupported is a system without a location service the package
	// knows.
	ErrUnsupported = errors.New("location: not supported on this system")
	// ErrDenied is a user (or a setting) that did not allow the program to
	// know where the computer is.
	ErrDenied = errors.New("location: not allowed")
	// ErrUnavailable is a system whose location service is off or missing
	// (Location Services turned off, no GeoClue).
	ErrUnavailable = errors.New("location: the location service is not available")
)

// Accuracy is how precise a fix is wanted: finer fixes take more power
// (and on Linux, a GeoClue that allows them).
type Accuracy int

const (
	Fine   Accuracy = iota // meters: GPS, Wi-Fi
	Coarse                 // the city, about a kilometer
)

type options struct {
	accuracy Accuracy
	appID    string
	interval time.Duration
}

// Option changes how Watch and Current ask.
type Option func(*options)

// WithAccuracy asks for fixes so precise (Fine by default).
func WithAccuracy(a Accuracy) Option { return func(o *options) { o.accuracy = a } }

// WithAppID names the program to GeoClue, which allows or asks the user by
// it: the base name of its desktop file (without .desktop). The default is
// the executable's name. Other systems ignore it.
func WithAppID(id string) Option { return func(o *options) { o.appID = id } }

// WithInterval is how often a system that is asked (rather than told) is
// asked again: Windows (2 s by default). Others report as they move.
func WithInterval(d time.Duration) Option { return func(o *options) { o.interval = d } }

func makeOptions(opts []Option) options {
	o := options{accuracy: Fine, interval: 2 * time.Second}
	for _, f := range opts {
		f(&o)
	}
	return o
}

// Watch calls f with where the computer is, as soon as it is known and
// whenever it moves, until ctx ends (it then returns nil) or the system says
// no (ErrDenied, ErrUnavailable) or fails. f runs on a goroutine of the
// package's, one call at a time.
func Watch(ctx context.Context, f func(Fix), opts ...Option) error {
	return watch(ctx, makeOptions(opts), f)
}

// Current is where the computer is: the first fix that Watch gets.
func Current(ctx context.Context, opts ...Option) (Fix, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		fix Fix
		got bool
	)
	err := watch(ctx, makeOptions(opts), func(f Fix) {
		if !got {
			fix, got = f, true
			cancel()
		}
	})
	if got {
		return fix, nil
	}
	if err == nil {
		err = ctx.Err()
	}
	return Fix{}, err
}
