package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"phenix/store"
	"phenix/store/storetest"
	"phenix/types"
	"phenix/util/common"
	"phenix/util/mm"
)

type runtimeMM struct {
	mm.MM

	hosts mm.Hosts
	vms   mm.VMs
}

func (m runtimeMM) GetClusterHosts(bool, bool) (mm.Hosts, error) {
	return m.hosts, nil
}

func (runtimeMM) GetNamespaces(...mm.Option) ([]mm.Namespace, error) {
	return []mm.Namespace{{Name: "tap-test"}}, nil
}

func (m runtimeMM) GetVMInfo(...mm.Option) mm.VMs {
	return m.vms
}

func TestPopulateRuntimeIncludesVMTapsInExperimentJSON(t *testing.T) {
	originalMM := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = originalMM }) //nolint:reassign // restore test double

	hosts := mm.Hosts{{Name: "compute-0"}}
	vms := mm.VMs{{
		Name: "router",
		Host: "compute-0",
		Taps: []string{"mega_tap101", "mega_tap102"},
	}}
	mm.DefaultMM = runtimeMM{hosts: hosts, vms: vms} //nolint:reassign // install test double

	exp := types.NewExperiment(store.ConfigMetadata{Name: "tap-test"})
	exp.Spec.SetExperimentName("tap-test")

	if err := PopulateRuntime(t.Context(), exp); err != nil {
		t.Fatalf("populating experiment runtime details: %v", err)
	}

	if len(exp.Hosts) != 1 || exp.Hosts[0].Name != hosts[0].Name {
		t.Fatalf("unexpected runtime hosts: %#v", exp.Hosts)
	}

	if len(exp.VMs) != 1 || exp.VMs[0].Name != vms[0].Name {
		t.Fatalf("unexpected runtime VMs: %#v", exp.VMs)
	}

	data, err := json.Marshal(exp)
	if err != nil {
		t.Fatalf("marshaling experiment: %v", err)
	}

	var payload struct {
		VMs []struct {
			Taps []string `json:"taps"`
		} `json:"vms"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("unmarshaling experiment JSON: %v", err)
	}

	if len(payload.VMs) != 1 || len(payload.VMs[0].Taps) != 2 {
		t.Fatalf("VM taps missing from experiment JSON: %s", data)
	}
}

// TestUserAppGetsTheHostnameSuffixes is a regression test: apps trimmed only
// the default suffixes -minimega and -phenix from host names to tell the
// headnode, since phenix passed them no --hostname-suffixes.
func TestUserAppGetsTheHostnameSuffixes(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "suffixes")

	if err := os.WriteFile(
		filepath.Join(dir, UserAppPrefix+"suffixes-test"),
		[]byte("#!/bin/sh\ncat >/dev/null\nprintf %s \"$PHENIX_HOSTNAME_SUFFIXES\" > "+out+"\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	originalMM, originalSuffixes := mm.DefaultMM, common.HostnameSuffixes
	t.Cleanup(func() {
		mm.DefaultMM = originalMM                  //nolint:reassign // restore test double
		common.HostnameSuffixes = originalSuffixes //nolint:reassign // restore configuration
	})

	mm.DefaultMM = runtimeMM{hosts: mm.Hosts{{Name: "compute-0"}}} //nolint:reassign // install test double
	common.HostnameSuffixes = "-foo,-bar"                          //nolint:reassign // configure the test

	var u UserApp
	if err := u.Init(Name("suffixes-test")); err != nil {
		t.Fatal(err)
	}

	exp := types.NewExperiment(store.ConfigMetadata{Name: "suffixes-test"})
	exp.Spec.SetExperimentName("suffixes-test")

	if err := u.shellOut(context.Background(), ActionConfigure, exp); err != nil {
		t.Fatalf("running user app: %v", err)
	}

	got, err := os.ReadFile(out)
	if err != nil || string(got) != "-foo,-bar" {
		t.Errorf("the app got PHENIX_HOSTNAME_SUFFIXES %q (%v), want -foo,-bar", got, err)
	}
}

// userAppResult returns an experiment, as a user app returns it, whose
// topology has the given nodes and whose status holds the given status of
// the app "check".
func userAppResult(t *testing.T, nodes []map[string]any, status map[string]any) *types.Experiment {
	t.Helper()

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "user-test"},
		Spec: map[string]any{
			"experimentName": "user-test",
			"topology":       map[string]any{"nodes": nodes},
		},
		Status: map[string]any{"apps": map[string]any{"check": status}},
	})
	if err != nil {
		t.Fatalf("types.DecodeExperimentFromConfig() error = %v", err)
	}

	return exp
}

// userAppNode returns a node named host1 with the given fields.
func userAppNode(fields map[string]any) map[string]any {
	node := map[string]any{"general": map[string]any{"hostname": "host1"}}
	maps.Copy(node, fields)

	return node
}

// The configure and pre-start stages refuse a spec that a user app returns
// when a node has an injection, a deletion or an advanced setting that
// experiment create refuses, and keep the experiment's own spec.
func TestUserAppRefusesAReturnedSpecPhenixRefuses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{
			name:   "an injection without a source",
			fields: map[string]any{"injections": []any{map[string]any{"dst": "/etc/motd"}}},
			want:   `node host1: injection to "/etc/motd" has no source`,
		},
		{
			name:   "a deletion without a path",
			fields: map[string]any{"deletions": []any{map[string]any{"description": "no path"}}},
			want:   "node host1: deletion 1 has no path",
		},
		{
			name:   "an advanced key with a control character",
			fields: map[string]any{"advanced": map[string]any{"bad\x00key": "1"}},
			want:   `node host1: advanced setting "bad\x00key" contains a control character`,
		},
	} {
		for _, action := range []Action{ActionConfigure, ActionPreStart} {
			t.Run(fmt.Sprintf("%s in %s", tc.name, action), func(t *testing.T) {
				t.Parallel()

				u := UserApp{options: NewOptions(Name("check"))}
				exp := types.NewExperiment(store.ConfigMetadata{Name: "user-test"})
				own := exp.Spec

				err := u.adoptResult(action, exp, userAppResult(t, []map[string]any{userAppNode(tc.fields)}, nil))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("adoptResult(%s) error = %v, want %s", action, err, tc.want)
				}

				if exp.Spec != own {
					t.Errorf("adoptResult(%s) took the refused spec into the experiment", action)
				}
			})
		}
	}
}

// The checks of a returned spec skip an external node, which minimega never
// launches or injects into.
func TestUserAppTakesAnExternalNodeUnchecked(t *testing.T) {
	t.Parallel()

	u := UserApp{options: NewOptions(Name("check"))}
	exp := types.NewExperiment(store.ConfigMetadata{Name: "user-test"})
	result := userAppResult(t, []map[string]any{userAppNode(map[string]any{
		"external":   true,
		"injections": []any{map[string]any{"dst": "/etc/motd"}},
	})}, nil)

	if err := u.adoptResult(ActionConfigure, exp, result); err != nil {
		t.Fatalf("adoptResult(configure) with an external node error = %v, want nil", err)
	}

	if exp.Spec != result.Spec {
		t.Errorf("adoptResult(configure) did not take the returned spec")
	}
}

// The running stage of a user app stores the status that the app returns, and nothing else: another app can store its
// own status at the same time, and the caller of the stage stores only the running flag.
func TestUserAppStoresItsStatusAfterTheRunningStage(t *testing.T) {
	const name = "status-test"

	dir := t.TempDir()
	script := `#!/bin/sh
cat >/dev/null
echo '{"metadata":{"name":"exp"},"spec":{"experimentName":"exp","baseDir":"/changed"},"status":{"apps":{"status-test":{"runs":3}}}}'
`

	if err := os.WriteFile(filepath.Join(dir, UserAppPrefix+name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	original := mm.DefaultMM
	t.Cleanup(func() { mm.DefaultMM = original }) //nolint:reassign // restore test double

	mm.DefaultMM = runtimeMM{hosts: mm.Hosts{{Name: "compute-0"}}} //nolint:reassign // install test double

	storetest.Use(t)

	c := &store.Config{
		Version: "phenix.sandia.gov/v1", Kind: "Experiment", Metadata: store.ConfigMetadata{Name: "exp"},
		Spec:   map[string]any{"experimentName": "exp", "baseDir": "/stored", "topology": map[string]any{"nodes": []any{}}},
		Status: map[string]any{"startTime": "2026-01-01T00:00:00Z", "apps": map[string]any{name: map[string]any{"runs": 1}}},
	}
	if err := store.Create(c); err != nil {
		t.Fatalf("store.Create(exp) error = %v", err)
	}

	exp, err := types.DecodeExperimentFromConfig(*c)
	if err != nil {
		t.Fatalf("types.DecodeExperimentFromConfig(exp) error = %v", err)
	}

	// another app stores its status after the stage read the experiment
	c.Status["apps"] = map[string]any{name: map[string]any{"runs": 1}, "soh": map[string]any{"done": true}}
	if err := store.Update(c); err != nil {
		t.Fatalf("store.Update(exp) error = %v", err)
	}

	if err := (UserApp{options: NewOptions(Name(name))}).Running(t.Context(), exp); err != nil {
		t.Fatalf("Running(exp) error = %v", err)
	}

	if err := store.Get(c); err != nil {
		t.Fatalf("store.Get(exp) error = %v", err)
	}

	want := map[string]any{name: map[string]any{"runs": float64(3)}, "soh": map[string]any{"done": true}}
	if diff := cmp.Diff(want, c.Status["apps"]); diff != "" {
		t.Errorf("stored app status after Running(exp) mismatch (-want +got):\n%s", diff)
	}

	if got := c.Spec["baseDir"]; got != "/stored" {
		t.Errorf("stored base directory after Running(exp) = %v, want it unchanged", got)
	}
}

// A user app that returns no spec does not make the configure stage panic.
func TestUserAppTakesANilSpec(t *testing.T) {
	t.Parallel()

	u := UserApp{options: NewOptions(Name("check"))}
	exp := types.NewExperiment(store.ConfigMetadata{Name: "user-test"})
	result := types.NewExperiment(store.ConfigMetadata{Name: "user-test"})
	result.Spec = nil

	if err := u.adoptResult(ActionConfigure, exp, result); err != nil {
		t.Errorf("adoptResult(configure) with a nil spec error = %v, want nil", err)
	}
}

// The cleanup stage only warns about a returned spec that the next configure
// or start refuses: it takes the spec and the app's status and returns no
// error, so the cleanup of the apps after it still runs.
func TestUserAppCleanupOnlyWarnsAboutARefusedSpec(t *testing.T) {
	t.Parallel()

	u := UserApp{options: NewOptions(Name("check"))}
	exp := types.NewExperiment(store.ConfigMetadata{Name: "user-test"})
	result := userAppResult(
		t,
		[]map[string]any{userAppNode(map[string]any{"injections": []any{map[string]any{"dst": "/etc/motd"}}})},
		map[string]any{"cleaned": true},
	)

	if err := u.adoptResult(ActionCleanup, exp, result); err != nil {
		t.Fatalf("adoptResult(cleanup) with an injection without a source error = %v, want nil", err)
	}

	if exp.Spec != result.Spec {
		t.Errorf("adoptResult(cleanup) did not take the returned spec")
	}

	if got := exp.Status.AppStatus()["check"]; !reflect.DeepEqual(got, map[string]any{"cleaned": true}) {
		t.Errorf("adoptResult(cleanup) app status = %v, want map[cleaned:true]", got)
	}
}
