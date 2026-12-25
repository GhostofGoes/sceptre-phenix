package types_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"phenix/store"
	"phenix/types"
	"phenix/types/version"
)

// TestValidateSchemaAccepts proves values are converted to JSON types before
// validation, so Go ints, typed maps and tagged structs validate like a
// decoded JSON document. Both values have a spec, which the Workflow schema
// requires.
func TestValidateSchemaAccepts(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{
			name: "map holding Go ints",
			value: map[string]any{
				"apiVersion": "phenix.sandia.gov/v0",
				"kind":       "Workflow",
				"spec": map[string]any{
					"vlans":     map[string]int{"EXP": 101},
					"vlanRange": map[string]any{"min": 100, "max": 200},
				},
			},
		},
		{
			name: "struct with JSON tags",
			value: store.Config{
				Version: "phenix.sandia.gov/v0",
				Kind:    "Workflow",
				Spec:    map[string]any{"topology": "helloworld"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := types.ValidateSchema("Workflow", "v0", tc.value); err != nil {
				t.Fatalf("ValidateSchema() error = %v", err)
			}
		})
	}
}

// schemaFailure is where a schema error points and the keyword it breaks.
type schemaFailure struct {
	Pointer []string
	Field   string
}

// checkSchemaError returns an error unless err is a validation failure whose
// schema error has the given JSON pointer and breaks the given schema keyword.
func checkSchemaError(err error, pointer []string, field string) error {
	if !errors.Is(err, types.ErrValidationFailed) {
		return fmt.Errorf("error = %w, want ErrValidationFailed", err)
	}

	var schemaErr *openapi3.SchemaError
	if !errors.As(err, &schemaErr) {
		return fmt.Errorf("error %w carries no *openapi3.SchemaError", err)
	}

	want := schemaFailure{Pointer: pointer, Field: field}
	got := schemaFailure{Pointer: schemaErr.JSONPointer(), Field: schemaErr.SchemaField}

	if diff := cmp.Diff(want, got, cmpopts.EquateEmpty()); diff != "" {
		return fmt.Errorf("schema error mismatch (-want +got):\n%s", diff)
	}

	return nil
}

// TestValidateSchemaRejects checks the chain of validation failures, whose
// pointers are relative to the validated value.
func TestValidateSchemaRejects(t *testing.T) {
	cases := []struct {
		name        string
		value       any
		wantPointer []string
		wantField   string
	}{
		{
			name:        "required property missing",
			value:       map[string]any{"apiVersion": "phenix.sandia.gov/v0"},
			wantPointer: []string{"kind"},
			wantField:   "required",
		},
		{
			name: "nested property of the wrong type",
			value: map[string]any{
				"apiVersion": "phenix.sandia.gov/v0",
				"kind":       "Workflow",
				"spec":       map[string]any{"auto": map[string]any{"update": "yes"}},
			},
			wantPointer: []string{"spec", "auto", "update"},
			wantField:   "type",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkSchemaError(types.ValidateSchema("Workflow", "v0", tc.value), tc.wantPointer, tc.wantField); err != nil {
				t.Errorf("ValidateSchema(Workflow, v0, value): %v", err)
			}
		})
	}
}

// includeTopologies may be a list, a single name (a list of one) or null (a Go topology without
// includes), as the topology decoder reads; a list of anything but names is refused.
func TestValidateSchemaTopologyIncludes(t *testing.T) {
	ver := version.StoredVersion["Topology"]

	for _, includes := range []any{[]string{"base"}, "base", nil} {
		value := map[string]any{"includeTopologies": includes, "nodes": []any{}}

		if err := types.ValidateSchema("Topology", ver, value); err != nil {
			t.Errorf("ValidateSchema(Topology, %s, includeTopologies %#v) error = %v, want nil", ver, includes, err)
		}
	}

	value := map[string]any{"includeTopologies": []any{map[string]any{"name": "x"}}, "nodes": []any{}}

	if err := types.ValidateSchema("Topology", ver, value); !errors.Is(err, types.ErrValidationFailed) {
		t.Errorf("ValidateSchema(Topology, %s, includeTopologies of mappings) error = %v, want %v", ver, err, types.ErrValidationFailed)
	}
}

// TestValidateSchemaExperimentWithoutScenario checks that an experiment
// without a scenario, whose Go spec marshals the scenario to null, is valid.
func TestValidateSchemaExperimentWithoutScenario(t *testing.T) {
	value := map[string]any{"topology": map[string]any{"nodes": []any{}}, "scenario": nil}

	if err := types.ValidateSchema("Experiment", "v1", value); err != nil {
		t.Errorf("ValidateSchema(Experiment, v1, scenario null) error = %v, want nil", err)
	}
}

