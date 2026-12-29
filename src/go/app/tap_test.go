package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"pgregory.net/rapid"

	"phenix/store"
	"phenix/types"
	"phenix/util/mm"
	"phenix/util/tap"
)

// TestTapCleanupNoopWhenStatusMissing reproduces the bug where stopping an
// experiment before a post-start tap app has run (e.g. because the
// experiment was stopped while waiting on delayed VMs) causes Cleanup to
// fail with "missing status for app tap", even though the app never
// created any taps that need to be cleaned up.
func TestTapCleanupNoopWhenStatusMissing(t *testing.T) {
	exp := types.NewExperiment(store.ConfigMetadata{Name: "tap-cleanup-test"})
	exp.Spec.SetExperimentName("tap-cleanup-test")

	var tapApp Tap

	if err := tapApp.Cleanup(context.Background(), exp); err != nil {
		t.Fatalf("expected no error cleaning up tap app with no recorded status, got: %v", err)
	}
}

// TestTapCleanupEmptyTapStatus verifies that Cleanup parses a recorded tap
// status that holds no taps and returns no error.
func TestTapCleanupEmptyTapStatus(t *testing.T) {
	exp := types.NewExperiment(store.ConfigMetadata{Name: "tap-cleanup-test"})
	exp.Spec.SetExperimentName("tap-cleanup-test")

	// No taps recorded, but the status entry itself exists -- this should
	// still be treated as a legitimate (empty) status rather than "missing".
	exp.Status.SetAppStatus("tap", TapAppStatus{Host: "compute-0"})

	var tapApp Tap

	if err := tapApp.Cleanup(context.Background(), exp); err != nil {
		t.Fatalf("expected no error cleaning up tap app with empty taps, got: %v", err)
	}
}

func TestTapHost(t *testing.T) {
	t.Parallel()

	hosts := mm.Hosts{{Name: "compute2", VMs: 1}, {Name: "head", VMs: 3}, {Name: "compute1", VMs: 1}}

	if got, err := tapHost(hosts); got != "compute1" || err != nil {
		t.Errorf("tapHost(%v) = %q, %v; want compute1, the first by name of those with fewest VMs", hosts, got, err)
	}

	if got, err := tapHost(nil); err == nil {
		t.Errorf("tapHost(nil) = %q, want an error", got)
	}
}

// genTapHosts draws host lists with few distinct names and VM counts, so ties
// are common.
func genTapHosts() *rapid.Generator[mm.Hosts] {
	return rapid.Custom(func(t *rapid.T) mm.Hosts {
		return rapid.SliceOfN(rapid.Custom(func(t *rapid.T) mm.Host {
			return mm.Host{
				Name: rapid.SampledFrom([]string{"head", "compute1", "compute2", "compute3"}).Draw(t, "name"),
				VMs:  rapid.IntRange(0, 3).Draw(t, "vms"),
			}
		}), 1, 6).Draw(t, "hosts")
	})
}

// The tap host has the fewest VMs, and the same hosts in any order give the
// same host.
func TestTapHostProperties(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		hosts := genTapHosts().Draw(t, "hosts")

		got, err := tapHost(hosts)
		if err != nil {
			t.Fatalf("tapHost(%v) error = %v", hosts, err)
		}

		fewest := slices.MinFunc(hosts, func(a, b mm.Host) int { return a.VMs - b.VMs }).VMs
		if !slices.ContainsFunc(hosts, func(h mm.Host) bool { return h.Name == got && h.VMs == fewest }) {
			t.Fatalf("tapHost(%v) = %q, want a host with %d VMs", hosts, got, fewest)
		}

		perm := rapid.Permutation(hosts).Draw(t, "order")

		if again, _ := tapHost(perm); again != got {
			t.Fatalf("tapHost(%v) = %q, but %q for the same hosts in order %v", hosts, got, again, perm)
		}
	})
}

// namespaceHostsMM fakes the experiment's hosts; other mm.MM methods panic.
type namespaceHostsMM struct {
	mm.MM

	hosts mm.Hosts
}

func (m namespaceHostsMM) GetNamespaceHosts(context.Context, string) (mm.Hosts, error) {
	return m.hosts, nil
}

