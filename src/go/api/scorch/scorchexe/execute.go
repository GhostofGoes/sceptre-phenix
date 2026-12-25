package scorchexe

import (
	"context"
	"fmt"
	"slices"

	"github.com/hashicorp/go-multierror"

	"phenix/api/scorch/scorchmd"
	"phenix/app"
	"phenix/types"
	ifaces "phenix/types/interfaces"
	"phenix/util/mm"
	"phenix/util/tap"
)

// SetRunStatus sets, in memory only, the SCORCH status that exp has while it
// executes run: the scorch app runs, with run as its run ID. The components
// of the run get this status on stdin.
func SetRunStatus(exp *types.Experiment, run int) {
	setRunStatus(exp.Status, run)
}

func setRunStatus(status ifaces.ExperimentStatus, run int) {
	status.SetAppRunning("scorch", true)
	status.SetAppStatus("scorch", scorchmd.ScorchStatus{RunID: run}) //nolint:exhaustruct // partial initialization
}

// Execute runs run of exp, whose stored status records the run until it has
// returned.
func Execute(ctx context.Context, exp *types.Experiment, run int) error {
	if !slices.ContainsFunc(exp.Apps(), func(a ifaces.ScenarioApp) bool { return a.Name() == "scorch" }) {
		return fmt.Errorf("experiment %s doesn't include a Scorch configuration", exp.Metadata.Name)
	}

	if !exp.Running() {
		return fmt.Errorf("experiment %s is not running", exp.Metadata.Name)
	}

	if exp.Status.AppRunning()["scorch"] {
		return ErrAlreadyRunning
	}

	// The flag of exp can be older than the stored one, so the store decides:
	// one update checks the flag and sets it.
	claimed := false

	err := exp.UpdateStatus(func(s ifaces.ExperimentStatus) {
		if claimed = !s.AppRunning()["scorch"]; claimed {
			setRunStatus(s, run)
		}
	})
	if err != nil {
		return fmt.Errorf("error updating store with experiment %s: %w", exp.Metadata.Name, err)
	}

	if !claimed {
		return ErrAlreadyRunning
	}

	scorch := app.GetApp("scorch")
	_ = scorch.Init()

	var errs error

	if err := scorch.Running(SetRunID(ctx, run), exp); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("running Scorch for experiment %s: %w", exp.Metadata.Name, err))
	}

	if err := ClearRun(exp); err != nil {
		errs = multierror.Append(errs, err)
	}

	return errs
}

// RecordRun records in the stored status of exp that it executes run.
func RecordRun(exp *types.Experiment, run int) error {
	if err := exp.UpdateStatus(func(s ifaces.ExperimentStatus) { setRunStatus(s, run) }); err != nil {
		return fmt.Errorf("recording Scorch run %d of experiment %s: %w", run, exp.Metadata.Name, err)
	}

	return nil
}

// ClearRun deletes the host taps that the run of exp left, and clears the run
// from the stored status. It keeps the rest of the stored status, which the
// components of the run, or an experiment stop, can have changed.
func ClearRun(exp *types.Experiment) error {
	var errs error

	_ = exp.Reload() // the components store the taps they create

	var status scorchmd.ScorchStatus
	if err := exp.Status.ParseAppStatus("scorch", &status); err == nil {
		for name, tp := range status.Taps {
			tp.Init(exp.Spec.DefaultBridge(), tap.Experiment(exp.Metadata.Name))

			if err := tp.Delete(mm.Headnode()); err != nil {
				errs = multierror.Append(errs, fmt.Errorf("cleaning up remaining scorch tap %s: %w", name, err))
			}
		}
	}

	err := exp.UpdateStatus(func(s ifaces.ExperimentStatus) {
		s.SetAppRunning("scorch", false)
		s.SetAppStatus("scorch", nil)
	})
	if err != nil {
		errs = multierror.Append(errs, fmt.Errorf("error updating store with experiment %s: %w", exp.Metadata.Name, err))
	}

	return errs
}
