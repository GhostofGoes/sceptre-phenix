package shell

import (
	"testing"
	"time"
)

// WithKillDelay returns a Shell that waits d, not killDelay, before it sends
// SIGKILL and before it stops the read of the output.
func WithKillDelay(d time.Duration) Shell { //nolint:ireturn // the tests call it as a Shell
	return shell{killDelay: d}
}

// SetMaxLineSize sets the longest line that ExecCommand reads to n bytes until
// the test ends, so a test can pass the limit without a very large output.
func SetMaxLineSize(t *testing.T, n int) {
	t.Helper()

	original := maxLineSize
	t.Cleanup(func() { maxLineSize = original })

	maxLineSize = n
}
