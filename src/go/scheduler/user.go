package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	ifaces "phenix/types/interfaces"
	v1 "phenix/types/version/v1"
	"phenix/util/common"
	"phenix/util/mm"
	"phenix/util/plog"
	"phenix/util/shell"
)

var ErrUserSchedulerNotFound = errors.New("user scheduler not found")

type userScheduler struct {
	options Options
}

func (us *userScheduler) Init(opts ...Option) error {
	us.options = NewOptions(opts...)

	return nil
}

func (us userScheduler) Name() string {
	return us.options.Name
}

func (us userScheduler) Schedule(ctx context.Context, spec ifaces.ExperimentSpec) ([]string, error) {
	warnings, err := us.shellOut(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("running user scheduler: %w", err)
	}

	return warnings, nil
}

// UserInput returns the JSON that a user scheduler gets on stdin for spec: an
// object with spec, after prepareSpec, and the schedulable cluster hosts
// with their disk usage, sorted by name (hosts). The user scheduler run and
// phenix util scheduler-json both make it here, so they cannot differ. The
// host read gives up once ctx is done; it is the only minimega read.
func UserInput(ctx context.Context, spec ifaces.ExperimentSpec) ([]byte, error) {
	prepareSpec(spec)

	cluster, err := schedulableHosts(ctx, true)
	if err != nil {
		return nil, err
	}

	exp := struct {
		Spec  ifaces.ExperimentSpec `json:"spec"`
		Hosts mm.Hosts              `json:"hosts"`
	}{
		Spec:  spec,
		Hosts: cluster,
	}

	data, err := json.Marshal(exp)
	if err != nil {
		return nil, fmt.Errorf("marshaling experiment spec to JSON: %w", err)
	}

	return data, nil
}

// shellOut runs the user scheduler on spec and the cluster hosts, takes the
// schedules it answers, and returns the warnings it answers in a top-level
// warnings array; it ignores the rest of what it answers. ctx bounds the
// command.
func (us userScheduler) shellOut(ctx context.Context, spec ifaces.ExperimentSpec) ([]string, error) {
	cmdName := "phenix-scheduler-" + us.options.Name

	if !shell.CommandExists(cmdName) {
		return nil, fmt.Errorf(
			"external user scheduler %s does not exist in your path: %w",
			cmdName,
			ErrUserSchedulerNotFound,
		)
	}

	data, err := UserInput(ctx, spec)
	if err != nil {
		return nil, err
	}

	stderrChan := make(chan []byte)
	go plog.ProcessStderrLogs(
		stderrChan,
		plog.TypeSystem,
		"scheduler",
		us.options.Name,
		"exp",
		spec.ExperimentName(),
	)

	opts := []shell.Option{
		shell.Command(cmdName),
		shell.Stdin(data),
		shell.Env(
			"PHENIX_LOG_LEVEL=DEBUG",
			"PHENIX_LOG_FILE=stderr",
			"PHENIX_DIR="+common.PhenixBase,
		),
		shell.StreamStderr(stderrChan),
	}

	stdOut, _, err := shell.ExecCommand(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("user scheduler %s command %s failed: %w", us.options.Name, cmdName, err)
	}

	// decoded apart from spec, as decoding into exp would also change the rest of spec in place
	var answer struct {
		Spec struct {
			Schedules map[string]string `json:"schedules"`
		} `json:"spec"`
		Warnings []string `json:"warnings"`
	}

	if err := json.Unmarshal(stdOut, &answer); err != nil {
		return nil, fmt.Errorf("unmarshaling experiment spec from JSON: %w", err)
	}

	if err := checkSchedules(answer.Spec.Schedules); err != nil {
		return nil, fmt.Errorf("user scheduler %s answered a schedule phenix refuses: %w", us.options.Name, err)
	}

	maps.Copy(spec.Schedules(), answer.Spec.Schedules)

	return answer.Warnings, nil
}

// checkSchedules refuses the schedules a user scheduler answered as experiment
// validation (v1.ExperimentSpec.Init) refuses them: a host the minimega script
// cannot hold unquoted, or a node and host minimega would expand. The
// experiment API stores a schedule without that validation.
func checkSchedules(schedules map[string]string) error {
	for _, node := range slices.Sorted(maps.Keys(schedules)) {
		host := schedules[node]

		if err := v1.CheckScriptWord("schedule host of node "+node, host); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}

		if err := mm.ValidateUnexpanded(node + " " + host); err != nil {
			return fmt.Errorf("schedule of node %q: %w", node, err)
		}
	}

	return nil
}
