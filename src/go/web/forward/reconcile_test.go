package forward

import (
	"context"
	"errors"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/sandia-minimega/minimega/v2/pkg/minicli"

	"phenix/api/experiment"
	"phenix/api/vm"
	"phenix/app"
	"phenix/store"
	"phenix/util/mm"
	"phenix/util/mm/mmtest"
	"phenix/util/plog/plogtest"
	"phenix/util/polltest"
	"phenix/util/pubsub"
	ft "phenix/web/forward/forwardtypes"
)

// openTunnel is a tunnel the fake minimega of a cluster keeps.
type openTunnel struct {
	id, src int
	dst     string
	dport   int
}

// cluster is minimega for the reconciler, on one node, node1: the VM states, the VMs without a miniccc client and the
// VNC endpoint are given, and the fake minimega opens, lists and closes the tunnels.
type cluster struct {
	mm.Minimega

	mu       sync.Mutex
	states   map[string]string
	noClient map[string]bool
	open     map[string][]openTunnel
	nextID   int
	// what the VM's node answers to a tunnel listing or to opening a tunnel, "" for success
	listErr, openErr string
	// the failure of a read of the VM states, nil for success
	statesErr error
	vnc       mm.VNCInfo
	// the tunnels asked for, as "<vm> <src port> <dst> <dst port>"
	asked    []string
	listings int
	// the reads of the VM states
	stateReads int
}

func (*cluster) IsHeadnode(string) bool { return true }

func (*cluster) GetVMHost(...mm.Option) (string, error) { return "node1", nil }

func (c *cluster) GetVNCInfo(...mm.Option) (mm.VNCInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.vnc, nil
}

// KillVM leaves the VM as it is: the tests set its state themselves.
func (*cluster) KillVM(...mm.Option) error { return nil }

func (c *cluster) GetVMStates(...mm.Option) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stateReads++

	if c.statesErr != nil {
		return nil, c.statesErr
	}

	return maps.Clone(c.states), nil
}

func (c *cluster) ActiveC2Clients(_ string, refs []mm.C2ClientRef) map[mm.C2ClientRef]bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	active := make(map[mm.C2ClientRef]bool, len(refs))
	for _, ref := range refs {
		active[ref] = !c.noClient[ref.VM]
	}

	return active
}

// set changes the cluster while it serves.
func (c *cluster) set(change func(c *cluster)) {
	c.mu.Lock()
	defer c.mu.Unlock()

	change(c)
}

// handle answers the tunnel commands of the fake minimega.
func (c *cluster) handle(cmd mmtest.Command) []*minicli.Response {
	c.mu.Lock()
	defer c.mu.Unlock()

	fields := strings.Fields(cmd.Base)
	if len(fields) < 4 || fields[0] != "cc" || fields[1] != "tunnel" {
		return nil
	}

	switch {
	case fields[2] == "list":
		c.listings++

		vm := fields[3]

		switch {
		case c.listErr != "":
			return []*minicli.Response{mmtest.Error("node1", c.listErr)}
		case c.noClient[vm]:
			return []*minicli.Response{mmtest.Error("node1", "no such client: "+vm)}
		}

		rows := [][]string{}
		for _, t := range c.open[vm] {
			rows = append(rows, []string{vm, strconv.Itoa(t.id), strconv.Itoa(t.src), t.dst, strconv.Itoa(t.dport)})
		}

		return []*minicli.Response{mmtest.Tabular("node1", []string{"vm", "id", "src port", "dst", "dst port"}, rows...)}
	case fields[2] == "close" && len(fields) == 5:
		id, _ := strconv.Atoi(fields[4])
		c.open[fields[3]] = slices.DeleteFunc(c.open[fields[3]], func(t openTunnel) bool { return t.id == id })
	case len(fields) == 6:
		vm := fields[2]
		src, _ := strconv.Atoi(fields[3])
		dport, _ := strconv.Atoi(fields[5])

		c.asked = append(c.asked, strings.Join(fields[2:], " "))

		if c.openErr != "" {
			return []*minicli.Response{mmtest.Error("node1", c.openErr)}
		}

		for _, tunnels := range c.open {
			for _, t := range tunnels {
				if t.src == src {
					return []*minicli.Response{mmtest.Error("node1", "listen tcp :"+fields[3]+": bind: address already in use")}
				}
			}
		}

		c.nextID++
		c.open[vm] = append(c.open[vm], openTunnel{id: c.nextID, src: src, dst: fields[4], dport: dport})
	}

	return nil
}

// tunnelsAsked returns the tunnels asked for so far, and forgets them.
func (c *cluster) tunnelsAsked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	asked := c.asked
	c.asked = nil

	return asked
}

// useCluster installs c as minimega for forwards, with the store, the running experiments and the forwards of
// useForwards; every VM of c runs unless c gives its state.
func useCluster(t *testing.T, c *cluster, running []string, forwarded ...ft.Listener) *cluster {
	t.Helper()

	useForwards(t, running, nil, forwarded...)

	if c.open == nil {
		c.open = make(map[string][]openTunnel)
	}

	mm.DefaultMM = c //nolint:reassign // install test double; useForwards restores minimega

	mmtest.Use(t, c.handle)

	return c
}

// fakeClock is the clock of the retries, which a test moves.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

// useClock makes a fake clock the clock of the retries until the test ends.
func useClock(t *testing.T) *fakeClock {
	t.Helper()

	clock := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}

	original := now
	now = clock.Now

	t.Cleanup(func() { now = original })

	return clock
}

