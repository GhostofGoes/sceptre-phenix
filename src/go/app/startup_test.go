package app

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"phenix/store"
	"phenix/types"
	v1 "phenix/types/version/v1"
	v2 "phenix/types/version/v2"
	"phenix/util/pubsub"
)

func TestStartupPreStartC2TriggerMatrix(t *testing.T) {
	tests := []struct {
		name             string
		annotations      map[string]any
		snapshot         bool
		injectPartition  int
		wantCommands     bool
		wantStartupInj   bool
		wantStagedScript bool
	}{
		{
			name:             "annotation enabled on injectable node",
			annotations:      map[string]any{startupViaCCAnnotation: true},
			snapshot:         true,
			injectPartition:  1,
			wantCommands:     true,
			wantStartupInj:   false,
			wantStagedScript: true,
		},
		{
			name:             "inject partition zero",
			snapshot:         true,
			injectPartition:  0,
			wantCommands:     true,
			wantStartupInj:   true,
			wantStagedScript: true,
		},
		{
			name:            "snapshot false without annotation",
			snapshot:        false,
			injectPartition: 1,
			wantCommands:    false,
			wantStartupInj:  true,
		},
		{
			name:            "normal injectable node",
			snapshot:        true,
			injectPartition: 1,
			wantCommands:    false,
			wantStartupInj:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, tt.snapshot, tt.injectPartition)
			node.AnnotationsF = tt.annotations

			if got := StartupUsesC2(node); got != tt.wantCommands {
				t.Errorf("StartupUsesC2() = %v, want %v as PreStart sends commands", got, tt.wantCommands)
			}

			if got := StartupInjects(node); got != tt.wantStartupInj {
				t.Errorf("StartupInjects() = %v, want %v as PreStart adds injects", got, tt.wantStartupInj)
			}

			exp, mmDir := newStartupTestExperiment(t, node, nil)
			runStartupPreStart(t, exp, mmDir)

			wantCommands := []string{
				"send exp1/linux1-hostname.sh",
				"exec bash /tmp/miniccc/files/exp1/linux1-hostname.sh",
				"send exp1/linux1-timezone.sh",
				"exec bash /tmp/miniccc/files/exp1/linux1-timezone.sh",
				"send exp1/linux1-interfaces.sh",
				"exec bash /tmp/miniccc/files/exp1/linux1-interfaces.sh",
			}

			for _, command := range wantCommands {
				if got := hasCommand(node, command); got != tt.wantCommands {
					t.Fatalf("command %q present = %v, want %v", command, got, tt.wantCommands)
				}
			}

			for _, dst := range []string{linuxHostnameInjectDst, linuxTimezoneInjectDst, linuxIfaceInjectDst} {
				if got := hasInjection(node, dst); got != tt.wantStartupInj {
					t.Fatalf("injection %q present = %v, want %v", dst, got, tt.wantStartupInj)
				}
			}

			staged := filepath.Join(mmDir, "exp1", "linux1-hostname.sh")
			_, err := os.Stat(staged)
			if tt.wantStagedScript && err != nil {
				t.Fatalf("expected staged script %s: %v", staged, err)
			}
			if !tt.wantStagedScript && !os.IsNotExist(err) {
				t.Fatalf("unexpected staged script %s", staged)
			}
		})
	}
}

