//go:build darwin

package location

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestCurrent runs Core Location the whole way. A test binary has no
// Info.plist, so macOS says no, or nothing until the timeout (a CI runner
// without Location Services); a fix is fine too. It must not hang or crash.
func TestCurrent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f, err := Current(ctx, WithAccuracy(Coarse))
	switch {
	case err == nil:
		t.Logf("fix: %+v", f)
	case errors.Is(err, ErrDenied), errors.Is(err, ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		t.Logf("no fix: %v", err)
	default:
		t.Fatal(err)
	}
}