// storeExperiment stores experiment exp as started at start ("" for stopped), with one VM for each of the
// phenix/startup-autotunnel annotations, by VM name.
func storeExperiment(t *testing.T, start string, autotunnels map[string][]any) {
	t.Helper()

	const name = "exp"

	nodes := make([]any, 0, len(autotunnels))

	for _, vm := range slices.Sorted(maps.Keys(autotunnels)) {
		nodes = append(nodes, map[string]any{
			"type":        "VirtualMachine",
			"general":     map[string]any{"hostname": vm},
			"annotations": map[string]any{"phenix/startup-autotunnel": autotunnels[vm]},
		})
	}

	c, _ := store.NewConfig("experiment/" + name)
	c.Spec = map[string]any{"experimentName": name, "topology": map[string]any{"nodes": nodes}}
	c.Status = map[string]any{"startTime": start}

	if err := store.Get(
		&store.Config{Version: c.Version, Kind: c.Kind, Metadata: c.Metadata},
	); err == nil {
		if err := store.Update(c); err != nil {
			t.Fatalf("store.Update(experiment/%s) = %v", name, err)
		}

		return
	}

	if err := store.Create(c); err != nil {
		t.Fatalf("store.Create(experiment/%s) = %v", name, err)
	}
}

// forwardOf returns the forward held under the key of l, the zero forward when there is none.
func forwardOf(l ft.Listener) ft.Listener {
	forwardsMu.Lock()
	defer forwardsMu.Unlock()

	return forwards[l.ToKey()]
}

// logFields returns the named fields of the records logged with msg since the last take, and forgets every record.
func logFields(t *testing.T, logs *plogtest.Logs, msg string, names ...string) []map[string]any {
	t.Helper()

	records := logs.Records(t, plogtest.Message(msg))
	got := make([]map[string]any, 0, len(records))

	for _, record := range records {
		fields := make(map[string]any, len(names))
		for _, name := range names {
			fields[name] = record[name]
		}

		got = append(got, fields)
	}

	return got
}

// A forward whose open tunnel is gone, as after a VM restart, opens again from the same cluster port, and its close
// and its recovery are logged. The next pass finds the tunnel open and asks for nothing.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards and the logger
func TestReconcileReopensAClosedTunnelOnItsPort(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", SrcPort: 2222, DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusActive,
	}

	c := useCluster(t, &cluster{states: map[string]string{"vm": "RUNNING"}}, []string{"exp"}, forward)
	logs := plogtest.Capture(t)
	before := reaperQueued()

	reconcile(t.Context())

	if diff := cmp.Diff([]string{"vm 50001 127.0.0.1 22"}, c.tunnelsAsked()); diff != "" {
		t.Errorf("reconcile() tunnels asked for mismatch (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]ft.Listener{forward}, heldForwards()); diff != "" {
		t.Errorf("reconcile() forwards mismatch (-want +got):\n%s", diff)
	}

	if got := reaperQueued() - before; got != 0 {
		t.Errorf("reconcile() announced %d changes of a forward that is active again, want 0", got)
	}

	closed := logFields(t, logs, "port forward tunnel closed; phenix opens it again", "exp", "vm", "cport", "reason")
	if diff := cmp.Diff(
		[]map[string]any{{"exp": "exp", "vm": "vm", "cport": 50001.0, "reason": "its tunnel is not listed"}},
		closed,
	); diff != "" {
		t.Errorf("reconcile() closed logs mismatch (-want +got):\n%s", diff)
	}

	active := logFields(t, logs, "port forward active", "exp", "vm", "sport", "dport", "cport", "how")
	if diff := cmp.Diff(
		[]map[string]any{{"exp": "exp", "vm": "vm", "sport": 2222.0, "dport": 22.0, "cport": 50001.0, "how": "opened its tunnel"}},
		active,
	); diff != "" {
		t.Errorf("reconcile() active logs mismatch (-want +got):\n%s", diff)
	}

	reconcile(t.Context())

	if got := c.tunnelsAsked(); len(got) != 0 {
		t.Errorf("reconcile() with the tunnel open asked for %v, want nothing", got)
	}
}

