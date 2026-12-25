package scorchexe

import (
	"context"
	"errors"
	"time"

	"github.com/hashicorp/go-multierror"
)

// TeardownTimeout bounds the stop and cleanup stages of a canceled run: from
// the cancel, they get this long in all, at every loop level. An experiment
// stop waits longer than this for the run it cancels, so the stages end before
// the stop kills the VMs and clears the minimega namespace.
const TeardownTimeout = 4 * time.Minute

// Canceled reports whether err says only that a run was canceled: every error
// it collects is, or wraps, [context.Canceled]. The error of a canceled run
// whose stop or cleanup stage then failed is not.
func Canceled(err error) bool {
	for {
		switch e := err.(type) { //nolint:errorlint // walks the tree of collected errors
		case nil:
			return false
		case *multierror.Error:
			return allCanceled(e.Errors)
		case interface{ Unwrap() []error }:
			return allCanceled(e.Unwrap())
		}

		next := errors.Unwrap(err)
		if next == nil {
			return errors.Is(err, context.Canceled)
		}

		err = next
	}
}

func allCanceled(errs []error) bool {
	for _, err := range errs {
		if !Canceled(err) {
			return false
		}
	}

	return len(errs) > 0
}