func TestTapCreateFailsWithoutHosts(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	original := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	mm.DefaultMM = namespaceHostsMM{} //nolint:reassign // install test double

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "tap-test"},
		Spec: map[string]any{
			"experimentName": "tap-test",
			"scenario": map[string]any{"apps": []map[string]any{{
				"name":     "tap",
				"metadata": map[string]any{"taps": []map[string]any{{"vlan": "EXP", "ip": "10.0.0.254/24"}}},
			}}},
		},
	})
	if err != nil {
		t.Fatalf("types.DecodeExperimentFromConfig() error = %v", err)
	}

	var tapApp Tap

	err = tapApp.PostStart(context.Background(), exp)
	if err == nil || !strings.Contains(err.Error(), "no experiment hosts") {
		t.Errorf("PostStart() with no experiment hosts error = %v, want no experiment hosts", err)
	}
}

// In a dry run, the tap app asks minimega for nothing and creates no tap, in
// the stage of its taps and in the other stage.
func TestTapCreatesNoTapInADryRun(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	original := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	// without the dry run, a create fails here: the experiment has no hosts
	mm.DefaultMM = namespaceHostsMM{} //nolint:reassign // install test double

	for _, stage := range []string{tapStagePreStart, tapStagePostStart} {
		t.Run(stage, func(t *testing.T) {
			exp, err := types.DecodeExperimentFromConfig(store.Config{
				Version:  "phenix.sandia.gov/v1",
				Kind:     "Experiment",
				Metadata: store.ConfigMetadata{Name: "tap-test"},
				Spec: map[string]any{
					"experimentName": "tap-test",
					"scenario": map[string]any{"apps": []map[string]any{{
						"name": "tap",
						"metadata": map[string]any{
							"stage": stage,
							"taps":  []map[string]any{{"vlan": "EXP", "ip": "10.0.0.254/24"}},
						},
					}}},
				},
			})
			if err != nil {
				t.Fatalf("types.DecodeExperimentFromConfig() error = %v", err)
			}

			var tapApp Tap
			if err := tapApp.Init(Name("tap"), DryRun(true)); err != nil {
				t.Fatalf("Init() error = %v", err)
			}

			if err := tapApp.PreStart(context.Background(), exp); err != nil {
				t.Errorf("PreStart() in a dry run error = %v, want nil", err)
			}

			if err := tapApp.PostStart(context.Background(), exp); err != nil {
				t.Errorf("PostStart() in a dry run error = %v, want nil", err)
			}

			if _, ok := exp.Status.AppStatus()["tap"]; ok {
				t.Errorf("a dry run recorded a status of the tap app, want none: %v", exp.Status.AppStatus()["tap"])
			}
		})
	}
}

// The tap app refuses two taps for one VLAN before it asks minimega for
// anything, also in a dry run.
func TestTapRefusesTwoTapsForOneVLAN(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	original := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	// a check after the host lookup fails first here: the experiment has no hosts
	mm.DefaultMM = namespaceHostsMM{} //nolint:reassign // install test double

	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry run %t", dryRun), func(t *testing.T) {
			exp, err := types.DecodeExperimentFromConfig(store.Config{
				Version:  "phenix.sandia.gov/v1",
				Kind:     "Experiment",
				Metadata: store.ConfigMetadata{Name: "tap-test"},
				Spec: map[string]any{
					"experimentName": "tap-test",
					"scenario": map[string]any{"apps": []map[string]any{{
						"name": "tap",
						"metadata": map[string]any{"taps": []map[string]any{
							{"vlan": "EXP", "ip": "10.0.0.254/24"},
							{"vlan": "EXP", "ip": "10.0.0.253/24"},
						}},
					}}},
				},
			})
			if err != nil {
				t.Fatalf("types.DecodeExperimentFromConfig() error = %v", err)
			}

			var tapApp Tap
			if err := tapApp.Init(Name("tap"), DryRun(dryRun)); err != nil {
				t.Fatalf("Init() error = %v", err)
			}

			err = tapApp.PostStart(context.Background(), exp)
			if err == nil || !strings.Contains(err.Error(), "more than one tap for VLAN EXP") {
				t.Errorf("PostStart() with two taps for VLAN EXP error = %v, want more than one tap for VLAN EXP", err)
			}
		})
	}
}

// PostStart checks the ip of every tap with external access before it asks
// minimega for the experiment hosts or creates a tap.
func TestTapCreateRefusesInvalidIP(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	original := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	mm.DefaultMM = namespaceHostsMM{} //nolint:reassign // install test double

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "tap-test"},
		Spec: map[string]any{
			"experimentName": "tap-test",
			"scenario": map[string]any{"apps": []map[string]any{{
				"name": "tap",
				"metadata": map[string]any{"taps": []map[string]any{
					{"vlan": "EXP", "ip": "10.0.0.254/24", "externalAccess": map[string]any{"enabled": true}},
					{"vlan": "OTHER", "ip": "10.1.0.254", "externalAccess": map[string]any{"enabled": true}},
				}},
			}}},
		},
	})
	if err != nil {
		t.Fatalf("types.DecodeExperimentFromConfig() error = %v", err)
	}

	var tapApp Tap

	if err := tapApp.PostStart(context.Background(), exp); !errors.Is(err, tap.ErrInvalidIP) {
		t.Errorf("PostStart() with tap ip 10.1.0.254 error = %v, want %v", err, tap.ErrInvalidIP)
	}
}