// A tunnel that fails to open is tried again after 5 s, then after twice the last delay up to 2 min. The first
// failure logs a warning, the fifth an error, and the recovery an info record; a success starts the delays again.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards, the logger and the clock
func TestReconcileBacksOffAndLogs(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", SrcPort: 2222, DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusActive,
	}

	clock := useClock(t)
	c := useCluster(
		t,
		&cluster{states: map[string]string{"vm": "RUNNING"}, openErr: "vm busy"},
		[]string{"exp"},
		forward,
	)
	logs := plogtest.Capture(t)

	steps := []struct {
		advance time.Duration
		tries   int
		next    time.Duration
		fix     bool
		status  string
	}{
		{advance: 0, tries: 1, next: 5 * time.Second, status: ft.StatusRetrying},
		{advance: 4 * time.Second, tries: 0, next: time.Second, status: ft.StatusRetrying},
		{advance: time.Second, tries: 1, next: 10 * time.Second, status: ft.StatusRetrying},
		{advance: 10 * time.Second, tries: 1, next: 20 * time.Second, status: ft.StatusRetrying},
		{advance: 20 * time.Second, tries: 1, next: 40 * time.Second, status: ft.StatusRetrying},
		{advance: 40 * time.Second, tries: 1, next: 80 * time.Second, status: ft.StatusRetrying},
		{advance: 80 * time.Second, tries: 1, next: 2 * time.Minute, status: ft.StatusRetrying},
		{advance: 2 * time.Minute, tries: 1, next: 2 * time.Minute, status: ft.StatusRetrying},
		{advance: 2 * time.Minute, tries: 1, fix: true, status: ft.StatusActive},
	}

	for i, step := range steps {
		clock.Advance(step.advance)

		if step.fix {
			c.set(func(c *cluster) { c.openErr = "" })
		}

		due := reconcile(t.Context())

		if got := len(c.tunnelsAsked()); got != step.tries {
			t.Errorf("step %d: reconcile() tried %d times, want %d", i, got, step.tries)
		}

		var wantDue time.Time
		if step.next != 0 {
			wantDue = clock.Now().Add(step.next)
		}

		if !due.Equal(wantDue) {
			t.Errorf("step %d: reconcile() next retry = %v, want %v", i, due, wantDue)
		}

		if held := forwardOf(forward); held.Status != step.status || (held.Error != "") != (step.status == ft.StatusRetrying) {
			t.Errorf("step %d: forward status = %q, error %q; want %q with an error when retrying", i, held.Status, held.Error, step.status)
		}
	}

	// the tunnel closes again, and the next failure is a first one
	c.set(func(c *cluster) { c.open, c.openErr = map[string][]openTunnel{}, "vm busy" })

	if due := reconcile(t.Context()); !due.Equal(clock.Now().Add(retryFirstDelay)) {
		t.Errorf("reconcile() after a success and a new failure: next retry = %v, want in %v", due, retryFirstDelay)
	}

	fields := []string{"exp", "vm", "sport", "dhost", "dport", "cport", "attempt", "next"}
	failure := map[string]any{"exp": "exp", "vm": "vm", "sport": 2222.0, "dhost": "127.0.0.1", "dport": 22.0, "cport": 50001.0}

	with := func(attempt int, next string) map[string]any {
		m := maps.Clone(failure)
		m["attempt"], m["next"] = float64(attempt), next

		return m
	}

	if diff := cmp.Diff([]map[string]any{with(1, "5s"), with(1, "5s")},
		logFields(t, logs, "opening the tunnel of a port forward failed; retrying", fields...),
		cmpopts.IgnoreSliceElements(func(m map[string]any) bool { return m["attempt"] != 1.0 })); diff != "" {
		t.Errorf("warnings mismatch (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]map[string]any{with(5, "1m20s")},
		logFields(t, logs, "opening the tunnel of a port forward keeps failing; still retrying", fields...)); diff != "" {
		t.Errorf("errors mismatch (-want +got):\n%s", diff)
	}

	levels := map[string]int{}
	for _, record := range logs.Records(t, nil) {
		if strings.HasPrefix(record["msg"].(string), "opening the tunnel") || record["msg"] == "port forward active" {
			levels[record["level"].(string)]++
		}
	}

	if diff := cmp.Diff(map[string]int{"WARN": 2, "ERROR": 1, "INFO": 1, "DEBUG": 5}, levels); diff != "" {
		t.Errorf("log levels of the tries mismatch (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]map[string]any{{"attempt": 8.0, "how": "opened its tunnel"}},
		logFields(t, logs, "port forward active", "attempt", "how")); diff != "" {
		t.Errorf("recovery logs mismatch (-want +got):\n%s", diff)
	}
}

// A failed tunnel listing keeps the forwards as they are and warns once, while the VM's miniccc client is active.
// Without a client, the listing fails as the tunnels are gone: the forward waits, without a warning.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards and the logger
func TestReconcileKeepsForwardsWhenListingFails(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusActive,
	}

	c := useCluster(
		t,
		&cluster{states: map[string]string{"vm": "RUNNING"}, listErr: "minimega busy"},
		[]string{"exp"},
		forward,
	)
	logs := plogtest.Capture(t)

	reconcile(t.Context())
	reconcile(t.Context())

	if got := c.tunnelsAsked(); len(got) != 0 {
		t.Errorf("reconcile() with a failed listing asked for %v, want nothing", got)
	}

	if diff := cmp.Diff([]ft.Listener{forward}, heldForwards()); diff != "" {
		t.Errorf("reconcile() with a failed listing forwards mismatch (-want +got):\n%s", diff)
	}

	const failed = "port forwards kept as they are: listing the VM's tunnels failed"

	if diff := cmp.Diff([]map[string]any{{"exp": "exp", "vm": "vm"}}, logFields(t, logs, failed, "exp", "vm")); diff != "" {
		t.Errorf("two passes with a failed listing logged mismatch (-want +got):\n%s", diff)
	}

	c.set(func(c *cluster) { c.listErr, c.noClient = "", map[string]bool{"vm": true} })

	reconcile(t.Context())

	want := forward
	want.Status = ft.StatusWaiting

	if diff := cmp.Diff([]ft.Listener{want}, heldForwards()); diff != "" {
		t.Errorf("reconcile() without a miniccc client forwards mismatch (-want +got):\n%s", diff)
	}

	if n := len(logs.Records(t, plogtest.Message(failed))); n != 1 {
		t.Errorf("reconcile() without a miniccc client logged %d listing failures in all, want the first 1", n)
	}
}

