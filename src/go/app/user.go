package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"phenix/scheduler"
	"phenix/types"
	ifaces "phenix/types/interfaces"
	v1 "phenix/types/version/v1"
	"phenix/util"
	"phenix/util/common"
	"phenix/util/plog"
	"phenix/util/shell"
)

const (
	ExitSchedule int = 101
)

var (
	UserAppPrefix      = "phenix-app-" //nolint:gochecknoglobals // global constant
	ErrUserAppNotFound = errors.New("user app not found")
)

type UserApp struct {
	options Options
}

func (u *UserApp) Init(opts ...Option) error {
	u.options = NewOptions(opts...)

	return nil
}

func (u UserApp) Name() string {
	return u.options.Name
}

func (u UserApp) Configure(ctx context.Context, exp *types.Experiment) error {
	err := u.shellOut(ctx, ActionConfigure, exp)
	if err != nil {
		return fmt.Errorf("running user app: %w", err)
	}

	return nil
}

func (u UserApp) PreStart(ctx context.Context, exp *types.Experiment) error {
	err := u.shellOut(ctx, ActionPreStart, exp)
	if err != nil {
		return fmt.Errorf("running user app: %w", err)
	}

	return nil
}

func (u UserApp) PostLaunch(ctx context.Context, exp *types.Experiment) error {
	err := u.shellOut(ctx, ActionPostLaunch, exp)
	if err != nil {
		return fmt.Errorf("running user app: %w", err)
	}

	return nil
}

func (u UserApp) PostStart(ctx context.Context, exp *types.Experiment) error {
	err := u.shellOut(ctx, ActionPostStart, exp)
	if err != nil {
		return fmt.Errorf("running user app: %w", err)
	}

	return nil
}

func (u UserApp) Running(ctx context.Context, exp *types.Experiment) error {
	err := u.shellOut(ctx, ActionRunning, exp)
	if err != nil {
		return fmt.Errorf("running user app: %w", err)
	}

	// The caller of the running stage stores only the running flag, because apps
	// such as soh store their own status while they run.
	status, ok := exp.Status.AppStatus()[u.options.Name]
	if !ok {
		return nil
	}

	stored := *exp // UpdateStatus replaces the status of stored, not of exp

	err = stored.UpdateStatus(func(s ifaces.ExperimentStatus) { s.SetAppStatus(u.options.Name, status) })
	if err != nil {
		return fmt.Errorf("storing the status of user app %s: %w", u.options.Name, err)
	}

	return nil
}

func (u UserApp) Cleanup(ctx context.Context, exp *types.Experiment) error {
	err := u.shellOut(ctx, ActionCleanup, exp)
	if err != nil {
		return fmt.Errorf("running user app: %w", err)
	}

	return nil
}

