package scorch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"phenix/api/scorch/scorchexe"
)

// teardownTimeout bounds the stop and cleanup stages of a canceled run, from
// the cancel, at every loop level together.
var teardownTimeout = scorchexe.TeardownTimeout //nolint:gochecknoglobals // tests shorten it

// errTeardownExpired is the failure of the stop and cleanup stages that
// teardownTimeout ended.
var errTeardownExpired = errors.New("the stop and cleanup stages of the canceled run ran out of time")

type (
	teardownKey struct{}
	runKey      struct{}
)

// withTeardown returns ctx with the context that the stop and cleanup stages of
// the run get, unless ctx has one already, and a function that releases it. A
// cancel of ctx does not end that context at once, so those stages release what
// configure and start set up, but it ends teardownTimeout later, so that a
// component that hangs cannot hold the run.
func withTeardown(ctx context.Context) (context.Context, func()) {
	if _, ok := ctx.Value(teardownKey{}).(context.Context); ok {
		return ctx, func() {}
	}

	tctx, cancel := context.WithCancelCause(context.WithValue(context.WithoutCancel(ctx), runKey{}, ctx))

	var (
		mu       sync.Mutex
		released bool
		timer    *time.Timer
	)

	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()

		if !released {
			timer = time.AfterFunc(teardownTimeout, func() { cancel(errTeardownExpired) })
		}
	})

	release := func() {
		stop()

		mu.Lock()
		defer mu.Unlock()

		released = true

		if timer != nil {
			timer.Stop()
		}

		cancel(nil)
	}

	return context.WithValue(ctx, teardownKey{}, tctx), release
}

// teardownContext returns the context that the stop and cleanup stages of the
// run of ctx get.
func teardownContext(ctx context.Context) context.Context {
	if tctx, ok := ctx.Value(teardownKey{}).(context.Context); ok {
		return tctx
	}

	return context.WithoutCancel(ctx)
}

// runContext returns the context of the run that ctx, the context of a stop or
// cleanup stage, belongs to, which a cancel ends at once, or else ctx.
// Components that release nothing, such as pause and break, use it.
func runContext(ctx context.Context) context.Context {
	if rctx, ok := ctx.Value(runKey{}).(context.Context); ok {
		return rctx
	}

	return ctx
}

// markCanceled returns err as the error of ctx when ctx has ended, whatever the
// component reported, such as the exit status of a process that the cancel
// terminated.
func markCanceled(ctx context.Context, err error) error {
	if err == nil || ctx.Err() == nil || scorchexe.Canceled(err) {
		return err
	}

	// wraps the error of the context only, so that the result reads as a cancel
	return fmt.Errorf("%w: %v", ctx.Err(), err) //nolint:errorlint // see above
}

// teardownError returns err, the error of a stop or cleanup stage that ran with
// ctx, as a failure rather than a cancel when the time of ctx ran out.
func teardownError(ctx context.Context, err error) error {
	if err == nil || !errors.Is(context.Cause(ctx), errTeardownExpired) {
		return err
	}

	return fmt.Errorf("%w after %v: %v", errTeardownExpired, teardownTimeout, err) //nolint:errorlint // not a cancel
}
