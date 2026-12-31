package vm_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/sandia-minimega/minimega/v2/pkg/minicli"

	"phenix/api/disk"
	"phenix/api/vm"
	"phenix/util/file"
	"phenix/util/mm"
	"phenix/util/mm/mmtest"
)

// snapshotFiles lists the cluster's snapshots. Any other file.ClusterFiles
// method panics through the nil embedded interface.
type snapshotFiles struct {
	file.ClusterFiles

	snapshots []string
}

func (f snapshotFiles) GetExperimentSnapshots(string) ([]string, error) {
	return f.snapshots, nil
}

func TestRestore(t *testing.T) {
	relaunch := []string{
		"vm info",
		"vm config clone vm1",
		"vm config uuid uuid-vm1",
		"vm config state exp/files/vm1__snap.state",
		"vm config disk exp/files/vm1__snap.hdd,writeback",
		"vm kill vm1",
		"vm flush vm1",
		"vm launch kvm vm1",
		"vm launch",
		"vm start vm1",
	}

	// the commands for the snapshot vm1__v1.2, for the snapshot of the longest name Snapshot takes, and for a VM whose
	// disk has an interface, with and without a cache mode
	var (
		long     = "vm1__" + strings.Repeat("a", 128)
		dotted   = make([]string, len(relaunch))
		longest  = make([]string, len(relaunch))
		virtio   = make([]string, len(relaunch))
		uncached = make([]string, len(relaunch))
	)

	for i, cmd := range relaunch {
		dotted[i] = strings.ReplaceAll(cmd, "vm1__snap", "vm1__v1.2")
		longest[i] = strings.ReplaceAll(cmd, "vm1__snap", long)
		virtio[i] = strings.ReplaceAll(cmd, ".hdd,writeback", ".hdd,virtio,writeback")
		uncached[i] = strings.ReplaceAll(cmd, ".hdd,writeback", ".hdd,virtio,none")
	}

	tests := []struct {
		name    string
		snap    string
		disks   []*minicli.Response // the answer to the VM's vm info
		flush   []*minicli.Response
		wantErr error
		want    []string // the commands sent to minimega
	}{
		{
			name: "relaunches the VM from its snapshot on whichever node runs it",
			snap: "vm1__snap.SNAP",
			flush: []*minicli.Response{
				{Host: "head"},
				{Host: "compute1", Error: "vm not found: vm1"},
			},
			want: relaunch,
		},
		{
			// QEMU exits when the memory state has another disk interface than the VM
			name: "keeps the interface of the VM's disk",
			snap: "vm1__snap",
			disks: []*minicli.Response{mmtest.Tabular("compute1", []string{"disks", "snapshot"},
				[]string{"/phenix/images/exp_vm1_snapshot,virtio", "true"})},
			want: virtio,
		},
		{
			name: "keeps the interface and the cache mode of the VM's disk",
			snap: "vm1__snap",
			disks: []*minicli.Response{mmtest.Tabular("compute1", []string{"disks", "snapshot"},
				[]string{"/phenix/images/exp_vm1_snapshot,virtio,none", "true"})},
			want: uncached,
		},
		{
			name: "rejects a disk it cannot read before it changes anything",
			snap: "vm1__snap",
			disks: []*minicli.Response{mmtest.Tabular("compute1", []string{"disks", "snapshot"},
				[]string{"/phenix/images/exp_vm1_snapshot,nvme", "true"})},
			wantErr: mm.ErrMalformedDiskSpec,
			want:    relaunch[:1],
		},
		{
			name: "stops at an error flushing the VM",
			snap: "vm1__snap.SNAP",
			flush: []*minicli.Response{
				{Host: "head", Error: "vm is busy"},
				{Host: "compute1", Error: "vm not found: vm1"},
			},
			wantErr: errAny,
			want:    relaunch[:7],
		},
		{
			name: "restores a snapshot whose name holds a dot, given as the list prints it",
			snap: "vm1__v1.2",
			flush: []*minicli.Response{
				{Host: "head"},
				{Host: "compute1", Error: "vm not found: vm1"},
			},
			want: dotted,
		},
		{
			// the name's limit holds without the "<vm>__" prefix that Snapshot adds
			name: "restores a snapshot whose name is the longest that Snapshot takes",
			snap: long,
			flush: []*minicli.Response{
				{Host: "head"},
				{Host: "compute1", Error: "vm not found: vm1"},
			},
			want: longest,
		},
		{
			name:    "rejects a snapshot the cluster does not have",
			snap:    "vm1__other.SNAP",
			wantErr: vm.ErrSnapshotNotFound,
		},
		{
			// QEMU reads the memory state with a shell command that holds the name
			name:    "rejects a snapshot whose name a shell would run before it sends anything",
			snap:    "vm1__a;reboot",
			wantErr: disk.ErrUnsafeName,
		},
		{
			name: "rejects a VM with more than one disk before it changes anything",
			snap: "vm1__snap",
			disks: []*minicli.Response{mmtest.Tabular("compute1", []string{"disks"},
				[]string{"/tmp/minimega/1/disk-0.qcow2,virtio /phenix/images/data.qc2,virtio"})},
			wantErr: vm.ErrMultipleDisks,
			want:    relaunch[:1],
		},
		{
			name: "rejects a VM whose snapshot flag is not set before it changes anything",
			snap: "vm1__snap",
			disks: []*minicli.Response{mmtest.Tabular("compute1", []string{"disks", "snapshot"},
				[]string{"/phenix/images/base.qc2,virtio", "false"})},
			wantErr: vm.ErrSnapshotDisabled,
			want:    relaunch[:1],
		},
		{
			name:    "stops at an error reading the VM's disks",
			snap:    "vm1__snap",
			disks:   []*minicli.Response{mmtest.Error("compute1", "minimega busy")},
			wantErr: errAny,
			want:    relaunch[:1],
		},
	}

	snapshots := []string{"vm1__snap", "vm2__snap", "vm1__a;reboot", "vm1__v1.2", long}

	originalFiles := file.DefaultClusterFiles
	file.DefaultClusterFiles = snapshotFiles{snapshots: snapshots} //nolint:reassign // install test double

	t.Cleanup(func() { file.DefaultClusterFiles = originalFiles }) //nolint:reassign // restore test double

	useMM(t, &fakeMM{vms: mm.VMs{{Name: "vm1", UUID: "uuid-vm1"}}})

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var (
				received func() []mmtest.Command
				other    sync.WaitGroup
				lockedAt = -1
			)

			// Once Restore clones the VM's config, a second VM config sequence waits for the lock
			// and records how many commands had been sent.
			received = mmtest.Use(t, func(cmd mmtest.Command) []*minicli.Response {
				switch {
				case cmd.Base == "vm info":
					return test.disks
				case strings.HasPrefix(cmd.Base, "vm flush "):
					return test.flush
				case strings.HasPrefix(cmd.Base, "vm config clone "):
					other.Add(1)

					go func() {
						defer other.Done()
						defer mm.LockVMConfig("exp")()

						lockedAt = len(received())
					}()
				}

				return nil
			})

			err := vm.Restore(t.Context(), "exp", "vm1", test.snap)

			if !errMatches(err, test.wantErr) {
				t.Errorf("Restore(%q, %q, %q) error = %v, want %v", "exp", "vm1", test.snap, err, test.wantErr)
			}

			other.Wait()

			sent := received()

			if diff := cmp.Diff(test.want, mmtest.Bases(sent), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("Restore(%q, %q, %q) minimega commands mismatch (-want +got):\n%s", "exp", "vm1", test.snap, diff)
			}

			for _, cmd := range sent {
				if cmd.Namespace != "exp" {
					t.Errorf("Restore(%q, %q, %q) sent %q in namespace %q, want %q",
						"exp", "vm1", test.snap, cmd.Base, cmd.Namespace, "exp")
				}
			}

			// no other VM config sequence runs in the namespace from the clone
			// until Restore returns
			if lockedAt >= 0 && lockedAt != len(sent) {
				t.Errorf("another VM config sequence locked namespace exp after %d of the %d commands Restore sent, want after all",
					lockedAt, len(sent))
			}
		})
	}
}