// A forward waits without a word while its VM is paused, and waits while it does not run or has no miniccc client.
// Once the client is late by c2Grace, each check fails; once the client is back, the tunnel opens on the port it had.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards, the logger and the clock
func TestReconcileWaitsForTheVMAndItsClient(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", SrcPort: 2222, DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusActive,
	}

	clock := useClock(t)
	c := useCluster(t, &cluster{states: map[string]string{"vm": "PAUSED"}}, []string{"exp"}, forward)
	logs := plogtest.Capture(t)

	steps := []struct {
		name    string
		advance time.Duration
		change  func(c *cluster)
		status  string
		err     string
		asked   []string
	}{
		{name: "paused", status: ft.StatusActive},
		{name: "killed", change: func(c *cluster) { c.states = map[string]string{} }, status: ft.StatusWaiting},
		{name: "quit", change: func(c *cluster) { c.states["vm"] = "QUIT" }, status: ft.StatusWaiting},
		{
			name:   "started, no client",
			change: func(c *cluster) { c.states["vm"], c.noClient = "RUNNING", map[string]bool{"vm": true} },
			status: ft.StatusWaiting,
		},
		{name: "client late", advance: c2Grace, status: ft.StatusRetrying, err: errNoClient.Error()},
		{
			name:    "client back",
			advance: retryFirstDelay,
			change:  func(c *cluster) { c.noClient = nil },
			status:  ft.StatusActive,
			asked:   []string{"vm 50001 127.0.0.1 22"},
		},
	}

	for _, step := range steps {
		clock.Advance(step.advance)

		if step.change != nil {
			c.set(step.change)
		}

		reconcile(t.Context())

		held := forwardOf(forward)
		if held.Status != step.status || held.Error != step.err {
			t.Errorf("%s: forward status = %q, error %q; want %q, error %q", step.name, held.Status, held.Error, step.status, step.err)
		}

		if diff := cmp.Diff(step.asked, c.tunnelsAsked(), cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("%s: tunnels asked for mismatch (-want +got):\n%s", step.name, diff)
		}

		if step.name == "paused" {
			if n := len(logs.Records(t, nil)); n != 0 || c.listings != 0 {
				t.Errorf("paused: logged %d records and listed tunnels %d times, want none", n, c.listings)
			}
		}
	}

	if held := forwardOf(forward); held.ClusterPort != 50001 {
		t.Errorf("restored forward cluster port = %d, want 50001", held.ClusterPort)
	}
}

// After a restart of phenix ui, the reconciler reads the phenix/startup-autotunnel forwards of each running
// experiment again: it takes over the tunnels that are still open, so it opens no second one, and opens the others.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega and the forwards
func TestReconcileRecoversAfterARestart(t *testing.T) {
	c := useCluster(t, &cluster{
		states: map[string]string{"vm": "RUNNING"},
		open:   map[string][]openTunnel{"vm": {{id: 1, src: 50007, dst: "127.0.0.1", dport: 22}}},
		vnc:    mm.VNCInfo{Host: "node1", Port: 5901},
	}, nil)

	storeExperiment(t, "2026-01-01T00:00:00Z", map[string][]any{"vm": {"22", "8080:80", "5901:VNC"}})

	reconcile(t.Context())

	auto := func(src, dst, cport int, qemu bool) ft.Listener {
		return ft.Listener{
			Exp: "exp", VM: "vm", SrcPort: src, DstHost: "127.0.0.1", DstPort: dst, Owner: "bot",
			Status: ft.StatusActive, Auto: true, ClusterHost: "node1", ClusterPort: cport, QEMU: qemu,
		}
	}

	held := heldForwards()

	var opened int

	for _, l := range held {
		if l.DstPort == 80 {
			opened = l.ClusterPort
		}
	}

	want := []ft.Listener{auto(22, 22, 50007, false), auto(5901, 5900, 5901, true), auto(8080, 80, opened, false)}
	if diff := cmp.Diff(want, held); diff != "" {
		t.Errorf("reconcile() after a restart forwards mismatch (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]string{"vm " + strconv.Itoa(opened) + " 127.0.0.1 80"}, c.tunnelsAsked()); diff != "" {
		t.Errorf("reconcile() after a restart tunnels asked for mismatch (-want +got):\n%s", diff)
	}
}

// A manual forward of a VM that was killed and launched again opens again on its port, as an annotation one does.
// The forwards of an experiment that stopped or started again elsewhere, such as by the phenix command line, are
// dropped and announced; a start reads the annotation's forwards again.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega and the forwards, and counts the broker's queue
func TestReconcileFollowsRuns(t *testing.T) {
	manual := ft.Listener{
		Exp: "exp", VM: "vm", SrcPort: 8080, DstHost: "10.0.0.5", DstPort: 80, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50002, Status: ft.StatusActive,
	}

	c := useCluster(t, &cluster{states: map[string]string{"vm": "RUNNING"}}, nil, manual)

	storeExperiment(t, "2026-01-01T00:00:00Z", map[string][]any{"vm": {"22"}})

	reconcile(t.Context())

	if got := c.tunnelsAsked(); len(got) != 2 || !slices.Contains(got, "vm 50002 10.0.0.5 80") {
		t.Errorf("reconcile() tunnels asked for = %v, want the manual one on port 50002 and the annotation one", got)
	}

	if n := len(heldForwards()); n != 2 {
		t.Fatalf("reconcile() held %d forwards, want 2", n)
	}

	before := reaperQueued()

	storeExperiment(t, "2026-01-01T01:00:00Z", map[string][]any{"vm": {"22"}})
	reconcile(t.Context())

	// the deletes of both forwards, the create of the annotation's forward, and its update once open
	if got := reaperQueued() - before; got != 4 {
		t.Errorf("reconcile() of an experiment started again announced %d forwards, want 4", got)
	}

	held := heldForwards()
	if len(held) != 1 || held[0].Owner != "bot" || held[0].DstPort != 22 {
		t.Errorf("reconcile() of an experiment started again held %+v, want only its annotation forward", held)
	}

	storeExperiment(t, "", map[string][]any{"vm": {"22"}})
	reconcile(t.Context())

	forwardsMu.Lock()
	defer forwardsMu.Unlock()

	if len(forwards) != 0 || len(works) != 0 || len(restores) != 0 {
		t.Errorf("reconcile() of a stopped experiment left forwards %v, works %v, restores %v; want none", forwards, works, restores)
	}
}

// stopMM lists no tunnels, and holds the opening of a tunnel until released.
type stopMM struct {
	tunnelsMM

	entered chan struct{}
	gate    chan struct{}
	closes  atomic.Int32
}

func (*stopMM) GetVMHost(...mm.Option) (string, error) { return "node1", nil }

func (m *stopMM) CreateTunnel(...mm.Option) error {
	m.entered <- struct{}{}
	<-m.gate

	return nil
}

func (m *stopMM) CloseTunnel(...mm.Option) error {
	m.closes.Add(1)

	return nil
}

// A stop during a pass ends the experiment's work: the pass keeps nothing of it, and closes no tunnel, as a close
// would recreate the namespace.
//
//nolint:paralleltest // replaces the store, minimega and the forwards, and counts the broker's queue
func TestStopDuringReconcileDropsEverything(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u", ClusterPort: 50001, Status: ft.StatusActive,
	}

	useForwards(t, []string{"exp"}, nil, forward)

	fake := &stopMM{entered: make(chan struct{}, 1), gate: make(chan struct{})}
	mm.DefaultMM = fake //nolint:reassign // install test double; useForwards restores minimega

	done := make(chan struct{})

	go func() {
		defer close(done)

		reconcile(t.Context())
	}()

	polltest.Within(t, "the reconciler opening the tunnel", func() { <-fake.entered })

	forwardsMu.Lock()
	ctx := works["exp"].ctx
	forwardsMu.Unlock()

	dropExperimentForwards("exp")

	if ctx.Err() == nil {
		t.Error("dropExperimentForwards(exp) left the experiment's work running")
	}

	before := reaperQueued()

	close(fake.gate)
	polltest.Within(t, "the pass ending", func() { <-done })

	if held := heldForwards(); len(held) != 0 {
		t.Errorf("a pass during a stop kept %+v, want nothing", held)
	}

	if n := fake.closes.Load(); n != 0 {
		t.Errorf("a pass during a stop closed %d tunnels, want 0", n)
	}

	if got := reaperQueued() - before; got != 0 {
		t.Errorf("a pass during a stop announced %d changes, want 0", got)
	}
}