// StartupUsesC2 is false for the nodes whose startup scripts PreStart skips: routers other than minirouters, a
// minirouter that keeps its hostname, nodes with the default apps off or set to not boot, and operating systems it
// makes no scripts for.
func TestStartupUsesC2Skips(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		modify func(*v1.Node)
		want   bool
	}{
		"windows":           {modify: func(n *v1.Node) { n.HardwareF.OSTypeF = osWindows }, want: true},
		"router":            {modify: func(n *v1.Node) { n.TypeF = "Router" }},
		"minirouter router": {modify: func(n *v1.Node) { n.TypeF, n.HardwareF.OSTypeF = "Router", osMinirouter }, want: true},
		"minirouter firewall": {
			modify: func(n *v1.Node) { n.TypeF, n.HardwareF.OSTypeF = "Firewall", osMinirouter }, want: true,
		},
		"minirouter, set-hostname off": {modify: func(n *v1.Node) {
			n.TypeF, n.HardwareF.OSTypeF = "Router", osMinirouter
			n.AnnotationsF[startupSetHostnameAnnotation] = false
		}},
		"default apps off":  {modify: func(n *v1.Node) { n.AnnotationsF[defaultAppsAnnotation] = false }},
		"other os":          {modify: func(n *v1.Node) { n.HardwareF.OSTypeF = "plan9" }},
		"do not boot":       {modify: func(n *v1.Node) { n.GeneralF.DoNotBootF = boolPtr(true) }},
		"linux, C2 enabled": {modify: func(*v1.Node) {}, want: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			node := newStartupTestNode(t, "n1", osLinux, true, 1)
			node.AnnotationsF = map[string]any{startupViaCCAnnotation: true}
			tc.modify(node)

			if got := StartupUsesC2(node); got != tc.want {
				t.Errorf("StartupUsesC2() = %v, want %v", got, tc.want)
			}
		})
	}
}

// StartupInjects is false for the nodes whose startup scripts PreStart does not inject: routers other than
// minirouters, a minirouter that keeps its hostname, nodes with the default apps off or startup via cc on, and other
// operating systems.
func TestStartupInjects(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		modify func(*v1.Node)
		want   bool
	}{
		"linux":   {modify: func(*v1.Node) {}, want: true},
		"windows": {modify: func(n *v1.Node) { n.HardwareF.OSTypeF = osWindows }, want: true},
		"router":  {modify: func(n *v1.Node) { n.TypeF = "Router" }},
		"minirouter router": {
			modify: func(n *v1.Node) { n.TypeF, n.HardwareF.OSTypeF = "Router", osMinirouter }, want: true,
		},
		"minirouter firewall": {
			modify: func(n *v1.Node) { n.TypeF, n.HardwareF.OSTypeF = "Firewall", osMinirouter }, want: true,
		},
		"minirouter, set-hostname off": {modify: func(n *v1.Node) {
			n.TypeF, n.HardwareF.OSTypeF = "Router", osMinirouter
			n.AnnotationsF = map[string]any{startupSetHostnameAnnotation: false}
		}},
		"default apps off": {modify: func(n *v1.Node) { n.AnnotationsF = map[string]any{defaultAppsAnnotation: false} }},
		"startup via cc":   {modify: func(n *v1.Node) { n.AnnotationsF = map[string]any{startupViaCCAnnotation: true} }},
		"other os":         {modify: func(n *v1.Node) { n.HardwareF.OSTypeF = "plan9" }},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			node := newStartupTestNode(t, "n1", osLinux, true, 1)
			tc.modify(node)

			if got := StartupInjects(node); got != tc.want {
				t.Errorf("StartupInjects() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartupPreStartWindowsC2Commands(t *testing.T) {
	node := newStartupTestNode(t, "win1", osWindows, true, 0)
	exp, mmDir := newStartupTestExperiment(t, node, nil)

	runStartupPreStart(t, exp, mmDir)

	wantSend := "send exp1/win1-startup.ps1"
	wantExec := "exec cmd /c 'powershell.exe -noprofile -executionpolicy bypass -file /tmp/miniccc/files/exp1/win1-startup.ps1'"

	if !hasCommand(node, wantSend) {
		t.Fatalf("missing command %q", wantSend)
	}
	if !hasCommand(node, wantExec) {
		t.Fatalf("missing command %q", wantExec)
	}
	if !hasInjection(node, windowsStartupInjectDst) {
		t.Fatalf("expected Windows startup script injection to remain for inject partition 0")
	}
	if hasInjection(node, windowsStartupWrapperDst) {
		t.Fatalf("unexpected Windows startup wrapper injection with C2 delivery")
	}
	if hasInjection(node, windowsSchedulerDst) || hasInjection(node, "/"+windowsSchedulerDst) {
		t.Fatalf("unexpected Windows Start Menu scheduler injection with C2 delivery")
	}

	staged := filepath.Join(mmDir, "exp1", "win1-startup.ps1")
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("expected staged Windows script %s: %v", staged, err)
	}
}

func TestStartupPreStartWindowsWrapperInjections(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]any
		wantWrapper bool
	}{
		{
			name:        "disk injection",
			wantWrapper: true,
		},
		{
			name:        "startup via cc suppresses wrapper",
			annotations: map[string]any{startupViaCCAnnotation: true},
			wantWrapper: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := newStartupTestNode(t, "win1", osWindows, true, 1)
			node.AnnotationsF = tt.annotations

			exp, mmDir := newStartupTestExperiment(t, node, nil)
			runStartupPreStart(t, exp, mmDir)

			for _, dst := range []string{windowsStartupWrapperDst, windowsSchedulerDst} {
				if got := hasInjection(node, dst); got != tt.wantWrapper {
					t.Fatalf("injection %q present = %v, want %v", dst, got, tt.wantWrapper)
				}
			}

			if !tt.wantWrapper {
				return
			}

			startupDir := filepath.Join(exp.Spec.BaseDir(), "startup")

			for _, asset := range []string{windowsStartupWrapperAsset, windowsSchedulerAsset} {
				if _, err := os.Stat(filepath.Join(startupDir, asset)); err != nil {
					t.Fatalf("expected restored asset %s: %v", asset, err)
				}
			}
		})
	}
}

