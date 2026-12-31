package scorch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"phenix/util/plog"
	"phenix/web/scorch"
)

// backgroundStopTimeout bounds how long a stop or cleanup stage waits for the
// background stage that it ends. A user component gets SIGTERM, and SIGKILL 10
// seconds later (util/shell), so only a stage whose output a detached process
// holds open takes longer.
const backgroundStopTimeout = 30 * time.Second

var errBackgroundStopTimeout = fmt.Errorf("it did not exit within %v of being stopped", backgroundStopTimeout)

// backgroundTask is a configure or start stage of a component that runs in the
// background until the component's cleanup or stop stage ends it, or the loop
// that started it ends.
type backgroundTask struct {
	stage   Action
	options Options // the options the stage was started with

	cancel context.CancelFunc
	done   chan struct{} // closed once the stage has returned
	err    error         // why the stage failed before it was canceled; set before done is closed
}

// backgroundKey names background stages. It has the loop and count of the
// component, so that a nested loop that starts the same component does not
// replace the outer one.
type backgroundKey struct {
	exp              string
	run, loop, count int
	stage            Action
	component        string
}

var (
	backgroundedMu sync.Mutex //nolint:gochecknoglobals // global lock

	// backgrounded holds the background stages that nothing has ended. A stage
	// that lists a component twice has two under one key.
	backgrounded = make(map[backgroundKey][]*backgroundTask) //nolint:gochecknoglobals // global state
)

func newBackgroundKey(stage Action, o Options) backgroundKey {
	return backgroundKey{
		exp: o.Exp.Spec.ExperimentName(), run: o.Run, loop: o.Loop, count: o.Count, stage: stage, component: o.Name,
	}
}

// runInBackground runs stage of a component in a goroutine, with a context
// that the stage which ends it cancels.
func runInBackground(ctx context.Context, stage Action, options Options, run func(context.Context) error) {
	ctx, cancel := context.WithCancel(ctx)

	task := &backgroundTask{stage: stage, options: options, cancel: cancel, done: make(chan struct{}), err: nil}
	key := newBackgroundKey(stage, options)

	backgroundedMu.Lock()
	backgrounded[key] = append(backgrounded[key], task)
	backgroundedMu.Unlock()

	go func() {
		defer close(task.done)

		err := run(ctx)

		// A stage that ends once it is canceled did what it was asked. Only a
		// failure before that is the component's.
		if err == nil || ctx.Err() != nil {
			return
		}

		task.err = err

		plog.Error(
			plog.TypeScorch,
			"background component stage failed",
			"exp", key.exp,
			"component", options.Name,
			"stage", stage,
			"err", err,
		)

		task.updatePipeline(statusFailure)
	}()
}

// endTasks cancels the tasks and waits for them to end, up to
// backgroundStopTimeout in all and while ctx lasts, so that what they write as
// they stop is there before the run goes on. It returns the errors that they
// failed with before they were canceled.
func endTasks(ctx context.Context, tasks []*backgroundTask) error {
	for _, task := range tasks {
		task.cancel()
	}

	ctx, cancel := context.WithTimeoutCause(ctx, backgroundStopTimeout, errBackgroundStopTimeout)
	defer cancel()

	errs := make([]error, 0, len(tasks))

	for _, task := range tasks {
		errs = append(errs, task.wait(ctx))
	}

	return errors.Join(errs...)
}

// wait waits, while ctx lasts, for the canceled task to end. It returns the
// error that the task failed with before it was canceled.
func (t *backgroundTask) wait(ctx context.Context) error {
	what := fmt.Sprintf("background %s stage of component %s", t.stage, t.options.Name)

	select {
	case <-t.done:
	case <-ctx.Done():
		t.updatePipeline(statusFailure)

		return fmt.Errorf("%s: %w", what, context.Cause(ctx))
	}

	if t.err != nil {
		return fmt.Errorf("%s failed: %w", what, t.err)
	}

	t.updatePipeline(statusSuccess)

	return nil
}

func (t *backgroundTask) updatePipeline(status string) {
	update := scorch.ComponentUpdate{ //nolint:exhaustruct // partial update
		Exp:     t.options.Exp.Spec.ExperimentName(),
		Run:     t.options.Run,
		Loop:    t.options.Loop,
		Count:   t.options.Count,
		Stage:   string(t.stage),
		CmpType: t.options.Type,
		CmpName: t.options.Name,
		Status:  status,
	}

	_ = scorch.UpdatePipeline(update)
	scorch.UpdateComponent(update)
}

// handleBackgrounded ends the background start stage (for the stop stage) or
// configure stage (for the cleanup stage) of the component of options, if there
// is one, and waits for it while ctx lasts. It reports whether there was one,
// and returns the error that it failed with before it was ended.
func handleBackgrounded(ctx context.Context, stage Action, options Options) (bool, error) {
	var begun Action

	switch stage {
	case ActionStop:
		begun = ActionStart
	case ActionCleanup:
		begun = ActionConfigure
	case ActionConfigure, ActionStart, ActionDone, ActionLoop:
		return false, nil
	default:
		return false, nil
	}

	key := newBackgroundKey(begun, options)

	backgroundedMu.Lock()
	tasks, ok := backgrounded[key]
	delete(backgrounded, key)
	backgroundedMu.Unlock()

	if !ok {
		return false, nil
	}

	return true, endTasks(ctx, tasks)
}

// endBackgrounded ends the background stages of the run, loop and count of
// options that no stop or cleanup stage ended, so that none outlives the loop
// that started it, and waits for them while ctx lasts. It returns the errors
// that they failed with before they were ended.
func endBackgrounded(ctx context.Context, options Options) error {
	var left []*backgroundTask

	want := newBackgroundKey("", options)

	backgroundedMu.Lock()

	for key, tasks := range backgrounded {
		if key.exp == want.exp && key.run == want.run && key.loop == want.loop && key.count == want.count {
			left = append(left, tasks...)
			delete(backgrounded, key)
		}
	}

	backgroundedMu.Unlock()

	for _, task := range left {
		plog.Warn(
			plog.TypeScorch,
			"ending background component stage that no stop or cleanup stage ended",
			"exp", want.exp,
			"component", task.options.Name,
			"stage", task.stage,
		)
	}

	return endTasks(ctx, left)
}
