package vm_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"phenix/api/experiment"
	"phenix/api/vm"
	"phenix/util/freshness"
	"phenix/util/mm"
)

// observingMM is a minimega that also reports how its VM info was read.
type observingMM struct {
	fakeMM

	obs freshness.Observation
}

func (m *observingMM) GetVMInfoObserved(...mm.Option) (mm.VMs, freshness.Observation) {
	return m.vms, m.obs
}

func vmNames(vms []mm.VM) []string {
	names := make([]string, len(vms))
	for i, v := range vms {
		names[i] = v.Name
	}

	return names
}

// When minimega fails to answer for a running experiment, its VMs are listed
// as configured, not dropped as undeployed, and the failure is reported.
//
//nolint:paralleltest // replaces the store and minimega
func TestListForObservedKeepsConfiguredVMsWhenUnknown(t *testing.T) {
	useExperiment(t, startTime, vmNode("a"), vmNode("b"))

	exp, err := experiment.Get(testExp)
	if err != nil {
		t.Fatalf("experiment.Get(%q) error = %v", testExp, err)
	}

	at := time.Now()
	unknown := freshness.Observation{At: at, Known: false, Err: errors.New("compute1: timed out")}
	fake := &observingMM{fakeMM: fakeMM{vms: mm.VMs{runningVM("a")}}, obs: unknown}

	original := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	mm.DefaultMM = fake //nolint:reassign // install test double

	vms, obs := vm.ListForObserved(t.Context(), exp)
	if diff := cmp.Diff(unknown, obs, cmpopts.EquateErrors()); diff != "" {
		t.Errorf("ListForObserved(%s) observation mismatch (-want +got):\n%s", testExp, diff)
	}

	if diff := cmp.Diff([]string{"a", "b"}, vmNames(vms)); diff != "" {
		t.Fatalf("ListForObserved(%s) VM names mismatch (-want +got):\n%s", testExp, diff)
	}

	if !vms[0].Running {
		t.Errorf("ListForObserved(%s) a.Running = false, want true", testExp)
	}

	if vms[1].Running || vms[1].State != "" {
		t.Errorf("ListForObserved(%s) b Running, State = %t, %q; want false, \"\"", testExp, vms[1].Running, vms[1].State)
	}

	// a known answer drops the VM minimega does not run, as not deployed
	fake.obs = freshness.Observed(at)

	vms, _ = vm.ListForObserved(t.Context(), exp)
	if diff := cmp.Diff([]string{"a"}, vmNames(vms)); diff != "" {
		t.Errorf("ListForObserved(%s) with a known answer VM names mismatch (-want +got):\n%s", testExp, diff)
	}
}

// List returns minimega's failure for a running experiment, so its VMs do not
// read as not running. The VMs come with it when minimega reported some.
//
//nolint:paralleltest // replaces the store and minimega
func TestListReportsMinimegaFailures(t *testing.T) {
	down := errors.New("unable to dial")

	a := runningVM("a")
	a.Captures = []mm.Capture{{VM: "a", Interface: 0, Filepath: "/p/a.pcap"}}

	tests := []struct {
		name        string
		startTime   string
		reported    mm.VMs // beside the failure
		wantVMs     []string
		wantErr     error // nil for none
		wantPartial bool
	}{
		{name: "minimega reports no VMs", startTime: startTime, wantErr: down},
		{
			name: "minimega reports some VMs", startTime: startTime, reported: mm.VMs{a},
			wantVMs: []string{"a", "b"}, wantErr: down, wantPartial: true,
		},
		{name: "a stopped experiment does not need minimega", startTime: "", wantVMs: []string{"a", "b"}},
		{name: "a dry run does not need minimega", startTime: dryRunTime, wantVMs: []string{"a", "b"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			useExperiment(t, test.startTime, vmNode("a"), vmNode("b"))

			original := mm.DefaultMM
			t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

			//nolint:reassign // install test double
			mm.DefaultMM = &observingMM{
				fakeMM: fakeMM{vms: test.reported},
				obs:    freshness.Observation{At: time.Now(), Known: false, Err: down},
			}

			vms, err := vm.List(t.Context(), testExp)
			if !errors.Is(err, test.wantErr) {
				t.Errorf("List(%q) error = %v, want %v", testExp, err, test.wantErr)
			}

			if prefix := "getting VMs of " + testExp + " from minimega: "; err != nil && !strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("List(%q) error = %q, want it to start with %q", testExp, err, prefix)
			}

			if got := errors.Is(err, vm.ErrPartialList); got != test.wantPartial {
				t.Errorf("List(%q) error = %v, wraps ErrPartialList = %t, want %t", testExp, err, got, test.wantPartial)
			}

			if diff := cmp.Diff(test.wantVMs, vmNames(vms), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("List(%q) VM names mismatch (-want +got):\n%s", testExp, diff)
			}

			if test.startTime != startTime {
				return
			}

			// a filter and a capture change go on with a partial list
			want := map[string][]string{}
			if test.wantPartial {
				want = map[string][]string{"filter": {"a"}, "capture": {"a"}}
				test.wantErr = nil
			}

			got := map[string][]string{}

			names, err := vm.FilterVMs(t.Context(), testExp, "running")
			if !errors.Is(err, test.wantErr) {
				t.Errorf("FilterVMs(%q, running) error = %v, want %v", testExp, err, test.wantErr)
			}

			if names != nil {
				got["filter"] = names
			}

			capturing, err := vm.SubnetCaptureVMs(t.Context(), testExp, "", nil)
			if !errors.Is(err, test.wantErr) {
				t.Errorf("SubnetCaptureVMs(%q) error = %v, want %v", testExp, err, test.wantErr)
			}

			if capturing != nil {
				got["capture"] = vmNames(capturing)
			}

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("VMs of a filter and a capture change mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
