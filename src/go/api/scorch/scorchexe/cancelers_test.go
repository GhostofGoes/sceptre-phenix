package scorchexe

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// register registers run of exp and ends it with the test.
func register(t *testing.T, exp string, run int) (context.Context, func()) {
	t.Helper()

	ctx, finished, err := Register(context.Background(), exp, run)
	if err != nil {
		t.Fatalf("Register(%s, %d) error = %v", exp, run, err)
	}

	t.Cleanup(finished)

	return ctx, finished
}

// A registered run executes until its finish function is called, also after a
// cancel, and only then can another run of the experiment register. Cancel ends
// the context of the run it names only.
func TestRegisterAndCancel(t *testing.T) {
	t.Parallel()

	const exp = "register-and-cancel"

	if diff := cmp.Diff([]int{}, ExecutingRuns(exp)); diff != "" {
		t.Errorf("ExecutingRuns() without a run mismatch (-want +got):\n%s", diff)
	}

	ctx, finished := register(t, exp, 2)

	if Cancel(exp, 1) || Cancel(exp+"-other", 2) || ctx.Err() != nil {
		t.Errorf("Cancel() of another run reported one or ended run 2 (context error %v)", ctx.Err())
	}

	if !Cancel(exp, 2) || !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("after Cancel(run 2), context error = %v, want %v", ctx.Err(), context.Canceled)
	}

	if diff := cmp.Diff([]int{2}, ExecutingRuns(exp)); diff != "" || !Executing(exp, 2) || Executing(exp, 1) {
		t.Errorf("after Cancel(run 2), it does not execute until it finishes: ExecutingRuns() mismatch (-want +got):\n%s", diff)
	}

	if _, _, err := Register(context.Background(), exp, 3); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("Register(run 3) while run 2 ends: error = %v, want %v", err, ErrAlreadyRunning)
	}

	finished()

	later, _ := register(t, exp, 3)

	finished() // a second call does not end the later run

	if Executing(exp, 2) || !Executing(exp, 3) || later.Err() != nil {
		t.Errorf("after run 2 finished, ExecutingRuns() = %v and run 3's context error = %v, want run 3 to execute",
			ExecutingRuns(exp), later.Err())
	}
}

// CancelExperiment cancels the run of the experiment only, and returns once the
// run has finished, or an error that names the run when the run does not finish
// in time.
func TestCancelExperiment(t *testing.T) {
	t.Parallel()

	const exp = "cancel-experiment"

	if err := CancelExperiment(exp, 0); err != nil {
		t.Errorf("CancelExperiment() without a run: error = %v, want nil", err)
	}

	ctx, finished := register(t, exp, 4)
	other, _ := register(t, exp+"-other", 4)

	var tornDown atomic.Bool

	go func() {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		tornDown.Store(true)
		finished()
	}()

	if err := CancelExperiment(exp, time.Minute); err != nil || !tornDown.Load() {
		t.Errorf("CancelExperiment() error = %v with the run finished %t, want nil once it finished", err, tornDown.Load())
	}

	if other.Err() != nil {
		t.Errorf("CancelExperiment() ended the run of another experiment")
	}

	stuck, _ := register(t, exp, 5)

	err := CancelExperiment(exp, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "run 5 of experiment "+exp) || stuck.Err() == nil {
		t.Errorf(
			"CancelExperiment() of a run that does not finish: error = %v, context error = %v; want an error naming run 5, and the run canceled",
			err,
			stuck.Err(),
		)
	}
}

// Of several runs of an experiment that start at the same time, one registers.
func TestRegisterConcurrently(t *testing.T) {
	t.Parallel()

	var (
		wg         sync.WaitGroup
		registered atomic.Int32
	)

	for run := range 50 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, _, err := Register(context.Background(), "register-concurrently", run%2); err == nil {
				registered.Add(1)
			}
		}()
	}

	wg.Wait()

	if n := registered.Load(); n != 1 {
		t.Errorf("%d of 50 runs that started together registered, want 1", n)
	}
}
