package vm

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"phenix/util/common"
	"phenix/util/mm"
)

// mountedIn finds a 9p file system at the path, which the kernel lists without
// symlinks, and which another mount can hide.
func TestMountedIn(t *testing.T) {
	t.Parallel()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolving the temporary directory: %v", err)
	}

	if err := os.Mkdir(filepath.Join(root, "real"), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("real", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	var (
		vm    = filepath.Join(root, "real", "vm")
		mount = "127.0.0.1 " + vm + " 9p rw,trans=tcp 0 0\n"
	)

	for name, tc := range map[string]struct {
		mounts, path string
		want         bool
	}{
		"mounted":                     {mount, vm, true},
		"mounted behind a symlink":    {mount, filepath.Join(root, "link", "vm"), true},
		"another file system":         {"/dev/sda1 " + vm + " ext4 rw 0 0\n", vm, false},
		"hidden by another mount":     {mount + "tmpfs " + vm + " tmpfs rw 0 0\n", vm, false},
		"a mount below it":            {"127.0.0.1 " + vm + "/sub 9p rw 0 0\n", vm, false},
		"not mounted":                 {"proc /proc proc rw 0 0\n", vm, false},
		"a directory not there (yet)": {mount, filepath.Join(root, "none", "vm"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := mountedIn(tc.mounts, tc.path); got != tc.want {
				t.Errorf("mountedIn(%q, %s) = %t, want %t", tc.mounts, tc.path, got, tc.want)
			}
		})
	}
}

// Mounted reads the mount table of this host, where nothing is a VM mount.
func TestMountedIgnoresPlainDirectories(t *testing.T) {
	t.Parallel()

	for _, path := range []string{t.TempDir(), "/", "/proc"} {
		if Mounted(path) {
			t.Errorf("Mounted(%s) = true, want false", path)
		}
	}
}

// removeMountDirs removes the empty mount directories of an experiment, and
// never what is in one: that can be the file system of a VM.
func TestRemoveMountDirs(t *testing.T) { //nolint:paralleltest // replaces the mount directory
	original := common.MountBase
	common.MountBase = t.TempDir() //nolint:reassign // test configuration

	t.Cleanup(func() { common.MountBase = original }) //nolint:reassign // restore

	kept := filepath.Join(mm.GetLocalMountPath("exp", "vm2"), "etc", "hostname")

	for _, dir := range []string{mm.GetLocalMountPath("exp", "vm1"), filepath.Dir(kept), mm.GetLocalMountPath("empty", "vm1")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(kept, []byte("vm2"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, exp := range []string{"exp", "empty", "never-mounted"} {
		removeMountDirs(exp)
	}

	for path, want := range map[string]bool{
		mm.GetLocalMountPath("exp", "vm1"): false, kept: true, mm.GetLocalMountPath("empty", ""): false,
	} {
		if _, err := os.Stat(path); (err == nil) != want || (err != nil && !errors.Is(err, fs.ErrNotExist)) {
			t.Errorf("after removeMountDirs(), Stat(%s) error = %v, want it kept: %t", path, err, want)
		}
	}
}
