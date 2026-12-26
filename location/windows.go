//go:build windows

package location

// Windows.Devices.Geolocation through raw COM vtables: WinRT objects are COM
// objects whose interfaces start with IInspectable, so a Geolocator is
// activated by its class name and called slot by slot with
// syscall.SyscallN, as hwcamera calls Media Foundation.
//
// The Geolocator is asked (GetGeopositionAsync) once per interval rather
// than told to report (PositionChanged): a poll needs no COM object of the
// package's own, which a delegate would. f gets a fix only when it differs
// from the last one f got by more than its time, so a position that Windows
// hands back again, cached or measured anew, is not reported twice.
//
// Where the layouts come from: the windows-rs bindings (github.com/microsoft/
// windows-rs, master, December 2026), which are generated from the Windows
// SDK metadata (win32metadata / Windows.winmd):
//
//   - crates/libs/windows/src/Windows/Devices/Geolocation/mod.rs:
//     IGeolocator, IGeolocatorStatics, IGeoposition, IGeocoordinate (IIDs and
//     vtables), PositionAccuracy, PositionStatus, GeolocationAccessStatus.
//   - crates/libs/future/src/bindings.rs: IAsyncInfo (IID and vtable),
//     IAsyncOperation`1 (vtable), AsyncStatus.
//   - crates/libs/reference/src/bindings.rs: IReference`1 (vtable).
//
// The parameterized interfaces (IAsyncOperation<Geoposition>,
// IAsyncOperation<GeolocationAccessStatus>, IReference<double>) come back
// typed from the methods that return them, so only their vtables are needed,
// not their signature-derived IIDs. The vtable of an instantiation is the
// generic one's.

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modCombase = windows.NewLazySystemDLL("combase.dll")

	procRoInitialize           = modCombase.NewProc("RoInitialize")
	procRoUninitialize         = modCombase.NewProc("RoUninitialize")
	procRoActivateInstance     = modCombase.NewProc("RoActivateInstance")
	procRoGetActivationFactory = modCombase.NewProc("RoGetActivationFactory")
	procWindowsCreateString    = modCombase.NewProc("WindowsCreateString")
	procWindowsDeleteString    = modCombase.NewProc("WindowsDeleteString")
)

const geolocatorClass = "Windows.Devices.Geolocation.Geolocator"

var (
	// IGeolocator: a9c3bf62-4524-4989-8aa9-de019d2e551f (windows-rs, Geolocation/mod.rs).
	iidIGeolocator = windows.GUID{Data1: 0xa9c3bf62, Data2: 0x4524, Data3: 0x4989, Data4: [8]byte{0x8a, 0xa9, 0xde, 0x01, 0x9d, 0x2e, 0x55, 0x1f}}
	// IGeolocatorStatics: 9a8e7571-2df5-4591-9f87-eb5fd894e9b7 (windows-rs, Geolocation/mod.rs).
	iidIGeolocatorStatics = windows.GUID{Data1: 0x9a8e7571, Data2: 0x2df5, Data3: 0x4591, Data4: [8]byte{0x9f, 0x87, 0xeb, 0x5f, 0xd8, 0x94, 0xe9, 0xb7}}
	// IAsyncInfo: 00000036-0000-0000-c000-000000000046 (windows-rs, future/bindings.rs).
	iidIAsyncInfo = windows.GUID{Data1: 0x00000036, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

const (
	roInitMultithreaded = 1

	sOK             = 0
	sFalse          = 1
	eAccessDenied   = 0x80070005
	rpcEChangedMode = 0x80010106
	errorCancelled  = 0x800704C7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)

	// PositionAccuracy
	accuracyDefault = 0
	accuracyHigh    = 1

	// PositionStatus
	statusDisabled     = 3
	statusNotAvailable = 5

	// GeolocationAccessStatus
	accessDenied = 2

	// AsyncStatus
	asyncStarted   = 0
	asyncCompleted = 1
	asyncCanceled  = 2
	asyncError     = 3

	pollEvery = 50 * time.Millisecond
)

// hresultError is a failing HRESULT, named.
type hresultError struct {
	op string
	hr uint32
}

func (e *hresultError) Error() string {
	return fmt.Sprintf("location: Windows.Devices.Geolocation: %s: HRESULT 0x%08X", e.op, e.hr)
}

func failed(hr uint32) bool { return int32(hr) < 0 }

// call invokes the vtable slot of a COM object; the object is the first
// argument.
func call(obj unsafe.Pointer, slot int, args ...uintptr) uint32 {
	vtbl := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(vtbl, uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(obj)}, args...)...)
	return uint32(r)
}

