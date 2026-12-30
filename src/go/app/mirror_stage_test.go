package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/activeshadow/structs"
	"github.com/golang/mock/gomock"
	"github.com/google/go-cmp/cmp"
	"github.com/sandia-minimega/minimega/v2/pkg/minicli"

	"phenix/store"
	"phenix/store/storetest"
	"phenix/types"
	"phenix/util/mm/mmtest"
	"phenix/util/plog/plogtest"
)

const (
	mirrorTestExp  = "mirror-exp"
	mirrorTestHost = "compute1"

	// mirrorTestOVSScript is the OVS setup script that the pre-start stage writes for a target VM.
	mirrorTestOVSScript = "ovs-vsctl add-br phenix\n" +
		"ovs-vsctl add-port phenix sniffer -- set interface sniffer type=gre options:remote_ip=flow"
)

// mirrorTestNode is a topology node without interfaces.
func mirrorTestNode(hostname, typ, osType string) map[string]any {
	return map[string]any{
		"type":     typ,
		"general":  map[string]any{"hostname": hostname},
		"hardware": map[string]any{"os_type": osType},
		"network":  map[string]any{"interfaces": []any{}},
	}
}

// mirrorTestTarget is an entry of the hosts of the mirror app: a VM that gets mirrored traffic.
func mirrorTestTarget(hostname string, md map[string]any) map[string]any {
	return map[string]any{"hostname": hostname, "metadata": md}
}

// mirrorTestExperiment returns the experiment mirror-exp with the mirror app, its app metadata md, and its targets.
// The topology has the VMs monitor, monitor2, winmon and vm1 and the router router1. The host compute1 runs monitor,
// vm1 and router1, and the VMs ghost and short, which the topology does not have.
func mirrorTestExperiment(t *testing.T, md map[string]any, targets ...map[string]any) *types.Experiment {
	t.Helper()

	hosts := make([]any, 0, len(targets))
	for _, target := range targets {
		hosts = append(hosts, target)
	}

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: mirrorTestExp},
		Spec: map[string]any{
			"experimentName": mirrorTestExp,
			"baseDir":        t.TempDir(),
			"defaultBridge":  "phenix",
			"topology": map[string]any{"nodes": []any{
				mirrorTestNode("monitor", "VirtualMachine", "linux"),
				mirrorTestNode("monitor2", "VirtualMachine", "linux"),
				mirrorTestNode("winmon", "VirtualMachine", "windows"),
				mirrorTestNode("vm1", "VirtualMachine", "linux"),
				mirrorTestNode("router1", "Router", "vyos"),
			}},
			"scenario": map[string]any{"apps": []any{map[string]any{
				"name": mirrorAppName, "metadata": md, "hosts": hosts,
			}}},
		},
		Status: map[string]any{
			"schedules": map[string]any{
				"monitor": mirrorTestHost, "vm1": mirrorTestHost, "router1": mirrorTestHost, "ghost": mirrorTestHost,
				"short": mirrorTestHost,
			},
			"vlans": map[string]any{"EXP_1": 101, "EXP_2": 102},
		},
	})
	if err != nil {
		t.Fatalf("types.DecodeExperimentFromConfig(%s) error = %v", mirrorTestExp, err)
	}

	return exp
}

// mirrorTestMetadata is app metadata with a tap name, so the tap commands of a test are known.
func mirrorTestMetadata() map[string]any {
	return map[string]any{"version": "v1", "tapName": "capture-mirror"}
}

// mirrorTestHostMetadata is host metadata that mirrors the two experiment VLANs to interface IF0.
func mirrorTestHostMetadata() map[string]any {
	return map[string]any{"interface": "IF0", "vlans": []any{"EXP_1", "EXP_2"}}
}

// mirrorTestDefault is mirrorTestExperiment with the metadata above and the target monitor.
func mirrorTestDefault(t *testing.T) *types.Experiment {
	t.Helper()

	return mirrorTestExperiment(t, mirrorTestMetadata(), mirrorTestTarget("monitor", mirrorTestHostMetadata()))
}

// newMirror returns the mirror app, initialized as ApplyApps does.
func newMirror(t *testing.T, dryRun bool) *Mirror {
	t.Helper()

	m := new(Mirror)
	if err := m.Init(Name(mirrorAppName), DryRun(dryRun)); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	return m
}

// mirrorStage runs one lifecycle stage of m.
func mirrorStage(m *Mirror, stage Action, exp *types.Experiment) error {
	ctx := context.Background()

	switch stage {
	case ActionConfigure:
		return m.Configure(ctx, exp)
	case ActionPreStart:
		return m.PreStart(ctx, exp)
	case ActionPostLaunch:
		return m.PostLaunch(ctx, exp)
	case ActionPostStart:
		return m.PostStart(ctx, exp)
	case ActionRunning:
		return m.Running(ctx, exp)
	case ActionCleanup:
		return m.Cleanup(ctx, exp)
	}

	return nil
}

// mirrorFake says how the fake minimega of a test answers.
type mirrorFake struct {
	// fail has text of the commands that fail: a command that contains one of them gets an error.
	fail []string
	// failWhen, when set, also tells if a command fails.
	failWhen func(command string) bool
	// seen, when set, gets each command before its answer.
	seen func(command string)
	// partial makes a second host fail `vm info`, so the list of VMs has only the VMs of compute1.
	partial bool
	// stale is the answer to the search for mirrors with the name of a new mirror: the IDs of the mirrors that an
	// earlier start left.
	stale string
	// mirrors is the answer to the list of the mirrors of a bridge. The default is a bridge without a mirror.
	mirrors string
}

// useMirrorMM makes the fake minimega answer `vm info` with the VMs that compute1 runs in mirrorTestExperiment. It
// returns a lister of the commands that the fake got for a cluster host, each without its `mesh send` prefix.
func useMirrorMM(t *testing.T, fake mirrorFake) func() []string {
	t.Helper()

	header := []string{
		"uuid", "host", "name", "state", "uptime", "vlan", "tap", "mac", "ip", "memory", "vcpus", "disks", "snapshot",
		"cdrom", "tags",
	}

	row := func(name, vlans, taps string) []string {
		return []string{"", mirrorTestHost, name, "RUNNING", "1s", vlans, taps, "", "", "", "", "", "", "", "{}"}
	}

	if fake.mirrors == "" {
		fake.mirrors = "[]"
	}

	received := mmtest.Use(t, func(cmd mmtest.Command) []*minicli.Response {
		if fake.seen != nil {
			fake.seen(cmd.Base)
		}

		if slices.ContainsFunc(fake.fail, func(text string) bool { return strings.Contains(cmd.Base, text) }) ||
			fake.failWhen != nil && fake.failWhen(cmd.Base) {
			return []*minicli.Response{mmtest.Error(mirrorTestHost, "command failed")}
		}

		if strings.Contains(cmd.Base, "find mirror name=") {
			return []*minicli.Response{mmtest.Text(mirrorTestHost, fake.stale)}
		}

		if strings.HasSuffix(cmd.Base, "ovs-vsctl get bridge phenix mirrors") {
			return []*minicli.Response{mmtest.Text(mirrorTestHost, fake.mirrors)}
		}

		if cmd.Base != "vm info" {
			return nil
		}

		answer := []*minicli.Response{mmtest.Tabular(
			mirrorTestHost, header,
			row("vm1", "[EXP_1 (101)]", "[mega_tap1]"),
			row("router1", "[EXP_1 (101), EXP_2 (102)]", "[mega_tap2, mega_tap3]"),
			row("monitor", "[mirror (103)]", "[mega_tap4]"),
			row("ghost", "[EXP_2 (102)]", "[mega_tap5]"),
			// minimega reports one tap for two networks
			row("short", "[EXP_1 (101), EXP_2 (102)]", "[mega_tap6]"),
		)}

		if fake.partial {
			answer = append(answer, mmtest.Error("compute2", "no answer"))
		}

		return answer
	})

	return func() []string {
		var sent []string

		for _, cmd := range received() {
			if rest, ok := strings.CutPrefix(cmd.Base, "mesh send "); ok {
				sent = append(sent, rest)
			}
		}

		return sent
	}
}

