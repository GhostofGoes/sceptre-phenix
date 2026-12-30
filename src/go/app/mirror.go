package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/go-multierror"
	"inet.af/netaddr"

	"phenix/store"
	"phenix/tmpl"
	"phenix/types"
	ifaces "phenix/types/interfaces"
	"phenix/util"
	"phenix/util/mm"
	"phenix/util/plog"
)

const (
	mirrorAppName = "mirror"

	// mirrorSetupOVSTemplate is the script that makes the OVS bridge and the GRE port in a target VM.
	mirrorSetupOVSTemplate = "mirror_setup_ovs.tmpl"

	mirrorTapNameLength = 8
	mirrorNameLength    = 15
	erspanVersion2      = 2
)

// ErrMirrorNetTooSmall is wrapped by the error of the mirror app for a mirror network that does not have an address
// for each cluster host and each mirror host.
var ErrMirrorNetTooSmall = errors.New("mirror network is too small")

func init() { //nolint:gochecknoinits // app registration
	err := RegisterUserApp(mirrorAppName, func() App { return new(Mirror) })
	if err != nil {
		panic(err)
	}
}

// Mirror is the mirror app. It mirrors the traffic of VLANs from each cluster host to an interface of a VM, through
// GRE or ERSPAN tunnels. A stage returns the error that stops it, so a failed stage fails the action of the
// experiment. The cleanup stage only logs a mirror or tap that it cannot remove: it asks each cluster host to remove
// each mirror, and a host without VMs on the mirrored VLANs has none.
type Mirror struct {
	options Options
}

func (m *Mirror) Init(opts ...Option) error {
	m.options = NewOptions(opts...)

	return nil
}

func (*Mirror) Name() string {
	return mirrorAppName
}

// mirrorLogger returns the app logger of ctx with the fields that phenix adds to the logs of a user app.
func mirrorLogger(ctx context.Context, exp *types.Experiment, stage Action) *slog.Logger {
	return plog.LoggerFromContext(ctx, plog.TypePhenixApp).
		With("app", mirrorAppName, "action", string(stage), "exp", exp.Metadata.Name)
}

func (m *Mirror) Configure(ctx context.Context, exp *types.Experiment) error {
	app := exp.App(m.Name())
	if app == nil {
		return fmt.Errorf("%s app not defined in experiment scenario", m.Name())
	}

	amd, err := extractMirrorMetadata(app.Metadata(), exp.Spec.DefaultBridge())
	if err != nil {
		return fmt.Errorf("extracting app metadata: %w", err)
	}

	nw, err := mirrorNet(mirrorLogger(ctx, exp, ActionConfigure), &amd, exp.Metadata.Name)
	if err != nil {
		return fmt.Errorf("determining mirror network: %w", err)
	}

	// The cluster hosts are not known yet. Each experiment has one or more.
	err = checkMirrorNetSize(nw, 1, len(app.Hosts()))
	if err != nil {
		return err
	}

	// For configurations where multiple hosts are configured to receive mirrored
	// traffic, we'll start addressing them at the end of the network range and
	// work our way backwards, and the cluster hosts will be addressed at the
	// beginning of the network range forward.
	ip := nw.Range().To().Prior()

	for _, host := range app.Hosts() {
		var hmd MirrorHostMetadata
		hmd, err = extractMirrorHostMetadata(host.Metadata())
		if err != nil {
			return fmt.Errorf("extracting host metadata for %s: %w", host.Hostname(), err)
		}

		if hmd.Interface == "" {
			return fmt.Errorf("no interface specified for host %s", host.Hostname())
		}

		node := exp.Spec.Topology().FindNodeByName(host.Hostname())
		if node == nil {
			return fmt.Errorf("no node found in topology for %s", host.Hostname())
		}

		var iface ifaces.NodeNetworkInterface

		for _, i := range node.Network().Interfaces() {
			if i.Name() == hmd.Interface {
				iface = i

				break
			}
		}

		// If the configured interface isn't present in the topology, create it.
		if iface == nil {
			iface = node.AddNetworkInterface("ethernet", hmd.Interface, amd.MirrorVLAN)
		}

		// No matter what, set the IP for the configured interface, even if it was
		// already set in the topology.
		iface.SetBridge(amd.MirrorBridge)
		iface.SetProto("static")
		iface.SetAddress(ip.String())
		iface.SetMask(int(nw.Bits()))
		iface.SetGateway("") // just in case it was set in the topology...
		iface.SetVLAN(amd.MirrorVLAN)

		// Decrement IP for next target VM.
		ip = ip.Prior()
	}

	return nil
}