// IUnknown and IInspectable slots. IInspectable adds GetIids,
// GetRuntimeClassName and GetTrustLevel (3, 4, 5), so an interface's own
// methods start at 6.
const (
	slotQueryInterface = 0
	slotRelease        = 2
	slotFirst          = 6
)

// IGeolocator (Geolocation/mod.rs, IGeolocator_Vtbl), after IInspectable.
const (
	slotGetDesiredAccuracy = slotFirst + iota
	slotPutDesiredAccuracy
	slotGetMovementThreshold
	slotPutMovementThreshold
	slotGetReportInterval
	slotPutReportInterval
	slotGetLocationStatus
	slotGetGeopositionAsync
)

// IGeolocatorStatics (IGeolocatorStatics_Vtbl): RequestAccessAsync first.
const slotRequestAccessAsync = slotFirst

// IAsyncInfo (future/bindings.rs, IAsyncInfo_Vtbl): Id, Status, ErrorCode,
// Cancel, Close.
const (
	slotAsyncID = slotFirst + iota
	slotAsyncStatus
	slotAsyncErrorCode
	slotAsyncCancel
	slotAsyncClose
)

// IAsyncOperation`1 (IAsyncOperation_Vtbl): SetCompleted, Completed,
// GetResults.
const slotAsyncGetResults = slotFirst + 2

// IGeoposition (IGeoposition_Vtbl): Coordinate, CivicAddress.
const slotGetCoordinate = slotFirst

// IGeocoordinate (IGeocoordinate_Vtbl). Altitude, AltitudeAccuracy, Heading
// and Speed are IReference<double>, null when not known.
const (
	slotLatitude = slotFirst + iota
	slotLongitude
	slotAltitude
	slotAccuracy
	slotAltitudeAccuracy
	slotHeading
	slotSpeed
	slotTimestamp
)

// IReference`1 (reference/bindings.rs, IReference_Vtbl): Value.
const slotReferenceValue = slotFirst

func release(obj unsafe.Pointer) {
	if obj != nil {
		call(obj, slotRelease)
	}
}

func queryInterface(obj unsafe.Pointer, iid *windows.GUID) (unsafe.Pointer, uint32) {
	var out unsafe.Pointer
	hr := call(obj, slotQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return out, hr
}

// getObject calls a method whose only argument is an interface out
// parameter.
func getObject(obj unsafe.Pointer, slot int) (unsafe.Pointer, uint32) {
	var out unsafe.Pointer
	hr := call(obj, slot, uintptr(unsafe.Pointer(&out)))
	return out, hr
}

func getDouble(obj unsafe.Pointer, slot int) (float64, uint32) {
	var v float64
	hr := call(obj, slot, uintptr(unsafe.Pointer(&v)))
	return v, hr
}

// getOptional reads an IReference<double> property; ok is false when it is
// null.
func getOptional(obj unsafe.Pointer, slot int) (v float64, ok bool) {
	ref, hr := getObject(obj, slot)
	if failed(hr) || ref == nil {
		return 0, false
	}
	defer release(ref)
	v, hr = getDouble(ref, slotReferenceValue)
	return v, !failed(hr)
}

// hstring is a WinRT string, which WindowsDeleteString frees.
func hstring(s string) (uintptr, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h uintptr
	r, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&h)))
	if failed(uint32(r)) {
		return 0, &hresultError{"WindowsCreateString", uint32(r)}
	}
	return h, nil
}

// closeAsync closes an async operation (IAsyncInfo.Close), which frees its
// result: it must come after GetResults, not before.
func closeAsync(op unsafe.Pointer) {
	info, hr := queryInterface(op, &iidIAsyncInfo)
	if failed(hr) || info == nil {
		return
	}
	call(info, slotAsyncClose)
	release(info)
}

