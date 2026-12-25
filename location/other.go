//go:build !darwin && !linux && !windows

package location

import "context"

func watch(context.Context, options, func(Fix)) error { return ErrUnsupported }