func TestStartupPreStartAnnotationPreservesUnrelatedInjections(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 1)
	node.AnnotationsF = map[string]any{startupViaCCAnnotation: true}
	node.InjectionsF = []*v1.Injection{
		{SrcF: "user-file", DstF: "/etc/user-file"},
		{SrcF: "old-hostname", DstF: linuxHostnameInjectDst},
		{SrcF: "old-wrapper", DstF: windowsStartupWrapperDst},
		{SrcF: "old-scheduler", DstF: windowsSchedulerDst},
	}

	exp, mmDir := newStartupTestExperiment(t, node, nil)
	runStartupPreStart(t, exp, mmDir)

	if !hasInjection(node, "/etc/user-file") {
		t.Fatalf("expected unrelated user injection to remain")
	}
	if hasInjection(node, linuxHostnameInjectDst) {
		t.Fatalf("unexpected startup app injection")
	}
	if hasInjection(node, windowsStartupWrapperDst) {
		t.Fatalf("unexpected Windows startup wrapper injection")
	}
	if hasInjection(node, windowsSchedulerDst) {
		t.Fatalf("unexpected scheduler injection")
	}
	if !hasCommand(node, "send exp1/linux1-hostname.sh") {
		t.Fatalf("expected startup C2 send command")
	}
}

func TestStartupPreStartRemovesWindowsWrapperInjectionsForC2Delivery(t *testing.T) {
	node := newStartupTestNode(t, "win1", osWindows, true, 0)
	node.InjectionsF = []*v1.Injection{
		{SrcF: "user-file", DstF: "/etc/user-file"},
		{SrcF: "old-wrapper", DstF: windowsStartupWrapperDst},
		{SrcF: "old-scheduler", DstF: windowsSchedulerDst},
		{SrcF: "old-scheduler-abs", DstF: "/" + windowsSchedulerDst},
	}

	exp, mmDir := newStartupTestExperiment(t, node, nil)
	runStartupPreStart(t, exp, mmDir)

	if !hasInjection(node, "/etc/user-file") {
		t.Fatalf("expected unrelated user injection to remain")
	}
	if !hasInjection(node, windowsStartupInjectDst) {
		t.Fatalf("expected current Windows startup injection to remain")
	}
	if hasInjection(node, windowsStartupWrapperDst) {
		t.Fatalf("unexpected Windows startup wrapper injection with C2 delivery")
	}
	if hasInjection(node, windowsSchedulerDst) || hasInjection(node, "/"+windowsSchedulerDst) {
		t.Fatalf("unexpected Windows Start Menu scheduler injection with C2 delivery")
	}
	if !hasCommand(node, "send exp1/win1-startup.ps1") {
		t.Fatalf("expected startup C2 command")
	}
}

