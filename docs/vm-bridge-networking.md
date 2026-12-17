# VM Bridge Networking

LinuxIO gives a VM a physical-LAN presence by attaching it to a Linux bridge.
The host and VM can then communicate normally, unlike macvtap. Libvirt's
`default` NAT network remains the safe default.

Bridge setup runs from the LinuxIO UI through the host's existing network
manager, without manual configuration or additional networking packages, on
Netplan and NetworkManager hosts. Phase 1 attaches VMs to any existing bridge;
Phase 2a creates a bridge on a spare NIC; Phase 2b moves the host's management
IP onto a new bridge inside the manager's native rollback transaction. ifupdown
hosts are out of scope by design and get a manual recipe. See
[Deliberately not done](#deliberately-not-done) for the gaps that were closed
as not worth their cost.

Implementation coverage:

| Host networking owner | Phase 2a: spare NIC | Phase 2b: move host IP |
| --- | --- | --- |
| NetworkManager | Implemented; refuses NICs that already have a profile | Implemented; dynamic IPv6 identity is re-derived on the bridge |
| Netplan | Implemented with renderer/configuration restrictions | Implemented with configuration restrictions |
| Native systemd-networkd | Implemented | Missing |
| ifupdown / interfaces-based Debian | Out of scope; manual recipe shown | Out of scope; manual recipe shown |
| Legacy ifcfg / network service | Missing | Missing |

An ifcfg profile managed by NetworkManager belongs to the NetworkManager row.
The legacy ifcfg row refers to hosts using the network service and ifup/ifdown.
LinuxIO's ordinary network settings recognize these configuration backends;
that support does not include bridge creation for all of them.

Retain one ownership rule across all phases:

- Phase 1 consumes a bridge that already exists.
- Phase 2a asks the current network owner to create a bridge without moving
  the host IP.
- Phase 2b moves the host IP through the current network owner, using its native
  rollback transaction. Owners without one (networkd, ifupdown) are not
  automated.

## Phase 1 — attach VMs to an existing bridge

Implemented behavior:

1. `virt.networks` returns libvirt's supported `default` NAT network and host
   Linux bridges. All libvirt network XML is still inspected so its backing
   bridges are not offered twice.
2. VM creation validates the selected source before storage mutation and emits
   either `<interface type="network">` or `<interface type="bridge">`.
3. The create dialog defaults to NAT. Home Assistant OS prefers the sole active
   host bridge only when it has a live physical Ethernet uplink. Other bridges
   remain available for explicit selection. When a bridge-preferring image
   stays on NAT, the dialog warns that the VM is reachable only from the host
   and cannot discover LAN devices, and points at **Create LAN bridge**.
   **Create LAN bridge** beside the network selector opens the existing bridge
   setup. It can create a bridge on a spare wired NIC or guide the host-IP move
   below. Successful setup selects the new bridge and retains the VM form;
   canceling or reverting leaves its network selection unchanged. A page refresh
   recovers a pending handoff, but does not retain the unsaved VM form.
4. New domains include the QEMU guest-agent channel, and cloud images install
   `qemu-guest-agent`.
5. Bridged guest addresses are discovered best-effort through libvirt ARP,
   followed by the guest agent for unresolved interfaces. Discovery has a
   three-second budget that interrupts blocked transport reads; missing address
   data does not prevent VM list or detail results.

Phase 1 does not configure the host network manager. It can use an existing
bridge regardless of who created it.

## Phase 2a — create a bridge on a spare NIC

LinuxIO offers only wired physical interfaces that are not wireless, loopback,
already enslaved, or carrying non-link-local addresses/default routes. A NIC
that is the parent of macvlan/macvtap/ipvlan links (a Docker `macvlan`
network, for example) is refused in both flows: those links hold the kernel
rx handler a bridge port needs, so enslaving fails with `EBUSY`. The scan
covers every network namespace reachable through `/proc/*/ns/net`,
`/run/netns` and `/run/docker/netns`, because a Docker macvlan network moves
the container's link into the container namespace where the host link list
and sysfs no longer show it. The reason names the links, with the owning pid
or namespace path, and the fix: remove them, set up the bridge, recreate them
with the bridge as parent.

Docker loads `br_netfilter` and sets the iptables `FORWARD` policy to `DROP`,
which drops VM↔LAN frames on any Linux bridge. The package installs
`packaging/libvirt/hooks/qemu.d/linuxio-bridge-netfilter` into
`/etc/libvirt/hooks/qemu.d/` ([The libvirt hook](./packaging.md#the-libvirt-hook)); on every domain start it inserts
`FORWARD -i <bridge> -o <bridge> -j ACCEPT` (IPv4 and IPv6) for each host bridge
the domain attaches to, skipping libvirt's own `virbr*`. libvirt runs a hook
only when it is an executable regular file, and finds its hooks only when its
daemon starts, which is why the package's post-install step restarts
`libvirtd.service` and `virtqemud.service` after it installs the hook. The hook's first line exits
when `/usr/bin/linuxio` is missing: a Debian-family package removal leaves a
configuration file in place until a purge, and libvirt would go on running it.

When `bridge-nf-call-iptables` is `1` and the `FORWARD` policy is `DROP`,
LinuxIO warns if the hook is missing, or if it exists but is not an executable
regular file. The warning appears in the bridge options of the create-bridge
and hand-off dialogs, and in the VM preflight shown on the Virtual Machines
page and in the Create VM dialog, so a hook removed after the bridge exists is
still reported. It is a warning only and never blocks creating a bridge or a
VM. Bridge options also say when the `FORWARD` policy could not be read
(`iptables -S FORWARD` failed); the VM preflight, which the page asks for every
few seconds, says nothing then.

Both answers (`network.get_bridge_options`, `virt.preflight`) carry the hook as
a field of its own, `bridgeHook`, present only while that firewall drops
bridged traffic: its `state` is `installed`, `missing` or `not_executable`, and
`restorable` says the package's untouched copy of the hook,
`/usr/share/linuxio/libvirt/linuxio-bridge-netfilter`, is there. Beside the
warning, a privileged session gets a Restore button when that copy is there;
without it, the warning says so. Reinstalling the package is not the fix on
the Debian family, where a reinstall does not bring back a configuration file
an administrator deleted.

Restore (`network.restore_bridge_hook`, privileged, no request) takes no path
from the request. It copies the fixed copy under `/usr/share/linuxio` to the
fixed hook path, mode `0755`, through a new temporary file in
`/etc/libvirt/hooks/qemu.d` (made `0755` when missing) and a rename, so libvirt
never runs a half-written hook. A regular file at the hook's path is replaced
whatever its mode; a symlink, a folder or anything else there is refused with a
409 and left for the administrator to remove, never followed. A missing copy is
a 409 too. Then it runs the package's restart over D-Bus, `TryRestartUnit`
for `libvirtd.service` and `virtqemud.service`: a daemon that is stopped, not
installed or masked is left alone. libvirt's man pages say restarting
`libvirtd` or `virtqemud` does not interrupt running guests, and on that
restart libvirt calls the hook with `reconnect` for each running guest, which
the hook ignores (libvirt kills a guest whose `reconnect` hook fails). A restart
that cannot be queued is reported as an error that says the hook is restored
but libvirt runs it only after its daemon next starts; the Restore button shows
it in place, and the restored file stays.

Known limits:

- The check reads the hook's file, not what libvirt loaded. A hook made
  executable or put back while the libvirt daemon runs passes the check, and
  libvirt runs it only after that daemon restarts.
- Restore does not open the bridge for guests already running: the hook adds
  its rule when a guest starts, so a running guest's bridge gets it when a
  guest on that bridge next starts.
- Restore returns once the daemons' restart jobs are queued; a daemon that
  then fails to start is not reported there.

The current request performs one inventory and ownership scan. The selected
backend then rechecks its mutation boundary and owns persistence:

- **NetworkManager:** creates persistent bridge and port profiles inside a
  checkpoint of the member card with flag `0x02` (`DELETE_NEW_CONNECTIONS`),
  as the handoff below does. A rollback deletes the new profiles, which takes
  the bridge, and leaves the card, which had no profile, disconnected.
- **Netplan:** writes a D-Bus configuration transaction, calls `Try`, verifies
  the link, and calls `Apply`. Failure calls `Cancel`.
- **Native systemd-networkd:** writes `.netdev`/`.network` files atomically,
  reloads/reconfigures networkd, and restores those files synchronously on
  failure. This is safe here because the spare NIC does not carry management
  L3 state.

## Phase 2b — move a management NIC onto a bridge

This flow requires explicit console/out-of-band acknowledgement. It preserves
the member's L3 configuration, pins the bridge MAC to the live member MAC, and
verifies that the member, addresses, and default route moved before offering
confirmation.

The current runtime ownership check resolves NetworkManager and networkd per
interface and refuses mixed or unknown ownership. An interface configured in
`/etc/network/interfaces` is reported as ifupdown with the manual recipe below.

After the move the member is a bridge port with no address of its own.
`network.get_network_info` names a port's bridge or bond in `master`, read
from the kernel's `/sys/class/net/<port>/master` link, and the dashboard's
Network card, which hides bridges from its list, shows a port's addresses from
that bridge under a "Port of" row.

### NetworkManager

1. Read the member's active profile with `GetSettings` and refuse non-Ethernet,
   already-enslaved, and 802.1X profiles. LinuxIO cannot safely copy 802.1X
   secrets. A setting other than `connection`, `802-3-ethernet`, `ipv4` and
   `ipv6` is refused too, except `proxy` while it is empty: NetworkManager
   gives every profile with IP configuration one, empty while it holds the
   default (no proxy), and the new bridge profile gets the same. `user` is
   accepted and not copied: it holds notes of the profile's author, such as
   the origin cloud-init writes there on Fedora's cloud image
   (`cloud-init enp1s0`), and the new profiles are LinuxIO's.
2. Create a 90-second checkpoint of the member card alone with flag `0x02`
   (`DELETE_NEW_CONNECTIONS`). NetworkManager refuses
   `DISCONNECT_NEW_DEVICES` (`0x04`) with a device list
   (`nm_checkpoint_manager_create`, `src/core/nm-checkpoint-manager.c`), and a
   checkpoint of every device would roll back the management card and
   Docker's links as well.
3. Add a persistent bridge profile containing copies of the active `ipv4` and
   `ipv6` maps, connection policy including the firewall zone, and the pinned MAC.
   The copies leave out the deprecated `addresses` and `routes` that
   `GetSettings` also returns: NetworkManager reads them in place of
   `address-data`, `route-data` and `gateway` when they are sent, and godbus
   sends IPv6's arrays of structs back with a signature NetworkManager
   refuses.
   Dynamic IPv6 (`auto`/`dhcp`) is pinned to the cloned MAC on the bridge:
   `addr-gen-mode=eui64`, `ip6-privacy=0`, `dhcp-duid=ll`, `dhcp-iaid=mac`.
   Stock profiles use stable-privacy addresses and interface-name DHCPv6
   identities that cannot cross the rename, so the host may get a different
   global IPv6 address once; verification therefore requires the original IPv4
   addresses and default route on the bridge, not the original IPv6 addresses.
4. Add a persistent Ethernet port profile, retaining physical Ethernet
   settings, and activate both profiles.
5. Confirmation calls `CheckpointDestroy`; explicit revert calls
   `CheckpointRollback`; no confirmation lets NetworkManager roll back by
   itself. Explicit rollback checks every device result returned by
   NetworkManager before reporting success.

A rollback, explicit or at the timeout, is NetworkManager's
`nm_checkpoint_rollback` (`src/core/nm-checkpoint.c`, 1.58) on a checkpoint
of one device:

- the member's original profile is put back as the checkpoint saved it, if it
  changed, and activated on the card again, so its address returns;
- every profile whose UUID was not there when the checkpoint was made is
  deleted, the new bridge and port profiles among them; and
- deleting the bridge profile deactivates the bridge, which NetworkManager
  created and therefore deletes on deactivation
  (`delete_on_deactivate_check_and_schedule`,
  `src/core/devices/nm-device.c`). An explicit revert then also removes a
  bridge left with no port (`removeEmptyRuntimeBridge`), as it does for
  Netplan.

A rollback does not touch any other device: the management card, when it is
not the member, and Docker's links stay as they are.

Known limits:

- A rollback deletes every NetworkManager profile added on the host during
  the 90 seconds, not only LinuxIO's two: `DELETE_NEW_CONNECTIONS` compares
  all of the host's profiles with those the checkpoint saw.
- After NetworkManager's own rollback, LinuxIO reports the handoff as
  reverted only at its release deadline, the start timeout (60 s) after the
  rollback window; until then its status still says it awaits confirmation,
  and the page keeps Confirm and Revert off since the deadline has passed.
- A start that fails after the bridge came up (the port's activation
  refused) leaves the bridge's removal to NetworkManager, which deletes a
  bridge it made when the rollback deletes its profile; LinuxIO does not
  remove it by name there, where it could not tell it from an empty bridge
  that was already on the host.
- LinuxIO has no route that removes a bridge: an administrator deletes its
  two profiles (`nmcli connection delete <bridge> <bridge>-<card>`), and
  NetworkManager deletes the bridge with them.

### Netplan

1. Create a Netplan D-Bus configuration object.
2. `Set` deltas remove L3 keys from the member and place them on the bridge,
   preserving the member's effective renderer. The member delta uses the file
   that defines the interface as its origin hint, because `netplan set` only
   rewrites its origin-hint file and later files merge by amending keys: a
   delta under a fresh file would leave the installer's addresses and default
   route on the bridge port. Netplan rewrites that file inside its staged copy
   and restores the original on `Cancel`. The bridge delta goes to
   `90-linuxio-handoff-<bridge>.yaml`.
3. Call `Try(90)` and leave the transaction pending.
4. Confirmation calls `Apply`; explicit revert calls `Cancel`; no confirmation
   lets Netplan reject the change automatically.

Netplan remains the persistence owner even when it renders NetworkManager.

### Native systemd-networkd

Guided handoff is refused because networkd has no native timed rollback
primitive; the message tells the operator to define the bridge in networkd
configuration, after which Phase 1 attaches VMs to it.

### ifupdown / interfaces-based Debian

Out of scope by design: ifupdown has no transactional rollback and
`systemctl restart networking` drops every interface, so a guided handoff
cannot be made safe without replacing the network manager. Both bridge flows
report the interface as ifupdown-managed and give the manual recipe: add a
`br0` stanza (`iface br0 inet dhcp`, `bridge_ports <nic>`) carrying the NIC's
address settings, set the NIC to `inet manual`, restart networking, then pick
`br0` as the VM network. Phase 1 attaches VMs to that bridge like any other.

## Durable operation record

The root job store (`backend/common/jobs`, `/var/lib/linuxio/jobs/0`) keeps one
record per handoff under the route label `network.start_bridge_handoff`, with
only the data needed after reconnect:

- operation ID and initiating numeric UID;
- backend, bridge, member, and confirmation deadline; and
- the NetworkManager checkpoint path or Netplan configuration path.

The route is host-exclusive, so two administrators cannot start overlapping
handoffs. Confirm/revert first claim the durable decision state and then call
the stored native D-Bus object. The client never supplies an arbitrary object
path.

The network and VM pages store the operation UUID in validated `handoffOperationId`
URL search before starting the mutation. Refreshing that URL resumes status
polling for the same UID-bound operation. A new start reconciles expired records
under the store's exclusive lock, including records owned by another UID,
without exposing their contents. Recovery allows for bounded native start and
decision calls before releasing exclusivity.

There is no LinuxIO reverter service or startup recovery hook. NetworkManager
or Netplan owns the timeout outside the authenticated session.

## Safety limits and invariants

- Rebooting during the confirmation window is unsupported: native D-Bus
  transaction objects are not assumed to survive daemon or host restart. The
  new profiles stay on disk, so a working change becomes permanent and a broken
  one needs a console fix.
- A process failure exactly while committing a confirmation can leave the
  durable result unknown. LinuxIO reports that state and asks the operator to
  inspect the console instead of claiming either outcome.
- A recorded apply or rollback failure also remains unknown after expiry;
  elapsed time does not prove that native recovery succeeded.
- A timeout is intentionally treated as a revert. Redoing a successful change
  is preferable to locking out the host.
- A NetworkManager checkpoint covers the member card alone. Its rollback puts
  the card's profile back and deletes every profile added since, which takes
  the bridge with it, and leaves every other device as it is
  ([NetworkManager](#networkmanager)).
- Complex or secret-bearing layouts are refused rather than partially copied.
- Dynamic IPv6 needs a portable address and DHCP identity. NetworkManager
  handoff re-derives it from the cloned MAC on the bridge and accepts that the
  host's global IPv6 address may change once. Netplan DHCPv6 and
  NetworkManager-rendered dynamic IPv6 are refused. Netplan with networkd
  supports static IPv6 and EUI64 SLAAC without privacy extensions. LinuxIO
  never converts a dynamic address into a static one to make verification pass.
- Docker's startup wait for published host IPs
  ([Bridge Configuration Storage](./config-storage.md#wait-for-published-host-ips))
  names addresses and no network card, so a handoff, its confirmation and its
  revert leave that drop-in alone. Every original IPv4 address is on the bridge
  before a handoff can be confirmed, and a Netplan handoff holds every
  non-link-local IPv6 address to the same check, so those addresses are still
  the ones Docker waits for. The bridge is created with STP off, so the
  address is not held back by a forwarding delay. After a NetworkManager
  handoff that changed the global IPv6 address, the old address is never
  assigned again: Docker waits the full 30 s for it at every boot, and the
  Docker settings mark it as not assigned until it is replaced by hand there
  and in the container's port binding.
- A WireGuard interface's NAT lines name a network card, and a handoff, its
  confirmation and its revert leave them alone too. One that names the card
  the handoff moved passes none of its peers' traffic afterwards: its card on
  the WireGuard page says so and offers the bridge
  ([WireGuard Interfaces](./wireguard.md), "A NIC that became a port").

## Deliberately not done

Closed on 2026-10-09 as not worth their cost for the targeted hosts (Debian
stable, Ubuntu LTS, current and previous Fedora):

- **Session-independent recovery.** It would only change the outcome when a
  broken bridge configuration coincides with a reboot inside the 90-second
  window. NetworkManager and Netplan already revert on timeout; the reverter
  service, boot ordering and state directory are not justified by that double
  failure.
- **Native systemd-networkd host-IP handoff.** Hosts running networkd without
  Netplan are outside the target list, and the feature needs the recovery
  mechanism above. Those operators get a clear message and write the bridge
  themselves.
- **Debian ifupdown automation.** No transactional rollback, and restarting
  `networking.service` drops every interface. The manual recipe is the product.
- **Legacy ifcfg/network-service hosts, bond/VLAN uplinks, spare-NIC bridges on
  NICs that already carry a NetworkManager auto-profile.** Revisit only when a
  real host needs them.

## Tests

Automated coverage includes:

- network enumeration, domain XML, and ARP/guest-agent fallback;
- one-scan Phase 2a preflight and all three persistence backends;
- NetworkManager setting copies (the `user` setting and the deprecated
  `addresses` and `routes` left out), 802.1X refusal, the checkpoint flag,
  checkpoint handle lifecycle;
- Netplan `Set`/`Try` without early `Apply`, then confirm/revert calls; and
- UID-bound durable status, confirmation, explicit revert, timeout, and
  exclusive claims after abandoned operations;
- transport interruption during blocked address discovery; and
- real browser navigation and refresh recovery without a second Start;
- bridge setup from VM creation, preserving its form and selecting only a
  successfully created or confirmed bridge;
- NetworkManager dynamic-IPv6 pinning, IPv4-only handoff verification, the
  ifupdown recipe in both flows, and hook-aware firewall warnings.

In the test VMs, `network-interfaces.spec.ts` presses the Network page's
Create bridge on a second card with no address, through Netplan on Ubuntu
and Debian and NetworkManager on Fedora, and reads the port and the saved
configuration (`netplan get`, `nmcli`); it then deletes the libvirt hook on a
host whose firewall drops bridged traffic and presses Restore in that dialog,
and reads the file's mode, owner and content. Those VMs have no libvirt, so
the daemons' restart is not checked there.

Runtime verification still pending on representative hosts (unit tests,
browser fixtures and WSL do not establish host-IP migration or guest LAN
connectivity):

- [ ] Ubuntu Server (Netplan/networkd) with Docker: handoff from the Create VM
  dialog, Home Assistant reachable from the LAN and from a container, and still
  reachable after a host reboot (exercises the libvirt hook). The 2026-10-19
  run on such a host rolled back cleanly: networkd logged `Failed to set master
  interface: Device or resource busy` because a Docker macvlan network on the
  NIC lived in a container namespace, and netplan warned about two default
  routes because the member delta was written under a fresh file. Both are
  fixed above; the run has not been repeated yet. The same run checks Docker's
  startup wait: with "Wait for published host IPs" on and a container
  publishing on the host address, confirm the handoff, then check that
  `systemctl cat docker.service` is unchanged, that the port answers without
  restarting Docker, and that after a reboot the container is up and
  `systemd-analyze blame` shows no 30 s wait on `docker.service`. Revert a
  second handoff and check the same. The test VM runs the boot part of that
  check on Ubuntu and on Fedora (`docker-host-ip-wait.spec.ts`, [Bridge Configuration Storage](./config-storage.md#wait-for-published-host-ips)):
  a handoff of a second card with a static address, confirmed, then a reboot.
- [x] Stock Fedora/NetworkManager host with `ipv6.method=auto` defaults: handoff
  succeeds and the host keeps its IPv4 address. Run in the test VM (Fedora 45
  cloud image, NetworkManager 1.58) by `network-bridge-nm.spec.ts` on
  2026-11-30, which reads the host with `ip`, `nmcli` and `busctl` after
  each step. The card the browser reaches the VM on, under the profile
  cloud-init wrote (`ipv4.method=auto`, `ipv6.method=auto`, a `user`
  setting), is handed to a bridge and confirmed through that page over the
  moved address; the bridge holds the same DHCP address, the card is its
  port, the original profile's file is unchanged and no checkpoint is left.
  On a second card with a static address, gateway and route: confirmed, the
  bridge holds all three and the same holds after a reboot; reverted, the address is back on the card under its own profile
  and both new profiles and the bridge are gone at the first look after the
  answer; left alone, NetworkManager's rollback restored the same 95 s after
  the start, and LinuxIO's status said reverted at 150 s.
  `network.create_bridge` on a card with no profile makes the bridge with
  the card as its port, which forwards once STP's delay has passed, and
  deleting its two profiles takes the bridge. `docker-host-ip-wait.spec.ts`
  runs the handoff on Fedora too.
- [ ] ifupdown Debian host: both bridge flows show the recipe; a hand-made
  `br0` is attached and reachable.

Use console access during host-level tests.