// markStopping records in the stored status of experiment name that process pid of this host stops it, or that none
// does for 0.
func markStopping(t *testing.T, name string, pid int) {
	t.Helper()

	host, _ := os.Hostname()

	c, _ := store.NewConfig("experiment/" + name)
	if err := store.Get(c); err != nil {
		t.Fatalf("store.Get(experiment/%s) = %v", name, err)
	}

	delete(c.Status, "stopping")

	if pid != 0 {
		c.Status["stopping"] = map[string]any{"since": "2026-01-01T00:00:00Z", "pid": pid, "host": host}
	}

	if err := store.Update(c); err != nil {
		t.Fatalf("store.Update(experiment/%s) = %v", name, err)
	}
}

// While a process, such as phenix experiment stop, stops an experiment, a pass asks minimega nothing about it, as a
// command creates a cleared namespace again. It keeps the forwards, and opens them again when the stop fails.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega and the forwards
func TestReconcileLeavesAStoppingExperimentAlone(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u", ClusterPort: 50001, Status: ft.StatusActive,
	}

	c := useCluster(t, &cluster{states: map[string]string{"vm": "RUNNING"}}, []string{"exp"}, forward)

	for _, step := range []struct {
		name  string
		pid   int
		asked []string
	}{
		{name: "a live stop", pid: os.Getpid(), asked: nil},
		{name: "a stop whose process is gone", pid: 1 << 30, asked: []string{"vm 50001 127.0.0.1 22"}},
		{name: "another live stop", pid: os.Getpid(), asked: nil},
		{name: "a stop that ended without stopping it", pid: 0, asked: []string{"vm 50001 127.0.0.1 22"}},
	} {
		markStopping(t, "exp", step.pid)

		c.set(func(c *cluster) {
			c.open = make(map[string][]openTunnel)
			c.listings, c.stateReads = 0, 0
		})

		reconcile(t.Context())

		if diff := cmp.Diff(step.asked, c.tunnelsAsked()); diff != "" {
			t.Errorf("reconcile() during %s: tunnels asked for mismatch (-want +got):\n%s", step.name, diff)
		}

		c.set(func(c *cluster) {
			if reads := c.listings + c.stateReads; step.asked == nil && reads != 0 {
				t.Errorf("reconcile() during %s read minimega %d times, want 0", step.name, reads)
			}
		})

		if held := heldForwards(); len(held) != 1 {
			t.Errorf("reconcile() during %s held %+v, want the forward", step.name, held)
		}
	}
}

// clearMM is stopMM with a namespace that a stop clears, or fails to.
type clearMM struct {
	stopMM

	clearErr error
	cleared  atomic.Bool
	// the reads of the VM states, and those after the namespace was cleared
	reads, late atomic.Int32
}

func (m *clearMM) ClearNamespace(string) error {
	m.cleared.Store(m.clearErr == nil)

	return m.clearErr
}

// GetVMInfo gives no VMs, so the other hooks of the stop have nothing to do.
func (*clearMM) GetVMInfo(...mm.Option) mm.VMs { return nil }

