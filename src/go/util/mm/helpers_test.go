package mm

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp/cmpopts"

	"phenix/util/common"
	"phenix/util/mm/mmtest"
)

//nolint:gochecknoglobals // cmp options shared by the package's tests
var (
	// ignoreRaw compares received commands by namespace and base alone.
	ignoreRaw = cmpopts.IgnoreFields(mmtest.Command{}, "Raw")
	// sortCommands compares received commands regardless of their order.
	sortCommands = cmpopts.SortSlices(func(a, b mmtest.Command) bool { return a.Base < b.Base })
)

// useFakeMinimega points mmcli at the fake minimega (see mmtest.Use), with
// nothing remembered about the cluster from earlier tests.
func useFakeMinimega(t *testing.T, handle mmtest.Handler) func() []mmtest.Command {
	t.Helper()

	received := mmtest.Use(t, handle)

	ForgetCluster()
	t.Cleanup(ForgetCluster)

	return received
}

// startMinimega has mmcli.Started find a command socket made at the given
// time, as if minimega had started then, or none for a zero time. It works on
// a stand-in for the socket: the fake minimega has no socket file.
func startMinimega(t *testing.T, at time.Time) {
	t.Helper()

	// The fake's folder is a relative path (an abstract socket's name).
	socket := filepath.Join(common.MinimegaBase, "minimega")
	if filepath.IsAbs(socket) {
		t.Fatalf("the fake minimega's socket is %s, want a relative path", socket)
	}

	t.Chdir(t.TempDir())

	if at.IsZero() {
		return
	}

	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatalf("making the stand-in for minimega's socket: %v", err)
	}

	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatalf("making the stand-in for minimega's socket: %v", err)
	}

	if err := os.Chtimes(socket, at, at); err != nil {
		t.Fatalf("making the stand-in for minimega's socket: %v", err)
	}
}
