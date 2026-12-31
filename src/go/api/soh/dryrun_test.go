package soh

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"phenix/app"
	"phenix/store"
	"phenix/types"
	"phenix/util/mm"
)

// dryRunMM is a minimega double whose every method panics, so a call reaching
// it fails the test.
type dryRunMM struct {
	mm.MM
}

// dryRunExperiment returns a dry run experiment whose soh app has the C2
// timeout c2Timeout.
func dryRunExperiment(t *testing.T, c2Timeout string) *types.Experiment {
	t.Helper()

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "soh-dry"},
		Spec: map[string]any{
			"experimentName": "soh-dry",
			"scenario": map[string]any{
				"apps": []map[string]any{{"name": "soh", "metadata": map[string]any{"c2Timeout": c2Timeout}}},
			},
		},
		Status: map[string]any{"startTime": "2026-10-18T00:00:00Z-DRYRUN"},
	})
	if err != nil {
		t.Fatalf("decoding experiment: %v", err)
	}

	return exp
}

// TestSOHLeavesMinimegaAloneInADryRun checks that the cleanup and running
// stages of a dry run send minimega nothing, since minimega would create the
// experiment's namespace for their commands.
func TestSOHLeavesMinimegaAloneInADryRun(t *testing.T) {
	original := mm.DefaultMM

	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	mm.DefaultMM = dryRunMM{} //nolint:reassign // install test double

	exp := dryRunExperiment(t, "1s")
	s := newSOH()

	if err := s.Init(app.DryRun(true)); err != nil {
		t.Fatalf("Init: %v", err)
	}

	stages := []struct {
		name string
		run  func(context.Context, *types.Experiment) error
	}{
		{"cleanup", s.Cleanup},
		{"running", s.Running},
	}

	for _, stage := range stages {
		done := make(chan error, 1)

		go func() {
			defer func() {
				if r := recover(); r != nil {
					done <- fmt.Errorf("reached minimega: %v", r)
				}
			}()

			done <- stage.run(context.Background(), exp)
		}()

		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the %s stage of a dry run: %v", stage.name, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("the %s stage of a dry run still runs its checks after 10s", stage.name)
		}
	}
}

// TestSOHRunningDecodesMetadataInADryRun checks that the running stage of a dry
// run still refuses bad soh metadata, and logs that it skips the checks.
func TestSOHRunningDecodesMetadataInADryRun(t *testing.T) {
	original := mm.DefaultMM

	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	mm.DefaultMM = dryRunMM{} //nolint:reassign // install test double

	const skipMsg = "skipping SoH checks since this is a dry run"

	for name, tc := range map[string]struct {
		c2Timeout string
		wantErr   bool
		wantLogs  int
	}{
		"valid metadata":   {c2Timeout: "1s", wantLogs: 1},
		"invalid metadata": {c2Timeout: "soon", wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSOH()

			if err := s.Init(app.DryRun(true)); err != nil {
				t.Fatalf("Init: %v", err)
			}

			ctx, logs := jsonLogs(t)

			err := s.Running(ctx, dryRunExperiment(t, tc.c2Timeout))
			if (err != nil) != tc.wantErr {
				t.Errorf("Running() with c2Timeout %q error = %v, want error %t", tc.c2Timeout, err, tc.wantErr)
			}

			var got int

			dec := json.NewDecoder(logs)

			for dec.More() {
				var record map[string]any
				if err := dec.Decode(&record); err != nil {
					t.Fatalf("decoding soh log record: %v", err)
				}

				if record[slog.LevelKey] == slog.LevelInfo.String() && record[slog.MessageKey] == skipMsg {
					got++
				}
			}

			if got != tc.wantLogs {
				t.Errorf("Running() logged %q %d times, want %d", skipMsg, got, tc.wantLogs)
			}
		})
	}
}