func (m *clearMM) GetVMStates(...mm.Option) (map[string]string, error) {
	m.reads.Add(1)

	if m.cleared.Load() {
		m.late.Add(1)
	}

	return map[string]string{"vm": "RUNNING"}, nil
}

// A stop waits for the pass that checks the experiment before it clears the namespace, and no pass asks minimega about
// the experiment after that, not even one that read the store before the stop. A stop that fails gives the forwards
// back to the reconciler.
//
//nolint:paralleltest // replaces the store, minimega and the forwards
func TestStopWaitsForTheReconciler(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u", ClusterPort: 50001, Status: ft.StatusActive,
	}

	for name, clearErr := range map[string]error{"stop": nil, "failed stop": errors.New("minimega is busy")} {
		t.Run(name, func(t *testing.T) {
			useForwards(t, []string{"exp"}, nil, forward)

			fake := &clearMM{
				stopMM:   stopMM{entered: make(chan struct{}, 1), gate: make(chan struct{})},
				clearErr: clearErr,
			}
			mm.DefaultMM = fake //nolint:reassign // install test double; useForwards restores minimega

			passed, stopped := make(chan struct{}), make(chan error, 1)

			go func() {
				defer close(passed)

				reconcile(t.Context())
			}()

			polltest.Within(t, "the reconciler opening the tunnel", func() { <-fake.entered })

			old, stored, err := runningExperiments()
			if err != nil {
				t.Fatalf("runningExperiments() = %v", err)
			}

			go func() {
				stopped <- experiment.Stop(t.Context(), "exp", experiment.StopWithKeepInjectionSnapshots(true))
			}()

			polltest.Until(t, "the stop holding the experiment", func() bool {
				forwardsMu.Lock()
				defer forwardsMu.Unlock()

				return works["exp"].held != 0
			})

			select {
			case err := <-stopped:
				t.Fatalf("experiment.Stop(exp) = %v while the reconciler opened a tunnel, want it to wait", err)
			case <-time.After(50 * time.Millisecond):
			}

			// the pass in progress can still go on with what it read before the stop
			reads := fake.reads.Load()

			followRuns(old, stored, nil)
			polltest.Within(t, "the pass leaving the held experiment alone", func() { reconcileExperiment("exp") })

			if n := fake.reads.Load() - reads; n != 0 {
				t.Errorf("a pass read the VM states of the held experiment %d times, want 0", n)
			}

			close(fake.gate)
			polltest.Within(t, "the pass ending", func() { <-passed })
			polltest.Within(t, "the stop ending", func() { err = <-stopped })

			if !errors.Is(err, clearErr) {
				t.Fatalf("experiment.Stop(exp) = %v, want %v", err, clearErr)
			}

			reconcile(t.Context())

			if n := fake.late.Load(); n != 0 {
				t.Errorf("the reconciler sent %d commands to the cleared namespace, want 0", n)
			}

			want := 0
			if clearErr != nil {
				want = 1
			}

			if held := heldForwards(); len(held) != want {
				t.Errorf("after a %s the reconciler holds %+v, want %d forwards", name, held, want)
			}

			// the pass after a failed stop tries again: once in the pass during the stop, and once here
			if opened := len(fake.entered); opened != want {
				t.Errorf("after a %s the reconciler opened %d tunnels, want %d", name, opened, want)
			}
		})
	}
}

// A stop does not wait without end for a minimega that does not answer.
//
//nolint:paralleltest // replaces the store, minimega, the forwards, the logger and the time a stop waits
func TestStopGivesUpOnAPassThatHangs(t *testing.T) {
	useForwards(t, []string{"exp"}, nil, ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u", ClusterPort: 50001, Status: ft.StatusActive,
	})

	logs := plogtest.Capture(t)

	original := passEndTimeout
	passEndTimeout = time.Millisecond

	t.Cleanup(func() { passEndTimeout = original })

	fake := &stopMM{entered: make(chan struct{}, 1), gate: make(chan struct{})}
	mm.DefaultMM = fake //nolint:reassign // install test double; useForwards restores minimega

	done := make(chan struct{})

	go func() {
		defer close(done)

		reconcile(t.Context())
	}()

	polltest.Within(t, "the reconciler opening the tunnel", func() { <-fake.entered })
	polltest.Within(t, "the stop giving up on the pass", func() { holdForStop("exp") })

	if diff := cmp.Diff([]map[string]any{{"exp": "exp"}},
		logFields(t, logs, "stopping an experiment while minimega still answers for its port forwards", "exp")); diff != "" {
		t.Errorf("holdForStop(exp) logs mismatch (-want +got):\n%s", diff)
	}

	close(fake.gate)
	polltest.Within(t, "the pass ending", func() { <-done })
}