// TestValidateSchemaLookupErrors proves a missing schema is a lookup failure,
// not a validation failure, so callers can report it as an internal error.
func TestValidateSchemaLookupErrors(t *testing.T) {
	cases := []struct {
		name        string
		component   string
		ver         string
		wantPrefix  string
		invalidKind bool
	}{
		{
			name:        "unknown component",
			component:   "Nope",
			ver:         "v0",
			wantPrefix:  "getting validator for config: invalid kind: no schema definition found for version v0 of Nope",
			invalidKind: true,
		},
		{
			name:        "kind not in that version's schemas",
			component:   "Topology",
			ver:         "v2",
			wantPrefix:  "getting validator for config: invalid kind: no schema definition found for version v2 of Topology",
			invalidKind: true,
		},
		{
			name:        "unknown version",
			component:   "Workflow",
			ver:         "v9",
			wantPrefix:  "getting validator for config: reading embedded OpenAPI schema schemas/v9.yaml: ",
			invalidKind: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := types.ValidateSchema(tc.component, tc.ver, map[string]any{})
			if err == nil || !strings.HasPrefix(err.Error(), tc.wantPrefix) {
				t.Fatalf("ValidateSchema() error = %v, want prefix %q", err, tc.wantPrefix)
			}

			if errors.Is(err, types.ErrValidationFailed) {
				t.Errorf("ValidateSchema() error %v wraps ErrValidationFailed", err)
			}

			if got := errors.Is(err, version.ErrInvalidKind); got != tc.invalidKind {
				t.Errorf("error wraps ErrInvalidKind = %t, want %t", got, tc.invalidKind)
			}
		})
	}
}

// TestValidateConfigSpecErrorChain checks a per-kind schema failure, whose
// pointer is relative to the spec, as ValidateConfigSpec reports it through
// ValidateSchema.
func TestValidateConfigSpecErrorChain(t *testing.T) {
	cfg := store.Config{
		Version:  "phenix.sandia.gov/v2",
		Kind:     "Scenario",
		Metadata: store.ConfigMetadata{Name: "apps"},
		Spec:     map[string]any{"apps": []any{map[string]any{}}},
	}

	if err := checkSchemaError(types.ValidateConfigSpec(cfg), []string{"apps", "0", "name"}, "required"); err != nil {
		t.Errorf("ValidateConfigSpec(Scenario without an app name): %v", err)
	}
}

// TestValidateConfigSpecRejectsWorkflowKind proves a Workflow document cannot
// pass config validation, so phenix config create and POST /configs, which
// validate through config.Create, reject one.
func TestValidateConfigSpecRejectsWorkflowKind(t *testing.T) {
	cfg := store.Config{
		Version:  "phenix.sandia.gov/v0",
		Kind:     "Workflow",
		Metadata: store.ConfigMetadata{Name: "wf"},
		Spec:     map[string]any{"topology": "helloworld"},
	}

	if err := checkSchemaError(types.ValidateConfigSpec(cfg), []string{"kind"}, "enum"); err != nil {
		t.Errorf("ValidateConfigSpec(Workflow config): %v", err)
	}
}

// TestValidateConfigSpecUsesOwnVersion proves a config validates against the
// schema file of its own apiVersion: each kind has a schema at its stored
// version, and a kind at a version whose file does not hold it gives
// ErrValidationFailed that wraps version.ErrInvalidKind.
func TestValidateConfigSpecUsesOwnVersion(t *testing.T) {
	specs := map[string]map[string]any{
		"Topology":   {"nodes": []any{}},
		"Scenario":   {"apps": []any{map[string]any{"name": "app"}}},
		"Experiment": {"topology": map[string]any{"nodes": []any{}}},
		"Image":      {"format": "qcow2", "mirror": "m", "release": "focal", "size": "10G", "variant": "minbase"},
		"User":       {"first_name": "John", "last_name": "Doe", "username": "john"},
		"Role":       {"roleName": "viewer", "policies": []any{}},
	}

	config := func(kind, ver string) store.Config {
		return store.Config{
			Version:  store.APIGroup + "/" + ver,
			Kind:     kind,
			Metadata: store.ConfigMetadata{Name: "own-version"},
			Spec:     specs[kind],
		}
	}

	for kind := range specs {
		t.Run(kind, func(t *testing.T) {
			stored := version.StoredVersion[kind]
			if err := types.ValidateConfigSpec(config(kind, stored)); err != nil {
				t.Errorf("ValidateConfigSpec(%s %s) error = %v", stored, kind, err)
			}

			other := map[string]string{"v1": "v2", "v2": "v1"}[stored]

			err := types.ValidateConfigSpec(config(kind, other))
			if !errors.Is(err, types.ErrValidationFailed) || !errors.Is(err, version.ErrInvalidKind) {
				t.Errorf("ValidateConfigSpec(%s %s) error = %v, want ErrValidationFailed wrapping ErrInvalidKind", other, kind, err)
			}
		})
	}
}