func (u UserApp) shellOut(ctx context.Context, action Action, exp *types.Experiment) error {
	cmdName := UserAppPrefix + u.options.Name

	if !shell.CommandExists(cmdName) {
		return fmt.Errorf(
			"external user app %s does not exist in your path: %w",
			cmdName,
			ErrUserAppNotFound,
		)
	}

	if err := populateStageRuntime(ctx, exp); err != nil {
		return err
	}

	data, err := json.Marshal(exp)
	if err != nil {
		return fmt.Errorf("marshaling experiment to JSON: %w", err)
	}

	stderrChan := make(chan []byte)
	go plog.ProcessStderrLogs(
		stderrChan,
		plog.TypePhenixApp,
		"app",
		u.options.Name,
		"action",
		action,
		"exp",
		exp.Metadata.Name,
	)

	opts := []shell.Option{
		shell.Command(cmdName),
		shell.Args(string(action)),
		shell.Stdin(data),
		shell.SplitBytes(),
		shell.Env(
			"PHENIX_DIR="+common.PhenixBase,
			"PHENIX_FILES_DIR="+exp.FilesDir(),
			"PHENIX_LOG_LEVEL="+util.GetEnv("PHENIX_LOG_LEVEL", "DEBUG"),
			"PHENIX_LOG_FILE=stderr",
			"PHENIX_DRYRUN="+strconv.FormatBool(u.options.DryRun),
			"PHENIX_STORE_ENDPOINT="+common.StoreEndpoint,
			// The suffixes core trims from host names to tell the headnode.
			"PHENIX_HOSTNAME_SUFFIXES="+common.HostnameSuffixes,
		),
		shell.StreamStderr(stderrChan),
	}

	stdOut, _, err := shell.ExecCommand(ctx, opts...)
	if err != nil {
		var exitErr *exec.ExitError

		// The user app returned a non-zero exit status, so see if it matches any of
		// our special exit codes and handle accordingly.
		if errors.As(err, &exitErr) && exitErr.ExitCode() == ExitSchedule {
			sched := strings.TrimSpace(string(stdOut))

			warnings, err := scheduler.Schedule(ctx, sched, exp.Spec)
			if err != nil {
				return fmt.Errorf("scheduling experiment with %s: %w", sched, err)
			}

			for _, warning := range warnings {
				plog.Warn(plog.TypeSystem, "schedule warning", "exp", exp.Spec.ExperimentName(), "algorithm", sched,
					"warning", warning)
			}

			return u.shellOut(ctx, action, exp)
		}

		return fmt.Errorf("user app %s command %s failed: %w", u.options.Name, cmdName, err)
	}

	// If we make it to this point, then the user app exited with a 0 exit code.
	// If the user app didn't make any modifications, then we don't require it to
	// output an experiment config. So, if there's nothing on STDOUT then just
	// return immediately without error.
	if len(stdOut) == 0 {
		return nil
	}

	result := types.NewExperiment(exp.Metadata)

	if err := json.Unmarshal(stdOut, &result); err != nil {
		return fmt.Errorf("unmarshaling experiment from JSON: %w", err)
	}

	return u.adoptResult(action, exp, result)
}

// adoptResult takes into exp what the app's stage may change of the
// experiment it returned.
func (u UserApp) adoptResult(action Action, exp, result *types.Experiment) error {
	switch action {
	case ActionConfigure, ActionPreStart:
		if err := checkInjections(result.Spec); err != nil {
			return fmt.Errorf("user app %s returned an experiment phenix refuses: %w", u.options.Name, err)
		}

		exp.SetSpec(result.Spec)
	case ActionPostLaunch, ActionPostStart, ActionRunning:
		if metadata, ok := result.Status.AppStatus()[u.options.Name]; ok {
			exp.Status.SetAppStatus(u.options.Name, metadata)
		}
	case ActionCleanup:
		// Nothing renders the spec of a stopping experiment, and failing here
		// would skip the cleanup of every app after this one; the next
		// configure or start refuses the spec instead.
		if err := checkInjections(result.Spec); err != nil {
			plog.Warn(
				plog.TypePhenixApp,
				"user app returned an experiment the next configure or start refuses",
				"app", u.options.Name, "exp", exp.Metadata.Name, "err", err,
			)
		}

		exp.SetSpec(result.Spec)

		if metadata, ok := result.Status.AppStatus()[u.options.Name]; ok {
			exp.Status.SetAppStatus(u.options.Name, metadata)
		}
	}

	return nil
}

// checkInjections refuses an experiment spec a user app returned when a node
// minimega launches has an injection, a deletion or an advanced setting
// phenix refuses, such as an injection that names no source, which the
// minimega script would render as the experiment's base directory. External
// nodes are never injected into or launched.
func checkInjections(spec ifaces.ExperimentSpec) error {
	if spec == nil {
		return nil
	}

	for _, node := range spec.Topology().Nodes() {
		if node.External() {
			continue
		}

		if err := v1.CheckInjections(node.Injections()); err != nil {
			return fmt.Errorf("node %s: %w", node.General().Hostname(), err)
		}

		if err := v1.CheckDeletions(node.Deletions()); err != nil {
			return fmt.Errorf("node %s: %w", node.General().Hostname(), err)
		}

		if err := v1.CheckAdvanced(node.Advanced()); err != nil {
			return fmt.Errorf("node %s: %w", node.General().Hostname(), err)
		}
	}

	return nil
}
