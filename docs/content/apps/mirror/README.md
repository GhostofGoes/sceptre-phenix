# mirror App

The `mirror` app configures cluster-wide packet mirroring for specific VLANs
to a specific interface on a predefined node using GRE tunnels.

For example, let's assume the app is configured as follows in the scenario
file:

```yaml
apiVersion: phenix.sandia.gov/v2
kind: Scenario
metadata:
  name: foobar
  annotations:
    topology: traffic-gen
spec:
  apps:
  - name: mirror
    metadata:
      version: v1
      tapName: capture-mirror
    hosts:
    - hostname: monitor
      metadata:
        interface: IF0
        vlans:
        - EXP_1
```

| App metadata field | Default | Meaning |
| --- | --- | --- |
| `tapName` | random `<8 chars>-mirror` | Host tap name created on each cluster host for the mirror network. Set it in `v1` metadata when another host-side control needs to know the tap name before `post-start`; it must be a safe Linux interface name of at most 15 characters. |

| Host metadata field | Default | Meaning |
| --- | --- | --- |
| `interface` | required | Interface on the target VM that receives mirrored traffic. This is not the cluster-host mirror tap name. |

Given the above configuration, each cluster host participating in the
experiment except for the cluster host the `monitor` VM is scheduled on will
create a GRE tunnel port in OVS to the cluster host the `monitor` VM is
scheduled on. Each cluster host will also create an OVS mirror that includes
taps from all VMs with an interface in the `EXP_1` VLAN that are not routers
or firewalls, using the GRE tunnel as the destination port for the mirrored
traffic, except for the cluster host the `monitor` VM is scheduled on, which
will instead use the tap of the `IF0` interface for the `monitor` VM as the
mirror destination.

## Mirror Limit

Open vSwitch only supports 32 mirrors per bridge, and silently ignores any
beyond that. To avoid ending up with a mirror that never sees any traffic, the
app checks how many mirrors are already on each cluster host's bridge before
creating a new one. If there is no room left, the stage fails with this error:

```text
no Open vSwitch mirror left: bridge <bridge> on cluster host <host> has 32 of 32 Open vSwitch mirrors
```

If you run into this, remove a mirror that is no longer needed, or use a
different bridge. Keep in mind that minimega's bridge and namespace captures
also count toward the limit, as does any other mirror on the bridge.

Each mirror is tagged with the name of the experiment
(`external_ids:minimega-namespace`) and `external_ids:minimega-kind=app-mirror`,
so phēnix can count it toward the experiment.

## Failed Stages

The `mirror` app is a [core app](../../apps.md#additional-core-apps): the
`phenix` program contains it, and it has no program of its own. When the
`configure`, `pre-start`, or `post-start` stage of the app fails, phēnix stops
the action and shows the error.

| Stage | What fails | Examples |
| --- | --- | --- |
| `configure` | `phenix experiment create`, and each later configuration of the apps | Metadata that is not valid, a host that is not in the topology, a host without `interface`, no free mirror network, or a mirror network with fewer usable addresses than hosts |
| `pre-start` | `phenix experiment start`, before the VMs launch | A host with `setupOVS` that is not in the topology, or a setup script that phēnix cannot write |
| `post-start` | `phenix experiment start`. phēnix removes the taps and mirrors that the stage made, then stops the experiment | A tap, tunnel, or mirror that a cluster host cannot create, a mirror network with fewer usable addresses than hosts, a bridge that already has [32 mirrors](#mirror-limit), VMs that minimega cannot list, or a start that the user cancels |

The mirror network (`mirrorNet`, default `10.248.171.0/24`) must have one
usable address for each cluster host and one for each host of the app. The
first and the last address of the network are not usable. A network of two
addresses is the exception: it has an address for one cluster host and for
one host of the app.

The `cleanup` stage does not fail when a cluster host cannot remove a mirror
or a tap. It writes the error to the log and continues. For another error of
the `cleanup` stage, such as metadata that is not valid, the stop shows the
error and continues.

!!! note
    A `phenix-app-mirror` program in `<base-dir.apps>/bin` or on `PATH`
    replaces the built-in app. Older versions of phēnix installed that
    program. [`phenix doctor`](../../doctor.md) names the program in its
    `apps` row. Remove the program to use the built-in app.