func TestStartupPreStartC2CommandsAreIdempotent(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 0)
	exp, mmDir := newStartupTestExperiment(t, node, nil)

	runStartupPreStart(t, exp, mmDir)
	first := append([]string(nil), node.CommandsF...)

	runStartupPreStart(t, exp, mmDir)
	second := append([]string(nil), node.CommandsF...)

	if !reflect.DeepEqual(first, second) {
		t.Fatalf("commands changed after second PreStart:\nfirst:  %#v\nsecond: %#v", first, second)
	}
	if len(second) != 6 {
		t.Fatalf("expected 6 startup C2 commands, got %d: %#v", len(second), second)
	}
}

func TestStartupPreStartRemovesStaleC2Commands(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 1)
	node.CommandsF = []string{
		"send exp1/linux1-hostname.sh",
		"exec bash /tmp/miniccc/files/exp1/linux1-hostname.sh",
		"exec df -h",
	}

	exp, mmDir := newStartupTestExperiment(t, node, nil)
	runStartupPreStart(t, exp, mmDir)

	if hasCommand(node, "send exp1/linux1-hostname.sh") {
		t.Fatalf("unexpected stale startup C2 send command")
	}
	if hasCommand(node, "exec bash /tmp/miniccc/files/exp1/linux1-hostname.sh") {
		t.Fatalf("unexpected stale startup C2 exec command")
	}
	if !hasCommand(node, "exec df -h") {
		t.Fatalf("expected user command to remain")
	}
}

