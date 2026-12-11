package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"

	"phenix/util/notes"
)

// startupStatImage makes the startup app's image checks call stat until the
// test ends. It returns the file info of an image that exists.
func startupStatImage(t *testing.T, stat func(string) (os.FileInfo, error)) os.FileInfo {
	t.Helper()

	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatalf("stat of a test directory: %v", err)
	}

	original := statImage
	t.Cleanup(func() { statImage = original })

	statImage = stat

	return info
}

// startupPathError is the error [os.Stat] returns for name with errno.
func startupPathError(name string, errno syscall.Errno) error {
	return &fs.PathError{Op: "stat", Path: name, Err: errno}
}

// TestStartupImageCheck covers what the startup app does with each answer to
// its check of a node's disk image: a missing image marks the node
// do-not-boot, with the reason the app clears once the image is back, and an
// error that does not tell whether the image exists fails the start unless
// the node does not boot or minimega may still read the image.
func TestStartupImageCheck(t *testing.T) {
	const userReason = "kept down for maintenance"

	for _, tc := range []struct {
		name    string
		statErr syscall.Errno // 0 for an image that exists
		dnb     bool
		reason  string // the node's do-not-boot reason annotation, if any

		wantErr     bool
		wantDNB     bool
		wantReason  string
		wantWarning bool // a note warns that the image cannot be checked
	}{
		{name: "image exists"},
		{name: "image missing", statErr: syscall.ENOENT, wantDNB: true, wantReason: dnbReasonMissingImage},
		{name: "path through a file", statErr: syscall.ENOTDIR, wantDNB: true, wantReason: dnbReasonMissingImage},
		{name: "image missing, user's do-not-boot", statErr: syscall.ENOENT, dnb: true, wantDNB: true},
		{name: "permission denied", statErr: syscall.EACCES, wantWarning: true},
		{name: "other error", statErr: syscall.ENAMETOOLONG, wantErr: true},
		{name: "other error, do-not-boot", statErr: syscall.ENAMETOOLONG, dnb: true, wantDNB: true, wantWarning: true},
		{name: "image back", dnb: true, reason: dnbReasonMissingImage},
		{
			name: "image back, user's reason", dnb: true, reason: userReason,
			wantDNB: true, wantReason: userReason,
		},
		{
			name: "image unreadable after the app's do-not-boot", statErr: syscall.EACCES, dnb: true,
			reason: dnbReasonMissingImage, wantDNB: true, wantReason: dnbReasonMissingImage, wantWarning: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, true, 1)
			node.GeneralF.DoNotBootF = boolPtr(tc.dnb)

			if tc.reason != "" {
				node.AnnotationsF = map[string]any{DoNotBootReasonAnnotation: tc.reason}
			}

			var info os.FileInfo

			info = startupStatImage(t, func(name string) (os.FileInfo, error) {
				if tc.statErr != 0 {
					return nil, startupPathError(name, tc.statErr)
				}

				return info, nil
			})

			exp, mmDir := newStartupTestExperiment(t, node, nil)
			if err := os.MkdirAll(mmDir, 0o750); err != nil {
				t.Fatalf("creating minimega file directory: %v", err)
			}

			ctx := notes.Context(context.Background(), false)

			err := (Startup{}).PreStart(ctx, exp)

			switch {
			case tc.wantErr && !errors.Is(err, tc.statErr):
				t.Fatalf("PreStart = %v, want an error that wraps %v", err, tc.statErr)
			case !tc.wantErr && err != nil:
				t.Fatalf("PreStart = %v, want nil", err)
			case tc.wantErr:
				return
			}

			if got := node.GeneralF.DoNotBootF; got == nil || *got != tc.wantDNB {
				t.Errorf("do_not_boot = %v, want %v", got, tc.wantDNB)
			}

			reason, ok := node.GetAnnotation(DoNotBootReasonAnnotation)
			if got, _ := reason.(string); ok != (tc.wantReason != "") || got != tc.wantReason {
				t.Errorf("%s = %v (set %v), want %q", DoNotBootReasonAnnotation, reason, ok, tc.wantReason)
			}

			warned := false

			for _, w := range notes.Warnings(ctx, true) {
				warned = warned || tc.statErr != 0 && errors.Is(w, tc.statErr)
			}

			if warned != tc.wantWarning {
				t.Errorf("warned that the image cannot be checked = %v, want %v (warnings %v)",
					warned, tc.wantWarning, notes.Warnings(ctx, true))
			}
		})
	}
}

// TestStartupImageCheckPath covers the path the startup app checks: a relative
// image path is relative to minimega's files directory, not to the directory
// phenix runs in.
func TestStartupImageCheckPath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		image func(mmDir string) string
		want  func(mmDir string) string
	}{
		{
			name:  "relative",
			image: func(string) string { return filepath.Join("images", "linux1.qc2") },
			want:  func(mmDir string) string { return filepath.Join(mmDir, "images", "linux1.qc2") },
		},
		{
			name:  "absolute",
			image: func(string) string { return filepath.Join(string(filepath.Separator), "srv", "linux1.qc2") },
			want:  func(string) string { return filepath.Join(string(filepath.Separator), "srv", "linux1.qc2") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, true, 1)
			exp, mmDir := newStartupTestExperiment(t, node, nil)
			node.HardwareF.DrivesF[0].ImageF = tc.image(mmDir)

			var (
				mu      sync.Mutex
				checked []string
			)

			var info os.FileInfo

			info = startupStatImage(t, func(name string) (os.FileInfo, error) {
				mu.Lock()
				defer mu.Unlock()

				checked = append(checked, name)

				return info, nil
			})

			runStartupPreStart(t, exp, mmDir)

			if want := []string{tc.want(mmDir)}; len(checked) != 1 || checked[0] != want[0] {
				t.Errorf("PreStart checked images %q, want %q", checked, want)
			}
		})
	}
}
