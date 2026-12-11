package app

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	v1 "phenix/types/version/v1"
)

// startupC2DirNames are experiment names that cannot name the directory the
// C2 startup scripts are staged in.
var startupC2DirNames = []string{"", ".", "..", "a/b", `a\b`, "exp*", "exp?", "exp[1]"} //nolint:gochecknoglobals // test table

func TestCheckStartupC2Dir(t *testing.T) {
	for _, name := range startupC2DirNames {
		if err := checkStartupC2Dir(name); err == nil {
			t.Errorf("checkStartupC2Dir(%q) = nil, want an error", name)
		}
	}

	for _, name := range []string{"exp1", "exp.1", "..exp", "exp..", "exp-1_b", "exp]"} {
		if err := checkStartupC2Dir(name); err != nil {
			t.Errorf("checkStartupC2Dir(%q) = %v, want nil", name, err)
		}
	}
}

// TestStartupAddC2ScriptRefusesDirNames checks that an experiment whose name
// cannot name its staging directory stages no script, in minimega's files
// directory or its parent, and queues no command.
func TestStartupAddC2ScriptRefusesDirNames(t *testing.T) {
	for _, name := range startupC2DirNames {
		// quoted, so the empty name does not become "#00", which the image path
		// of the test node may not contain
		t.Run(strconv.Quote(name), func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, true, 0)
			exp, mmDir := newStartupTestExperiment(t, node, nil)
			exp.Spec.(*v1.ExperimentSpec).ExperimentNameF = name //nolint:forcetypeassert // built by newStartupTestExperiment

			if err := os.MkdirAll(mmDir, 0o750); err != nil {
				t.Fatalf("creating minimega file directory: %v", err)
			}

			script := filepath.Join(t.TempDir(), "linux1-hostname.sh")
			if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0o600); err != nil {
				t.Fatalf("writing startup script: %v", err)
			}

			if err := addStartupC2Script(exp, node, script, startupC2Linux); err == nil {
				t.Errorf("addStartupC2Script for experiment %q = nil, want an error", name)
			}

			if len(node.CommandsF) != 0 {
				t.Errorf("addStartupC2Script for experiment %q queued %q, want nothing", name, node.CommandsF)
			}

			var staged []string

			_ = filepath.WalkDir(filepath.Dir(mmDir), func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && filepath.Base(path) == "linux1-hostname.sh" {
					staged = append(staged, path)
				}

				return nil
			})

			if len(staged) != 0 {
				t.Errorf("addStartupC2Script for experiment %q staged %q, want nothing", name, staged)
			}
		})
	}
}

// TestIsStartupC2Command covers the commands PreStart removes before it adds
// the current ones: the startup scripts it sent to any node of the experiment,
// under any hostname, for Linux and Windows and in the exec-once form older
// phenix versions stored. Every other command stays.
func TestIsStartupC2Command(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 1)
	exp, _ := newStartupTestExperiment(t, node, nil)

	const (
		files = "/tmp/miniccc/files/exp1/"
		ps    = "cmd /c 'powershell.exe -noprofile -executionpolicy bypass -file " + files
	)

	for _, tc := range []struct {
		command string
		want    bool
	}{
		{command: "send exp1/linux1-hostname.sh", want: true},
		{command: "exec bash " + files + "linux1-hostname.sh", want: true},
		{command: "exec-once bash " + files + "linux1-hostname.sh", want: true},
		{command: "send exp1/old-name-timezone.sh", want: true},
		{command: "exec bash " + files + "old-name-interfaces.sh", want: true},
		{command: "exec-once bash " + files + "web-domain.sh", want: true},
		{command: "send exp1/win1-startup.ps1", want: true},
		{command: "exec " + ps + "win1-startup.ps1'", want: true},
		{command: "exec-once " + ps + "win1-startup.ps1'", want: true},

		{command: "exec df -h"},
		{command: "send exp1/notes.txt"},
		{command: "exec bash " + files + "setup.sh"},
		{command: "send exp2/linux1-hostname.sh"},
		{command: "exec bash /tmp/miniccc/files/exp2/linux1-hostname.sh"},
		{command: "send exp1/-hostname.sh"},
		{command: "send exp1/dir/linux1-hostname.sh"},
		{command: "exec bash " + files + "my linux1-hostname.sh"},
		{command: "exec bash " + files + "my\tlinux1-hostname.sh"},
		{command: "exec bash " + files + "linux1-hostname.sh --again"},
		{command: "exec bash " + files + "linux1-hostname.sh.bak"},
		{command: "exec " + ps + "win1-other.ps1'"},
		{command: "exec powershell.exe -file " + files + "win1-startup.ps1"},
	} {
		if got := isStartupC2Command(exp, tc.command); got != tc.want {
			t.Errorf("isStartupC2Command(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}
