package scorch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"phenix/api/scorch/scorchexe"
	"phenix/api/scorch/scorchmd"
	"phenix/app"
	"phenix/store/storetest"
	"phenix/types"
	v1 "phenix/types/version/v1"
)

// storedRecord returns the record of the SCORCH run in the status that the
// store has for exp, or nil when it has none.
func storedRecord(t *testing.T, exp *types.Experiment) *scorchmd.ScorchStatus {
	t.Helper()

	stored := *exp
	if err := stored.Reload(); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}

	if stored.Status.AppStatus()[appName] == nil {
		return nil
	}

	status := new(scorchmd.ScorchStatus)
	if err := stored.Status.ParseAppStatus(appName, status); err != nil {
		t.Fatalf("ParseAppStatus(scorch) error = %v", err)
	}

	return status
}

// The running stage of the app framework (phenix experiment trigger, or
// runPeriodically) executes run 0. The components then find the record of the
// run, a cancel finds the run, and the record is gone after the run.
//
//nolint:paralleltest // replaces the store, minimega and the components
func TestRunningForTheFrameworkRecordsTheRun(t *testing.T) {
	storetest.UseBolt(t)
	useMinimega(t, nil)

	exp, calls := scorchExperiment(t)
	exp.Status = new(v1.ExperimentStatus)
	builtinStore(t, exp)

	const name = "scorch-test"

	update, _ := recordDoneUpdates()

	var during *scorchmd.ScorchStatus

	original := components["test-recorder"]
	components["test-recorder"] = func() Component {
		if status := storedRecord(t, exp); status != nil {
			during = status
		}

		if !scorchexe.Executing(name, 0) {
			t.Error("during the run, run 0 is not registered as executing")
		}

		return original()
	}

	if err := newScorch(update).Running(context.Background(), exp); err != nil {
		t.Fatalf("Running() without a run ID error = %v", err)
	}

	if diff := cmp.Diff([]Action{ActionConfigure, ActionStart, ActionStop, ActionCleanup}, *calls); diff != "" {
		t.Errorf("Running() stages mismatch (-want +got):\n%s", diff)
	}

	if during == nil || during.RunID != 0 {
		t.Errorf("SCORCH status during the run = %+v, want the record of run 0", during)
	}

	if after := storedRecord(t, exp); after != nil || scorchexe.Executing(name, 0) {
		t.Errorf("SCORCH status after the run = %+v, executing %t; want no record and no run", after, scorchexe.Executing(name, 0))
	}
}

// The app framework does not start a run while another one executes.
//
//nolint:paralleltest // replaces the components
func TestRunningForTheFrameworkRefusesASecondRun(t *testing.T) {
	exp, calls := scorchExperiment(t)
	update, _ := recordDoneUpdates()

	_, finished, err := scorchexe.Register(context.Background(), exp.Metadata.Name, 3)
	if err != nil {
		t.Fatalf("Register(run 3) error = %v", err)
	}

	defer finished()

	err = newScorch(update).Running(context.Background(), exp)
	if !errors.Is(err, app.ErrAlreadyRunning) || len(*calls) != 0 {
		t.Errorf("Running() while run 3 executes: error = %v after stages %v, want %v before any stage",
			err, *calls, app.ErrAlreadyRunning)
	}
}

// harvestWatcher is a recorder that cancels the run in its start stage, and
// notes in its stop stage whether Filebeat, which writes ended when it stops,
// still runs.
type harvestWatcher struct {
	recorder

	cancel  context.CancelFunc
	ended   string
	stopped *bool
}

func (w harvestWatcher) Start(context.Context) error {
	w.cancel()

	return context.Canceled
}

func (w harvestWatcher) Stop(context.Context) error {
	time.Sleep(300 * time.Millisecond) // a signal of the cancel would have arrived

	_, err := os.Stat(w.ended)
	*w.stopped = err == nil

	return nil
}

// Filebeat outlives a cancel of the run, so that it ships what the stop and
// cleanup stages write.
//
//nolint:paralleltest // replaces package state
func TestFilebeatOutlivesACancel(t *testing.T) {
	useMinimega(t, nil)

	exp, calls := scorchExperiment(t)
	appFilebeat(exp, map[string]any{"filebeat.inputs": []any{map[string]any{"type": "log"}}})
	appUseShell(t, true, false)

	var (
		ended   = filepath.Join(t.TempDir(), "ended")
		stopped bool
	)

	// it runs a little longer than its startup delay and the stop stage
	appFakeFilebeat(t, "#!/bin/sh", "trap 'touch "+ended+"; exit 0' INT\nsleep 3 & wait")

	ctx, cancel := context.WithCancel(scorchexe.SetRunID(context.Background(), 0))
	defer cancel()

	components["test-recorder"] = func() Component {
		return harvestWatcher{recorder: recorder{calls: calls}, cancel: cancel, ended: ended, stopped: &stopped}
	}

	update, _ := recordDoneUpdates()

	if err := newScorch(update).Running(ctx, exp); !scorchexe.Canceled(err) {
		t.Errorf("Running() of a canceled run error = %v, want the cancel", err)
	}

	if !slices.Contains(*calls, ActionCleanup) || stopped {
		t.Errorf("stages %v, Filebeat stopped before the stop stage: %t; want the cleanup stage, and Filebeat running",
			*calls, stopped)
	}
}

// A tap component without the record of its run in the experiment status, which
// it could not add the tap to, creates no tap.
//
//nolint:paralleltest // replaces minimega
func TestTapNeedsTheRunRecord(t *testing.T) {
	fake := useBuiltinTapMM(t, nil)

	var c Tap

	_ = c.Init(Experiment(*builtinExperiment()), Name("tap1"), Type("tap"),
		Metadata(scorchmd.ComponentMetadata{"bridge": "phenix", "vlan": "LAN", "ip": "10.10.0.210/24"}))

	if err := c.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "missing status for app scorch") {
		t.Errorf("Tap.Start() error = %v, want a missing status", err)
	}

	if fake.calls != 0 {
		t.Errorf("Tap.Start() ran %d tap commands, want 0", fake.calls)
	}
}

// The experiment stop hook drops the record of a run, and nothing else, from
// the stored status.
//
//nolint:paralleltest // replaces the store
func TestDropRunRecord(t *testing.T) {
	storetest.UseBolt(t)

	exp := builtinExperiment("scorch", "soh")
	exp.Status.SetAppStatus("soh", map[string]any{"initialized": true})
	exp.Status.SetAppStatus(appName, scorchmd.ScorchStatus{RunID: 2, Taps: nil})
	builtinStore(t, exp)

	dropRunRecord("missing") // logs the error only

	for _, what := range []string{"with a record", "without one"} {
		dropRunRecord("exp")

		if err := exp.Reload(); err != nil {
			t.Fatalf("Reload() error = %v", err)
		}

		body, err := json.Marshal(exp.Status.AppStatus())
		if err != nil {
			t.Fatalf("Marshal(app status) error = %v", err)
		}

		if want := `{"soh":{"initialized":true}}`; string(body) != want {
			t.Errorf("app status after dropRunRecord() %s = %s, want %s", what, body, want)
		}
	}
}