// A VM lifecycle change makes the next pass try at once, whatever the delay, and read a VNC endpoint again.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards and the clock
func TestVMChangeTriesAtOnce(t *testing.T) {
	var (
		retrying = ft.Listener{
			Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
			ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusRetrying, Error: "vm busy",
		}
		vnc = ft.Listener{
			Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 5900, Owner: "u",
			ClusterHost: "node1", ClusterPort: 5901, Status: ft.StatusActive, QEMU: true,
		}
	)

	clock := useClock(t)
	c := useCluster(
		t,
		&cluster{states: map[string]string{"vm": "RUNNING"}, vnc: mm.VNCInfo{Host: "node2", Port: 5902}},
		[]string{"exp"},
		retrying,
		vnc,
	)

	forwardsMu.Lock()
	restores[retrying.ToKey()] = &restore{failures: 3, next: clock.Now().Add(time.Minute)}
	forwardsMu.Unlock()

	reconcile(t.Context())

	if got := c.tunnelsAsked(); len(got) != 0 {
		t.Errorf("reconcile() before the retry is due asked for %v, want nothing", got)
	}

	if held := forwardOf(vnc); held.ClusterPort != 5901 {
		t.Errorf("reconcile() without a VM change read the VNC endpoint again: port %d, want 5901", held.ClusterPort)
	}

	select {
	case <-nudges:
	default:
	}

	if err := vm.Kill(t.Context(), "exp", "vm"); err != nil {
		t.Fatalf("vm.Kill(exp, vm) = %v", err)
	}

	select {
	case <-nudges:
	default:
		t.Error("vm.Kill(exp, vm) did not ask for a pass")
	}

	reconcile(t.Context())

	if diff := cmp.Diff([]string{"vm 50001 127.0.0.1 22"}, c.tunnelsAsked()); diff != "" {
		t.Errorf("reconcile() after a VM change tunnels asked for mismatch (-want +got):\n%s", diff)
	}

	if held := forwardOf(vnc); held.ClusterHost != "node2" || held.ClusterPort != 5902 {
		t.Errorf("reconcile() after a VM change VNC endpoint = %s, want node2:5902", held.ClusterEndpoint())
	}
}

// The reconciler's loop passes at once, and ends with its context, ending the work of every experiment.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega and the forwards
func TestReconcileUntilEndsWithItsContext(t *testing.T) {
	useCluster(t, &cluster{states: map[string]string{"vm": "RUNNING"}}, nil)
	storeExperiment(t, "2026-01-01T00:00:00Z", map[string][]any{"vm": {"22"}})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		reconcileUntil(ctx)
	}()

	polltest.Until(t, "the first pass opening the annotation's forward", func() bool {
		held := heldForwards()

		return len(held) == 1 && held[0].Status == ft.StatusActive
	})

	forwardsMu.Lock()
	work := works["exp"]
	forwardsMu.Unlock()

	cancel()
	polltest.Within(t, "the loop ending", func() { <-done })

	if work.ctx.Err() == nil {
		t.Error("reconcileUntil left the work of exp running after its context ended")
	}
}

// A failed read of the VM states keeps the forwards as they are and warns once for each run of failures: a success
// ends the run, so the next failure warns again.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards and the logger
func TestReconcileKeepsForwardsWhenStatesFail(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusActive,
	}

	c := useCluster(t, &cluster{
		states:    map[string]string{"vm": "RUNNING"},
		open:      map[string][]openTunnel{"vm": {{id: 1, src: 50001, dst: "127.0.0.1", dport: 22}}},
		statesErr: errors.New("minimega busy"),
	}, []string{"exp"}, forward)
	logs := plogtest.Capture(t)

	const failed = "port forwards not checked: reading the VM states failed"

	for _, step := range []struct {
		name     string
		statesOK bool
		warnings int
	}{
		{name: "first failure", warnings: 1},
		{name: "second failure", warnings: 1},
		{name: "success", statesOK: true, warnings: 1},
		{name: "new failure", warnings: 2},
	} {
		c.set(func(c *cluster) {
			c.statesErr = nil
			if !step.statesOK {
				c.statesErr = errors.New("minimega busy")
			}
		})

		reconcile(t.Context())

		if diff := cmp.Diff([]ft.Listener{forward}, heldForwards()); diff != "" {
			t.Errorf("%s: reconcile() forwards mismatch (-want +got):\n%s", step.name, diff)
		}

		if got := c.tunnelsAsked(); len(got) != 0 {
			t.Errorf("%s: reconcile() asked for %v, want nothing", step.name, got)
		}

		records := logs.Records(t, plogtest.Message(failed))
		if len(records) != step.warnings {
			t.Errorf("%s: reconcile() logged %d state read failures in all, want %d", step.name, len(records), step.warnings)
		}

		for _, record := range records {
			if record["level"] != "WARN" || record["exp"] != "exp" {
				t.Errorf("%s: state read failure logged %v, want a warning for exp", step.name, record)
			}
		}
	}
}

// A retry that came due while the pass could not try it, as for a paused VM or a failed read of minimega, is left to
// the ticker: the pass reports no due retry, so the loop does not pass again at once.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards and the clock
func TestReconcileLeavesAMissedRetryToTheTicker(t *testing.T) {
	forward := ft.Listener{
		Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "u",
		ClusterHost: "node1", ClusterPort: 50001, Status: ft.StatusRetrying, Error: "vm busy",
	}

	for name, change := range map[string]func(c *cluster){
		"paused VM":             func(c *cluster) { c.states["vm"] = "PAUSED" },
		"failed state read":     func(c *cluster) { c.statesErr = errors.New("minimega busy") },
		"failed tunnel listing": func(c *cluster) { c.listErr = "minimega busy" },
	} {
		t.Run(name, func(t *testing.T) {
			clock := useClock(t)
			c := useCluster(
				t,
				&cluster{states: map[string]string{"vm": "RUNNING"}},
				[]string{"exp"},
				forward,
			)

			forwardsMu.Lock()
			restores[forward.ToKey()] = &restore{failures: 1, next: clock.Now().Add(retryFirstDelay)}
			forwardsMu.Unlock()

			c.set(change)
			clock.Advance(retryFirstDelay + time.Second)

			if due := reconcile(t.Context()); !due.IsZero() {
				t.Errorf("reconcile() with a %s next retry = %v, want none (now is %v)", name, due, clock.Now())
			}

			if got := c.tunnelsAsked(); len(got) != 0 {
				t.Errorf("reconcile() with a %s asked for %v, want nothing", name, got)
			}
		})
	}
}

