package util

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestParseMounts(t *testing.T) {
	t.Parallel()

	const data = `127.0.0.1 /phenix/mounts/exp/vm1 9p rw,relatime,trans=tcp,port=40125 0 0
/dev/nbd2p1 /tmp/minimega/dstImg123\040x ext4 rw 0 0
short /line

`

	want := []Mount{
		{Device: "127.0.0.1", Path: "/phenix/mounts/exp/vm1", Type: "9p"},
		{Device: "/dev/nbd2p1", Path: "/tmp/minimega/dstImg123 x", Type: "ext4"},
	}
	if diff := cmp.Diff(want, ParseMounts(data)); diff != "" {
		t.Errorf("ParseMounts() mismatch (-want +got):\n%s", diff)
	}
}