func TestStartupViaCCAnnotationValues(t *testing.T) {
	tests := []struct {
		name string
		val  any
		want bool
	}{
		{name: "bool true", val: true, want: true},
		{name: "bool false", val: false, want: false},
		{name: "string true", val: "true", want: true},
		{name: "string false", val: "false", want: false},
		{name: "string zero", val: "0", want: false},
		{name: "int zero", val: 0, want: false},
		{name: "int one", val: 1, want: true},
		{name: "int64 zero", val: int64(0), want: false},
		{name: "int64 one", val: int64(1), want: true},
		{name: "int64 nonzero", val: int64(2), want: true},
		{name: "uint64 zero", val: uint64(0), want: false},
		{name: "uint64 nonzero", val: uint64(1), want: true},
		{name: "float zero", val: float64(0), want: false},
		{name: "float one", val: float64(1), want: true},
		{name: "float64 nonzero", val: float64(0.5), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, true, 1)
			node.AnnotationsF = map[string]any{startupViaCCAnnotation: tt.val}

			if got := startupViaCCEnabled(node); got != tt.want {
				t.Fatalf("startupViaCCEnabled = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStartupPreStartLinuxDomainScriptUsesC2(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 0)
	scenario := &v2.ScenarioSpec{AppsF: []*v2.ScenarioApp{
		{
			NameF: "startup",
			HostsF: []*v2.ScenarioAppHost{
				{
					HostnameF: "linux1",
					MetadataF: map[string]any{
						"domain_controller": map[string]any{
							"username": "admin",
							"password": "password",
							"domain":   "example.test",
						},
					},
				},
			},
		},
	}}

	exp, mmDir := newStartupTestExperiment(t, node, scenario)
	runStartupPreStart(t, exp, mmDir)

	if !hasCommand(node, "send exp1/linux1-domain.sh") {
		t.Fatalf("expected domain script send command")
	}
	if !hasCommand(node, "exec bash /tmp/miniccc/files/exp1/linux1-domain.sh") {
		t.Fatalf("expected domain script exec command")
	}
	if _, err := os.Stat(filepath.Join(mmDir, "exp1", "linux1-domain.sh")); err != nil {
		t.Fatalf("expected staged domain script: %v", err)
	}
}

func TestStartupSetHostnameAnnotationValues(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]any
		want        bool
	}{
		{name: "absent defaults to true", annotations: nil, want: true},
		{name: "bool true", annotations: map[string]any{startupSetHostnameAnnotation: true}, want: true},
		{name: "bool false", annotations: map[string]any{startupSetHostnameAnnotation: false}, want: false},
		{name: "string true ignored", annotations: map[string]any{startupSetHostnameAnnotation: "true"}, want: true},
		{name: "string false ignored", annotations: map[string]any{startupSetHostnameAnnotation: "false"}, want: true},
		{name: "string zero ignored", annotations: map[string]any{startupSetHostnameAnnotation: "0"}, want: true},
		{name: "int zero ignored", annotations: map[string]any{startupSetHostnameAnnotation: 0}, want: true},
		{name: "int64 zero ignored", annotations: map[string]any{startupSetHostnameAnnotation: int64(0)}, want: true},
		{name: "float64 zero ignored", annotations: map[string]any{startupSetHostnameAnnotation: float64(0)}, want: true},
		{name: "int one ignored", annotations: map[string]any{startupSetHostnameAnnotation: 1}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, true, 1)
			node.AnnotationsF = tt.annotations

			if got := startupSetHostnameEnabled(node); got != tt.want {
				t.Fatalf("startupSetHostnameEnabled = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStartupPreStartLinuxSkipsHostname(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 1)
	node.AnnotationsF = map[string]any{startupSetHostnameAnnotation: false}
	node.InjectionsF = []*v1.Injection{
		{SrcF: "user-file", DstF: "/etc/user-file"},
		{SrcF: "old-hostname", DstF: linuxHostnameInjectDst},
	}

	exp, mmDir := newStartupTestExperiment(t, node, nil)
	runStartupPreStart(t, exp, mmDir)

	if hasInjection(node, linuxHostnameInjectDst) {
		t.Fatalf("unexpected hostname injection %q when %s is false", linuxHostnameInjectDst, startupSetHostnameAnnotation)
	}
	if !hasInjection(node, "/etc/user-file") {
		t.Fatalf("expected unrelated user injection to remain")
	}
	for _, dst := range []string{linuxTimezoneInjectDst, linuxIfaceInjectDst} {
		if !hasInjection(node, dst) {
			t.Fatalf("expected injection %q to remain", dst)
		}
	}

	hostnameScript := filepath.Join(exp.Spec.BaseDir(), "startup", "linux1-hostname.sh")
	if _, err := os.Stat(hostnameScript); !os.IsNotExist(err) {
		t.Fatalf("unexpected hostname script %s", hostnameScript)
	}
}

func TestStartupPreStartLinuxC2SkipsHostname(t *testing.T) {
	node := newStartupTestNode(t, "linux1", osLinux, true, 0)
	node.AnnotationsF = map[string]any{startupSetHostnameAnnotation: false}

	exp, mmDir := newStartupTestExperiment(t, node, nil)
	runStartupPreStart(t, exp, mmDir)

	for _, cmd := range []string{
		"send exp1/linux1-hostname.sh",
		"exec bash /tmp/miniccc/files/exp1/linux1-hostname.sh",
	} {
		if hasCommand(node, cmd) {
			t.Fatalf("unexpected hostname C2 command %q", cmd)
		}
	}
	for _, cmd := range []string{
		"send exp1/linux1-timezone.sh",
		"exec bash /tmp/miniccc/files/exp1/linux1-timezone.sh",
		"send exp1/linux1-interfaces.sh",
		"exec bash /tmp/miniccc/files/exp1/linux1-interfaces.sh",
	} {
		if !hasCommand(node, cmd) {
			t.Fatalf("expected C2 command %q", cmd)
		}
	}

	staged := filepath.Join(mmDir, "exp1", "linux1-hostname.sh")
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatalf("unexpected staged hostname script %s", staged)
	}
}

// PowerShell logs the text of the Windows startup script, so PreStart gives the
// passwords to the guest in a separate file, which the script deletes.
func TestStartupPreStartWindowsCredentials(t *testing.T) {
	joinPassword := "join'$pw\u00e9\r\nend"

	node := newStartupTestNode(t, "win1", osWindows, true, 0)
	exp, mmDir := newStartupTestExperiment(t, node, &v2.ScenarioSpec{AppsF: []*v2.ScenarioApp{
		{
			NameF: appNameStartup,
			HostsF: []*v2.ScenarioAppHost{{
				HostnameF: "win1",
				MetadataF: map[string]any{
					"domain_controller": map[string]any{
						"ip": "192.0.2.10", "domain": "example.test", "username": "admin", "password": joinPassword,
					},
					"auto_logon": map[string]any{"username": "student", "password": "logon-pw"},
				},
			}},
		},
	}})

	runStartupPreStart(t, exp, mmDir)

	startupDir := filepath.Join(exp.Spec.BaseDir(), "startup")

	credentials, err := os.ReadFile(filepath.Join(startupDir, "win1-startup.txt"))
	if err != nil {
		t.Fatalf("reading generated credentials file: %v", err)
	}
	want := base64.StdEncoding.EncodeToString([]byte(joinPassword)) + "\nbG9nb24tcHc=\n"
	if got := string(credentials); got != want {
		t.Errorf("credentials file = %q, want %q", got, want)
	}

	script, err := os.ReadFile(filepath.Join(startupDir, "win1-startup.ps1"))
	if err != nil {
		t.Fatalf("reading generated windows startup script: %v", err)
	}
	for _, password := range []string{"join'", "$pw", "logon-pw"} {
		if strings.Contains(string(script), password) {
			t.Errorf("windows startup script contains the password text %q", password)
		}
	}
	if !strings.Contains(string(script), "Phenix-DeletePasswords\n    Restart-Computer") {
		t.Error("windows startup script does not delete the credentials file before the restart")
	}

	if !hasInjection(node, windowsCredentialsInjectDst) {
		t.Errorf("missing injection %q", windowsCredentialsInjectDst)
	}

	send := slices.Index(node.CommandsF, "send exp1/win1-startup.txt")
	exec := slices.IndexFunc(node.CommandsF, func(cmd string) bool { return strings.HasPrefix(cmd, "exec ") })
	if send < 0 || exec < send {
		t.Errorf("commands = %q, want the credentials file sent before the script runs", node.CommandsF)
	}
}

func TestStartupPreStartWindowsSkipsHostname(t *testing.T) {
	node := newStartupTestNode(t, "win1", osWindows, true, 1)
	node.AnnotationsF = map[string]any{startupSetHostnameAnnotation: false}

	exp, mmDir := newStartupTestExperiment(t, node, nil)
	runStartupPreStart(t, exp, mmDir)

	startupScript := filepath.Join(exp.Spec.BaseDir(), "startup", "win1-startup.ps1")
	content, err := os.ReadFile(startupScript)
	if err != nil {
		t.Fatalf("reading generated windows startup script: %v", err)
	}

	if !strings.Contains(string(content), "if ($true) {") {
		t.Fatalf("expected windows startup script to bypass hostname check, got:\n%s", content)
	}
	if strings.Contains(string(content), `$host_name -ceq "win1"`) {
		t.Fatalf("unexpected hostname comparison in windows startup script")
	}
}

// newStartupTestNode builds a minimal VM node with a real test disk path.
func newStartupTestNode(t *testing.T, hostname, osType string, snapshot bool, injectPartition int) *v1.Node {
	t.Helper()

	image := filepath.Join(t.TempDir(), hostname+".qc2")
	if err := os.WriteFile(image, []byte("disk"), 0o600); err != nil {
		t.Fatalf("creating test image: %v", err)
	}

	return &v1.Node{
		TypeF: "VirtualMachine",
		GeneralF: &v1.General{
			HostnameF:  hostname,
			SnapshotF:  &snapshot,
			DoNotBootF: boolPtr(false),
		},
		HardwareF: &v1.Hardware{
			OSTypeF: osType,
			DrivesF: []*v1.Drive{
				{
					ImageF:           image,
					InjectPartitionF: &injectPartition,
				},
			},
		},
		NetworkF: &v1.Network{},
	}
}

// newStartupTestExperiment builds a minimal experiment and redirects minimega file staging.
func newStartupTestExperiment(t *testing.T, node *v1.Node, scenario *v2.ScenarioSpec) (*types.Experiment, string) {
	t.Helper()

	root := t.TempDir()
	mmDir := filepath.Join(root, "images")

	oldStartupMMFullPath := startupMMFullPath
	startupMMFullPath = func(rel string) string {
		return filepath.Join(mmDir, filepath.FromSlash(rel))
	}

	t.Cleanup(func() {
		startupMMFullPath = oldStartupMMFullPath
	})

	spec := &v1.ExperimentSpec{
		ExperimentNameF: "exp1",
		BaseDirF:        filepath.Join(root, "experiments", "exp1"),
		TopologyF:       &v1.TopologySpec{NodesF: []*v1.Node{node}},
		ScenarioF:       scenario,
	}
	if err := spec.Init(); err != nil {
		t.Fatalf("initializing test experiment spec: %v", err)
	}

	status := &v1.ExperimentStatus{}
	if err := status.Init(); err != nil {
		t.Fatalf("initializing test experiment status: %v", err)
	}

	return &types.Experiment{
		Metadata: store.ConfigMetadata{Name: "exp1"},
		Spec:     spec,
		Status:   status,
	}, mmDir
}

// runStartupPreStart creates the staged file directory and invokes startup PreStart.
func runStartupPreStart(t *testing.T, exp *types.Experiment, mmDir string) {
	t.Helper()

	if err := os.MkdirAll(mmDir, 0o750); err != nil {
		t.Fatalf("creating minimega file directory: %v", err)
	}

	if err := (Startup{}).PreStart(context.Background(), exp); err != nil {
		t.Fatalf("running startup PreStart: %v", err)
	}
}

// hasCommand reports whether the node contains command.
func hasCommand(node *v1.Node, command string) bool {
	return slices.Contains(node.CommandsF, command)
}

// hasInjection reports whether the node contains an injection targeting dst.
func hasInjection(node *v1.Node, dst string) bool {
	for _, injection := range node.InjectionsF {
		if injection.DstF == dst {
			return true
		}
	}

	return false
}

// boolPtr returns a pointer to v.
func boolPtr(v bool) *bool {
	return &v
}

// startupHostScenario returns a scenario whose startup app lists host with md.
func startupHostScenario(host string, md map[string]any) *v2.ScenarioSpec {
	return &v2.ScenarioSpec{AppsF: []*v2.ScenarioApp{
		{NameF: appNameStartup, HostsF: []*v2.ScenarioAppHost{{HostnameF: host, MetadataF: md}}},
	}}
}

// PreStart makes and injects the Linux domain join script only for a host
// with domain_controller metadata, and refuses metadata that lacks a key.
func TestStartupPreStartLinuxDomainScript(t *testing.T) {
	dc := func(omit string) map[string]any {
		m := map[string]any{"domain": "example.test", "username": "admin", "password": "pw"}
		delete(m, omit)

		return map[string]any{"domain_controller": m}
	}

	tests := []struct {
		name     string
		md       map[string]any
		want     string // the join line of the script, none for no script
		wantErr  bool
		sentinel error
	}{
		{name: "no domain_controller", md: map[string]any{}},
		{name: "null domain_controller", md: map[string]any{"domain_controller": nil}},
		{name: "empty domain_controller", md: map[string]any{"domain_controller": map[string]any{}}},
		{name: "complete", md: dc(""), want: `printf '%s\n' 'pw' | realm join --user='admin' 'example.test'`},
		{name: "no domain", md: dc("domain"), wantErr: true, sentinel: ErrDomainControllerIncomplete},
		{name: "no username", md: dc("username"), wantErr: true, sentinel: ErrDomainControllerIncomplete},
		{name: "no password", md: dc("password"), wantErr: true, sentinel: ErrDomainControllerIncomplete},
		{name: "not a map", md: map[string]any{"domain_controller": "dc1"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := newStartupTestNode(t, "linux1", osLinux, true, 1)
			exp, mmDir := newStartupTestExperiment(t, node, startupHostScenario("linux1", tt.md))

			if tt.wantErr {
				err := (Startup{}).PreStart(context.Background(), exp)
				if err == nil {
					t.Fatalf("PreStart() with metadata %v error = nil, want an error", tt.md)
				}

				if tt.sentinel != nil && !errors.Is(err, tt.sentinel) {
					t.Errorf("PreStart() with metadata %v error = %v, want %v", tt.md, err, tt.sentinel)
				}

				return
			}

			runStartupPreStart(t, exp, mmDir)

			script := filepath.Join(exp.Spec.BaseDir(), "startup", "linux1-domain.sh")
			content, err := os.ReadFile(script)

			if tt.want == "" {
				if !os.IsNotExist(err) {
					t.Errorf("domain script %s exists, want none", script)
				}

				if hasInjection(node, linuxDomainInjectDst) {
					t.Errorf("node injects %s, want no domain script", linuxDomainInjectDst)
				}

				return
			}

			if err != nil {
				t.Fatalf("reading domain script: %v", err)
			}

			if !strings.Contains(string(content), tt.want) {
				t.Errorf("domain script does not contain %q:\n%s", tt.want, content)
			}

			if !hasInjection(node, linuxDomainInjectDst) {
				t.Errorf("node does not inject %s", linuxDomainInjectDst)
			}
		})
	}
}

// The Windows startup script uses the same domain_controller metadata, and
// its address too.
func TestStartupPreStartWindowsDomainControllerIncomplete(t *testing.T) {
	md := map[string]any{"domain_controller": map[string]any{"domain": "example.test", "username": "admin", "password": "pw"}}

	node := newStartupTestNode(t, "win1", osWindows, true, 1)
	exp, mmDir := newStartupTestExperiment(t, node, startupHostScenario("win1", md))

	if err := os.MkdirAll(mmDir, 0o750); err != nil {
		t.Fatal(err)
	}

	if err := (Startup{}).PreStart(context.Background(), exp); !errors.Is(err, ErrDomainControllerIncomplete) {
		t.Errorf("PreStart() with domain_controller without ip error = %v, want %v", err, ErrDomainControllerIncomplete)
	}
}

// PostStart publishes the forwards of the autotunnel annotation on the
// create-tunnel topic; a dry run, by its option or its start time, publishes
// none.
func TestStartupPostStartAutotunnel(t *testing.T) { //nolint:paralleltest // subscribes to a shared topic
	const started = "2026-10-19T00:00:00Z"

	for _, tc := range []struct {
		name   string
		dryRun bool
		start  string
		want   []any
	}{
		{name: "launched", start: started, want: []any{CreateTunnel{
			Experiment: "exp", VM: "vm", Sport: "8080", Dhost: "127.0.0.1", Dport: "8080", User: "bot", Auto: true,
		}}},
		{name: "dry-run option", dryRun: true, start: started},
		{name: "dry-run start time", start: started + "-DRYRUN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tunnels := pubsub.Subscribe(CreateTunnelTopic)
			t.Cleanup(func() { pubsub.Unsubscribe(CreateTunnelTopic, tunnels) })

			var got []any

			stop := make(chan struct{})
			done := make(chan struct{})

			go func() {
				defer close(done)

				for {
					select {
					case msg := <-tunnels:
						got = append(got, msg)
					case <-stop:
						return
					}
				}
			}()

			node := &v1.Node{
				GeneralF:     &v1.General{HostnameF: "vm"},
				AnnotationsF: map[string]any{"phenix/startup-autotunnel": []any{"8080"}},
			}
			exp := &types.Experiment{
				Metadata: store.ConfigMetadata{Name: "exp"},
				Spec:     &v1.ExperimentSpec{ExperimentNameF: "exp", TopologyF: &v1.TopologySpec{NodesF: []*v1.Node{node}}},
				Status:   &v1.ExperimentStatus{StartTimeF: tc.start},
			}

			s := new(Startup)
			_ = s.Init(Name(appNameStartup), DryRun(tc.dryRun))

			if err := s.PostStart(t.Context(), exp); err != nil {
				t.Fatalf("PostStart() error = %v", err)
			}

			// Publish returns once the subscriber has read the message, so got is final
			close(stop)
			<-done

			if diff := cmp.Diff(tc.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("PostStart() create-tunnel messages mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
