package app

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestMirrorFilterVMs(t *testing.T) {
	t.Parallel()

	var (
		log = slog.Default()
		vms = []string{"vm1", "router1", "vm2", "firewall1"}
	)

	getNodeType := func(name string) string {
		switch name {
		case "router1":
			return "router"
		case "firewall1":
			return "firewall"
		default:
			return "vm"
		}
	}

	tests := []struct {
		name     string
		hmd      MirrorHostMetadata
		expected []string
	}{
		{
			name:     "single vlan",
			hmd:      mirrorFilterMetadata([]string{"100"}, false),
			expected: []string{"vm1", "router1", "vm2", "firewall1"},
		},
		{
			name:     "multiple vlans, no mirror routed",
			hmd:      mirrorFilterMetadata([]string{"100", "101"}, false),
			expected: []string{"vm1", "vm2"},
		},
		{
			name:     "multiple vlans, mirror routed",
			hmd:      mirrorFilterMetadata([]string{"100", "101"}, true),
			expected: []string{"vm1", "router1", "vm2", "firewall1"},
		},
		{
			name:     "empty vms",
			hmd:      mirrorFilterMetadata([]string{"100", "101"}, false),
			expected: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var inputVMs []string
			if tt.name != "empty vms" {
				inputVMs = make([]string, len(vms))
				copy(inputVMs, vms)
			}

			got := mirrorFilterVMs(log, inputVMs, tt.hmd, "target", getNodeType)
			if diff := cmp.Diff(tt.expected, got); diff != "" {
				t.Errorf("mirrorFilterVMs() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestMirrorFilterVMs_CaseInsensitive(t *testing.T) {
	t.Parallel()

	log := slog.Default()
	vms := []string{"ROUTER1"}
	hmd := mirrorFilterMetadata([]string{"1", "2"}, false)

	getNodeType := func(_ string) string {
		return "ROUTER"
	}

	got := mirrorFilterVMs(log, vms, hmd, "target", getNodeType)
	if len(got) != 0 {
		t.Errorf("mirrorFilterVMs() = %q, want no VMs (ROUTER is a router, case insensitive)", got)
	}
}

func TestMirrorTapNameUsesConfiguredNameOrRandomFallback(t *testing.T) {
	t.Parallel()

	var configured MirrorAppMetadataV1
	configured.TapName = "guarded-mirror"

	if got := mirrorTapName(configured); got != "guarded-mirror" {
		t.Errorf("mirrorTapName(configured) = %q, want %q", got, "guarded-mirror")
	}

	generated := mirrorTapName(MirrorAppMetadataV1{})

	want := regexp.MustCompile(`^[A-Za-z0-9]{8}-mirror$`)
	if !want.MatchString(generated) {
		t.Errorf("mirrorTapName(empty) = %q, want a match for %s", generated, want)
	}
}

func TestCheckMirrorBudget(t *testing.T) {
	t.Parallel()

	errShell := errors.New("mesh failed")

	for name, tt := range map[string]struct {
		out     string
		err     error
		wantErr error
	}{
		"empty":         {out: "[]"},
		"one left":      {out: mirrorRows(31)},
		"full":          {out: mirrorRows(32), wantErr: errMirrorBudget},
		"unreadable":    {out: "no row", wantErr: errMirrorList},
		"command fails": {err: errShell, wantErr: errShell},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var sent []string

			shell := func(_ context.Context, host, cmd string) (string, error) {
				sent = append(sent, host+": "+cmd)

				return tt.out, tt.err
			}

			if err := checkMirrorBudget(t.Context(), shell, "phenix", "compute1"); !errors.Is(err, tt.wantErr) {
				t.Errorf("checkMirrorBudget() = %v, want %v", err, tt.wantErr)
			}

			if diff := cmp.Diff([]string{"compute1: ovs-vsctl get bridge phenix mirrors"}, sent); diff != "" {
				t.Errorf("checkMirrorBudget() commands mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCreateMirrorArg(t *testing.T) {
	t.Parallel()

	const want = "--id=@m create mirror name=abc123 select-dst-port=@i0,@i1 select-vlan=101,102 output-port=@o " +
		"external_ids:minimega-namespace=exp1 external_ids:minimega-kind=app-mirror"

	got, err := createMirrorArg("abc123", "exp1", []string{"@i0", "@i1"}, []string{"101", "102"})
	if err != nil || got != want {
		t.Errorf("createMirrorArg(exp1) = %q, %v, want %q, nil", got, err, want)
	}

	// phenix accepts each of these as an experiment name
	for _, name := range []string{"lab@1", "exp_1.a-b"} {
		got, err := createMirrorArg("abc123", name, []string{"@i0"}, []string{"101"})
		if err != nil || !strings.Contains(got, "external_ids:minimega-namespace="+name+" ") {
			t.Errorf("createMirrorArg(experiment %q) = %q, %v, want the name in the tag, nil", name, got, err)
		}
	}

	for _, name := range []string{"", "exp 1", "exp1 -- del-br phenix", "$(id)", "--"} {
		if _, err := createMirrorArg("abc123", name, []string{"@i0"}, []string{"101"}); err == nil {
			t.Errorf("createMirrorArg(experiment %q) = nil error, want an error", name)
		}
	}
}

// mirrorRows is the answer of ovs-vsctl for a bridge with this many mirrors.
func mirrorRows(count int) string {
	return "[" + strings.Join(slices.Repeat([]string{"uuid"}, count), ", ") + "]"
}

func mirrorFilterMetadata(vlans []string, routed bool) MirrorHostMetadata {
	return MirrorHostMetadata{
		Interface:    "",
		VLANs:        vlans,
		HIL:          nil,
		SetupOVS:     false,
		MirrorRouted: routed,
	}
}
