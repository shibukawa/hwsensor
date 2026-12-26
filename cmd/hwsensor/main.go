// Command hwsensor shows what the computer's sensors say:
//
//	hwsensor location           # where the computer is, once
//	hwsensor location -watch    # and as it moves, until Ctrl-C
//	hwsensor location -coarse   # to the city
//
// On macOS the program that runs it (the terminal) must be allowed Location
// Services, and only apps whose Info.plist asks for them are: from a
// terminal it is told no (see the location package).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/shibukawa/hwsensor/location"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "location" {
		fmt.Fprintln(os.Stderr, "usage: hwsensor location [-watch] [-coarse] [-app ID] [-timeout D]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("location", flag.ExitOnError)
	watch := fs.Bool("watch", false, "go on as it moves, until Ctrl-C")
	coarse := fs.Bool("coarse", false, "to the city, not the meter")
	app := fs.String("app", "", "the desktop file's name, for GeoClue (Linux)")
	timeout := fs.Duration("timeout", 30*time.Second, "how long to wait for the first fix")
	fs.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	opts := []location.Option{location.WithAppID(*app)}
	if *coarse {
		opts = append(opts, location.WithAccuracy(location.Coarse))
	}
	if !*watch {
		ctx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		f, err := location.Current(ctx, opts...)
		if err != nil {
			fail(err)
		}
		print(f)
		return
	}
	if err := location.Watch(ctx, print, opts...); err != nil {
		fail(err)
	}
}

func print(f location.Fix) {
	s := fmt.Sprintf("%.6f, %.6f ±%.0f m", f.Latitude, f.Longitude, f.Accuracy)
	if f.HasAltitude {
		s += fmt.Sprintf(", %.0f m high", f.Altitude)
	}
	if f.HasSpeed {
		s += fmt.Sprintf(", %.1f m/s", f.Speed)
	}
	if f.HasCourse {
		s += fmt.Sprintf(" to %.0f°", f.Course)
	}
	if !f.Time.IsZero() {
		s += ", at " + f.Time.Local().Format(time.TimeOnly)
	}
	fmt.Println(s)
}

func fail(err error) {
	switch {
	case errors.Is(err, location.ErrDenied):
		fmt.Fprintln(os.Stderr, "hwsensor: not allowed to know where the computer is:", err)
	case err == context.DeadlineExceeded:
		fmt.Fprintln(os.Stderr, "hwsensor: no fix in time")
	case errors.Is(err, context.DeadlineExceeded):
		fmt.Fprintln(os.Stderr, "hwsensor: no fix in time:", err)
	default:
		fmt.Fprintln(os.Stderr, "hwsensor:", err)
	}
	os.Exit(1)
}
