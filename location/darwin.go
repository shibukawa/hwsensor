//go:build darwin

package location

// Core Location through purego: a CLLocationManager on a thread of its own
// (runtime.LockOSThread), whose run loop delivers the calls of its
// delegate, a class registered at run time.

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

type clCoordinate struct{ Lat, Lon float64 } // CLLocationCoordinate2D

// CLAuthorizationStatus
const (
	clNotDetermined = 0
	clRestricted    = 1
	clDenied        = 2
)

// CLError
const (
	clErrorLocationUnknown = 0
	clErrorDenied          = 1
)

// CLLocationAccuracy
const (
	clAccuracyBest      = -1.0
	clAccuracyKilometer = 1000.0
)

var (
	setupOnce sync.Once
	setupErr  error
	delegate  objc.Class
	runInMode func(mode uintptr, seconds float64, returnAfterSourceHandled bool) int32
	defMode   uintptr

	mu       sync.Mutex
	watchers = map[objc.ID]*clWatcher{} // by delegate
)

type clWatcher struct {
	f       func(Fix)
	err     chan error
	started bool // startUpdatingLocation: once the user allowed it
}

func setup() error {
	setupOnce.Do(func() {
		if _, err := purego.Dlopen("/System/Library/Frameworks/CoreLocation.framework/CoreLocation", purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
			setupErr = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			setupErr = err
			return
		}
		purego.RegisterLibFunc(&runInMode, cf, "CFRunLoopRunInMode")
		m, err := purego.Dlsym(cf, "kCFRunLoopDefaultMode")
		if err != nil {
			setupErr = err
			return
		}
		defMode = *(*uintptr)(ptr(m))
		delegate, setupErr = objc.RegisterClass("HWSensorLocationDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
			{Cmd: objc.RegisterName("locationManager:didUpdateLocations:"), Fn: didUpdate},
			{Cmd: objc.RegisterName("locationManager:didFailWithError:"), Fn: didFail},
			{Cmd: objc.RegisterName("locationManagerDidChangeAuthorization:"), Fn: didChangeAuthorization},
		})
	})
	return setupErr
}

// ptr is the address of a symbol (Dlsym) as a pointer.
func ptr(a uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&a)) }

func watcherOf(d objc.ID) *clWatcher {
	mu.Lock()
	defer mu.Unlock()
	return watchers[d]
}

func (w *clWatcher) fail(err error) {
	select {
	case w.err <- err:
	default:
	}
}

var (
	selCoordinate         = objc.RegisterName("coordinate")
	selAltitude           = objc.RegisterName("altitude")
	selHorizontalAccuracy = objc.RegisterName("horizontalAccuracy")
	selVerticalAccuracy   = objc.RegisterName("verticalAccuracy")
	selSpeed              = objc.RegisterName("speed")
	selCourse             = objc.RegisterName("course")
	selTimestamp          = objc.RegisterName("timestamp")
	selTimeSince1970      = objc.RegisterName("timeIntervalSince1970")
)

// fixOf is a CLLocation as a Fix. Negative accuracies, speeds and courses
// are Core Location's "not known".
func fixOf(l objc.ID) (Fix, bool) {
	if l == 0 {
		return Fix{}, false
	}
	h := objc.Send[float64](l, selHorizontalAccuracy)
	if h < 0 {
		return Fix{}, false // the coordinate is not valid
	}
	c := objc.Send[clCoordinate](l, selCoordinate)
	f := Fix{Latitude: c.Lat, Longitude: c.Lon, Accuracy: h}
	if v := objc.Send[float64](l, selVerticalAccuracy); v > 0 {
		f.Altitude, f.AltitudeAccuracy, f.HasAltitude = objc.Send[float64](l, selAltitude), v, true
	}
	if s := objc.Send[float64](l, selSpeed); s >= 0 {
		f.Speed, f.HasSpeed = s, true
	}
	if c := objc.Send[float64](l, selCourse); c >= 0 {
		f.Course, f.HasCourse = c, true
	}
	if ts := l.Send(selTimestamp); ts != 0 {
		sec, frac := math.Modf(objc.Send[float64](ts, selTimeSince1970))
		f.Time = time.Unix(int64(sec), int64(frac*1e9))
	}
	return f, true
}

