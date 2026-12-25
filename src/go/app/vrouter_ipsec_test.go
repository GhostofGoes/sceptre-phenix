package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"phenix/types"
	v1 "phenix/types/version/v1"
	v2 "phenix/types/version/v2"
)

// ipsecRouter is a router of TestVrouterIPSecSuites, with its address on the WAN and its ipsec sites.
type ipsecRouter struct {
	name, osType, addr string
	// the node has phenix/default-apps false, so the vrouter app does not configure it
	unmanaged bool
	sites     []any
}

// ipsecTo is an ipsec site from local to the peer at remote, with the suite ("" for none).
func ipsecTo(local, remote, suite string) map[string]any {
	site := map[string]any{"local": local, "remote": remote, "peer": "peer-" + remote[strings.LastIndexAny(remote, ".-")+1:]}
	if suite != "" {
		site["suite"] = suite
	}

	return site
}

func ipsecExperiment(t *testing.T, routers ...ipsecRouter) *types.Experiment {
	t.Helper()

	var (
		nodes = make([]*v1.Node, 0, len(routers))
		app   = &v2.ScenarioApp{NameF: appNameVrouter}
	)

	for _, r := range routers {
		node := vrouterNode(r.name, r.osType)
		node.NetworkF.InterfacesF[1].AddressF = r.addr

		if r.unmanaged {
			node.AnnotationsF = map[string]any{"phenix/default-apps": false}
		}

		nodes = append(nodes, node)
		app.HostsF = append(app.HostsF, &v2.ScenarioAppHost{HostnameF: r.name, MetadataF: map[string]any{"ipsec": r.sites}})
	}

	return vrouterExperiment(t, vrouterScenario(app), nodes...)
}

// ipsecLines returns the lines of router name's rendered config about its IKE and ESP groups, and which of them each
// peer uses.
func ipsecLines(t *testing.T, exp *types.Experiment, name string) []string {
	t.Helper()

	b, err := os.ReadFile(filepath.Join(exp.Spec.BaseDir(), "vrouter", name+".boot"))
	if err != nil {
		t.Fatalf("reading the config of %s: %v", name, err)
	}

	var lines []string

	for line := range strings.Lines(string(b)) {
		if strings.Contains(line, "-group ") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "set vpn ipsec ")))
		}
	}

	return lines
}

// sha1Group are the lines of the group 1W with the suite aes256-sha1-dh2, as they were before there was a choice.
func sha1Group() []string {
	return []string{
		"esp-group ESP-1W lifetime 1800",
		"esp-group ESP-1W mode tunnel",
		"esp-group ESP-1W pfs enable",
		"esp-group ESP-1W proposal 1 encryption aes256",
		"esp-group ESP-1W proposal 1 hash sha1",
		"ike-group IKE-1W key-exchange ikev2",
		"ike-group IKE-1W lifetime 3600",
		"ike-group IKE-1W proposal 1 encryption aes256",
		"ike-group IKE-1W proposal 1 hash sha1",
	}
}

// sha256Group are the lines of a group with the suite aes256-sha256-dh19.
func sha256Group(name string) []string {
	return []string{
		"esp-group ESP-" + name + " lifetime 1800",
		"esp-group ESP-" + name + " mode tunnel",
		"esp-group ESP-" + name + " pfs enable",
		"esp-group ESP-" + name + " proposal 1 encryption aes256",
		"esp-group ESP-" + name + " proposal 1 hash sha256",
		"ike-group IKE-" + name + " key-exchange ikev2",
		"ike-group IKE-" + name + " lifetime 3600",
		"ike-group IKE-" + name + " proposal 1 dh-group 19",
		"ike-group IKE-" + name + " proposal 1 encryption aes256",
		"ike-group IKE-" + name + " proposal 1 hash sha256",
	}
}

func usesGroup(peer, name string) []string {
	return []string{
		"site-to-site peer " + peer + " default-esp-group ESP-" + name,
		"site-to-site peer " + peer + " ike-group IKE-" + name,
	}
}