// TestValidateConfigSpecRefusesOtherVersions proves a config is validated
// only at the stored version of its kind, the one experiment create decodes,
// since phenix has no config upgraders: a v1 Scenario is refused whatever the
// shape of its apps, as are a v0 Topology, a Scenario of a later version and
// an Image at another version, and the error names the kind and apiVersion.
func TestValidateConfigSpecRefusesOtherVersions(t *testing.T) {
	app := map[string]any{"name": "e2e-probe", "metadata": map[string]any{"k": "v"}}

	node := map[string]any{
		"type":    "VirtualMachine",
		"general": map[string]any{"hostname": "host-a"},
		"hardware": map[string]any{
			"os_type": "linux",
			"drives":  []any{map[string]any{"image": "ubuntu.qc2"}},
		},
	}

	image := map[string]any{
		"format": "qcow2", "mirror": "http://us.archive.ubuntu.com/ubuntu/",
		"release": "noble", "size": "10G", "variant": "minbase",
	}

	cases := []struct {
		name    string
		version string
		kind    string
		spec    map[string]any
		wantErr string // empty when the config is valid
	}{
		{
			name:    "v2 scenario with a list of apps",
			version: "v2",
			kind:    "Scenario",
			spec:    map[string]any{"apps": []any{app}},
		},
		{
			name:    "v2 scenario with the v1 map of apps",
			version: "v2",
			kind:    "Scenario",
			spec:    map[string]any{"apps": map[string]any{"experiment": []any{app}}},
			wantErr: `Error at "/apps": value must be an array`,
		},
		{
			name:    "v1 scenario with experiment and host apps",
			version: "v1",
			kind:    "Scenario",
			spec: map[string]any{"apps": map[string]any{
				"experiment": []any{app},
				"host": []any{map[string]any{
					"name":  "protonuke",
					"hosts": []any{map[string]any{"hostname": "h1", "metadata": map[string]any{}}},
				}},
			}},
			wantErr: "kind Scenario is not valid at apiVersion v1",
		},
		{
			name:    "v1 scenario with the v2 list of apps",
			version: "v1",
			kind:    "Scenario",
			spec:    map[string]any{"apps": []any{app}},
			wantErr: "kind Scenario is not valid at apiVersion v1",
		},
		{
			name:    "scenario in a later version",
			version: "v3",
			kind:    "Scenario",
			spec:    map[string]any{"apps": []any{app}},
			wantErr: "kind Scenario is not valid at apiVersion v3",
		},
		{
			name:    "v1 topology",
			version: "v1",
			kind:    "Topology",
			spec:    map[string]any{"nodes": []any{node}},
		},
		{
			name:    "v0 topology",
			version: "v0",
			kind:    "Topology",
			spec:    map[string]any{"nodes": []any{node}},
			wantErr: "kind Topology is not valid at apiVersion v0",
		},
		{
			name:    "v2 experiment",
			version: "v2",
			kind:    "Experiment",
			spec:    map[string]any{"topology": map[string]any{"nodes": []any{node}}},
			wantErr: "kind Experiment is not valid at apiVersion v2",
		},
		{
			name:    "image in another version",
			version: "v2",
			kind:    "Image",
			spec:    image,
			wantErr: "kind Image is not valid at apiVersion v2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := store.Config{
				Version:  "phenix.sandia.gov/" + tc.version,
				Kind:     tc.kind,
				Metadata: store.ConfigMetadata{Name: "probe"},
				Spec:     tc.spec,
			}

			err := types.ValidateConfigSpec(cfg)

			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateConfigSpec() error = %v, want nil", err)
				}

				return
			}

			if !errors.Is(err, types.ErrValidationFailed) {
				t.Fatalf("ValidateConfigSpec() error = %v, want ErrValidationFailed", err)
			}

			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("ValidateConfigSpec() error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// TestDecodeScenarioFromConfigV1 checks that experiment create refuses a v1
// Scenario that validation refuses, whatever the shape of its apps, with the
// same unknown version, and decodes the v2 Scenario that validation accepts.
func TestDecodeScenarioFromConfigV1(t *testing.T) {
	cfg := store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Scenario",
		Metadata: store.ConfigMetadata{Name: "v1map"},
	}

	for _, apps := range []any{
		map[string]any{"experiment": []any{map[string]any{"name": "e2e-probe"}}},
		[]any{map[string]any{"name": "e2e-probe"}},
	} {
		cfg.Spec = map[string]any{"apps": apps}

		_, err := types.DecodeScenarioFromConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "unknown scenario version v1") {
			t.Errorf("DecodeScenarioFromConfig(v1, apps %v) error = %v, want an unknown scenario version", apps, err)
		}
	}

	cfg.Version = "phenix.sandia.gov/v2"

	if err := types.ValidateConfigSpec(cfg); err != nil {
		t.Fatalf("ValidateConfigSpec(v2) error = %v", err)
	}

	spec, err := types.DecodeScenarioFromConfig(cfg)
	if err != nil {
		t.Fatalf("DecodeScenarioFromConfig(v2) error = %v", err)
	}

	if apps := spec.Apps(); len(apps) != 1 || apps[0].Name() != "e2e-probe" {
		t.Errorf("DecodeScenarioFromConfig(v2) apps = %v, want one app named e2e-probe", apps)
	}
}