func didUpdate(self objc.ID, _ objc.SEL, _ objc.ID, locations objc.ID) {
	if w := watcherOf(self); w != nil {
		if f, ok := fixOf(locations.Send(objc.RegisterName("lastObject"))); ok {
			w.f(f)
		}
	}
}

func didFail(self objc.ID, _ objc.SEL, m objc.ID, nserr objc.ID) {
	w := watcherOf(self)
	if w == nil {
		return
	}
	switch code := objc.Send[int](nserr, objc.RegisterName("code")); code {
	case clErrorDenied:
		// Also while the user has not answered yet: only the status says
		// no for good (didChangeAuthorization).
		if st := objc.Send[int32](m, objc.RegisterName("authorizationStatus")); st == clDenied || st == clRestricted {
			w.fail(ErrDenied)
		}
	case clErrorLocationUnknown:
		// Not known yet: it goes on trying.
	default:
		desc := objc.Send[objc.ID](nserr, objc.RegisterName("localizedDescription"))
		w.fail(fmt.Errorf("location: Core Location error %d: %s", code, goString(desc)))
	}
}

func didChangeAuthorization(self objc.ID, _ objc.SEL, m objc.ID) {
	w := watcherOf(self)
	if w == nil {
		return
	}
	switch objc.Send[int32](m, objc.RegisterName("authorizationStatus")) {
	case clNotDetermined:
		// The question is on the screen.
	case clDenied, clRestricted:
		w.fail(ErrDenied)
	default: // allowed
		w.start(m)
	}
}

// start starts the updates, once.
func (w *clWatcher) start(m objc.ID) {
	if w.started {
		return
	}
	w.started = true
	m.Send(objc.RegisterName("startUpdatingLocation"))
	if fx, ok := fixOf(m.Send(objc.RegisterName("location"))); ok { // the last it knew
		w.f(fx)
	}
}

func goString(s objc.ID) string {
	if s == 0 {
		return ""
	}
	p := objc.Send[*byte](s, objc.RegisterName("UTF8String"))
	if p == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}

func watch(ctx context.Context, o options, f func(Fix)) error {
	if err := setup(); err != nil {
		return fmt.Errorf("location: Core Location: %w", err)
	}
	runtime.LockOSThread() // the manager's calls come on this thread's run loop
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))

	if !objc.Send[bool](objc.ID(objc.GetClass("CLLocationManager")), objc.RegisterName("locationServicesEnabled")) {
		return ErrUnavailable
	}
	d := objc.ID(delegate).Send(objc.RegisterName("new"))
	defer d.Send(objc.RegisterName("release"))
	w := &clWatcher{f: f, err: make(chan error, 1)}
	mu.Lock()
	watchers[d] = w
	mu.Unlock()
	defer func() {
		mu.Lock()
		delete(watchers, d)
		mu.Unlock()
	}()

	m := objc.ID(objc.GetClass("CLLocationManager")).Send(objc.RegisterName("new"))
	defer m.Send(objc.RegisterName("release"))
	m.Send(objc.RegisterName("setDelegate:"), d)
	acc := clAccuracyBest
	if o.accuracy == Coarse {
		acc = clAccuracyKilometer
	}
	m.Send(objc.RegisterName("setDesiredAccuracy:"), acc)
	// Updates start once the user allowed them: started before, Core
	// Location says kCLErrorDenied at once, while its question is still on
	// the screen.
	switch objc.Send[int32](m, objc.RegisterName("authorizationStatus")) {
	case clDenied, clRestricted:
		return ErrDenied
	case clNotDetermined:
		m.Send(objc.RegisterName("requestWhenInUseAuthorization")) // didChangeAuthorization starts them
	default:
		w.start(m)
	}
	defer func() {
		if w.started {
			m.Send(objc.RegisterName("stopUpdatingLocation"))
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-w.err:
			return err
		default:
		}
		runInMode(defMode, 0.25, false)
	}
}