// Two VyOS routers that phenix configures get a suite with Diffie-Hellman group 19 and SHA-256. A site whose other end
// phenix does not configure, or cannot give that suite, keeps the suite it always had, unless the scenario sets one.
func TestVrouterIPSecSuites(t *testing.T) {
	t.Parallel()

	const (
		one, two, outside = "203.0.113.1", "203.0.113.2", "203.0.113.9"
		sha1, sha256      = "aes256-sha1-dh2", "aes256-sha256-dh19"
	)

	for name, tt := range map[string]struct {
		routers []ipsecRouter
		want    map[string][]string
	}{
		"two VyOS routers": {
			routers: []ipsecRouter{
				{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo(one, two, "")}},
				{name: "r2", osType: "VyOS", addr: two, sites: []any{ipsecTo(two, one, "")}},
			},
			want: map[string][]string{
				"r1": slices.Concat(sha256Group("1W"), usesGroup("peer-2", "1W")),
				"r2": slices.Concat(sha256Group("1W"), usesGroup("peer-1", "1W")),
			},
		},
		"two VyOS routers with hostname|iface addresses": {
			routers: []ipsecRouter{
				{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo("r1|eth1", "r2|eth1", "")}},
				{name: "r2", osType: "vyos", addr: two, sites: []any{ipsecTo(two, one, "")}},
			},
			want: map[string][]string{
				"r1": slices.Concat(sha256Group("1W"), usesGroup("peer-r2|eth1", "1W")),
				"r2": slices.Concat(sha256Group("1W"), usesGroup("peer-1", "1W")),
			},
		},
		"one end asks for the old suite": {
			routers: []ipsecRouter{
				{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo(one, two, "")}},
				{name: "r2", osType: "vyos", addr: two, sites: []any{ipsecTo(two, one, sha1)}},
			},
			want: map[string][]string{
				"r1": slices.Concat(sha1Group(), usesGroup("peer-2", "1W")),
				"r2": slices.Concat(sha1Group(), usesGroup("peer-1", "1W")),
			},
		},
		"a peer outside the experiment": {
			routers: []ipsecRouter{{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo(one, outside, "")}}},
			want:    map[string][]string{"r1": slices.Concat(sha1Group(), usesGroup("peer-9", "1W"))},
		},
		"a peer outside the experiment with a suite": {
			routers: []ipsecRouter{{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo(one, outside, sha256)}}},
			want:    map[string][]string{"r1": slices.Concat(sha256Group("1W"), usesGroup("peer-9", "1W"))},
		},
		"a peer that the vrouter app does not configure": {
			routers: []ipsecRouter{
				{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo(one, two, "")}},
				{name: "r2", osType: "vyos", addr: two, unmanaged: true, sites: []any{ipsecTo(two, one, "")}},
			},
			want: map[string][]string{"r1": slices.Concat(sha1Group(), usesGroup("peer-2", "1W"))},
		},
		"a Vyatta peer": {
			routers: []ipsecRouter{
				{name: "r1", osType: "vyos", addr: one, sites: []any{ipsecTo(one, two, "")}},
				{name: "r2", osType: "vyatta", addr: two, sites: []any{ipsecTo(two, one, "")}},
			},
			want: map[string][]string{
				"r1": slices.Concat(sha1Group(), usesGroup("peer-2", "1W")),
				"r2": {"esp-group ESP-1W {", "ike-group IKE-1W {", "default-esp-group ESP-1W", "ike-group IKE-1W"},
			},
		},
		"a VyOS peer and a peer outside the experiment": {
			routers: []ipsecRouter{
				{name: "r1", osType: "vyos", addr: one, sites: []any{
					ipsecTo(one, outside, ""), ipsecTo(one, two, ""), ipsecTo(one, "203.0.113.8", ""),
				}},
				{name: "r2", osType: "vyos", addr: two, sites: []any{ipsecTo(two, one, "")}},
			},
			want: map[string][]string{
				"r1": slices.Concat(sha1Group(), sha256Group("2W"),
					usesGroup("peer-9", "1W"), usesGroup("peer-2", "2W"), usesGroup("peer-8", "1W")),
				"r2": slices.Concat(sha256Group("1W"), usesGroup("peer-1", "1W")),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			exp := ipsecExperiment(t, tt.routers...)

			var v Vrouter
			if err := v.PreStart(t.Context(), exp); err != nil {
				t.Fatalf("PreStart() error = %v", err)
			}

			for router, want := range tt.want {
				if diff := cmp.Diff(want, ipsecLines(t, exp, router)); diff != "" {
					t.Errorf("IKE and ESP groups of %s mismatch (-want +got):\n%s", router, diff)
				}
			}
		})
	}
}

// A suite that would leave the tunnel down stops the experiment start.
func TestVrouterIPSecSuiteErrors(t *testing.T) {
	t.Parallel()

	const one, two = "203.0.113.1", "203.0.113.2"

	for name, tt := range map[string]struct {
		osTypes, suites [2]string
		want            string
	}{
		"a suite that phenix does not know": {
			osTypes: [2]string{"vyos", "vyos"}, suites: [2]string{"aes128-md5", ""},
			want: `site 0 has suite "aes128-md5", want aes256-sha256-dh19 or aes256-sha1-dh2`,
		},
		"two ends with two suites": {
			osTypes: [2]string{"vyos", "vyos"}, suites: [2]string{"aes256-sha1-dh2", "aes256-sha256-dh19"},
			want: "site 0 has suite aes256-sha1-dh2, but its other end r2 has aes256-sha256-dh19",
		},
		"the new suite on a Vyatta router": {
			osTypes: [2]string{"vyatta", "vyos"}, suites: [2]string{"", "aes256-sha256-dh19"},
			want: "site 0 has suite aes256-sha256-dh19, which needs a VyOS router",
		},
		"the new suite with a Vyatta peer": {
			osTypes: [2]string{"vyos", "vyatta"}, suites: [2]string{"aes256-sha256-dh19", ""},
			want: "site 0 has suite aes256-sha256-dh19, but its other end r2 is not a VyOS router",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			exp := ipsecExperiment(t,
				ipsecRouter{name: "r1", osType: tt.osTypes[0], addr: one, sites: []any{ipsecTo(one, two, tt.suites[0])}},
				ipsecRouter{name: "r2", osType: tt.osTypes[1], addr: two, sites: []any{ipsecTo(two, one, tt.suites[1])}},
			)

			var v Vrouter

			err := v.PreStart(t.Context(), exp)
			if !errors.Is(err, ErrIPSecSuite) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("PreStart() error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}
