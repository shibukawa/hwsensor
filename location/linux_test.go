//go:build linux

package location

import (
	"bufio"
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeGeoClue starts a bus of its own (dbus-daemon) with the fake GeoClue of
// testdata on it, as the system bus of this process. It needs dbus-daemon
// and python3 with dbus and gi (Debian: dbus-daemon python3-dbus
// python3-gi); without them the test is skipped.
func fakeGeoClue(t *testing.T, env ...string) (log string) {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("no dbus-daemon")
	}
	if exec.Command("python3", "-c", "import dbus, gi").Run() != nil {
		t.Skip("no python3 with dbus and gi")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "bus")
	conf := filepath.Join(dir, "bus.conf")
	os.WriteFile(conf, []byte(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig><type>system</type><listen>unix:path=`+sock+`</listen><auth>EXTERNAL</auth>
<policy context="default"><allow user="*"/><allow own="*"/><allow send_destination="*"/><allow eavesdrop="true"/></policy>
</busconfig>`), 0o644)
	bus := exec.Command("dbus-daemon", "--nofork", "--config-file="+conf)
	if err := bus.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bus.Process.Kill(); bus.Wait() })
	addr := "unix:path=" + sock
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	log = filepath.Join(dir, "geoclue.log")
	fake := exec.Command("python3", "testdata/fake_geoclue.py")
	fake.Env = append(append(os.Environ(), "DBUS_SYSTEM_BUS_ADDRESS="+addr, "FAKE_GEOCLUE_LOG="+log), env...)
	fake.Stderr = os.Stderr
	out, _ := fake.StdoutPipe()
	if err := fake.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fake.Process.Kill(); fake.Wait() })
	if l, err := bufio.NewReader(out).ReadString('\n'); err != nil || l != "ready\n" {
		t.Fatalf("the fake GeoClue: %q %v", l, err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", addr)
	return log
}

func TestGeoClue(t *testing.T) {
	log := fakeGeoClue(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f, err := Current(ctx, WithAppID("hwsensor-test"), WithAccuracy(Coarse))
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(f.Latitude-35.681236) > 1e-9 || math.Abs(f.Longitude-139.767125) > 1e-9 || f.Accuracy != 25 {
		t.Errorf("fix %+v", f)
	}
	if f.HasAltitude || f.HasSpeed || !f.HasCourse || f.Course != 90 {
		t.Errorf("unknowns: %+v", f)
	}
	if !f.Time.Equal(time.Unix(1766631845, 500000000)) {
		t.Errorf("time %v", f.Time)
	}
	time.Sleep(200 * time.Millisecond) // Stop, after Current returned
	b, _ := os.ReadFile(log)
	for _, want := range []string{"set DesktopId=hwsensor-test", "set RequestedAccuracyLevel=4", "start", "stop"} {
		if !strings.Contains(string(b), want+"\n") {
			t.Errorf("GeoClue was not told %q:\n%s", want, b)
		}
	}
}

func TestGeoClueDenied(t *testing.T) {
	fakeGeoClue(t, "FAKE_GEOCLUE_DENY=1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := Current(ctx); !errors.Is(err, ErrDenied) {
		t.Errorf("err %v, want ErrDenied", err)
	}
}

func TestGeoClueNoAgent(t *testing.T) {
	fakeGeoClue(t, "FAKE_GEOCLUE_NO_AGENT=1")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := Current(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "agent") {
		t.Errorf("err %v, want a deadline that names the agent", err)
	}
}

func TestNoGeoClue(t *testing.T) {
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path=/nonexistent/bus")
	if _, err := Current(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err %v, want ErrUnavailable", err)
	}
}
