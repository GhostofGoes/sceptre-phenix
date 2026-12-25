package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mitchellh/mapstructure"

	ifaces "phenix/types/interfaces"
)

// The suites of an ipsec site: the encryption, the hash and the Diffie-Hellman group of its IKE and ESP proposals.
const (
	ipsecSuiteSHA256 = "aes256-sha256-dh19"
	// the suite of each site before there was a choice, which every other end that phenix does not configure has.
	ipsecSuiteSHA1 = "aes256-sha1-dh2"
)

// ErrIPSecSuite is the error for an ipsec suite that a site cannot have.
var ErrIPSecSuite = errors.New("ipsec suite cannot be used")

// IPSecGroup is an IKE group and an ESP group of a VyOS router, for its sites with the same suite.
type IPSecGroup struct {
	suite string

	Name string
	Hash string
	// 0 leaves it out: VyOS then uses group 2
	DHGroup int
}

func newIPSecGroup(name, suite string) IPSecGroup {
	if suite == ipsecSuiteSHA256 {
		return IPSecGroup{suite: suite, Name: name, Hash: "sha256", DHGroup: 19} //nolint:mnd // the group of the suite
	}

	return IPSecGroup{suite: suite, Name: name, Hash: "sha1", DHGroup: 0}
}

// setSuites sets the suite of each site of router, and the groups that a VyOS router needs for them. The two ends of a
// connection need the same suite, so a site with none takes the one of the other end, then ipsecSuiteSHA256 when both
// ends are VyOS routers that phenix configures, and ipsecSuiteSHA1 otherwise.
func (c *IPSecConfig) setSuites(router string, vyos bool, apps []ifaces.ScenarioApp, topo ifaces.TopologySpec) error {
	for i := range c.Sites {
		site := &c.Sites[i]

		if site.Suite != "" && site.Suite != ipsecSuiteSHA256 && site.Suite != ipsecSuiteSHA1 {
			return fmt.Errorf("%w: site %d has suite %q, want %s or %s", ErrIPSecSuite, i, site.Suite,
				ipsecSuiteSHA256, ipsecSuiteSHA1)
		}

		peer := findIPSecPeer(router, *site, apps, topo)

		if site.Suite == "" {
			site.Suite = peer.suite
		}

		if site.Suite == "" {
			site.Suite = ipsecSuiteSHA1

			if vyos && peer.vyos {
				site.Suite = ipsecSuiteSHA256
			}
		}

		switch {
		case peer.suite != "" && peer.suite != site.Suite:
			return fmt.Errorf("%w: site %d has suite %s, but its other end %s has %s", ErrIPSecSuite, i, site.Suite,
				peer.router, peer.suite)
		case site.Suite == ipsecSuiteSHA256 && !vyos:
			return fmt.Errorf("%w: site %d has suite %s, which needs a VyOS router", ErrIPSecSuite, i, site.Suite)
		case site.Suite == ipsecSuiteSHA256 && peer.router != "" && !peer.vyos:
			return fmt.Errorf("%w: site %d has suite %s, but its other end %s is not a VyOS router", ErrIPSecSuite, i,
				site.Suite, peer.router)
		}

		group := slices.IndexFunc(c.Groups, func(g IPSecGroup) bool { return g.suite == site.Suite })
		if group < 0 {
			group = len(c.Groups)
			c.Groups = append(c.Groups, newIPSecGroup(fmt.Sprintf("%dW", group+1), site.Suite))
		}

		site.Group = c.Groups[group].Name
	}

	return nil
}

// ipsecPeer is the router at the other end of an ipsec site, the zero value when phenix does not configure it.
type ipsecPeer struct {
	router string
	vyos   bool
	// the suite that its site sets, "" for none
	suite string
}

// findIPSecPeer returns the other end of site, a site of router: the router whose site in the vrouter app has the
// local and remote addresses of site the other way around.
func findIPSecPeer(router string, site IPSecSite, apps []ifaces.ScenarioApp, topo ifaces.TopologySpec) ipsecPeer {
	for _, app := range apps {
		if app.Name() != appNameVrouter {
			continue
		}

		for _, host := range app.Hosts() {
			node := topo.FindNodeByName(host.Hostname())
			if host.Hostname() == router || node == nil || !isRouterNode(node) {
				continue
			}

			var other IPSecConfig

			// a fault in the other router's sites is an error of its own config, not of this one
			if err := mapstructure.Decode(host.Metadata(), &other); err != nil {
				continue
			}

			for _, s := range other.Sites {
				if err := resolveAddrs(topo, &s.Local, &s.Remote); err != nil {
					continue
				}

				if s.Local == site.Remote && s.Remote == site.Local {
					return ipsecPeer{
						router: host.Hostname(),
						vyos:   strings.EqualFold(node.Hardware().OSType(), osTypeVyos),
						suite:  s.Suite,
					}
				}
			}
		}
	}

	return ipsecPeer{router: "", vyos: false, suite: ""}
}

// isRouterNode reports whether the vrouter app configures node, a router of the experiment.
func isRouterNode(node ifaces.NodeSpec) bool {
	return !node.External() && defaultAppsEnabled(node) &&
		(strings.EqualFold(node.Type(), "router") || strings.EqualFold(node.Type(), "firewall"))
}
