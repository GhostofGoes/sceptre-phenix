package experiment

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"phenix/store"
	"phenix/store/storetest"
	v1 "phenix/types/version/v1"
	dct "phenix/util/diskchain/diskchaintest"
	"phenix/util/notes"
)

// c2Node is a topology node with hostname, booting from image, that waits
// on the C2 clients of waits.
func c2Node(hostname, image string, waits ...string) map[string]any {
	node := map[string]any{
		"type":     "VirtualMachine",
		"general":  map[string]any{"hostname": hostname},
		"hardware": map[string]any{"os_type": "linux", "drives": []any{map[string]any{"image": image}}},
	}

	if len(waits) > 0 {
		c2 := make([]any, 0, len(waits))
		for _, w := range waits {
			c2 = append(c2, map[string]any{"hostname": w})
		}

		node["delay"] = map[string]any{"c2": c2}
	}

	return node
}

// injectingNode is a topology node with hostname, booting from a snapshot of
// image, that injects src with perms.
func injectingNode(hostname, image, src, perms string) map[string]any {
	return map[string]any{
		"type":     "VirtualMachine",
		"general":  map[string]any{"hostname": hostname, "snapshot": true},
		"hardware": map[string]any{"os_type": "linux", "drives": []any{map[string]any{"image": image}}},
		"injections": []any{
			map[string]any{"src": src, "dst": "/etc/" + src, "permissions": perms},
		},
	}
}

// testImage writes a qcow2 image and returns its path.
func testImage(t *testing.T) string {
	t.Helper()

	image := filepath.Join(t.TempDir(), "a.qc2")
	dct.WriteQcow2(t, image, dct.Qcow2{})

	return image
}

// modeConflict returns two nodes that give source cfg in base different
// permissions, with the source written at mode 0640, and the path of the
// source.
func modeConflict(t *testing.T, base string) ([]any, string) {
	t.Helper()

	image := testImage(t)

	cfg := filepath.Join(base, "cfg")
	if err := os.WriteFile(cfg, []byte("x\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	return []any{injectingNode("a", image, "cfg", "0600"), injectingNode("b", image, "cfg", "0644")}, cfg
}

const wantModeConflict = `give source`

// Experiment create refuses a C2 delay on a hostname no configure app added,
// and still accepts one on a node the startup app marked do not boot, which
// pre-start boots again once its image exists. Create and update refuse two
// nodes that give one source in the base directory different permissions.
func TestCreateAndUpdateHooksCheckTheTopology(t *testing.T) { //nolint:paralleltest // replaces the package store
	missingImage := c2Node("off", "off.qc2")
	missingImage["general"].(map[string]any)["do_not_boot"] = true
	missingImage["annotations"] = map[string]any{v1.DoNotBootReasonAnnotation: "missing disk image"}

	tests := []struct {
		name   string
		stages []string
		nodes  func(t *testing.T, base string) []any
		want   string // the error holds it, or "" for none
	}{
		{
			name:   "a C2 delay on a hostname no configure app added",
			stages: []string{"create"},
			nodes:  func(*testing.T, string) []any { return []any{c2Node("a", "a.qc2", "nothere")} },
			want:   `delay.c2 hostname "nothere" is not a node in the topology`,
		},
		{
			name:   "a C2 delay on a node the startup app marked do not boot",
			stages: []string{"create"},
			nodes:  func(*testing.T, string) []any { return []any{missingImage, c2Node("b", "b.qc2", "off")} },
		},
		{
			name:   "two permissions for one source in the base directory",
			stages: []string{"create", "update"},
			nodes: func(t *testing.T, base string) []any {
				t.Helper()

				nodes, _ := modeConflict(t, base)

				return nodes
			},
			want: wantModeConflict,
		},
	}

	for _, tc := range tests {
		for _, stage := range tc.stages {
			t.Run(stage+"/"+tc.name, func(t *testing.T) {
				storetest.Use(t)

				base := t.TempDir()
				c := hookConfig("exp", map[string]any{
					"experimentName": "exp",
					"baseDir":        base,
					"topology":       map[string]any{"nodes": tc.nodes(t, base)},
				}, map[string]any{})

				err := experimentConfigHook(t.Context(), stage, c)

				if tc.want == "" {
					if err != nil {
						t.Fatalf("experimentConfigHook(%s) error = %v, want nil", stage, err)
					}

					return
				}

				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("experimentConfigHook(%s) error = %v, want one containing %q", stage, err, tc.want)
				}
			})
		}
	}
}

// storeTopologyExperiment stores experiment exp, stopped, with base directory
// base and the topology nodes of nodes.
func storeTopologyExperiment(t *testing.T, base string, nodes []any) {
	t.Helper()

	err := store.Create(&store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "exp"},
		Spec: map[string]any{
			"experimentName": "exp",
			"baseDir":        base,
			"topology":       map[string]any{"nodes": nodes},
		},
		Status: map[string]any{},
	})
	if err != nil {
		t.Fatalf("store.Create(experiment exp) error = %v", err)
	}
}