func (m *Mirror) PreStart(ctx context.Context, exp *types.Experiment) error {
	log := mirrorLogger(ctx, exp, ActionPreStart)

	app := exp.App(m.Name())
	if app == nil {
		return fmt.Errorf("%s app not defined in experiment scenario", m.Name())
	}

	startupDir := exp.Spec.BaseDir() + "/startup"

	for _, host := range app.Hosts() {
		hmd, err := extractMirrorHostMetadata(host.Metadata())
		if err != nil {
			return fmt.Errorf("extracting host metadata for %s: %w", host.Hostname(), err)
		}

		if !hmd.SetupOVS {
			continue
		}

		node := exp.Spec.Topology().FindNodeByName(host.Hostname())
		if node == nil {
			return fmt.Errorf("no node found in topology for %s", host.Hostname())
		}

		if strings.EqualFold(node.Hardware().OSType(), osWindows) {
			log.ErrorContext(ctx, "setting up OVS not supported on Windows", "host", host.Hostname())

			continue
		}

		setupFile := startupDir + "/" + host.Hostname() + "-setup-ovs.sh"

		node.AddInject(
			setupFile,
			"/etc/phenix/startup/99-setup-ovs.sh",
			"0755", "",
		)

		// The rename in CreateFileFromTemplate also replaces the file of an earlier start, which can be read-only.
		err = tmpl.CreateFileFromTemplate(mirrorSetupOVSTemplate, nil, setupFile)
		if err != nil {
			return fmt.Errorf("writing OVS setup script to file: %w", err)
		}
	}

	// no need to try to clean up previous experiments if this is a dry run
	if m.options.DryRun {
		return nil
	}

	// The remaining code in this function is essentially the same as the cleanup
	// function, but without logging. We are running the cleanup code here just in
	// case the previous experiment didn't exit cleanly, so we can avoid any
	// post-start errors arising from GRE taps and mirrors already existing on
	// cluster nodes.

	var status MirrorAppStatus

	err := exp.Status.ParseAppStatus(m.Name(), &status)
	if err != nil {
		//nolint:nilerr // Likely no mirror app data in experiment status, so nothing else to do here.
		return nil
	}

	cluster := mirrorCluster(exp)

	for _, cfg := range status.Mirrors {
		// Ignoring errors here since in most cases all the mirrors would have
		// already been removed when the previous experiment was stopped.
		_ = deleteMirror(log, cfg.MirrorName, cfg.MirrorBridge, cluster)
	}

	// Ignoring errors here since in most cases all the taps would have already
	// been removed when the previous experiment was stopped.
	_ = deleteMirrorTap(log, status.TapName, exp.Metadata.Name, cluster)

	return nil
}

func (*Mirror) PostLaunch(context.Context, *types.Experiment) error {
	return nil
}

func (m *Mirror) PostStart(ctx context.Context, exp *types.Experiment) error {
	var (
		err    error
		log    = mirrorLogger(ctx, exp, ActionPostStart)
		dryrun = m.options.DryRun
	)

	app := exp.App(m.Name())
	if app == nil {
		return fmt.Errorf("%s app not defined in experiment scenario", m.Name())
	}

	var amd MirrorAppMetadataV1
	amd, err = extractMirrorMetadata(app.Metadata(), exp.Spec.DefaultBridge())
	if err != nil {
		return fmt.Errorf("extracting app metadata: %w", err)
	}

	// Use the subnet configure gave the mirror hosts, so the cluster host taps
	// end up on the same network as the hosts receiving the mirrored traffic.
	nw, ok := mirrorSensorSubnet(exp)
	if !ok {
		nw, err = mirrorNet(log, &amd, exp.Metadata.Name)
		if err != nil {
			return fmt.Errorf("determining mirror network: %w", err)
		}
	}

	cluster := mirrorCluster(exp)

	err = checkMirrorNetSize(nw, len(cluster), len(app.Hosts()))
	if err != nil {
		return err
	}

	// A second run of the stage, such as a manual run for a running experiment, replaces what the first run made.
	if !dryrun {
		removeEarlierMirrorRun(ctx, log, exp, cluster)
	}

	status := MirrorAppStatus{
		TapName: mirrorTapName(amd),
		Subnet:  nw.Masked().String(),
		Mirrors: make(map[string]MirrorConfig),
	}

	defer func() {
		// don't do any cleanup if no error is being returned or this is a dry run
		if err == nil || dryrun {
			return
		}

		// clean up any taps already created for this mirror
		_ = deleteMirrorTap(log, status.TapName, exp.Metadata.Name, cluster)

		// clean up any mirrors already created for this mirror
		for _, mirror := range status.Mirrors {
			_ = deleteMirror(log, mirror.MirrorName, mirror.MirrorBridge, cluster)
		}
	}()

	err = createMirrorTaps(ctx, log, exp, amd, nw, status, cluster, dryrun)
	if err != nil {
		return err
	}

	err = setupMirrors(ctx, log, exp, app, amd, status, cluster, dryrun)
	if err != nil {
		return err
	}

	// A canceled start records no status, so the removal above runs: the stop that follows cannot remove the mirrors.
	err = ctx.Err()
	if err != nil {
		return fmt.Errorf("setting up mirrors: %w", err)
	}

	exp.Status.SetAppStatus(m.Name(), status)

	return nil
}

