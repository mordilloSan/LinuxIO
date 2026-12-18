# End-to-end tests: what is not built yet

What exists is described in
[Development](../development/development.md#test-vm): a disposable VM per
distribution (Ubuntu, Debian, Fedora), the root suites, the Playwright specs
that work the pages of a LinuxIO installed from its package, a look at the
VM's journal after every test, and a count of the routes a run completed.
This file is the plan for the rest. An item is deleted when it lands.

## Mutations no spec completes

A run writes the routes no spec completed so far to
`.cache/vm-routes/<distribution>/never-completed.txt`
([Development](../development/development.md#routes-a-run-completed)). On
Ubuntu, on 2026-12-15, the specs completed 190 of the 219 mutation routes, 7
of the 13 duplex routes and 112 of the 140 call routes. The root suites call
the Go code of many of the others (btrfs above all) and count for nothing
there: what is missing is the route as a page calls it, with its privilege
check, its job and its record.

The mutation routes left, by area, in the order to write their specs. Each
spec presses the page's own control where there is one, reads the result on
the VM itself, and puts back what it changed.

1. **Network, 1.** `set_ipv6`, which no page calls: the interface card has
   no IPv6 control, so there is nothing to press, and a spec waits for one
   (`network-interfaces.spec.ts` completes the other eight on the second
   card). On Fedora `enable_connection` is left too: the test skips itself
   there until the page stops showing a card NetworkManager disconnected as
   enabled ([Backlog](./backlog.md#visible-bugs)).
2. **The rest, 7.** `power.set_profile`, `power.start`, `power.disable`;
   `indexer.set_config`, `indexer.set_timer_interval`; `schedules.disable`;
   `updates.apply_offline_updates`.
3. **Nothing to press, 3.** `alerts.mark_seen`: the bell marks with
   `alerts.mark_all_seen`, and no page calls the route with IDs.
   `monitoring.maintain_database`: no page calls it, nor
   `monitoring.check_database`. `monitoring.refresh_smart`: the page calls
   it only when a SMART self-test has completed, and the rig's disks have no
   SMART; it waits for a rig disk that has (an emulated SATA or NVMe one).

The duplex routes left are the log followers (`docker.logs.follow_all`,
`logs.general.follow`), `container.open`, `virt.console_open` and
`filebrowser.download_stream`.

## The journal check reads no LinuxIO error

The check after every test fails on a denial, a crash or a panic. It does
not fail on an Error line of a LinuxIO program, because many specs cause
one on purpose (a refused request, a killed job host). To add it, each such
spec first needs its expected lines in `allowedJournal`; then the check
can read priority 3 of the `linuxio-*` identifiers.

## Not planned

- Ten mutation routes and one duplex route stay out of the specs, so the
  count of routes completed stops short of them (owner, 2026-12-15): the six
  `assistant.*` plugin and marketplace routes and `assistant.open`, which
  need the Claude CLI signed in; `virt.reboot` and `virt.shutdown`, which
  need a guest that answers ACPI; and `virt.template_download` and
  `virt.template_delete`, which download an image.
- A scheduled run of the VM suites: `make test-vm-all` stays run by hand. A
  release merges only with its six runs on record
  ([Releases](../development/releases.md#the-vm-test-record)), which is
  enough (owner, 2026-12-15).
- A second browser suite that signs in on the developer's own host: the VM
  specs sign in for real, on a machine that can be thrown away.
- More distributions, and Cockpit's test framework: see
  [Rejected](./rejected.md).
