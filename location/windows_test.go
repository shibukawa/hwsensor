//go:build windows

package location

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestCurrent runs the whole path on a Windows machine. A machine without a
// location (a CI runner, a setting that says no) passes too: it only logs
// what it got.
func TestCurrent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f, err := Current(ctx, WithAccuracy(Coarse))
	switch {
	case err == nil:
		t.Logf("fix: %+v", f)
	case errors.Is(err, ErrDenied):
		t.Log("denied: location access is off for desktop apps")
	case errors.Is(err, ErrUnavailable):
		t.Log("unavailable: no location service")
	case errors.Is(err, context.DeadlineExceeded):
		t.Log("timeout: no fix in 10 s")
	default:
		t.Fatal(err)
	}
}

func TestWindowsTime(t *testing.T) {
	// 2000-01-01T00:00:00Z in Windows ticks.
	got := windowsTime(125911584000000000).UTC()
	if want := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
