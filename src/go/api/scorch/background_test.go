package scorch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"phenix/api/scorch/scorchmd"
)

// backgroundStages returns the "<stage> <component>" of each background stage
// that nothing has ended.
func backgroundStages() []string {
	backgroundedMu.Lock()
	defer backgroundedMu.Unlock()

	var stages []string

	for key, tasks := range backgrounded {
		for range tasks {
			stages = append(stages, string(key.stage)+" "+key.component)
		}
	}

	slices.Sort(stages)

	return stages
}

// stageComponent installs the user component type "stages", whose stages write
// "<stage> <component> <loop>" to a file. The start stage of a component runs
// in one of these ways, by the start of its name:
//
//   - "sleep": until SIGTERM, which it acts on half a second later
//   - "die": until SIGTERM kills it
//   - "fail": it exits 3 at once
//   - "hang": until SIGTERM, in the stop and cleanup stages as well
//
// The stop stage of a "badstop" component exits 4. It returns the lines that
// the stages have written.
func stageComponent(t *testing.T) func() []string {
	t.Helper()

	dir := t.TempDir()
	file := filepath.Join(dir, "stages")

	script := `#!/bin/sh
/bin/cat > /dev/null
say() { echo "$*" >> ` + file + `; }
forever() { i=0; while [ $i -lt 600 ]; do /bin/sleep 0.05; i=$((i+1)); done; }
stage="$1 $2 $4"
case "$1 $2" in
"start sleep"*) trap '/bin/sleep 0.5; say "$stage" terminated; exit 0' TERM; say "$stage"; forever ;;
*" hang"*) trap 'say "$stage" terminated; exit 0' TERM; say "$stage"; forever ;;
"start die"*|"start badstop"*) say "$stage"; forever ;;
"start fail"*) say "$stage"; exit 3 ;;
"stop badstop"*) say "$stage"; exit 4 ;;
*) say "$stage" ;;
esac
`

	if err := os.WriteFile(filepath.Join(dir, "phenix-scorch-component-stages"), []byte(script), 0o700); err != nil {
		t.Fatalf("writing the stages component: %v", err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() []string {
		body, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("reading what the stages wrote: %v", err)
		}

		return strings.FieldsFunc(string(body), func(r rune) bool { return r == '\n' })
	}
}

// stageSpecs returns the specs of the named components of type "stages", those
// in background in the background, and of "wait", a pause that gives the
// background stages before it the time to begin.
func stageSpecs(background []string, names ...string) scorchmd.ComponentSpecMap {
	specs := scorchmd.ComponentSpecMap{
		"wait": {Name: "wait", Type: "pause", Metadata: scorchmd.ComponentMetadata{"duration": "500ms"}},
	}

	for _, name := range names {
		specs[name] = scorchmd.ComponentSpec{Name: name, Type: "stages", Background: slices.Contains(background, name)}
	}

	return specs
}

// A stop stage ends the background start stage of its component, and waits
// until the start stage has acted on SIGTERM.
//
//nolint:paralleltest // sets PATH
func TestStopWaitsForTheBackgroundStage(t *testing.T) {
	stages := stageComponent(t)

	err := executor(
		context.Background(),
		stageSpecs([]string{"sleep1"}, "sleep1"),
		&scorchmd.Loop{Start: []string{"sleep1", "wait"}, Stop: []string{"sleep1"}},
		Experiment(*builtinExperiment()),
	)
	if err != nil {
		t.Errorf("executor() error = %v, want nil", err)
	}

	if diff := cmp.Diff([]string{"start sleep1 0", "start sleep1 0 terminated", "stop sleep1 0"}, stages()); diff != "" {
		t.Errorf("stages mismatch (-want +got):\n%s", diff)
	}
}

// A background stage that fails on its own fails the run, with or without a
// stop stage that ends it. One that SIGTERM ends does not.
//
//nolint:paralleltest // sets PATH
func TestBackgroundStageFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		component string
		stop      []string
		wantErr   string
	}{
		"fails, stopped":     {component: "fail1", stop: []string{"fail1"}, wantErr: "background start stage of component fail1 failed"},
		"fails, not stopped": {component: "fail1", wantErr: "background start stage of component fail1 failed"},
		"killed by its stop": {component: "die1", stop: []string{"die1"}},
	} {
		t.Run(name, func(t *testing.T) {
			stageComponent(t)

			err := executor(
				context.Background(),
				stageSpecs([]string{tc.component}, tc.component),
				&scorchmd.Loop{Start: []string{tc.component, "wait"}, Stop: tc.stop},
				Experiment(*builtinExperiment()),
			)

			if tc.wantErr == "" && err != nil {
				t.Errorf("executor() error = %v, want nil", err)
			}

			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("executor() error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// A loop ends the background stages that it started and that no stop stage
// ended, and only those: the stages of the loop around it go on until that loop
// ends them. A component that a stage lists twice has both of its stages ended.
//
//nolint:paralleltest // sets PATH
func TestLoopEndsItsBackgroundStages(t *testing.T) {
	const sleep, begun, ended = "sleep1", "start sleep1 ", " terminated"

	for name, tc := range map[string]struct {
		loop *scorchmd.Loop
		want []string
	}{
		"no stop stage": {
			loop: &scorchmd.Loop{
				Start: []string{sleep, "wait"},
				Loop:  &scorchmd.Loop{Count: 1, Start: []string{sleep, "wait"}},
				Stop:  []string{"echo"},
			},
			want: []string{begun + "0", begun + "1", begun + "1" + ended, "stop echo 0", begun + "0" + ended},
		},
		"stop stage in both loops": {
			loop: &scorchmd.Loop{
				Start: []string{sleep, "wait"},
				Loop:  &scorchmd.Loop{Count: 1, Start: []string{sleep, "wait"}, Stop: []string{sleep}},
				Stop:  []string{sleep},
			},
			want: []string{
				begun + "0", begun + "1", begun + "1" + ended, "stop sleep1 1", begun + "0" + ended, "stop sleep1 0",
			},
		},
		"stop stage of the inner loop only": {
			loop: &scorchmd.Loop{
				Start: []string{sleep, "wait"},
				Loop:  &scorchmd.Loop{Count: 1, Stop: []string{sleep}},
			},
			want: []string{begun + "0", "stop sleep1 1", begun + "0" + ended},
		},
		"component listed twice": {
			loop: &scorchmd.Loop{Start: []string{sleep, "wait", sleep, "wait"}, Stop: []string{sleep}},
			want: []string{begun + "0", begun + "0", begun + "0" + ended, begun + "0" + ended, "stop sleep1 0"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			stages := stageComponent(t)

			err := executor(
				context.Background(), stageSpecs([]string{sleep}, sleep, "echo"), tc.loop, Experiment(*builtinExperiment()),
			)
			if err != nil {
				t.Errorf("executor() error = %v, want nil", err)
			}

			if diff := cmp.Diff(tc.want, stages()); diff != "" {
				t.Errorf("stages mismatch (-want +got):\n%s", diff)
			}

			if left := backgroundStages(); len(left) != 0 {
				t.Errorf("background stages after the run = %v, want none", left)
			}
		})
	}
}

// Only the stop and cleanup stages end a background stage, and only the start
// or configure stage of the same component, run, loop and count.
//
//nolint:paralleltest // other tests list every background stage
func TestHandleBackgrounded(t *testing.T) {
	opts := NewOptions(Experiment(*builtinExperiment()), Name("bg"), RunID(1), CurrentLoop(2), LoopCount(3))

	untilEnded := func(ctx context.Context) error {
		<-ctx.Done()

		return ctx.Err()
	}

	runInBackground(context.Background(), ActionConfigure, opts, untilEnded)
	runInBackground(context.Background(), ActionStart, opts, untilEnded)

	other := func(change func(*Options)) Options {
		o := opts
		change(&o)

		return o
	}

	for _, tc := range []struct {
		name  string
		stage Action
		opts  Options
		want  bool
	}{
		{"configure", ActionConfigure, opts, false},
		{"start", ActionStart, opts, false},
		{"done", ActionDone, opts, false},
		{"loop", ActionLoop, opts, false},
		{"unknown stage", "other", opts, false},
		{"stop of another component", ActionStop, other(func(o *Options) { o.Name = "bg2" }), false},
		{"stop of another run", ActionStop, other(func(o *Options) { o.Run = 0 }), false},
		{"stop of another loop", ActionStop, other(func(o *Options) { o.Loop = 1 }), false},
		{"stop of another count", ActionStop, other(func(o *Options) { o.Count = 2 }), false},
		{"stop", ActionStop, opts, true},
		{"cleanup", ActionCleanup, opts, true},
		{"stop again", ActionStop, opts, false},
		{"cleanup again", ActionCleanup, opts, false},
	} {
		if got, err := handleBackgrounded(context.Background(), tc.stage, tc.opts); got != tc.want || err != nil {
			t.Errorf("handleBackgrounded(%s) = %t, %v, want %t, nil", tc.name, got, err, tc.want)
		}
	}
}

// A stage that does not end is an error once the context of the stage that ends
// it runs out.
//
//nolint:paralleltest // other tests list every background stage
func TestBackgroundStageThatDoesNotEnd(t *testing.T) {
	opts := NewOptions(Experiment(*builtinExperiment()), Name("stuck"))
	release := make(chan struct{})

	t.Cleanup(func() { close(release) })

	runInBackground(context.Background(), ActionStart, opts, func(context.Context) error {
		<-release

		return nil
	})

	ctx, cancel := context.WithCancelCause(context.Background())
	outOfTime := errors.New("out of time")
	cancel(outOfTime)

	ended, err := handleBackgrounded(ctx, ActionStop, opts)
	if diff := cmp.Diff(outOfTime, err, cmpopts.EquateErrors()); diff != "" || !ended {
		t.Errorf("handleBackgrounded() of a stage that does not end = %t, error mismatch (-want +got):\n%s", ended, diff)
	}
}

// The runs of several experiments use background stages at the same time.
//
//nolint:paralleltest // other tests list every background stage
func TestBackgroundStagesOfConcurrentRuns(t *testing.T) {
	var wg sync.WaitGroup

	for i := range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			exp := builtinExperiment()
			exp.Spec.SetExperimentName(fmt.Sprintf("exp-%d", i))

			opts := NewOptions(Experiment(*exp), Name("bg"))

			for range 50 {
				runInBackground(context.Background(), ActionStart, opts, func(ctx context.Context) error {
					<-ctx.Done()

					return nil
				})

				if ended, err := handleBackgrounded(context.Background(), ActionStop, opts); !ended || err != nil {
					t.Errorf("handleBackgrounded(exp-%d) = %t, %v, want true, nil", i, ended, err)
				}
			}
		}()
	}

	wg.Wait()
}