// Start refuses, once the pre-start apps ran and before it writes the
// minimega script, a C2 delay no VM can end and two nodes that give one
// source in the base directory different permissions. A dry run, which waits
// on no C2 client, reports the C2 delay as a warning.
func TestStartChecksTheTopologyAfterThePreStartApps(t *testing.T) { //nolint:paralleltest // replaces package globals
	t.Run("a C2 delay on a hostname that is not a node", func(t *testing.T) {
		storetest.Use(t)

		base := t.TempDir()
		storeTopologyExperiment(t, base, []any{c2Node("a", testImage(t), "nothere")})
		fake := useStartMM(t, &startMM{readErr: errors.New("minimega got the script")})

		err := Start(notes.Context(t.Context(), false), StartWithName("exp"))

		want := `delay.c2 hostname "nothere" is not a node in the topology`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Start error = %v, want one containing %q", err, want)
		}

		if len(fake.cleared) != 0 {
			t.Errorf("Start cleared namespaces %q, want none", fake.cleared)
		}

		if _, err := os.Stat(base + "/mm_files/exp.mm"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("os.Stat(minimega script) error = %v, want no script", err)
		}
	})

	t.Run("a dry run warns of a C2 delay on a hostname that is not a node", func(t *testing.T) {
		storetest.Use(t)

		storeTopologyExperiment(t, t.TempDir(), []any{c2Node("a", testImage(t), "nothere")})
		useStartMM(t, &startMM{})

		ctx := notes.Context(t.Context(), false)

		if err := Start(ctx, StartWithName("exp"), StartWithDryRun(true)); err != nil {
			t.Fatalf("Start(dry run) error = %v, want none", err)
		}

		want := `delay.c2 hostname "nothere" is not a node in the topology`

		got := notes.Warnings(ctx, true)
		warnings := make([]string, 0, len(got))

		for _, w := range got {
			warnings = append(warnings, w.Error())
		}

		if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, want) }) {
			t.Errorf("Start(dry run) warnings = %q, want one containing %q", warnings, want)
		}
	})

	t.Run("two permissions for one source in the base directory", func(t *testing.T) {
		storetest.Use(t)

		base := t.TempDir()
		nodes, cfg := modeConflict(t, base)
		storeTopologyExperiment(t, base, nodes)
		useStartMM(t, &startMM{readErr: errors.New("minimega got the script")})

		err := Start(notes.Context(t.Context(), false), StartWithName("exp"))
		if err == nil || !strings.Contains(err.Error(), wantModeConflict) {
			t.Fatalf("Start error = %v, want one containing %q", err, wantModeConflict)
		}

		fi, err := os.Stat(cfg)
		if err != nil {
			t.Fatal(err)
		}

		if got := fi.Mode().Perm(); got != 0o640 {
			t.Errorf("source cfg has mode %v, want it left at 640", got)
		}
	})
}