// tapScriptMM fakes the experiment's hosts and answers the n-th TapVLAN call,
// a create or a delete, with fails[n]; a call past the end of fails succeeds.
// Other mm.MM methods panic.
type tapScriptMM struct {
	mm.MM

	hosts mm.Hosts
	fails []error
	calls int
}

func (m *tapScriptMM) GetNamespaceHosts(context.Context, string) (mm.Hosts, error) {
	return m.hosts, nil
}

func (m *tapScriptMM) TapVLAN(...mm.TapOption) error {
	n := m.calls
	m.calls++

	if n < len(m.fails) {
		return m.fails[n]
	}

	return nil
}

// tapNoStore fails each list, so the tap app finds no running experiment.
type tapNoStore struct {
	store.Store
}

func (tapNoStore) List(...string) (store.Configs, error) {
	return nil, errors.New("no store in this test")
}

// tapInstallMM replaces mm.DefaultMM and store.DefaultStore for the test.
func tapInstallMM(t *testing.T, m mm.MM) {
	t.Helper()

	originalMM, originalStore := mm.DefaultMM, store.DefaultStore
	t.Cleanup(func() {
		mm.DefaultMM = originalMM          //nolint:reassign // restore test double
		store.DefaultStore = originalStore //nolint:reassign // restore test double
	})

	mm.DefaultMM = m                  //nolint:reassign // install test double
	store.DefaultStore = tapNoStore{} //nolint:reassign // install test double
}

// tapAppExperiment returns an experiment whose post-start tap app has the
// given taps.
func tapAppExperiment(t *testing.T, taps []any) *types.Experiment {
	t.Helper()

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "tap-test"},
		Spec: map[string]any{
			"experimentName": "tap-test",
			"scenario": map[string]any{"apps": []map[string]any{{
				"name":     "tap",
				"metadata": map[string]any{"taps": taps},
			}}},
		},
	})
	if err != nil {
		t.Fatalf("types.DecodeExperimentFromConfig() error = %v", err)
	}

	return exp
}

// tapStatusVLANs returns the host and the VLANs of the taps that the status of
// the tap app records, and false when it records no status.
func tapStatusVLANs(t *testing.T, exp *types.Experiment) (string, []string, bool) {
	t.Helper()

	if _, ok := exp.Status.AppStatus()["tap"]; !ok {
		return "", nil, false
	}

	var status TapAppStatus
	if err := exp.Status.ParseAppStatus("tap", &status); err != nil {
		t.Fatalf("ParseAppStatus(tap) error = %v", err)
	}

	vlans := make([]string, 0, len(status.Taps))
	for _, tp := range status.Taps {
		vlans = append(vlans, tp.VLAN)
	}

	return status.Host, vlans, true
}

// tapThreeTaps returns the taps for VLANs EXP, OTHER and THIRD, in order.
func tapThreeTaps() []any {
	return []any{
		map[string]any{"vlan": "EXP", "ip": "10.0.0.254/24"},
		map[string]any{"vlan": "OTHER", "ip": "10.1.0.254/24"},
		map[string]any{"vlan": "THIRD", "ip": "10.2.0.254/24"},
	}
}

// When a tap fails to create, PostStart deletes the taps it created before
// it, as no status records them for a cleanup.
func TestTapDeletesTheCreatedTapsWhenACreateFails(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	// calls 0 to 2 create EXP, OTHER and THIRD, call 3 deletes the THIRD that
	// failed, and calls 4 and 5 delete EXP and OTHER
	fake := &tapScriptMM{hosts: mm.Hosts{{Name: "compute1"}}, fails: []error{nil, nil, errors.New("no bridge")}}
	tapInstallMM(t, fake)

	exp := tapAppExperiment(t, tapThreeTaps())

	var tapApp Tap

	err := tapApp.PostStart(context.Background(), exp)
	if err == nil || !strings.Contains(err.Error(), "creating host tap for VLAN THIRD") {
		t.Errorf("PostStart() with a failed create of THIRD error = %v, want creating host tap for VLAN THIRD", err)
	}

	if fake.calls != 6 {
		t.Errorf("PostStart() sent %d tap commands, want 6: three creates, then deletes of THIRD, EXP and OTHER", fake.calls)
	}

	if host, vlans, ok := tapStatusVLANs(t, exp); ok {
		t.Errorf("PostStart() recorded taps %v on %s, want no status after a clean rollback", vlans, host)
	}
}

