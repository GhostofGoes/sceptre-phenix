package scorch

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"phenix/api/scorch/scorchexe"
	"phenix/api/scorch/scorchmd"
	"phenix/app"
	"phenix/util/polltest"
	scorchweb "phenix/web/scorch"
)

// executeTimeout is how long a canceled run has to return. It is much longer
// than the run needs, and much shorter than what the tests must not wait for.
const executeTimeout = 20 * time.Second

// executeAndCancel executes loop, and cancels it once a stage has written line.
func executeAndCancel(
	t *testing.T, stages func() []string, line string, specs scorchmd.ComponentSpecMap, loop *scorchmd.Loop,
) error {
	t.Helper()

	// as phenix ui executes a run, so a break opens a web terminal
	ctx, cancel := context.WithCancel(app.SetContextTriggerUI(context.Background()))
	defer cancel()

	done := make(chan error, 1)

	go func() { done <- executor(ctx, specs, loop, Experiment(*builtinExperiment())) }()

	polltest.Until(t, "a stage writes "+line, func() bool { return slices.Contains(stages(), line) })
	cancel()

	select {
	case err := <-done:
		return err
	case <-time.After(executeTimeout):
		t.Fatalf("executor() did not return within %v of a cancel", executeTimeout)

		return nil
	}
}

// setTeardownTimeout gives the stop and cleanup stages of a canceled run d.
func setTeardownTimeout(t *testing.T, d time.Duration) {
	t.Helper()

	original := teardownTimeout
	teardownTimeout = d

	t.Cleanup(func() { teardownTimeout = original })
}

// The stop and cleanup stages of a run execute after a cancel, and a failure of
// theirs is not taken for the cancel.
//
//nolint:paralleltest // sets PATH
func TestCanceledRunExecutesStopAndCleanup(t *testing.T) {
	for name, wantCanceled := range map[string]bool{"die1": true, "badstop1": false} {
		t.Run(name, func(t *testing.T) {
			stages := stageComponent(t)
			names := []string{name}

			err := executeAndCancel(
				t, stages, "start "+name+" 0", stageSpecs(nil, name), &scorchmd.Loop{Start: names, Stop: names, Cleanup: names},
			)
			if err == nil || scorchexe.Canceled(err) != wantCanceled {
				t.Errorf("executor() error = %v, want an error that is only the cancel: %t", err, wantCanceled)
			}

			want := []string{"start " + name + " 0", "stop " + name + " 0", "cleanup " + name + " 0"}
			if diff := cmp.Diff(want, stages()); diff != "" {
				t.Errorf("stages mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// A run canceled during its stop stage finishes the stage, and reports the
// cancel.
//
//nolint:paralleltest // sets PATH
func TestCancelDuringStop(t *testing.T) {
	setTeardownTimeout(t, time.Minute)

	stages := stageComponent(t)
	err := executeAndCancel(t, stages, "stop echo 0", stageSpecs(nil, "echo", "last"),
		&scorchmd.Loop{Stop: []string{"echo", "wait"}, Cleanup: []string{"last"}})
	if !scorchexe.Canceled(err) {
		t.Errorf("executor() error = %v, want the cancel", err)
	}

	if diff := cmp.Diff([]string{"stop echo 0", "cleanup last 0"}, stages()); diff != "" {
		t.Errorf("stages mismatch (-want +got):\n%s", diff)
	}
}

// The stop and cleanup stages of a canceled run have one time limit, at every
// loop level together. A stage that hangs is ended then, and that is a failure.
//
//nolint:paralleltest // sets PATH
func TestTeardownTimeout(t *testing.T) {
	setTeardownTimeout(t, time.Second)

	stages := stageComponent(t)
	specs := stageSpecs(nil, "echo", "hang1", "hang2")
	specs["wait"] = scorchmd.ComponentSpec{Name: "wait", Type: "pause", Metadata: scorchmd.ComponentMetadata{"duration": "1h"}}

	// the cancel ends the pause at once, so hang1 has all of the time
	err := executeAndCancel(t, stages, "start echo 1", specs, &scorchmd.Loop{
		Loop: &scorchmd.Loop{Count: 1, Start: []string{"echo", "wait"}, Stop: []string{"hang1"}},
		Stop: []string{"hang2"},
	})
	if !errors.Is(err, errTeardownExpired) || scorchexe.Canceled(err) {
		t.Errorf("executor() error = %v, want %v", err, errTeardownExpired)
	}

	// hang1 used the time up, so hang2 does not start
	if diff := cmp.Diff([]string{"start echo 1", "stop hang1 1", "stop hang1 1 terminated"}, stages()); diff != "" {
		t.Errorf("stages mismatch (-want +got):\n%s", diff)
	}
}

// A cancel ends a pause or a break in the stop and cleanup stages as well, so
// a canceled run opens no web terminal and waits for nobody.
//
//nolint:paralleltest // sets PATH
func TestCanceledRunSkipsPauseAndBreak(t *testing.T) {
	setTeardownTimeout(t, time.Minute)

	stages := stageComponent(t)
	specs := stageSpecs(nil, "die1")
	specs["wait"] = scorchmd.ComponentSpec{Name: "wait", Type: "pause", Metadata: scorchmd.ComponentMetadata{"duration": "1h"}}
	specs["brk"] = scorchmd.ComponentSpec{Name: "brk", Type: "break"}

	err := executeAndCancel(t, stages, "start die1 0", specs,
		&scorchmd.Loop{Start: []string{"die1"}, Stop: []string{"wait", "brk"}, Cleanup: []string{"brk", "wait"}})
	if !scorchexe.Canceled(err) {
		t.Errorf("executor() error = %v, want the cancel", err)
	}

	if terms, _ := scorchweb.GetExperimentTerminals("exp", -1); len(terms) != 0 {
		t.Errorf("web terminals after the canceled run = %v, want none", terms)
	}
}