func (*Mirror) Running(context.Context, *types.Experiment) error {
	return nil
}

// removeEarlierMirrorRun asks each cluster host to remove the mirrors and the tap of an earlier run of the
// post-start stage for exp, and clears the status of that run. The status is in exp, or only in the store when
// another copy of the experiment ran the stage: a manual run while the start waits for delayed VMs. It logs a
// removal that fails and continues, as the cleanup stage does.
func removeEarlierMirrorRun(ctx context.Context, log *slog.Logger, exp *types.Experiment, cluster map[string][]string) {
	var earlier MirrorAppStatus

	if exp.Status.ParseAppStatus(mirrorAppName, &earlier) != nil {
		var ok bool

		earlier, ok = storedMirrorStatus(exp.Metadata.Name)
		if !ok {
			return
		}
	}

	for _, cfg := range earlier.Mirrors {
		err := deleteMirror(log, cfg.MirrorName, cfg.MirrorBridge, cluster)
		if err != nil {
			log.WarnContext(ctx, "removing mirror of an earlier run", "mirror", cfg.MirrorName, "err", err)
		}
	}

	err := deleteMirrorTap(log, earlier.TapName, exp.Metadata.Name, cluster)
	if err != nil {
		log.WarnContext(ctx, "deleting tap of an earlier run", "tap", earlier.TapName, "err", err)
	}

	exp.Status.SetAppStatus(mirrorAppName, nil)
}

// storedMirrorStatus returns the status of the mirror app that the store has for the experiment name.
func storedMirrorStatus(name string) (MirrorAppStatus, bool) {
	var status, none MirrorAppStatus

	c, err := store.NewConfig("experiment/" + name)
	if err != nil {
		return none, false
	}

	err = store.Get(c)
	if err != nil {
		return none, false
	}

	stored, err := types.DecodeExperimentFromConfig(*c)
	if err != nil || stored.Status == nil {
		return none, false
	}

	if stored.Status.ParseAppStatus(mirrorAppName, &status) != nil {
		return none, false
	}

	return status, true
}

func mirrorTapName(md MirrorAppMetadataV1) string {
	if md.TapName != "" {
		return md.TapName
	}

	// Keep the historical random default when no tap name is configured.
	return util.RandomString(mirrorTapNameLength) + "-mirror"
}

func createMirrorTaps(
	ctx context.Context,
	log *slog.Logger,
	exp *types.Experiment,
	amd MirrorAppMetadataV1,
	nw netaddr.IPPrefix,
	status MirrorAppStatus,
	cluster map[string][]string,
	dryrun bool,
) error {
	// Cluster hosts will be addressed at the beginning of the mirror network
	// going forward (target VMs to receive mirrored data are addressed from the
	// end of the mirror network backwards).
	ip := nw.Range().From().Next()

	// For each cluster host, create tap on mirror VLAN with IP in mirror network.
	// The tap's name is either configured in app metadata or generated as
	// `<random 8 character string>-mirror`.
	// The maximum length of the name is dictated by the maximum length of a Linux
	// interface name, which is 15 characters. Once created, move the tap into a
	// network namespace on the cluster host so it doesn't interfere with other
	// experiments on the same cluster hosts that might be using the same mirror
	// network.
	for host := range cluster {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("creating mirror taps: %w", err)
		}

		log.InfoContext(
			ctx,
			"creating mirror tap",
			"tap",
			status.TapName,
			"vlan",
			amd.MirrorVLAN,
			"host",
			host,
		)

		addr := fmt.Sprintf("%s/%d", ip, nw.Bits())

		if dryrun {
			log.DebugContext(ctx, "[DRYRUN] using IP for tap", "ip", addr)
		} else {
			opts := []mm.TapOption{
				mm.TapHost(host), mm.TapNS(exp.Metadata.Name), mm.TapName(status.TapName),
				mm.TapBridge(amd.MirrorBridge), mm.TapVLANAlias(amd.MirrorVLAN), mm.TapIP(addr),
			}

			err := mm.TapVLAN(opts...)
			if err != nil {
				return fmt.Errorf(
					"creating tap using VLAN %s on host %s: %w",
					amd.MirrorVLAN,
					host,
					err,
				)
			}
		}

		// Increment IP for next cluster host.
		ip = ip.Next()
	}

	return nil
}