// wait polls an async operation until it ends or ctx does. done is false
// when ctx ended first: the operation is then canceled. err is the
// operation's failure. The caller closes the operation (closeAsync) once it
// has read the result.
func wait(ctx context.Context, op unsafe.Pointer, what string) (done bool, err error) {
	info, hr := queryInterface(op, &iidIAsyncInfo)
	if failed(hr) {
		return false, &hresultError{what + ": IAsyncInfo", hr}
	}
	defer release(info)
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		var st int32
		if hr := call(info, slotAsyncStatus, uintptr(unsafe.Pointer(&st))); failed(hr) {
			return false, &hresultError{what + ": Status", hr}
		}
		switch st {
		case asyncCompleted:
			return true, nil
		case asyncCanceled: // by someone else: this goroutine has not
			return true, &hresultError{what + ": canceled", errorCancelled}
		case asyncError:
			var code uint32
			call(info, slotAsyncErrorCode, uintptr(unsafe.Pointer(&code)))
			return true, &hresultError{what, code}
		}
		select {
		case <-ctx.Done():
			call(info, slotAsyncCancel)
			// Close is for an operation that has ended: give the
			// cancellation a moment to land.
			for i := 0; i < 10; i++ {
				if call(info, slotAsyncStatus, uintptr(unsafe.Pointer(&st))); st != asyncStarted {
					break
				}
				time.Sleep(pollEvery)
			}
			return false, nil
		case <-t.C:
		}
	}
}

// requestAccess asks for the right to know the position. Desktop programs
// get the answer of the "Let desktop apps access your location" setting.
// It is advisory: a failure to ask is left to GetGeopositionAsync to report.
func requestAccess(ctx context.Context, class uintptr) (denied bool) {
	var statics unsafe.Pointer
	r, _, _ := procRoGetActivationFactory.Call(class, uintptr(unsafe.Pointer(&iidIGeolocatorStatics)), uintptr(unsafe.Pointer(&statics)))
	if failed(uint32(r)) || statics == nil {
		return false
	}
	defer release(statics)
	op, hr := getObject(statics, slotRequestAccessAsync)
	if failed(hr) || op == nil {
		return hr == eAccessDenied
	}
	defer release(op)
	defer closeAsync(op)
	done, err := wait(ctx, op, "RequestAccessAsync")
	if e, ok := err.(*hresultError); ok {
		return e.hr == eAccessDenied
	}
	if !done {
		return false
	}
	var st int32
	if hr := call(op, slotAsyncGetResults, uintptr(unsafe.Pointer(&st))); failed(hr) {
		return false
	}
	return st == accessDenied
}

// windowsTime is a Windows DateTime (100 ns ticks since 1601-01-01 UTC) as
// a time.Time.
func windowsTime(ticks int64) time.Time {
	const unixEpoch = 116444736000000000 // 1970-01-01 in ticks
	d := ticks - unixEpoch
	return time.Unix(d/1e7, (d%1e7)*100)
}

// fixOf reads a Geoposition.
func fixOf(pos unsafe.Pointer) (Fix, error) {
	c, hr := getObject(pos, slotGetCoordinate)
	if failed(hr) || c == nil {
		return Fix{}, &hresultError{"Geoposition.Coordinate", hr}
	}
	defer release(c)
	var f Fix
	if f.Latitude, hr = getDouble(c, slotLatitude); failed(hr) {
		return Fix{}, &hresultError{"Geocoordinate.Latitude", hr}
	}
	if f.Longitude, hr = getDouble(c, slotLongitude); failed(hr) {
		return Fix{}, &hresultError{"Geocoordinate.Longitude", hr}
	}
	if a, hr := getDouble(c, slotAccuracy); !failed(hr) && a > 0 {
		f.Accuracy = a
	}
	// A position from Wi-Fi or an IP address has an altitude of 0 and no
	// altitude accuracy: an altitude counts only with its accuracy.
	if alt, ok := getOptional(c, slotAltitude); ok && !math.IsNaN(alt) {
		if a, ok := getOptional(c, slotAltitudeAccuracy); ok && a > 0 {
			f.Altitude, f.AltitudeAccuracy, f.HasAltitude = alt, a, true
		}
	}
	if s, ok := getOptional(c, slotSpeed); ok && !math.IsNaN(s) && s >= 0 {
		f.Speed, f.HasSpeed = s, true
	}
	// A NaN heading is a device that does not know where it heads (it is
	// standing still, say).
	if h, ok := getOptional(c, slotHeading); ok && !math.IsNaN(h) {
		f.Course, f.HasCourse = h, true
	}
	var ts int64
	if hr := call(c, slotTimestamp, uintptr(unsafe.Pointer(&ts))); !failed(hr) && ts != 0 {
		f.Time = windowsTime(ts)
	}
	return f, nil
}