// A tap that the rollback of a failed PostStart cannot delete stays in the
// status, so a cleanup deletes it.
func TestTapRecordsTheTapsARollbackCannotDelete(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	// call 2 fails the create of THIRD, and call 5 the delete of OTHER
	fake := &tapScriptMM{
		hosts: mm.Hosts{{Name: "compute1"}},
		fails: []error{nil, nil, errors.New("no bridge"), nil, nil, errors.New("tap busy")},
	}
	tapInstallMM(t, fake)

	exp := tapAppExperiment(t, tapThreeTaps())

	var tapApp Tap

	err := tapApp.PostStart(context.Background(), exp)
	if err == nil ||
		!strings.Contains(err.Error(), "creating host tap for VLAN THIRD") ||
		!strings.Contains(err.Error(), "deleting host tap for VLAN OTHER") {
		t.Errorf("PostStart() error = %v, want the failed create of THIRD and the failed delete of OTHER", err)
	}

	host, vlans, ok := tapStatusVLANs(t, exp)
	if !ok || host != "compute1" || !slices.Equal(vlans, []string{"OTHER"}) {
		t.Errorf("PostStart() recorded taps %v on %q (status %t), want [OTHER] on compute1", vlans, host, ok)
	}
}

// tapStatusNames returns the names of the taps that the status of the tap app
// records.
func tapStatusNames(t *testing.T, exp *types.Experiment) []string {
	t.Helper()

	var status TapAppStatus
	if err := exp.Status.ParseAppStatus("tap", &status); err != nil {
		t.Fatalf("ParseAppStatus(tap) error = %v", err)
	}

	names := make([]string, 0, len(status.Taps))
	for _, tp := range status.Taps {
		names = append(names, tp.Name)
	}

	return names
}

// A triggered PostStart replaces the taps of the one before: nothing records
// them after it, so they would outlive the experiment. When it cannot delete
// them, it keeps them in the status and creates none.
func TestTapReplacesItsTapsWhenTriggered(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	// calls 0 to 2 create the taps, 3 to 5 delete them, 6 to 8 create others,
	// and 9 to 11 fail to delete those
	var (
		busy = errors.New("tap busy")
		fake = &tapScriptMM{hosts: mm.Hosts{{Name: "compute1"}}, fails: append(make([]error, 9), busy, busy, busy)}
	)

	tapInstallMM(t, fake)

	var (
		exp    = tapAppExperiment(t, tapThreeTaps())
		tapApp Tap
		names  [2][]string
	)

	for i, calls := range []int{3, 9} {
		if err := tapApp.PostStart(context.Background(), exp); err != nil {
			t.Fatalf("PostStart() error = %v", err)
		}

		if fake.calls != calls {
			t.Errorf("after PostStart() %d, %d tap commands, want %d", i+1, fake.calls, calls)
		}

		names[i] = tapStatusNames(t, exp)
	}

	if len(names[1]) != 3 || slices.Equal(names[0], names[1]) {
		t.Errorf("the second PostStart() recorded taps %v, want three in place of %v", names[1], names[0])
	}

	err := tapApp.PostStart(context.Background(), exp)
	if err == nil || !strings.Contains(err.Error(), "deleting the host taps created before") || fake.calls != 12 {
		t.Errorf("PostStart() that cannot delete its taps error = %v after %d tap commands, want the failed deletes after 12",
			err, fake.calls)
	}

	if diff := cmp.Diff(names[1], tapStatusNames(t, exp)); diff != "" {
		t.Errorf("taps recorded after PostStart() cannot delete them mismatch (-want +got):\n%s", diff)
	}
}

// tapStore lists running experiments, by name, that each have a tap.
type tapStore struct {
	store.Store

	subnets map[string]string
}

func (s tapStore) List(...string) (store.Configs, error) {
	configs := make(store.Configs, 0, len(s.subnets))

	for name, subnet := range s.subnets {
		configs = append(configs, store.Config{
			Version:  "phenix.sandia.gov/v1",
			Kind:     "Experiment",
			Metadata: store.ConfigMetadata{Name: name},
			Spec:     map[string]any{"experimentName": name},
			Status: map[string]any{
				"startTime": "2026-01-02T15:04:05Z",
				"apps":      map[string]any{"tap": map[string]any{"taps": []any{map[string]any{"subnet": subnet}}}},
			},
		})
	}

	return configs, nil
}