func setupMirrors(
	ctx context.Context,
	log *slog.Logger,
	exp *types.Experiment,
	app ifaces.ScenarioApp,
	amd MirrorAppMetadataV1,
	status MirrorAppStatus,
	cluster map[string][]string,
	dryrun bool,
) error {
	// For each target VM specified in the app config, create a GRE tunnel from
	// each host to the VM (mirror network IP was configured for VM in configure
	// stage) and create a mirror on each host using the GRE tunnel as the
	// mirror's output port.
	for _, host := range app.Hosts() {
		hmd, err := extractMirrorHostMetadata(host.Metadata())
		if err != nil {
			return fmt.Errorf("extracting host metadata for %s: %w", host.Hostname(), err)
		}

		log.InfoContext(
			ctx,
			"setting up mirror",
			"to",
			host.Hostname(),
			"vlans",
			len(hmd.VLANs),
			"mirrored_route",
			hmd.MirrorRouted,
		)

		node := exp.Spec.Topology().FindNodeByName(host.Hostname())

		if node == nil {
			log.WarnContext(ctx, "no node found in topology", "host", host.Hostname())

			continue
		}

		if hmd.Interface == "" {
			log.WarnContext(ctx, "no target interface provided for host", "host", host.Hostname())

			continue
		}

		targetIP, err := mirrorTargetIP(node, hmd.Interface)
		if err != nil {
			return fmt.Errorf("getting target IP for %s: %w", host.Hostname(), err)
		}

		if targetIP.IsZero() {
			log.WarnContext(ctx, "no target interface IP configured for host", "host", host.Hostname())

			continue
		}

		name := mirrorName(exp.Metadata.Name, host.Hostname())

		cfg := MirrorConfig{MirrorName: name, MirrorBridge: amd.MirrorBridge, IP: targetIP.String()}
		status.Mirrors[host.Hostname()] = cfg

		for h := range cluster {
			err = ctx.Err()
			if err != nil {
				return fmt.Errorf("setting up mirror to %s: %w", host.Hostname(), err)
			}

			err = setupTunnelAndMirror(
				ctx,
				log,
				exp,
				amd,
				host,
				hmd,
				name,
				targetIP,
				h,
				cluster[h],
				dryrun,
			)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// mirrorName names the GRE port and mirror of a target host. It is the same on
// every start, so a start can find what an earlier one left behind without its
// status, and at most 15 characters, the Linux limit for an interface name.
func mirrorName(exp, host string) string {
	sum := sha256.Sum256([]byte(exp + "/" + host))

	return hex.EncodeToString(sum[:])[:mirrorNameLength]
}

// clearMirror removes the port and mirrors named name from bridge on host. A
// start that was killed in post-start never records them in its status, and the
// stale port makes the next add-port fail.
func clearMirror(ctx context.Context, log *slog.Logger, bridge, name, host string) error {
	ids, err := mm.MeshShellRead(ctx, host, "ovs-vsctl --bare --columns=_uuid find mirror name="+name)
	if err != nil {
		return fmt.Errorf("finding mirror %s on cluster host %s: %w", name, host, err)
	}

	for id := range strings.FieldsSeq(ids) {
		log.InfoContext(ctx, "removing stale mirror", "mirror", name, "host", host)

		err = mm.MeshShell(host, fmt.Sprintf("ovs-vsctl remove bridge %s mirrors %s", bridge, id))
		if err != nil {
			return fmt.Errorf("removing stale mirror %s on cluster host %s: %w", name, host, err)
		}
	}

	err = mm.MeshShell(host, fmt.Sprintf("ovs-vsctl --if-exists del-port %s %s", bridge, name))
	if err != nil {
		return fmt.Errorf("removing stale port %s on cluster host %s: %w", name, host, err)
	}

	return nil
}

// mirrorTargetIP returns the address of the interface ifaceName of node, or the zero IP when node has no such
// interface.
func mirrorTargetIP(node ifaces.NodeSpec, ifaceName string) (netaddr.IP, error) {
	// Get IP to mirror packets to via GRE
	for _, iface := range node.Network().Interfaces() {
		if iface.Name() == ifaceName {
			ip, err := netaddr.ParseIP(iface.Address())
			if err != nil {
				return netaddr.IP{}, fmt.Errorf("parsing address %q of interface %s: %w", iface.Address(), ifaceName, err)
			}

			return ip, nil
		}
	}

	return netaddr.IP{}, nil
}

func setupTunnelAndMirror(
	ctx context.Context,
	log *slog.Logger,
	exp *types.Experiment,
	amd MirrorAppMetadataV1,
	host ifaces.ScenarioAppHost,
	hmd MirrorHostMetadata,
	name string,
	targetIP netaddr.IP,
	clusterHost string,
	clusterVMs []string,
	dryrun bool,
) error {
	if !dryrun {
		err := clearMirror(ctx, log, amd.MirrorBridge, name, clusterHost)
		if err != nil {
			return err
		}
	}

	err := createTunnel(log, amd, name, targetIP, host.Hostname(), clusterHost, dryrun)
	if err != nil {
		return err
	}

	vms := mirrorFilterVMs(log, clusterVMs, hmd, host.Hostname(), func(name string) string {
		node := exp.Spec.Topology().FindNodeByName(name)
		if node == nil {
			// a VM that the topology does not have is not a router or a firewall
			return ""
		}

		return node.Type()
	})

	var command []string

	// only try to build the mirror command if this is not a dry run since
	// building the mirror command uses info about VMs actually deployed
	if !dryrun {
		// Create mirror, using GRE tunnel as the output port
		command, err = buildMirrorCommand(ctx, log, exp, name, amd.MirrorBridge, name, vms, hmd)
		if err != nil {
			return fmt.Errorf("building the mirror command for cluster host %s: %w", clusterHost, err)
		}

		if command == nil {
			// Likely means no VMs scheduled on this cluster host have interfaces in
			// VLANs being mirrored to the target VM.
			return nil
		}

		err = checkMirrorBudget(ctx, mm.MeshShellRead, amd.MirrorBridge, clusterHost)
		if err != nil {
			return err
		}
	}

	log.InfoContext(ctx, "creating mirror", "name", name, "for", host.Hostname(), "host", clusterHost)

	// only create the mirror if this is not a dry run
	if !dryrun {
		err = mm.MeshShell(clusterHost, strings.Join(command, " -- "))
		if err != nil {
			return fmt.Errorf(
				"adding ingress-only mirror %s on cluster host %s: %w",
				name,
				clusterHost,
				err,
			)
		}
	}

	return nil
}

func createTunnel(
	log *slog.Logger,
	amd MirrorAppMetadataV1,
	name string,
	targetIP netaddr.IP,
	targetHostname string,
	clusterHost string,
	dryrun bool,
) error {
	if amd.ERSPAN.Enabled {
		return createERSPANTunnel(log, amd, name, targetIP, targetHostname, clusterHost, dryrun)
	}

	return createGRETunnel(log, amd, name, targetIP, targetHostname, clusterHost, dryrun)
}

func createERSPANTunnel(
	log *slog.Logger,
	amd MirrorAppMetadataV1,
	name string,
	targetIP netaddr.IP,
	targetHostname string,
	clusterHost string,
	dryrun bool,
) error {
	log.Info("creating ERSPAN port", "name", name, "to", targetHostname, "host", clusterHost)

	var cmd string

	switch amd.ERSPAN.Version {
	case 1:
		//nolint:lll // command
		// Create ERSPAN v1 tunnel to target VM
		cmd = fmt.Sprintf(
			`ovs-vsctl add-port %s %s -- set interface %s type=erspan options:remote_ip=%s options:erspan_ver=%d options:erspan_idx=%d`,
			amd.MirrorBridge,
			name,
			name,
			targetIP,
			amd.ERSPAN.Version,
			amd.ERSPAN.Index,
		)
	case erspanVersion2:
		//nolint:lll // command
		// Create ERSPAN v2 tunnel to target VM
		cmd = fmt.Sprintf(
			`ovs-vsctl add-port %s %s -- set interface %s type=erspan options:remote_ip=%s options:erspan_ver=%d options:erspan_dir=%d options:erspan_hwid=%d`,
			amd.MirrorBridge,
			name,
			name,
			targetIP,
			amd.ERSPAN.Version,
			amd.ERSPAN.Direction,
			amd.ERSPAN.HardwareID,
		)
	default:
		return fmt.Errorf(
			"unknown ERSPAN version (%d) configured for %s",
			amd.ERSPAN.Version,
			targetHostname,
		)
	}

	if dryrun {
		log.Debug("[DRYRUN] ERSPAN tunnel command", "cmd", cmd)
	} else {
		err := mm.MeshShell(clusterHost, cmd)
		if err != nil {
			return fmt.Errorf(
				"adding ERSPAN tunnel %s from cluster host %s: %w",
				name,
				clusterHost,
				err,
			)
		}
	}

	return nil
}

func createGRETunnel(
	log *slog.Logger,
	amd MirrorAppMetadataV1,
	name string,
	targetIP netaddr.IP,
	targetHostname string,
	clusterHost string,
	dryrun bool,
) error {
	log.Info("creating GRE port", "name", name, "to", targetHostname, "host", clusterHost)

	// Create GRE tunnel to target VM
	cmd := fmt.Sprintf(
		`ovs-vsctl add-port %s %s -- set interface %s type=gre options:remote_ip=%s`,
		amd.MirrorBridge, name, name, targetIP,
	)

	if dryrun {
		log.Debug("[DRYRUN] GRE tunnel command", "cmd", cmd)
	} else {
		err := mm.MeshShell(clusterHost, cmd)
		if err != nil {
			return fmt.Errorf(
				"adding GRE tunnel %s from cluster host %s: %w",
				name,
				clusterHost,
				err,
			)
		}
	}

	return nil
}

func mirrorFilterVMs(
	log *slog.Logger,
	clusterVMs []string,
	hmd MirrorHostMetadata,
	targetHostname string,
	getNodeType func(string) string,
) []string {
	// list of VMs currently scheduled on this cluster host
	// (we make a copy since we potentially modify it below)
	vms := make([]string, len(clusterVMs))
	copy(vms, clusterVMs)

	// If more than one VLAN is being monitored, don't include router/firewall
	// interfaces in the mirror to avoid duplicate packets. By default, we
	// include routers and firewalls since doing so when monitoring a single
	// VLAN allows the capture of packets leaving the VLAN as well.
	if len(hmd.VLANs) > 1 && !hmd.MirrorRouted {
		// Iterate backwards so elements can be removed while iterating.
		for i, vmName := range slices.Backward(vms) {
			vmType := getNodeType(vmName)

			// check to see if this VM is a router or firewall
			if strings.EqualFold(vmType, "router") ||
				strings.EqualFold(vmType, "firewall") {
				log.Debug(
					"removing VM from list of VMs to mirror",
					"vm",
					vmName,
					"type",
					vmType,
					"mirrored_to",
					targetHostname,
					"vlans",
					len(hmd.VLANs),
					"mirrored_route",
					hmd.MirrorRouted,
				)

				// remove current VM from list of VMs
				vms = append(vms[:i], vms[i+1:]...)
			}
		}
	}

	return vms
}

func (m *Mirror) Cleanup(ctx context.Context, exp *types.Experiment) error {
	log := mirrorLogger(ctx, exp, ActionCleanup)

	// cleanup is not needed if this is a dry run
	if m.options.DryRun {
		log.DebugContext(ctx, "[DRYRUN] skipping cleanup code")

		return nil
	}

	app := exp.App(m.Name())
	if app == nil {
		return fmt.Errorf("%s app not defined in experiment scenario", m.Name())
	}

	_, err := extractMirrorMetadata(app.Metadata(), exp.Spec.DefaultBridge())
	if err != nil {
		return fmt.Errorf("extracting app metadata: %w", err)
	}

	// post-start records the status, and it does not run when the experiment
	// stops first, for example while delayed VMs still wait to start.
	if exp.Status == nil || exp.Status.AppStatus()[m.Name()] == nil {
		log.InfoContext(ctx, "no mirror app status in experiment, nothing to clean up")

		return nil
	}

	cluster := mirrorCluster(exp)

	var status MirrorAppStatus

	err = exp.Status.ParseAppStatus(m.Name(), &status)
	if err != nil {
		return fmt.Errorf("decoding app status: %w", err)
	}

	for _, cfg := range status.Mirrors {
		err = deleteMirror(log, cfg.MirrorName, cfg.MirrorBridge, cluster)
		if err != nil {
			log.ErrorContext(ctx, "removing mirror from cluster", "mirror", cfg.MirrorName, "err", err)
		}
	}

	err = deleteMirrorTap(log, status.TapName, exp.Metadata.Name, cluster)
	if err != nil {
		log.ErrorContext(ctx, "deleting tap from cluster", "tap", status.TapName, "err", err)
	}

	return nil
}

func deleteMirrorTap(log *slog.Logger, name, exp string, cluster map[string][]string) error {
	var errs *multierror.Error

	for host := range cluster {
		errs = multierror.Append(errs, deleteMirrorTapFromHost(log, name, exp, host))
	}

	//nolint:wrapcheck // multierror already wraps errors
	return errs.ErrorOrNil()
}

func deleteMirrorTapFromHost(log *slog.Logger, name, exp, host string) error {
	log.Info("deleting mirror tap", "mirror", name, "host", host)

	opts := []mm.TapOption{
		mm.TapHost(host), mm.TapNS(exp),
		mm.TapName(name), mm.TapDelete(),
	}

	err := mm.TapVLAN(opts...)
	if err != nil {
		return fmt.Errorf("deleting tap %s on host %s: %w", name, host, err)
	}

	return nil
}

func deleteMirror(log *slog.Logger, mirror, bridge string, cluster map[string][]string) error {
	var errs *multierror.Error

	for host := range cluster {
		errs = multierror.Append(errs, deleteMirrorFromHost(log, mirror, bridge, host))
	}

	//nolint:wrapcheck // multierror already wraps errors
	return errs.ErrorOrNil()
}

func deleteMirrorFromHost(log *slog.Logger, mirror, bridge, host string) error {
	log.Info("deleting mirror", "mirror", mirror, "bridge", bridge, "host", host)

	var errs *multierror.Error

	cmd := fmt.Sprintf(
		`ovs-vsctl -- --id=@m get mirror %s -- remove bridge %s mirrors @m`,
		mirror, bridge,
	)

	err := mm.MeshShell(host, cmd)
	if err != nil {
		errs = multierror.Append(
			errs,
			fmt.Errorf(
				"removing mirror %s from bridge %s on cluster host %s: %w",
				mirror,
				bridge,
				host,
				err,
			),
		)
	}

	cmd = fmt.Sprintf(`ovs-vsctl del-port %s %s`, bridge, mirror)

	err = mm.MeshShell(host, cmd)
	if err != nil {
		errs = multierror.Append(
			errs,
			fmt.Errorf(
				"deleting GRE tunnel %s from bridge %s on cluster host %s: %w",
				mirror,
				bridge,
				host,
				err,
			),
		)
	}

	//nolint:wrapcheck // multierror already wraps errors
	return errs.ErrorOrNil()
}

// mirrorNet returns the first subnet, starting at the configured mirror net,
// that no other stored experiment uses. name is the experiment being
// configured.
func mirrorNet(log *slog.Logger, md *MirrorAppMetadataV1, name string) (netaddr.IPPrefix, error) {
	md.Init()

	subnet, err := netaddr.ParseIPPrefix(md.MirrorNet)
	if err != nil {
		return netaddr.IPPrefix{}, fmt.Errorf("parsing mirror net: %w", err)
	}

	stored, failed, err := types.DecodableExperiments(false)
	if err != nil {
		// Without the other experiments, the subnet picked could already be in use.
		return netaddr.IPPrefix{}, fmt.Errorf("getting stored experiments: %w", err)
	}

	for _, f := range failed {
		log.Error("decoding experiment from config", "name", f.Name, "err", f.Err)
	}

	subnet, err = util.UnusedSubnet(subnet, mirrorUsedSubnets(stored, name))
	if err != nil {
		return netaddr.IPPrefix{}, fmt.Errorf("searching for unused subnet for mirror net: %w", err)
	}

	return subnet, nil
}

// checkMirrorNetSize returns an error that wraps ErrMirrorNetTooSmall when the mirror network nw does not have an
// address for each of hosts cluster hosts and targets mirror hosts. The cluster hosts get the addresses after the
// first one, and the mirror hosts the addresses before the last one, so the first and the last are not used. A
// network of two addresses is the exception: it has an address for one cluster host and one mirror host.
func checkMirrorNetSize(nw netaddr.IPPrefix, hosts, targets int) error {
	const (
		enough = 31 // host bits that give more addresses than an experiment can use
		pair   = 2  // the addresses of a point-to-point network
	)

	hostBits := int(nw.IP().BitLen()) - int(nw.Bits())
	if hostBits >= enough {
		return nil
	}

	var (
		size   = 1 << hostBits
		usable = max(size-2, 0) //nolint:mnd // without the first and the last address
		fits   = hosts+targets <= usable
	)

	if size == pair {
		usable, fits = pair, hosts <= 1 && targets <= 1
	}

	if fits {
		return nil
	}

	return fmt.Errorf(
		"%w: %s has %d usable addresses, and %d cluster hosts and %d mirror hosts each need one",
		ErrMirrorNetTooSmall, nw, usable, hosts, targets,
	)
}

// mirrorUsedSubnets returns the mirror subnets of every experiment except the one
// named name. Mirror hosts are addressed in configure, which runs when an
// experiment is created, but the mirror status is only written at the end of
// post-start, so both are checked.
func mirrorUsedSubnets(exps []*types.Experiment, name string) []netaddr.IPPrefix {
	var used []netaddr.IPPrefix

	for _, exp := range exps {
		if exp.Metadata.Name == name {
			continue
		}

		var status MirrorAppStatus

		// Not every experiment uses the mirror app, so don't worry about errors.
		if exp.Status != nil && exp.Status.ParseAppStatus(mirrorAppName, &status) == nil {
			prefix, err := netaddr.ParseIPPrefix(status.Subnet)
			if err == nil {
				used = append(used, prefix.Masked())
			}
		}

		if subnet, ok := mirrorSensorSubnet(exp); ok {
			used = append(used, subnet)
		}
	}

	return used
}

// mirrorSensorSubnet returns the mirror network configure assigned to the mirror
// hosts' interfaces in the experiment topology.
func mirrorSensorSubnet(exp *types.Experiment) (netaddr.IPPrefix, bool) {
	if exp.Spec == nil || exp.Spec.Topology() == nil {
		return netaddr.IPPrefix{}, false
	}

	app := exp.App(mirrorAppName)
	if app == nil {
		return netaddr.IPPrefix{}, false
	}

	for _, host := range app.Hosts() {
		hmd, err := extractMirrorHostMetadata(host.Metadata())
		if err != nil || hmd.Interface == "" {
			continue
		}

		node := exp.Spec.Topology().FindNodeByName(host.Hostname())
		if node == nil {
			continue
		}

		for _, iface := range node.Network().Interfaces() {
			if iface.Name() != hmd.Interface || iface.Address() == "" {
				continue
			}

			prefix, pErr := netaddr.ParseIPPrefix(fmt.Sprintf("%s/%d", iface.Address(), iface.Mask()))
			if pErr == nil {
				return prefix.Masked(), true
			}
		}
	}

	return netaddr.IPPrefix{}, false
}

// Returns a map of cluster hosts, each referencing a slice of names of VMs
// scheduled on the host.
func mirrorCluster(exp *types.Experiment) map[string][]string {
	cluster := make(map[string][]string)

	for vm, host := range exp.Status.Schedules() {
		cluster[host] = append(cluster[host], vm)
	}

	return cluster
}

func buildMirrorCommand(
	ctx context.Context,
	log *slog.Logger,
	exp *types.Experiment,
	name, bridge, port string,
	vms []string,
	hmd MirrorHostMetadata,
) ([]string, error) {
	var (
		vlans   []string
		command = []string{"ovs-vsctl"}
	)

	// convert VLAN aliases to IDs
	for _, vlan := range hmd.VLANs {
		id, ok := exp.Status.VLANs()[vlan]
		if ok {
			vlans = append(vlans, strconv.Itoa(id))
		}
	}

	taps, err := mirrorVLANTaps(ctx, log, exp.Spec.ExperimentName(), vms, vlans)
	if err != nil {
		return nil, err
	}

	// add HIL interfaces to list of taps to mirror
	log.InfoContext(ctx, "adding HIL taps to list of taps to mirror", "taps", hmd.HIL)
	taps = append(taps, hmd.HIL...)

	if len(taps) == 0 {
		return nil, nil
	}

	ids := make([]string, len(taps))

	for i, tap := range taps {
		id := fmt.Sprintf("@i%d", i)

		ids[i] = id
		command = append(command, fmt.Sprintf(`--id=%s get port %s`, id, tap))
	}

	create, err := createMirrorArg(name, exp.Spec.ExperimentName(), ids, vlans)
	if err != nil {
		return nil, err
	}

	command = append(command, "--id=@o get port "+port)
	command = append(command, create)
	command = append(command, fmt.Sprintf(`add bridge %s mirrors @m`, bridge))

	return command, nil
}

// createMirrorArg returns the ovs-vsctl argument that creates the mirror. The
// minimega tags let phenix count the mirror in the budget of the experiment.
func createMirrorArg(name, experiment string, ids, vlans []string) (string, error) {
	err := validateMirrorToken("experiment name", experiment, mirrorExpNameRegex)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf(
		`--id=@m create mirror name=%s select-dst-port=%s select-vlan=%s output-port=@o `+
			`external_ids:minimega-namespace=%s external_ids:minimega-kind=%s`,
		name,
		strings.Join(ids, ","),
		strings.Join(vlans, ","),
		experiment,
		mirrorKind,
	), nil
}

// checkMirrorBudget fails when the bridge on the cluster host already has the
// most mirrors that Open vSwitch applies. It ignores one more without an error.
func checkMirrorBudget(
	ctx context.Context,
	shell func(ctx context.Context, host, cmd string) (string, error),
	bridge, clusterHost string,
) error {
	out, err := shell(ctx, clusterHost, "ovs-vsctl get bridge "+bridge+" mirrors")
	if err != nil {
		return fmt.Errorf(
			"counting mirrors on bridge %s of cluster host %s: %w",
			bridge,
			clusterHost,
			err,
		)
	}

	count, err := countMirrors(out)
	if err != nil {
		return fmt.Errorf("counting mirrors on bridge %s of cluster host %s: %w", bridge, clusterHost, err)
	}

	if count >= ovsMirrorLimit {
		return fmt.Errorf(
			"%w: bridge %s on cluster host %s has %d of %d Open vSwitch mirrors",
			errMirrorBudget,
			bridge,
			clusterHost,
			count,
			ovsMirrorLimit,
		)
	}

	return nil
}

// mirrorVLANTaps returns the taps that the VMs vms of the namespace ns have on the VLAN IDs vlans. Its error wraps
// ErrRuntimeUnknown when minimega does not report every VM: a mirror would then lack the taps of the other VMs.
func mirrorVLANTaps(ctx context.Context, log *slog.Logger, ns string, vms, vlans []string) ([]string, error) {
	var (
		vmSet = make(map[string]struct{})
		taps  []string
	)

	for _, vm := range vms {
		vmSet[vm] = struct{}{}
	}

	aliasRegex := regexp.MustCompile(`(.*) \((\d*)\)`)

	info, observed := mm.GetVMInfoObserved(mm.NS(ns), mm.Context(ctx))
	if !observed.Known {
		return nil, errors.Join(ErrRuntimeUnknown, observed.Err)
	}

	for _, vm := range info {
		if _, ok := vmSet[vm.Name]; !ok {
			continue
		}

		for idx, alias := range vm.Networks {
			// assume by default that `alias` is the actual VLAN ID
			vlanID := alias

			// check to see if `alias` is indeed a VLAN alias (e.g., EXP_1 (101), EXP_2 (102))
			if match := aliasRegex.FindStringSubmatch(alias); match != nil {
				// `match` will be a slice of regex matches (e.g., EXP_1 (101), EXP_1, 101)
				vlanID = match[2]
			}

			// `vlans` will be a slice of VLAN IDs (e.g., 101, 102)
			if slices.Contains(vlans, vlanID) && idx < len(vm.Taps) {
				log.InfoContext(ctx, "adding tap for VM", "tap", vm.Taps[idx], "vlan", vlanID, "vm", vm.Name)

				taps = append(taps, vm.Taps[idx])
			}
		}
	}

	return taps, nil
}