// position asks the Geolocator once. ok is false when ctx ended first.
func position(ctx context.Context, g unsafe.Pointer) (f Fix, ok bool, err error) {
	op, hr := getObject(g, slotGetGeopositionAsync)
	if failed(hr) || op == nil {
		return Fix{}, false, statusError(g, &hresultError{"GetGeopositionAsync", hr})
	}
	defer release(op)
	defer closeAsync(op)
	done, err := wait(ctx, op, "GetGeopositionAsync")
	if err != nil {
		return Fix{}, false, statusError(g, err)
	}
	if !done {
		return Fix{}, false, nil
	}
	pos, hr := getObject(op, slotAsyncGetResults)
	if failed(hr) || pos == nil {
		return Fix{}, false, statusError(g, &hresultError{"GetGeopositionAsync: GetResults", hr})
	}
	defer release(pos)
	f, err = fixOf(pos)
	return f, err == nil, err
}

// statusError explains a failure by the Geolocator's status where it can:
// a location service that is off, or missing, or a program not allowed.
func statusError(g unsafe.Pointer, err error) error {
	if e, ok := err.(*hresultError); ok && e.hr == eAccessDenied {
		return ErrDenied
	}
	var st int32
	if hr := call(g, slotGetLocationStatus, uintptr(unsafe.Pointer(&st))); !failed(hr) {
		switch st {
		case statusDisabled:
			return ErrDenied
		case statusNotAvailable:
			return ErrUnavailable
		}
	}
	return err
}

func watch(ctx context.Context, o options, f func(Fix)) error {
	if err := modCombase.Load(); err != nil {
		return ErrUnsupported // Windows before 8: no WinRT
	}
	// The objects are free-threaded (MTA), but the thread that initialized
	// the runtime is the one that must uninitialize it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r, _, _ := procRoInitialize.Call(roInitMultithreaded)
	switch hr := uint32(r); hr {
	case sOK, sFalse:
		defer procRoUninitialize.Call()
	case rpcEChangedMode:
		// The thread is a single-threaded apartment already; it will do.
	default:
		return &hresultError{"RoInitialize", hr}
	}

	class, err := hstring(geolocatorClass)
	if err != nil {
		return err
	}
	defer procWindowsDeleteString.Call(class)

	if requestAccess(ctx, class) {
		return ErrDenied
	}
	if ctx.Err() != nil {
		return nil
	}

	var insp unsafe.Pointer
	r, _, _ = procRoActivateInstance.Call(class, uintptr(unsafe.Pointer(&insp)))
	if hr := uint32(r); failed(hr) || insp == nil {
		if hr == eAccessDenied {
			return ErrDenied
		}
		return &hresultError{"RoActivateInstance", hr}
	}
	defer release(insp)
	g, hr := queryInterface(insp, &iidIGeolocator)
	if failed(hr) || g == nil {
		return &hresultError{"IGeolocator", hr}
	}
	defer release(g)

	acc := uintptr(accuracyHigh)
	if o.accuracy == Coarse {
		acc = accuracyDefault
	}
	if hr := call(g, slotPutDesiredAccuracy, acc); failed(hr) {
		return statusError(g, &hresultError{"DesiredAccuracy", hr})
	}

	interval := o.interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	var (
		last Fix
		sent bool
	)
	for {
		fx, ok, err := position(ctx, g)
		if err != nil {
			return err
		}
		if !ok {
			return nil // ctx ended
		}
		if !sent || moved(last, fx) {
			last, sent = fx, true
			f(fx)
		}
		t := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// moved tells a fix from the last one: anything but the time, which is new
// whenever Windows measures again where the computer has not moved.
func moved(last, f Fix) bool {
	last.Time, f.Time = time.Time{}, time.Time{}
	return last != f
}
