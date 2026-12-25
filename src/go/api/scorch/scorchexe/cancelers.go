package scorchexe

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrAlreadyRunning is the refusal of a run while another SCORCH run of the
// experiment executes.
var ErrAlreadyRunning = errors.New("the Scorch app is currently already running")

// execution is a run that Register registered and that has not returned.
type execution struct {
	run    int
	cancel context.CancelFunc
	done   chan struct{} // closed once the run has returned
}

var (
	executionsMu sync.Mutex //nolint:gochecknoglobals // global lock

	// executions holds, for each experiment, the run of it that executes in
	// this process, if any.
	executions = make(map[string]*execution) //nolint:gochecknoglobals // global state
)

// Register records that run of experiment exp is about to execute in this
// process. It returns the run's context, which Cancel and CancelExperiment
// cancel, and the function to call once the run has returned. It refuses with
// ErrAlreadyRunning while a registered run of the experiment has not returned,
// such as a canceled run whose stop stage still executes.
func Register(ctx context.Context, exp string, run int) (context.Context, func(), error) {
	executionsMu.Lock()
	defer executionsMu.Unlock()

	if _, ok := executions[exp]; ok {
		return nil, nil, ErrAlreadyRunning
	}

	ctx, cancel := context.WithCancel(ctx)
	e := &execution{run: run, cancel: cancel, done: make(chan struct{})}
	executions[exp] = e

	finished := sync.OnceFunc(func() {
		cancel()

		executionsMu.Lock()
		defer executionsMu.Unlock()

		delete(executions, exp)
		close(e.done)
	})

	return ctx, finished, nil
}

// Executing reports whether this process executes run of experiment exp.
func Executing(exp string, run int) bool {
	executionsMu.Lock()
	defer executionsMu.Unlock()

	e, ok := executions[exp]

	return ok && e.run == run
}

// ExecutingRuns returns the runs of experiment exp that this process
// executes: at most one, and none is an empty slice.
func ExecutingRuns(exp string) []int {
	executionsMu.Lock()
	defer executionsMu.Unlock()

	if e, ok := executions[exp]; ok {
		return []int{e.run}
	}

	return []int{}
}

// Cancel cancels run of experiment exp if this process executes it, and
// reports whether it does. The run still executes its stop and cleanup stages.
func Cancel(exp string, run int) bool {
	executionsMu.Lock()
	defer executionsMu.Unlock()

	e, ok := executions[exp]
	if !ok || e.run != run {
		return false
	}

	e.cancel()

	return true
}

// CancelExperiment cancels the run of experiment exp that this process
// executes, if any, and waits up to timeout for it to return, so that its stop
// and cleanup stages execute while the VMs of the experiment still exist. It
// returns an error that names the run when the run has not returned by then.
func CancelExperiment(exp string, timeout time.Duration) error {
	executionsMu.Lock()
	e := executions[exp]
	executionsMu.Unlock()

	if e == nil {
		return nil
	}

	e.cancel()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-e.done:
		return nil
	case <-timer.C:
		return fmt.Errorf("run %d of experiment %s still executes %v after it was canceled", e.run, exp, timeout)
	}
}