// An experiment that replaces its taps can use their subnets again, but not
// those of another running experiment.
func TestTapReusesItsOwnSubnets(t *testing.T) { //nolint:paralleltest // replaces store.DefaultStore
	tapInstallMM(t, &tapScriptMM{})

	store.DefaultStore = tapStore{subnets: map[string]string{ //nolint:reassign // tapInstallMM restores it
		"tap-test": "10.213.0.0/30", "other": "10.213.0.4/30",
	}}

	if got := (Tap{}).discoverUsedPairs("tap-test"); len(got) != 1 || got[0].String() != "10.213.0.4/30" {
		t.Errorf("discoverUsedPairs(tap-test) = %v, want [10.213.0.4/30]", got)
	}
}

// Cleanup clears the status of the taps it deleted, so a second Cleanup
// deletes nothing.
func TestTapCleanupClearsTheStatus(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	fake := &tapScriptMM{}
	tapInstallMM(t, fake)

	exp := tapAppExperiment(t, nil)
	exp.Status.SetAppStatus("tap", TapAppStatus{Host: "compute1", Taps: []*tap.Tap{
		{VLAN: "EXP", Name: "aaaaaaaa-tapapp"},
		{VLAN: "OTHER", Name: "bbbbbbbb-tapapp"},
	}})

	var tapApp Tap

	if err := tapApp.Cleanup(context.Background(), exp); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	if fake.calls != 2 {
		t.Errorf("Cleanup() sent %d tap commands, want 2 deletes", fake.calls)
	}

	if host, vlans, ok := tapStatusVLANs(t, exp); ok {
		t.Errorf("Cleanup() left taps %v on %s in the status, want no status", vlans, host)
	}

	if err := tapApp.Cleanup(context.Background(), exp); err != nil {
		t.Errorf("a second Cleanup() error = %v, want nil", err)
	}

	if fake.calls != 2 {
		t.Errorf("a second Cleanup() sent %d more tap commands, want none", fake.calls-2)
	}
}

// Cleanup keeps in the status only the taps it failed to delete, and a later
// Cleanup deletes only those.
func TestTapCleanupKeepsTheTapsItCannotDelete(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	fake := &tapScriptMM{fails: []error{errors.New("tap busy")}}
	tapInstallMM(t, fake)

	exp := tapAppExperiment(t, nil)
	exp.Status.SetAppStatus("tap", TapAppStatus{Host: "compute1", Taps: []*tap.Tap{
		{VLAN: "EXP", Name: "aaaaaaaa-tapapp"},
		{VLAN: "OTHER", Name: "bbbbbbbb-tapapp"},
	}})

	var tapApp Tap

	err := tapApp.Cleanup(context.Background(), exp)
	if err == nil || !strings.Contains(err.Error(), "deleting host tap for VLAN EXP") {
		t.Errorf("Cleanup() with a failed delete of EXP error = %v, want deleting host tap for VLAN EXP", err)
	}

	host, vlans, ok := tapStatusVLANs(t, exp)
	if !ok || host != "compute1" || !slices.Equal(vlans, []string{"EXP"}) {
		t.Errorf("Cleanup() left taps %v on %q (status %t), want [EXP] on compute1", vlans, host, ok)
	}

	if err := tapApp.Cleanup(context.Background(), exp); err != nil {
		t.Errorf("a second Cleanup() error = %v, want nil", err)
	}

	if fake.calls != 3 {
		t.Errorf("two Cleanup() calls sent %d tap commands, want 3: EXP, OTHER, then EXP again", fake.calls)
	}

	if host, vlans, ok := tapStatusVLANs(t, exp); ok {
		t.Errorf("a second Cleanup() left taps %v on %s in the status, want no status", vlans, host)
	}
}

// The tap app refuses a null entry in its taps before it asks minimega for
// anything.
func TestTapRefusesANullTap(t *testing.T) { //nolint:paralleltest // replaces mm.DefaultMM
	fake := &tapScriptMM{hosts: mm.Hosts{{Name: "compute1"}}}
	tapInstallMM(t, fake)

	exp := tapAppExperiment(t, []any{map[string]any{"vlan": "EXP", "ip": "10.0.0.254/24"}, nil})

	var tapApp Tap

	err := tapApp.PostStart(context.Background(), exp)
	if err == nil || !strings.Contains(err.Error(), "taps[1] of the tap app is empty") {
		t.Errorf("PostStart() with a null second tap error = %v, want taps[1] of the tap app is empty", err)
	}

	if fake.calls != 0 {
		t.Errorf("PostStart() with a null tap sent %d tap commands, want none", fake.calls)
	}
}
