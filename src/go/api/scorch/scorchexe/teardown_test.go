package scorchexe

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/hashicorp/go-multierror"
)

// Canceled tells the error of a run that only its cancel ended from that of a
// run whose stop or cleanup stage then failed.
func TestCanceled(t *testing.T) {
	t.Parallel()

	var (
		stopFailed = errors.New("stop component qos1: exit status 1")
		canceled   = fmt.Errorf("start component wait120: %w", context.Canceled)
	)

	// as a run collects them: in the errors of a loop, in those of the run
	run := func(errs ...error) error {
		loop := fmt.Errorf("executing Scorch for run 0, count 0: %w", multierror.Append(nil, errs...))

		return fmt.Errorf("running Scorch for experiment exp: %w", multierror.Append(nil, loop))
	}

	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":                  {nil, false},
		"cancel":               {context.Canceled, true},
		"wrapped cancel":       {canceled, true},
		"failure":              {stopFailed, false},
		"deadline":             {context.DeadlineExceeded, false},
		"canceled run":         {run(canceled, canceled), true},
		"failed after cancel":  {run(canceled, stopFailed), false},
		"joined with a cancel": {errors.Join(canceled, stopFailed), false},
		"no errors":            {&multierror.Error{}, false},
	} {
		if got := Canceled(tc.err); got != tc.want {
			t.Errorf("Canceled(%s) = %t, want %t", name, got, tc.want)
		}
	}
}
