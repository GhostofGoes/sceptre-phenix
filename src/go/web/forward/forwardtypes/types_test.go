package forwardtypes_test

import (
	"net"
	"testing"

	ft "phenix/web/forward/forwardtypes"
)

// ClusterEndpoint gives an address that [net.Dial] takes. An IPv6 address gets
// brackets, and an IPv6 address that has brackets keeps them.
func TestListenerClusterEndpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		host     string
		want     string
		wantHost string // the host that [net.Dial] reads from the address
	}{
		{name: "host name", host: "node1", want: "node1:5900", wantHost: "node1"},
		{name: "IPv4 address", host: "10.0.0.2", want: "10.0.0.2:5900", wantHost: "10.0.0.2"},
		{name: "IPv6 address", host: "fd00::2", want: "[fd00::2]:5900", wantHost: "fd00::2"},
		{name: "IPv6 address with a zone", host: "fe80::2%eth0", want: "[fe80::2%eth0]:5900", wantHost: "fe80::2%eth0"},
		{name: "IPv6 address with brackets", host: "[fd00::2]", want: "[fd00::2]:5900", wantHost: "fd00::2"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := ft.Listener{ClusterHost: tc.host, ClusterPort: 5900}.ClusterEndpoint()
			if got != tc.want {
				t.Errorf("ClusterEndpoint() of host %q = %q, want %q", tc.host, got, tc.want)
			}

			host, port, err := net.SplitHostPort(got)
			if err != nil || host != tc.wantHost || port != "5900" {
				t.Errorf("net.SplitHostPort(%q) = %q, %q, %v, want %q, 5900", got, host, port, err, tc.wantHost)
			}
		})
	}
}
