package soh

import (
	"os"
	"path/filepath"
	"testing"

	"phenix/store"
	"phenix/types"
)

// packetCaptureExperiment returns an experiment, based in a temporary
// directory, whose soh app captures rtu-1's IF0 with the Elastic server at
// address.
func packetCaptureExperiment(t *testing.T, address string) *types.Experiment {
	t.Helper()

	exp, err := types.DecodeExperimentFromConfig(store.Config{
		Version:  "phenix.sandia.gov/v1",
		Kind:     "Experiment",
		Metadata: store.ConfigMetadata{Name: "soh-capture"},
		Spec: map[string]any{
			"experimentName": "soh-capture",
			"baseDir":        t.TempDir(),
			"topology": map[string]any{
				"nodes": []map[string]any{{
					"type":     "VirtualMachine",
					"general":  map[string]any{"hostname": "rtu-1"},
					"hardware": map[string]any{"os_type": "linux", "drives": []map[string]any{{"image": "bennu.qc2"}}},
					"network": map[string]any{"interfaces": []map[string]any{{
						"name": "IF0", "type": "ethernet", "vlan": "EXP", "proto": "static",
						"address": "10.117.4.101", "mask": 24,
					}}},
				}},
			},
			"scenario": map[string]any{
				"apps": []map[string]any{{"name": "soh", "metadata": map[string]any{
					"c2Timeout": "1s",
					"packetCapture": map[string]any{
						"elasticImage":    "elasticsearch.qc2",
						"packetBeatImage": "packetbeat.qc2",
						"elasticServer": map[string]any{
							"hostname":  "soh-elasticsearch-server",
							"ipAddress": address,
							"vlan":      "EXP",
						},
						"captureHosts": map[string]any{"rtu-1": []any{"IF0"}},
					},
				}}},
			},
		},
	})
	if err != nil {
		t.Fatalf("decoding experiment: %v", err)
	}

	return exp
}

// TestSOHConfigureAddsElasticServerOnMGMT checks the Elastic server node soh
// adds to the topology: on the MGMT VLAN, whatever elasticServer.vlan says,
// with the address and prefix length of elasticServer.ipAddress, and with the
// Elasticsearch and Kibana configs soh renders for it. It also checks that soh
// warns that it ignores elasticServer.vlan.
func TestSOHConfigureAddsElasticServerOnMGMT(t *testing.T) {
	t.Parallel()

	const vlanMsg = "ignoring packetCapture.elasticServer.vlan: the Elastic server and monitors always use the MGMT VLAN"

	exp := packetCaptureExperiment(t, "10.117.4.200/24")
	ctx, logs := jsonLogs(t)

	if err := newSOH().Configure(ctx, exp); err != nil {
		t.Fatalf("Configure() error = %v", err)
	}

	if n := warned(t, logs, vlanMsg); n != 1 {
		t.Errorf("Configure() warned %q %d times, want 1", vlanMsg, n)
	}

	servers := exp.Spec.Topology().FindNodesWithLabels("soh-elastic-server")
	if len(servers) != 1 {
		t.Fatalf("Configure() added %d Elastic server nodes, want 1", len(servers))
	}

	ifaces := servers[0].Network().Interfaces()
	if len(ifaces) != 1 {
		t.Fatalf("the Elastic server has %d interfaces, want 1", len(ifaces))
	}

	iface := ifaces[0]
	if iface.VLAN() != "MGMT" || iface.Address() != "10.117.4.200" || iface.Mask() != 24 {
		t.Errorf(
			"the Elastic server's interface is %s/%d on VLAN %s, want 10.117.4.200/24 on MGMT",
			iface.Address(), iface.Mask(), iface.VLAN(),
		)
	}

	for _, name := range []string{"elasticsearch.yml", "kibana.yml"} {
		file := filepath.Join(exp.Spec.BaseDir(), "startup", "soh-elasticsearch-server-"+name)

		if _, err := os.Stat(file); err != nil {
			t.Errorf("Configure() did not render the Elastic server's %s: %v", name, err)
		}
	}
}