// mirrorTestStatus returns the status that the post-start stage recorded for the mirror app.
func mirrorTestStatus(t *testing.T, exp *types.Experiment) MirrorAppStatus {
	t.Helper()

	var status MirrorAppStatus
	if err := exp.Status.ParseAppStatus(mirrorAppName, &status); err != nil {
		t.Fatalf("ParseAppStatus(%s) error = %v", mirrorAppName, err)
	}

	return status
}

// mirrorTestInterface is the configuration of a node interface.
type mirrorTestInterface struct {
	Name, VLAN, Bridge, Proto, Address, Gateway string
	Mask                                        int
}

// mirrorTestInterfaces returns the interfaces of the node hostname of exp.
func mirrorTestInterfaces(t *testing.T, exp *types.Experiment, hostname string) []mirrorTestInterface {
	t.Helper()

	node := exp.Spec.Topology().FindNodeByName(hostname)
	if node == nil {
		t.Fatalf("FindNodeByName(%s) = nil, want the node", hostname)
	}

	ifaces := node.Network().Interfaces()
	got := make([]mirrorTestInterface, 0, len(ifaces))

	for _, iface := range ifaces {
		got = append(got, mirrorTestInterface{
			Name: iface.Name(), VLAN: iface.VLAN(), Bridge: iface.Bridge(), Proto: iface.Proto(),
			Address: iface.Address(), Gateway: iface.Gateway(), Mask: iface.Mask(),
		})
	}

	return got
}

// mirrorTestTargetInterface is the interface IF0 that the configure stage gives a target, with address.
func mirrorTestTargetInterface(address string) mirrorTestInterface {
	return mirrorTestInterface{
		Name: "IF0", VLAN: "mirror", Bridge: "phenix", Proto: "static", Address: address, Gateway: "", Mask: 24,
	}
}

// storeMirrorStatus stores an experiment, running or stopped, whose mirror app status names subnet.
func storeMirrorStatus(t *testing.T, name, subnet string, running bool) {
	t.Helper()

	status := map[string]any{"apps": map[string]any{mirrorAppName: map[string]any{"subnet": subnet}}}
	if running {
		status["startTime"] = "2026-12-22T10:00:00-07:00"
	}

	config := &store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: name},
		Spec:     map[string]any{"experimentName": name},
		Status:   status,
	}

	if err := store.Create(config); err != nil {
		t.Fatalf("store.Create(experiment %s) error = %v", name, err)
	}
}

// storeMirrorExperiment stores exp under name, as phenix stores an experiment after the configure stage.
func storeMirrorExperiment(t *testing.T, exp *types.Experiment, name string) {
	t.Helper()

	config := &store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: name},
		Spec:     structs.MapDefaultCase(exp.Spec, structs.CASESNAKE),
		Status:   structs.MapDefaultCase(exp.Status, structs.CASESNAKE),
	}

	if err := store.Create(config); err != nil {
		t.Fatalf("store.Create(experiment %s) error = %v", name, err)
	}
}

