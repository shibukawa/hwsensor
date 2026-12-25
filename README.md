# hwsensor

The computer's sensors from Go, without cgo, through each operating system's
own API. For now it has one sensor: where the computer is.

| Platform | Backend | How it is reached |
| --- | --- | --- |
| macOS | Core Location | `CLLocationManager` and a delegate class registered at run time, through [purego](https://github.com/ebitengine/purego)'s Objective-C runtime |
| Linux | GeoClue 2 | the system bus, with a small D-Bus client of the module's own (`internal/dbus`): no library |
| Windows x64 / ARM64 | Windows.Devices.Geolocation | `Geolocator` through `RoActivateInstance` and raw COM vtable calls (`golang.org/x/sys/windows`) |

`CGO_ENABLED=0 go build` works everywhere and the module cross-compiles from
one machine, like its siblings [hwcamera](https://github.com/shibukawa/hwcamera)
(cameras and microphones) and [hwmediacodec](https://github.com/shibukawa/hwmediacodec)
(hardware video codecs). It depends only on purego and `golang.org/x/sys`.

## Location

```go
import "github.com/shibukawa/hwsensor/location"

// Once:
f, err := location.Current(ctx)
fmt.Println(f.Latitude, f.Longitude, f.Accuracy) // degrees, degrees, meters

// As it moves, until ctx ends:
err = location.Watch(ctx, func(f location.Fix) { ... })
```

A `Fix` has the latitude and longitude (WGS 84), the horizontal accuracy in
meters, and the altitude, speed, course and time where the system knows them
(`HasAltitude`, `HasSpeed`, `HasCourse`). Options:

- `WithAccuracy(location.Coarse)` asks for the city, not the meter.
- `WithAppID("org.example.App")` names the program to GeoClue, by its desktop file.
- `WithInterval(d)` sets how often Windows is asked (2 s by default).

`Watch` returns `ErrDenied` when the user or a setting does not allow it,
`ErrUnavailable` when the service is off or missing (no GeoClue, Location
Services off), and `ErrUnsupported` on other systems.

### Permission

Each system asks the user before it tells a program where the computer is:

- **macOS** asks for the program that is responsible for the process (an
  app, or the terminal that runs a tool), and only if that program's
  Info.plist has `NSLocationUsageDescription` and
  `NSLocationWhenInUseUsageDescription`. A bare command-line tool is told no
  without a question: put an Info.plist in its binary (its `__TEXT,__info_plist`
  section), or run it from an app that has one.
- **Linux**: GeoClue asks through the desktop's agent (GNOME's, KDE's), for
  the desktop file that `WithAppID` names (the executable's name by
  default). Without an agent (an SSH session, no desktop), GeoClue answers
  only the programs that its configuration (`/etc/geoclue/geoclue.conf`)
  marks `system=true`, and keeps the others waiting: `Current` ends with its
  context, with an error that says so.
- **Windows** asks desktop programs nothing: they follow Settings > Privacy &
  security > Location ("Let desktop apps access your location").

## Command

```sh
go install github.com/shibukawa/hwsensor/cmd/hwsensor@latest
hwsensor location            # where the computer is, once
hwsensor location -watch     # and as it moves, until Ctrl-C
hwsensor location -coarse    # to the city
```

## Tests

`go test ./...` runs everywhere. On Linux, the GeoClue tests start a bus of
their own with a fake GeoClue (`location/testdata/fake_geoclue.py`), if
`dbus-daemon` and Python's `dbus` and `gi` are there (Debian:
`dbus-daemon python3-dbus python3-gi`). On macOS and Windows, a test asks
the real service and takes a fix, a refusal or a timeout.

## License

Apache License 2.0