// markStarting records in the stored status of experiment name that this process starts it.
func markStarting(t *testing.T, name string) {
	t.Helper()

	host, _ := os.Hostname()

	c, _ := store.NewConfig("experiment/" + name)
	if err := store.Get(c); err != nil {
		t.Fatalf("store.Get(experiment/%s) = %v", name, err)
	}

	c.Status["starting"] = map[string]any{"since": "2026-01-01T00:00:00Z", "pid": os.Getpid(), "host": host}

	if err := store.Update(c); err != nil {
		t.Fatalf("store.Update(experiment/%s) = %v", name, err)
	}
}

// The forwards that apps ask for while an experiment starts wait for its run. When the start ends without a run, such
// as when a later app fails or for a dry run, they are dropped and announced.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega, the forwards and the logger
func TestReconcileDropsTheForwardsOfAStartWithoutARun(t *testing.T) {
	for name, start := range map[string]string{"failed start": "", "dry run": "2026-01-01T00:00:00Z-DRYRUN"} {
		t.Run(name, func(t *testing.T) {
			useCluster(t, &cluster{states: map[string]string{"vm": "RUNNING"}}, nil)
			logs := plogtest.Capture(t)

			storeExperiment(t, "", map[string][]any{"vm": {"22"}})
			markStarting(t, "exp")

			want([]app.CreateTunnel{{Experiment: "exp", VM: "vm", Sport: "22", Dhost: "127.0.0.1", Dport: "22", User: "bot", Auto: true}})

			reconcile(t.Context())

			if held := heldForwards(); len(held) != 1 || held[0].Status != ft.StatusWaiting {
				t.Fatalf("reconcile() while exp starts held %+v, want its forward, waiting", held)
			}

			storeExperiment(t, start, map[string][]any{"vm": {"22"}})

			before := reaperQueued()

			reconcile(t.Context())

			forwardsMu.Lock()
			left := len(forwards) + len(works) + len(restores)
			forwardsMu.Unlock()

			if left != 0 {
				t.Errorf("reconcile() after a %s left %d forwards, works and restores, want none", name, left)
			}

			if got := reaperQueued() - before; got != 1 {
				t.Errorf("reconcile() after a %s announced %d changes, want the delete of the forward", name, got)
			}

			if diff := cmp.Diff([]map[string]any{{"exp": "exp"}},
				logFields(t, logs, "experiment did not start: dropping its port forwards", "exp")); diff != "" {
				t.Errorf("reconcile() after a %s logs mismatch (-want +got):\n%s", name, diff)
			}
		})
	}
}

// reconcilerRuns reports whether a goroutine of the reconciler runs.
func reconcilerRuns() bool {
	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])

	return strings.Contains(stacks, "phenix/web/forward.takeRequests") ||
		strings.Contains(stacks, "phenix/web/forward.reconcileUntil")
}

// Start takes the forwards that apps ask for on the create-tunnel topic and opens their tunnels, until its context
// ends, which ends its goroutines.
//
//nolint:paralleltest // replaces the store, minimega, the fake minimega and the forwards, and starts the reconciler
func TestStartOpensTheForwardsAppsAskFor(t *testing.T) {
	c := useCluster(t, &cluster{states: map[string]string{"vm": "RUNNING"}}, []string{"exp"})

	startOnce = sync.Once{}
	t.Cleanup(func() { startOnce = sync.Once{} })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	Start(ctx)

	polltest.Within(t, "the reconciler taking the request", func() {
		pubsub.Publish("create-tunnel", app.CreateTunnel{
			Experiment: "exp", VM: "vm", Sport: "2222", Dhost: "127.0.0.1", Dport: "22", User: "bot", Auto: true,
		})
	})

	polltest.Until(t, "the forward opening", func() bool {
		held := heldForwards()

		return len(held) == 1 && held[0].Status == ft.StatusActive && held[0].SrcPort == 2222
	})

	if got := c.tunnelsAsked(); len(got) != 1 || !strings.HasSuffix(got[0], " 127.0.0.1 22") {
		t.Errorf("Start() tunnels asked for = %v, want one to 127.0.0.1 port 22", got)
	}

	cancel()

	polltest.Until(t, "the reconciler's goroutines ending", func() bool { return !reconcilerRuns() })
}

// A pass drops the forwards of an experiment that does not run only once it read that no process starts it: forwards
// asked for after the read wait for the next pass.
//
//nolint:paralleltest // replaces the store, minimega and the forwards
func TestFollowRunsKeepsTheForwardsItDidNotCheck(t *testing.T) {
	forward := ft.Listener{Exp: "exp", VM: "vm", DstHost: "127.0.0.1", DstPort: 22, Owner: "bot", Status: ft.StatusWaiting}

	useForwards(t, nil, nil, forward)

	forwardsMu.Lock()
	workLocked("exp")
	forwardsMu.Unlock()

	stored := map[string]store.Config{"exp": {}}

	for _, step := range []struct {
		starting map[string]bool
		gone     int
	}{
		{starting: map[string]bool{}, gone: 0},
		{starting: map[string]bool{"exp": true}, gone: 0},
		{starting: map[string]bool{"exp": false}, gone: 1},
	} {
		if gone, _ := followRuns(nil, stored, step.starting); len(gone) != step.gone {
			t.Errorf("followRuns(starting %v) dropped %d forwards, want %d", step.starting, len(gone), step.gone)
		}
	}
}
