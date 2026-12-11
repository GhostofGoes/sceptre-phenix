package app

import (
	"errors"
	"testing"

	"phenix/store"

	ifaces "phenix/types/interfaces"
)

// TestExperimentStillStarted covers what ends an autotunnel wait that a stop
// in another process cannot cancel. A stop stores its stop marker before it
// clears the experiment's namespace, and clears the start time only at its end,
// so a wait that kept polling minimega in between would create the namespace
// again.
func TestExperimentStillStarted(t *testing.T) {
	stopMarker := ifaces.StopMarker{Since: "2026-10-19T00:05:00Z", PID: 4242, Host: "other-host"}

	for _, tc := range []struct {
		name     string
		start    string
		stopping ifaces.StopMarker
		getErr   error
		want     bool
	}{
		{name: "same start", start: autotunnelTestStart, want: true},
		{name: "stopped", start: ""},
		{name: "started again", start: "2026-10-19T01:00:00Z"},
		{name: "stop in progress", start: autotunnelTestStart, stopping: stopMarker},
		{name: "deleted", start: autotunnelTestStart, getErr: store.ErrNotExist},
		{name: "store cannot tell", start: autotunnelTestStart, getErr: errors.New("store is locked"), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exp := newAutotunnelExperiment(t, "8080")

			stored := installAutotunnelTestStore(t, exp)
			stored.start, stored.stopping, stored.getErr = tc.start, tc.stopping, tc.getErr

			if got := ExperimentStillStarted(exp.Metadata.Name, autotunnelTestStart); got != tc.want {
				t.Errorf("ExperimentStillStarted(%q, %q) = %v, want %v", exp.Metadata.Name, autotunnelTestStart, got, tc.want)
			}
		})
	}
}
