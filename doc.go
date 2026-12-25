// Package hwsensor reads the computer's sensors from Go, without cgo,
// through each operating system's own API. Its packages:
//
//   - location: where the computer is (Core Location on macOS, GeoClue on
//     Linux, Windows.Devices.Geolocation on Windows).
//
// CGO_ENABLED=0 builds work on every desktop system, and the module
// cross-compiles from one machine, like its siblings hwcamera (cameras and
// microphones) and hwmediacodec (hardware video codecs).
package hwsensor