// The configure stage gives the target interface the last address of the mirror network. It uses the next network
// when the status of another stored experiment, running or stopped, names the first one. It skips a status whose
// subnet is no network.
func TestMirrorConfigureAddressesTargetInterface(t *testing.T) { //nolint:paralleltest // replaces the phenix store
	tests := []struct {
		name     string
		used     string // the mirror subnet in the status of another experiment
		running  bool   // the other experiment runs
		existing bool   // the topology has the target interface, on another VLAN
		want     string
	}{
		{name: "a new interface on the default network", want: "10.248.171.254"},
		{name: "an interface that the topology has", existing: true, want: "10.248.171.254"},
		{name: "a running experiment uses the default network", used: "10.248.171.0/24", running: true, want: "10.248.172.254"},
		{name: "a stopped experiment has the default network in its status", used: "10.248.171.0/24", want: "10.248.172.254"},
		{name: "another experiment has a subnet that is no network", used: "lan", running: true, want: "10.248.171.254"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storetest.Use(t)

			if tc.used != "" {
				storeMirrorStatus(t, "other", tc.used, tc.running)
			}

			exp := mirrorTestDefault(t)

			if tc.existing {
				iface := exp.Spec.Topology().FindNodeByName("monitor").AddNetworkInterface("ethernet", "IF0", "EXP_1")
				iface.SetProto("dhcp")
				iface.SetGateway("10.0.0.1")
			}

			if err := newMirror(t, false).Configure(context.Background(), exp); err != nil {
				t.Fatalf("Configure() error = %v", err)
			}

			want := []mirrorTestInterface{mirrorTestTargetInterface(tc.want)}
			if diff := cmp.Diff(want, mirrorTestInterfaces(t, exp, "monitor")); diff != "" {
				t.Errorf("interfaces of monitor after Configure() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// The configure stage gives each target its own address, from the end of the mirror network down.
func TestMirrorConfigureAddressesEachTarget(t *testing.T) { //nolint:paralleltest // replaces the phenix store
	storetest.Use(t)

	exp := mirrorTestExperiment(
		t, mirrorTestMetadata(),
		mirrorTestTarget("monitor", mirrorTestHostMetadata()), mirrorTestTarget("monitor2", mirrorTestHostMetadata()),
	)

	if err := newMirror(t, false).Configure(context.Background(), exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	for hostname, address := range map[string]string{"monitor": "10.248.171.254", "monitor2": "10.248.171.253"} {
		want := []mirrorTestInterface{mirrorTestTargetInterface(address)}
		if diff := cmp.Diff(want, mirrorTestInterfaces(t, exp, hostname)); diff != "" {
			t.Errorf("interfaces of %s after Configure() mismatch (-want +got):\n%s", hostname, diff)
		}
	}
}

// Experiments that are created before one of them starts each get their own mirror network: the configure stage
// also counts the network that it gave the target of another stored experiment. It does not count the network of
// the experiment that it configures, so a second configure keeps the network.
func TestMirrorConfigureExperimentsCreatedBeforeStart(t *testing.T) { //nolint:paralleltest // replaces the phenix store
	storetest.Use(t)

	m := newMirror(t, false)

	for i, want := range []string{"10.248.171.254", "10.248.172.254", "10.248.173.254"} {
		name := "exp" + string(rune('1'+i))

		exp := mirrorTestDefault(t)
		exp.Metadata.Name = name

		if err := m.Configure(context.Background(), exp); err != nil {
			t.Fatalf("Configure(%s) error = %v", name, err)
		}

		if diff := cmp.Diff([]mirrorTestInterface{mirrorTestTargetInterface(want)}, mirrorTestInterfaces(t, exp, "monitor")); diff != "" {
			t.Errorf("interfaces of monitor in %s mismatch (-want +got):\n%s", name, diff)
		}

		storeMirrorExperiment(t, exp, name)
	}

	again := mirrorTestDefault(t)
	again.Metadata.Name = "exp1"

	if err := m.Configure(context.Background(), again); err != nil {
		t.Fatalf("Configure(exp1) again error = %v", err)
	}

	want := []mirrorTestInterface{mirrorTestTargetInterface("10.248.171.254")}
	if diff := cmp.Diff(want, mirrorTestInterfaces(t, again, "monitor")); diff != "" {
		t.Errorf("interfaces of monitor in exp1 after a second Configure() mismatch (-want +got):\n%s", diff)
	}
}

// The configure and post-start stages refuse a mirror network that does not have an address for each cluster host
// and each target. The stages gave two of them the same address, or an address outside the network.
func TestMirrorRefusesSmallMirrorNetwork(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	target := func(hostname string) map[string]any { return mirrorTestTarget(hostname, mirrorTestHostMetadata()) }

	tests := []struct {
		name      string
		net       string
		targets   []map[string]any
		schedules map[string]string // the VMs on each cluster host at the post-start stage
		stage     Action            // the stage that refuses the network, "" for none
		want      []string          // the addresses of the targets after the configure stage
	}{
		{
			name: "four addresses for one cluster host and one target", net: "10.0.0.0/30",
			targets: []map[string]any{target("monitor")}, schedules: map[string]string{"vm1": "compute1"},
			want: []string{"10.0.0.2"},
		},
		{
			name: "four addresses for one cluster host and two targets", net: "10.0.0.0/30",
			targets: []map[string]any{target("monitor"), target("monitor2")}, stage: ActionConfigure,
		},
		{
			name: "four addresses for two cluster hosts and one target", net: "10.0.0.0/30",
			targets: []map[string]any{target("monitor")}, schedules: map[string]string{"vm1": "compute1", "monitor": "compute2"},
			stage: ActionPostStart, want: []string{"10.0.0.2"},
		},
		{
			name: "two addresses for one cluster host and one target", net: "10.0.0.4/31",
			targets: []map[string]any{target("monitor")}, schedules: map[string]string{"vm1": "compute1"},
			want: []string{"10.0.0.4"},
		},
		{
			name: "two addresses for one cluster host and two targets", net: "10.0.0.4/31",
			targets: []map[string]any{target("monitor"), target("monitor2")}, stage: ActionConfigure,
		},
		{
			name: "two addresses for two cluster hosts and one target", net: "10.0.0.4/31",
			targets: []map[string]any{target("monitor")}, schedules: map[string]string{"vm1": "compute1", "monitor": "compute2"},
			stage: ActionPostStart, want: []string{"10.0.0.4"},
		},
		{name: "one address", net: "10.0.0.5/32", targets: []map[string]any{target("monitor")}, stage: ActionConfigure},
		{
			name: "an IPv6 network", net: "fd00:1::/64",
			targets: []map[string]any{target("monitor")}, schedules: map[string]string{"vm1": "compute1"},
			want: []string{"fd00:1::ffff:ffff:ffff:fffe"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storetest.Use(t)

			sent := useMirrorMM(t, mirrorFake{})
			md := mirrorTestMetadata()
			md["mirrorNet"] = tc.net

			exp := mirrorTestExperiment(t, md, tc.targets...)
			exp.Status.SetSchedule(tc.schedules)

			m := newMirror(t, false)

			err := m.Configure(context.Background(), exp)
			if tc.stage == ActionConfigure {
				if !errors.Is(err, ErrMirrorNetTooSmall) {
					t.Errorf("Configure() with mirror network %s error = %v, want %v", tc.net, err, ErrMirrorNetTooSmall)
				}

				return
			}

			if err != nil {
				t.Fatalf("Configure() with mirror network %s error = %v", tc.net, err)
			}

			var got []string
			for _, target := range tc.targets {
				for _, iface := range mirrorTestInterfaces(t, exp, target["hostname"].(string)) {
					got = append(got, iface.Address)
				}
			}

			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("addresses of the targets after Configure() mismatch (-want +got):\n%s", diff)
			}

			err = m.PostStart(context.Background(), exp)
			if tc.stage != ActionPostStart {
				if err != nil {
					t.Errorf("PostStart() with mirror network %s error = %v, want nil", tc.net, err)
				}

				return
			}

			if !errors.Is(err, ErrMirrorNetTooSmall) {
				t.Errorf("PostStart() with mirror network %s error = %v, want %v", tc.net, err, ErrMirrorNetTooSmall)
			}

			if got := sent(); len(got) != 0 {
				t.Errorf("PostStart() with a mirror network that is too small sent %q, want no command", got)
			}
		})
	}
}

// The configure stage returns the error of a store that cannot list the experiments: the network that it picks
// can be in use.
func TestMirrorConfigureReturnsStoreError(t *testing.T) { //nolint:paralleltest // replaces the phenix store
	errStore := errors.New("the store is closed")

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	m := store.NewMockStore(ctrl)
	m.EXPECT().List(gomock.Eq("Experiment")).Return(nil, errStore)

	storetest.Use(t, m)

	if err := newMirror(t, false).Configure(context.Background(), mirrorTestDefault(t)); !errors.Is(err, errStore) {
		t.Errorf("Configure() with a store that cannot list error = %v, want %v", err, errStore)
	}
}

// A stage returns the error of metadata or of a topology that it cannot use.
func TestMirrorStagesReturnErrors(t *testing.T) { //nolint:paralleltest // replaces the phenix store
	var (
		unsafeBridge = map[string]any{"version": "v1", "mirrorBridge": "phenix -- del-br phenix"}
		unsafeHIL    = map[string]any{"interface": "IF0", "hilInterfaces": []any{"eth1 eth2"}}
	)

	tests := []struct {
		name   string
		stage  Action
		target string
		md     map[string]any
		hostMD map[string]any
		status bool // the experiment has a status of the mirror app
	}{
		{name: "configure with an unsafe bridge", stage: ActionConfigure, md: unsafeBridge},
		{
			name: "configure with a mirror network that is no network", stage: ActionConfigure,
			md: map[string]any{"version": "v1", "mirrorNet": "lan"},
		},
		{name: "configure without a target interface", stage: ActionConfigure, hostMD: map[string]any{}},
		{name: "configure with a target that the topology does not have", stage: ActionConfigure, target: "nosuch"},
		{name: "configure with an unsafe HIL interface", stage: ActionConfigure, hostMD: unsafeHIL},
		{
			name: "pre-start with a target that the topology does not have", stage: ActionPreStart, target: "nosuch",
			hostMD: map[string]any{"interface": "IF0", "setupOVS": true},
		},
		{name: "pre-start with an unsafe HIL interface", stage: ActionPreStart, hostMD: unsafeHIL},
		{name: "post-start with an unsafe bridge", stage: ActionPostStart, md: unsafeBridge},
		{name: "post-start with an unsafe HIL interface", stage: ActionPostStart, hostMD: unsafeHIL},
		{name: "cleanup with an unsafe bridge", stage: ActionCleanup, md: unsafeBridge, status: true},
		{name: "cleanup with an unsafe bridge and no status", stage: ActionCleanup, md: unsafeBridge},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storetest.Use(t)
			useMirrorMM(t, mirrorFake{})

			md, hostMD, target := tc.md, tc.hostMD, tc.target
			if md == nil {
				md = mirrorTestMetadata()
			}

			if hostMD == nil {
				hostMD = mirrorTestHostMetadata()
			}

			if target == "" {
				target = "monitor"
			}

			exp := mirrorTestExperiment(t, md, mirrorTestTarget(target, hostMD))

			if tc.status {
				exp.Status.SetAppStatus(mirrorAppName, MirrorAppStatus{TapName: "capture-mirror", Subnet: "", Mirrors: nil})
			}

			if err := mirrorStage(newMirror(t, false), tc.stage, exp); err == nil {
				t.Errorf("%s stage error = nil, want an error", tc.stage)
			}
		})
	}
}

// Each stage that uses the app metadata fails for an experiment whose scenario does not have the mirror app.
func TestMirrorStagesNeedTheScenarioApp(t *testing.T) {
	t.Parallel()

	for _, stage := range []Action{ActionConfigure, ActionPreStart, ActionPostStart, ActionCleanup} {
		t.Run(string(stage), func(t *testing.T) {
			t.Parallel()

			exp := types.NewExperiment(store.ConfigMetadata{Name: mirrorTestExp})
			exp.Status.SetAppStatus(mirrorAppName, MirrorAppStatus{TapName: "capture-mirror", Subnet: "", Mirrors: nil})

			if err := mirrorStage(newMirror(t, false), stage, exp); err == nil {
				t.Errorf("%s stage without the mirror app in the scenario error = nil, want an error", stage)
			}
		})
	}
}

// The pre-start stage writes the OVS setup script of a target VM and injects it. At the next start of the experiment
// it replaces the script, also a read-only script with other text, as the mirror program left its script.
func TestMirrorPreStartWritesOVSSetupScript(t *testing.T) {
	t.Parallel()

	exp := mirrorTestExperiment(
		t, mirrorTestMetadata(), mirrorTestTarget("monitor", map[string]any{"interface": "IF0", "setupOVS": true}),
	)
	script := filepath.Join(exp.Spec.BaseDir(), "startup", "monitor-setup-ovs.sh")

	type inject struct{ Src, Dst, Permissions string }

	for start := 1; start <= 3; start++ {
		// a dry run does not touch a host, so the stage needs no minimega here
		if err := newMirror(t, true).PreStart(context.Background(), exp); err != nil {
			t.Fatalf("PreStart() of start %d error = %v", start, err)
		}

		got, err := os.ReadFile(script)
		if err != nil {
			t.Fatalf("os.ReadFile(%s) after start %d error = %v", script, start, err)
		}

		if diff := cmp.Diff(mirrorTestOVSScript, string(got)); diff != "" {
			t.Errorf("OVS setup script after start %d mismatch (-want +got):\n%s", start, diff)
		}

		injections := exp.Spec.Topology().FindNodeByName("monitor").Injections()
		injects := make([]inject, 0, len(injections))

		for _, i := range injections {
			injects = append(injects, inject{Src: i.Src(), Dst: i.Dst(), Permissions: i.Permissions()})
		}

		want := []inject{{Src: script, Dst: "/etc/phenix/startup/99-setup-ovs.sh", Permissions: "0755"}}
		if diff := cmp.Diff(want, injects); diff != "" {
			t.Errorf("injections of monitor after start %d mismatch (-want +got):\n%s", start, diff)
		}

		if start == 2 {
			if err := os.WriteFile(script, []byte("the script of an earlier start"), 0o600); err != nil {
				t.Fatalf("os.WriteFile(%s) error = %v", script, err)
			}

			// the mirror program wrote the script with the read-only mode of its embedded file
			if err := os.Chmod(script, 0o444); err != nil {
				t.Fatalf("os.Chmod(%s) error = %v", script, err)
			}
		}
	}
}

// The pre-start stage returns the error of an OVS setup script that it cannot write.
func TestMirrorPreStartReturnsScriptError(t *testing.T) {
	t.Parallel()

	exp := mirrorTestExperiment(
		t, mirrorTestMetadata(), mirrorTestTarget("monitor", map[string]any{"interface": "IF0", "setupOVS": true}),
	)

	// the folder of the script is a file
	startup := filepath.Join(exp.Spec.BaseDir(), "startup")
	if err := os.WriteFile(startup, nil, 0o600); err != nil {
		t.Fatalf("os.WriteFile(%s) error = %v", startup, err)
	}

	if err := newMirror(t, true).PreStart(context.Background(), exp); err == nil {
		t.Error("PreStart() with a startup folder that is a file error = nil, want an error")
	}
}

// The pre-start stage skips a Windows target that asks for the OVS setup: it writes no script and adds no injection.
func TestMirrorPreStartSkipsOVSSetupOnWindows(t *testing.T) {
	t.Parallel()

	exp := mirrorTestExperiment(
		t, mirrorTestMetadata(), mirrorTestTarget("winmon", map[string]any{"interface": "IF0", "setupOVS": true}),
	)

	if err := newMirror(t, true).PreStart(context.Background(), exp); err != nil {
		t.Fatalf("PreStart() error = %v", err)
	}

	if got := exp.Spec.Topology().FindNodeByName("winmon").Injections(); len(got) != 0 {
		t.Errorf("PreStart() gave the Windows target %d injections, want 0", len(got))
	}

	script := filepath.Join(exp.Spec.BaseDir(), "startup", "winmon-setup-ovs.sh")
	if _, err := os.Stat(script); err == nil {
		t.Errorf("PreStart() wrote %s for the Windows target, want no script", script)
	}
}

// The pre-start stage of an experiment that has a status of the mirror app, as at a manual run of the stage, asks
// each cluster host to remove the mirrors and the tap of the status. It does not fail when a host cannot.
func TestMirrorPreStartRemovesLeftovers(t *testing.T) { //nolint:paralleltest // uses the fake minimega
	sent := useMirrorMM(t, mirrorFake{fail: []string{"get mirror", "ovs-vsctl del-port", "tap delete"}})
	exp := mirrorTestDefault(t)

	exp.Status.SetAppStatus(mirrorAppName, MirrorAppStatus{
		TapName: "capture-mirror", Subnet: "10.248.171.0/24",
		Mirrors: map[string]MirrorConfig{"monitor": {MirrorName: "oldmirror", MirrorBridge: "phenix", IP: "10.248.171.254"}},
	})

	if err := newMirror(t, false).PreStart(context.Background(), exp); err != nil {
		t.Errorf("PreStart() with leftovers that a host cannot remove error = %v, want nil", err)
	}

	want := []string{
		"compute1 shell ovs-vsctl -- --id=@m get mirror oldmirror -- remove bridge phenix mirrors @m",
		"compute1 shell ovs-vsctl del-port phenix oldmirror",
		`compute1 namespace "mirror-exp" tap delete capture-mirror`,
	}
	if diff := cmp.Diff(want, sent()); diff != "" {
		t.Errorf("commands of PreStart() mismatch (-want +got):\n%s", diff)
	}
}

// The post-start stage makes, on each cluster host, the tap of the mirror network, the GRE port to the target, and
// the mirror of the taps on the mirrored VLANs and of the HIL interfaces. Before it makes the port, it removes a port
// of the same name. With more than one VLAN it leaves out a router. It keeps a VM that the topology does not have,
// and it leaves out a network for which minimega reports no tap. The cleanup stage removes the mirror, the port and
// the tap, and does not fail when a host cannot.
func TestMirrorPostStartAndCleanupCommands(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)

	hostMD := mirrorTestHostMetadata()
	hostMD["hilInterfaces"] = []any{"eth9"}

	sent := useMirrorMM(t, mirrorFake{
		fail:    []string{"get mirror", "ovs-vsctl del-port", "tap delete"},
		mirrors: mirrorRows(31), // the last count that leaves room for one more
	})
	exp := mirrorTestExperiment(t, mirrorTestMetadata(), mirrorTestTarget("monitor", hostMD))
	m := newMirror(t, false)

	if err := m.Configure(context.Background(), exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	if err := m.PostStart(context.Background(), exp); err != nil {
		t.Fatalf("PostStart() error = %v", err)
	}

	status := mirrorTestStatus(t, exp)
	name := mirrorName(mirrorTestExp, "monitor")

	wantStatus := MirrorAppStatus{
		TapName: "capture-mirror",
		Subnet:  "10.248.171.0/24",
		Mirrors: map[string]MirrorConfig{"monitor": {MirrorName: name, MirrorBridge: "phenix", IP: "10.248.171.254"}},
	}
	if diff := cmp.Diff(wantStatus, status); diff != "" {
		t.Errorf("status after PostStart() mismatch (-want +got):\n%s", diff)
	}

	if !regexp.MustCompile(`^[0-9a-f]{15}$`).MatchString(name) {
		t.Errorf("mirrorName(%s, monitor) = %q, want 15 hexadecimal digits", mirrorTestExp, name)
	}

	wantStart := []string{
		`compute1 namespace "mirror-exp" tap create mirror-exp//mirror bridge phenix ip 10.248.171.1/24 capture-mirror`,
		"compute1 shell ovs-vsctl --bare --columns=_uuid find mirror name=" + name,
		"compute1 shell ovs-vsctl --if-exists del-port phenix " + name,
		"compute1 shell ovs-vsctl add-port phenix " + name + " -- set interface " + name +
			" type=gre options:remote_ip=10.248.171.254",
		"compute1 shell ovs-vsctl get bridge phenix mirrors",
		"compute1 shell ovs-vsctl -- --id=@i0 get port mega_tap1 -- --id=@i1 get port mega_tap5" +
			" -- --id=@i2 get port mega_tap6 -- --id=@i3 get port eth9 -- --id=@o get port " + name +
			" -- --id=@m create mirror name=" + name +
			" select-dst-port=@i0,@i1,@i2,@i3 select-vlan=101,102 output-port=@o" +
			" external_ids:minimega-namespace=mirror-exp external_ids:minimega-kind=app-mirror" +
			" -- add bridge phenix mirrors @m",
	}
	if diff := cmp.Diff(wantStart, sent()); diff != "" {
		t.Errorf("commands of PostStart() mismatch (-want +got):\n%s", diff)
	}

	if err := m.Cleanup(context.Background(), exp); err != nil {
		t.Errorf("Cleanup() with a host that cannot remove the mirror, the port and the tap error = %v, want nil", err)
	}

	wantStop := []string{
		"compute1 shell ovs-vsctl -- --id=@m get mirror " + name + " -- remove bridge phenix mirrors @m",
		"compute1 shell ovs-vsctl del-port phenix " + name,
		`compute1 namespace "mirror-exp" tap delete capture-mirror`,
	}
	if diff := cmp.Diff(wantStop, sent()[len(wantStart):]); diff != "" {
		t.Errorf("commands of Cleanup() mismatch (-want +got):\n%s", diff)
	}
}

// The post-start stage gives the tap of each cluster host its own address, from the start of the mirror network up,
// and makes a port to each target on each cluster host.
func TestMirrorPostStartAddressesEachClusterHost(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)

	sent := useMirrorMM(t, mirrorFake{})
	exp := mirrorTestExperiment(
		t, mirrorTestMetadata(),
		mirrorTestTarget("monitor", mirrorTestHostMetadata()), mirrorTestTarget("monitor2", mirrorTestHostMetadata()),
	)
	exp.Status.SetSchedule(map[string]string{"monitor": "compute1", "vm1": "compute1", "monitor2": "compute2"})

	m := newMirror(t, false)

	if err := m.Configure(context.Background(), exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	if err := m.PostStart(context.Background(), exp); err != nil {
		t.Fatalf("PostStart() error = %v", err)
	}

	var (
		tap  = regexp.MustCompile(`^(\S+) namespace "mirror-exp" tap create mirror-exp//mirror bridge phenix ip (\S+) capture-mirror$`)
		port = regexp.MustCompile(`^(\S+) shell ovs-vsctl add-port phenix \S+ -- set interface \S+ type=gre options:remote_ip=(\S+)$`)

		tapHosts, tapAddresses, ports []string
	)

	for _, cmd := range sent() {
		if match := tap.FindStringSubmatch(cmd); match != nil {
			tapHosts, tapAddresses = append(tapHosts, match[1]), append(tapAddresses, match[2])
		}

		if match := port.FindStringSubmatch(cmd); match != nil {
			ports = append(ports, match[1]+" to "+match[2])
		}
	}

	slices.Sort(tapHosts)
	slices.Sort(tapAddresses)
	slices.Sort(ports)

	if diff := cmp.Diff([]string{"compute1", "compute2"}, tapHosts); diff != "" {
		t.Errorf("hosts that PostStart() made a tap on mismatch (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]string{"10.248.171.1/24", "10.248.171.2/24"}, tapAddresses); diff != "" {
		t.Errorf("tap addresses of PostStart() mismatch (-want +got):\n%s", diff)
	}

	wantPorts := []string{
		"compute1 to 10.248.171.253", "compute1 to 10.248.171.254",
		"compute2 to 10.248.171.253", "compute2 to 10.248.171.254",
	}
	if diff := cmp.Diff(wantPorts, ports); diff != "" {
		t.Errorf("GRE ports of PostStart() mismatch (-want +got):\n%s", diff)
	}
}

// The post-start stage removes the mirrors with the name of the new mirror that an earlier start left on a cluster
// host, before it makes the port. The name is the same at each start of the experiment.
func TestMirrorPostStartRemovesMirrorsOfAnEarlierStart(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)

	sent := useMirrorMM(t, mirrorFake{stale: "6b1d6d52-6f0e-4c2c-9d4f-0d3c4e5f6a7b\n7c2e7e63-7a1f-4d3d-8e5a-1e4d5f6a7b8c"})
	exp := mirrorTestDefault(t)
	m := newMirror(t, false)

	if err := m.Configure(context.Background(), exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	if err := m.PostStart(context.Background(), exp); err != nil {
		t.Fatalf("PostStart() error = %v", err)
	}

	name := mirrorName(mirrorTestExp, "monitor")
	if again := mirrorName(mirrorTestExp, "monitor"); again != name {
		t.Errorf("mirrorName(%s, monitor) = %q, then %q, want the same name", mirrorTestExp, name, again)
	}

	if other := mirrorName(mirrorTestExp, "monitor2"); other == name {
		t.Errorf("mirrorName(%s, monitor2) = %q, want a name that differs from the name for monitor", mirrorTestExp, other)
	}

	if other := mirrorName("other-exp", "monitor"); other == name {
		t.Errorf("mirrorName(other-exp, monitor) = %q, want a name that differs from the name in %s", other, mirrorTestExp)
	}

	want := []string{
		"compute1 shell ovs-vsctl --bare --columns=_uuid find mirror name=" + name,
		"compute1 shell ovs-vsctl remove bridge phenix mirrors 6b1d6d52-6f0e-4c2c-9d4f-0d3c4e5f6a7b",
		"compute1 shell ovs-vsctl remove bridge phenix mirrors 7c2e7e63-7a1f-4d3d-8e5a-1e4d5f6a7b8c",
		"compute1 shell ovs-vsctl --if-exists del-port phenix " + name,
		"compute1 shell ovs-vsctl add-port phenix " + name + " -- set interface " + name +
			" type=gre options:remote_ip=10.248.171.254",
	}

	got := sent()
	if len(got) < 6 {
		t.Fatalf("PostStart() sent %q, want at least 6 commands", got)
	}

	if diff := cmp.Diff(want, got[1:6]); diff != "" {
		t.Errorf("commands of PostStart() after the tap mismatch (-want +got):\n%s", diff)
	}
}

// The post-start stage puts the taps on the mirror network that the configure stage gave the target, also when
// that network is no longer the first free one.
func TestMirrorPostStartUsesConfiguredSubnet(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)

	sent := useMirrorMM(t, mirrorFake{})
	exp := mirrorTestDefault(t)
	m := newMirror(t, false)

	if err := m.Configure(context.Background(), exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	// without the configured network, the stage takes the next one: this status names the first
	storeMirrorStatus(t, "other", "10.248.171.0/24", true)

	if err := m.PostStart(context.Background(), exp); err != nil {
		t.Fatalf("PostStart() error = %v", err)
	}

	if got := mirrorTestStatus(t, exp).Subnet; got != "10.248.171.0/24" {
		t.Errorf("subnet in the status after PostStart() = %q, want 10.248.171.0/24, as configured", got)
	}

	want := `compute1 namespace "mirror-exp" tap create mirror-exp//mirror bridge phenix ip 10.248.171.1/24 capture-mirror`
	if got := sent(); len(got) == 0 || got[0] != want {
		t.Errorf("PostStart() sent %q, want %q as the first command", got, want)
	}
}

// A second run of the post-start stage, as at a manual run of the stage for a running experiment, removes the
// mirror, the port and the tap of the first run before it makes its own. The first tap stayed on the hosts, or a
// second run that failed removed it. A second run that fails leaves no status of the first run. The stage logs a
// tap or a port that a host cannot delete and continues. It also finds a first run that only the store has.
func TestMirrorPostStartReplacesAnEarlierRun(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	tests := []struct {
		name     string
		tapName  string // the configured tap name, "" for a random name
		failPort bool   // the second run cannot make its port
		failTap  bool   // a cluster host cannot delete the tap of the first run
		failDel  bool   // a cluster host cannot delete the port of the first run
		stored   bool   // only the store has the status of the first run, as after a manual run of the stage
	}{
		{name: "a configured tap name", tapName: "capture-mirror"},
		{name: "a random tap name"},
		{name: "a second run that fails", tapName: "capture-mirror", failPort: true},
		{name: "a first tap that a host cannot delete", failTap: true},
		{name: "a first port that a host cannot delete", failDel: true},
		{name: "a first run that only the store has", stored: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storetest.Use(t)

			var second atomic.Bool

			logs := plogtest.Capture(t)
			sent := useMirrorMM(t, mirrorFake{failWhen: func(command string) bool {
				if !second.Load() {
					return false
				}

				return tc.failPort && strings.Contains(command, "type=gre") ||
					tc.failTap && strings.Contains(command, "tap delete") ||
					tc.failDel && strings.Contains(command, "ovs-vsctl del-port")
			}})

			md := map[string]any{"version": "v1"}
			if tc.tapName != "" {
				md["tapName"] = tc.tapName
			}

			exp := mirrorTestExperiment(t, md, mirrorTestTarget("monitor", mirrorTestHostMetadata()))
			m := newMirror(t, false)

			if err := m.Configure(context.Background(), exp); err != nil {
				t.Fatalf("Configure() error = %v", err)
			}

			if err := m.PostStart(context.Background(), exp); err != nil {
				t.Fatalf("first PostStart() error = %v", err)
			}

			var (
				first = mirrorTestStatus(t, exp).TapName
				name  = mirrorName(mirrorTestExp, "monitor")
				count = len(sent())
			)

			if tc.stored {
				storeMirrorExperiment(t, exp, mirrorTestExp)

				// the copy of the experiment that the start holds has no status of the manual run
				exp.Status.SetAppStatus(mirrorAppName, nil)
			}

			second.Store(true)

			err := m.PostStart(context.Background(), exp)

			got := sent()[count:]
			if len(got) > 3 {
				got = got[:3]
			}

			want := []string{
				"compute1 shell ovs-vsctl -- --id=@m get mirror " + name + " -- remove bridge phenix mirrors @m",
				"compute1 shell ovs-vsctl del-port phenix " + name,
				`compute1 namespace "mirror-exp" tap delete ` + first,
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("first commands of the second PostStart() mismatch (-want +got):\n%s", diff)
			}

			if tc.failPort {
				if err == nil {
					t.Error("second PostStart() error = nil, want the error of the port")
				}

				if status, ok := exp.Status.AppStatus()[mirrorAppName]; ok {
					t.Errorf("status after a second PostStart() that failed = %v, want none", status)
				}

				return
			}

			if err != nil {
				t.Fatalf("second PostStart() error = %v", err)
			}

			if now := mirrorTestStatus(t, exp).TapName; tc.tapName == "" && now == first {
				t.Errorf("tap name after the second PostStart() = %q, want a new random name", now)
			}

			warned := len(logs.Records(t, plogtest.Message("deleting tap of an earlier run"))) > 0
			if warned != tc.failTap {
				t.Errorf("second PostStart() logged a tap that it cannot delete = %t, want %t", warned, tc.failTap)
			}

			warned = len(logs.Records(t, plogtest.Message("removing mirror of an earlier run"))) > 0
			if warned != tc.failDel {
				t.Errorf("second PostStart() logged a mirror that it cannot remove = %t, want %t", warned, tc.failDel)
			}
		})
	}
}

// The post-start stage picks the first free mirror network when the configure stage gave the target no address.
func TestMirrorPostStartPicksNetworkWithoutConfiguredSubnet(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)
	storeMirrorStatus(t, "other", "10.248.171.0/24", true)

	sent := useMirrorMM(t, mirrorFake{})
	exp := mirrorTestDefault(t)

	if err := newMirror(t, false).PostStart(context.Background(), exp); err != nil {
		t.Fatalf("PostStart() error = %v", err)
	}

	if got := mirrorTestStatus(t, exp).Subnet; got != "10.248.172.0/24" {
		t.Errorf("subnet in the status after PostStart() = %q, want 10.248.172.0/24, the first free network", got)
	}

	// the target has no interface, so the stage makes the tap and no port
	want := []string{
		`compute1 namespace "mirror-exp" tap create mirror-exp//mirror bridge phenix ip 10.248.172.1/24 capture-mirror`,
	}
	if diff := cmp.Diff(want, sent()); diff != "" {
		t.Errorf("commands of PostStart() mismatch (-want +got):\n%s", diff)
	}
}

// The post-start stage makes an ERSPAN port when the app metadata enables ERSPAN.
func TestMirrorPostStartERSPANCommand(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	tests := []struct {
		name    string
		erspan  map[string]any
		options string
	}{
		{
			name:    "version 1",
			erspan:  map[string]any{"enabled": true, "version": 1, "index": 7},
			options: "options:erspan_ver=1 options:erspan_idx=7",
		},
		{
			name:    "version 2",
			erspan:  map[string]any{"enabled": true, "version": 2, "direction": 1, "hwid": 9},
			options: "options:erspan_ver=2 options:erspan_dir=1 options:erspan_hwid=9",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storetest.Use(t)

			sent := useMirrorMM(t, mirrorFake{})
			md := mirrorTestMetadata()
			md["erspan"] = tc.erspan

			exp := mirrorTestExperiment(t, md, mirrorTestTarget("monitor", mirrorTestHostMetadata()))
			m := newMirror(t, false)

			if err := m.Configure(context.Background(), exp); err != nil {
				t.Fatalf("Configure() error = %v", err)
			}

			if err := m.PostStart(context.Background(), exp); err != nil {
				t.Fatalf("PostStart() error = %v", err)
			}

			name := mirrorName(mirrorTestExp, "monitor")
			want := "compute1 shell ovs-vsctl add-port phenix " + name + " -- set interface " + name +
				" type=erspan options:remote_ip=10.248.171.254 " + tc.options

			if got := sent(); !slices.Contains(got, want) {
				t.Errorf("PostStart() sent %q, want it to hold %q", got, want)
			}
		})
	}
}

// A post-start stage that fails, or that the user cancels, returns the error, removes the tap and the port that it
// made, and records no status.
func TestMirrorPostStartUndoesAFailedStage(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	erspan3 := mirrorTestMetadata()
	erspan3["erspan"] = map[string]any{"enabled": true, "version": 3}

	tests := []struct {
		name    string
		fail    string // text of the command that fails
		cancel  string // text of the command at which the user cancels the start
		md      map[string]any
		wantErr error // nil for an error of any kind
		noPort  bool  // the stage stops before it makes a port
		partial bool  // minimega lists the VMs of one host only
		mirrors string
		expName string
		wantMsg string
	}{
		{name: "the tap", fail: "tap create"},
		{name: "the search for a mirror of an earlier start", fail: "find mirror name="},
		{name: "the removal of a port of an earlier start", fail: "--if-exists del-port"},
		{name: "the GRE port", fail: "type=gre"},
		{name: "the list of the mirrors", fail: "get bridge phenix mirrors"},
		{name: "a bridge with no mirror left", mirrors: mirrorRows(32), wantErr: errMirrorBudget},
		{name: "a list of mirrors that phenix cannot read", mirrors: "no row", wantErr: errMirrorList},
		{name: "an experiment name that is not safe in a tag", expName: "exp1,id", wantMsg: "invalid experiment name"},
		{name: "the mirror", fail: "create mirror name="},
		{name: "the list of VMs", fail: "vm info", wantErr: ErrRuntimeUnknown},
		{name: "a list of VMs without the VMs of one host", partial: true, wantErr: ErrRuntimeUnknown},
		{name: "an ERSPAN version that does not exist", md: erspan3},
		{name: "a cancel while the stage makes the tap", cancel: "tap create", wantErr: context.Canceled, noPort: true},
		{name: "a cancel while the stage makes the mirror", cancel: "create mirror name=", wantErr: context.Canceled},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			storetest.Use(t)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			fake := mirrorFake{partial: tc.partial, mirrors: tc.mirrors}
			if tc.fail != "" {
				fake.fail = []string{tc.fail}
			}

			if tc.cancel != "" {
				fake.seen = func(command string) {
					if strings.Contains(command, tc.cancel) {
						cancel()
					}
				}
			}

			md := tc.md
			if md == nil {
				md = mirrorTestMetadata()
			}

			sent := useMirrorMM(t, fake)
			exp := mirrorTestExperiment(t, md, mirrorTestTarget("monitor", mirrorTestHostMetadata()))
			m := newMirror(t, false)

			if err := m.Configure(ctx, exp); err != nil {
				t.Fatalf("Configure() error = %v", err)
			}

			if tc.expName != "" {
				exp.Spec.SetExperimentName(tc.expName)
			}

			switch err := m.PostStart(ctx, exp); {
			case err == nil:
				t.Error("PostStart() error = nil, want an error")
			case !strings.Contains(err.Error(), tc.wantMsg):
				t.Errorf("PostStart() error = %v, want an error with %q", err, tc.wantMsg)
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Errorf("PostStart() error = %v, want %v", err, tc.wantErr)
			}

			if status, ok := exp.Status.AppStatus()[mirrorAppName]; ok {
				t.Errorf("a failed PostStart() recorded the status %v, want none", status)
			}

			var removed []string

			for _, cmd := range sent() {
				if tc.noPort && strings.Contains(cmd, "add-port") {
					t.Errorf("PostStart() sent %q, want no port after the cancel", cmd)
				}

				for _, undo := range []string{"tap delete capture-mirror", "remove bridge phenix mirrors @m", "ovs-vsctl del-port phenix "} {
					if strings.Contains(cmd, undo) {
						removed = append(removed, undo)
					}
				}
			}

			want := []string{"tap delete capture-mirror"}
			if tc.fail != "tap create" {
				// the stage names the mirror before it makes the port, so it also asks the host to remove them
				want = append(want, "remove bridge phenix mirrors @m", "ovs-vsctl del-port phenix ")
			}

			if diff := cmp.Diff(want, removed); diff != "" {
				t.Errorf("commands that remove what a failed PostStart() made mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// A post-start stage that the user cancels while it makes the first tap makes no tap on the next cluster host, and
// no port.
func TestMirrorPostStartStopsAtACancel(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sent := useMirrorMM(t, mirrorFake{seen: func(command string) {
		if strings.Contains(command, "tap create") {
			cancel()
		}
	}})

	exp := mirrorTestDefault(t)
	exp.Status.SetSchedule(map[string]string{"monitor": "compute1", "vm1": "compute2"})

	m := newMirror(t, false)

	if err := m.Configure(ctx, exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	if err := m.PostStart(ctx, exp); !errors.Is(err, context.Canceled) {
		t.Errorf("PostStart() canceled at the first tap error = %v, want %v", err, context.Canceled)
	}

	var taps, ports int

	for _, cmd := range sent() {
		if strings.Contains(cmd, "tap create") {
			taps++
		}

		if strings.Contains(cmd, "add-port") {
			ports++
		}
	}

	if taps != 1 || ports != 0 {
		t.Errorf("PostStart() canceled at the first tap made %d taps and %d ports, want 1 and 0", taps, ports)
	}
}

// The post-start stage fails, and does not panic, when the target interface has an address that is not an IP.
func TestMirrorPostStartRefusesTargetAddress(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)
	useMirrorMM(t, mirrorFake{})

	exp := mirrorTestDefault(t)
	exp.Spec.Topology().FindNodeByName("monitor").AddNetworkInterface("ethernet", "IF0", "mirror")

	if err := newMirror(t, false).PostStart(context.Background(), exp); err == nil {
		t.Error("PostStart() with a target interface without an address error = nil, want an error")
	}
}

// In a dry run, the post-start stage records its status and sends no command. A second post-start stage, the
// pre-start stage after it, and the cleanup stage send none.
func TestMirrorDryRunSendsNoCommand(t *testing.T) { //nolint:paralleltest // uses the fake minimega and the store
	storetest.Use(t)

	sent := useMirrorMM(t, mirrorFake{})
	exp := mirrorTestDefault(t)
	m := newMirror(t, true)

	for _, stage := range []Action{
		ActionConfigure, ActionPreStart, ActionPostStart, ActionPostStart, ActionPreStart, ActionCleanup,
	} {
		if err := mirrorStage(m, stage, exp); err != nil {
			t.Fatalf("%s stage in a dry run error = %v", stage, err)
		}
	}

	if got := sent(); len(got) != 0 {
		t.Errorf("a dry run sent %q, want no command", got)
	}

	if got := mirrorTestStatus(t, exp); got.TapName != "capture-mirror" || len(got.Mirrors) != 1 {
		t.Errorf("status after a dry run = %+v, want the tap capture-mirror and one mirror", got)
	}
}

// The cleanup stage fails for a status of the mirror app that does not decode, and sends no command.
func TestMirrorCleanupRefusesMalformedStatus(t *testing.T) { //nolint:paralleltest // uses the fake minimega
	sent := useMirrorMM(t, mirrorFake{})
	exp := mirrorTestDefault(t)

	exp.Status.SetAppStatus(mirrorAppName, "not a status")

	if err := newMirror(t, false).Cleanup(context.Background(), exp); err == nil {
		t.Error("Cleanup() with a status that does not decode error = nil, want an error")
	}

	if got := sent(); len(got) != 0 {
		t.Errorf("Cleanup() with a status that does not decode sent %q, want no command", got)
	}
}

// The cleanup stage does nothing, and does not fail, for an experiment without a status of the mirror app: the
// post-start stage did not run, or it failed and removed what it made.
func TestMirrorCleanupWithoutStatus(t *testing.T) { //nolint:paralleltest // uses the fake minimega
	for _, other := range []bool{false, true} {
		name := "no app status"
		if other {
			name = "only the status of another app"
		}

		t.Run(name, func(t *testing.T) {
			sent := useMirrorMM(t, mirrorFake{})
			exp := mirrorTestDefault(t)

			if other {
				exp.Status.SetAppStatus("tap", map[string]any{"host": mirrorTestHost})
			}

			if err := newMirror(t, false).Cleanup(context.Background(), exp); err != nil {
				t.Errorf("Cleanup() without a status error = %v, want nil", err)
			}

			if got := sent(); len(got) != 0 {
				t.Errorf("Cleanup() without a status sent %q, want no command", got)
			}
		})
	}
}

// The mirror app does nothing in the post-launch and running stages.
func TestMirrorIgnoresOtherStages(t *testing.T) { //nolint:paralleltest // uses the fake minimega
	sent := useMirrorMM(t, mirrorFake{})
	exp := mirrorTestDefault(t)

	for _, stage := range []Action{ActionPostLaunch, ActionRunning} {
		if err := mirrorStage(newMirror(t, false), stage, exp); err != nil {
			t.Errorf("%s stage error = %v, want nil", stage, err)
		}
	}

	if got := sent(); len(got) != 0 {
		t.Errorf("the post-launch and running stages sent %q, want no command", got)
	}

	if status, ok := exp.Status.AppStatus()[mirrorAppName]; ok {
		t.Errorf("the post-launch and running stages recorded the status %v, want none", status)
	}
}
