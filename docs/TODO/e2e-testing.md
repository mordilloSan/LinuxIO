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
Ubuntu, on 2026-12-18, the specs completed 203 of the 219 mutation routes, 11
of the 13 duplex routes and 117 of the 140 call routes. The root suites call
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
2. **Nothing to press, 4.** `alerts.mark_seen`: the bell marks with
   `alerts.mark_all_seen`, and no page calls the route with IDs.
   `monitoring.maintain_database`: no page calls it, nor
   `monitoring.check_database`. `monitoring.refresh_smart`: the page calls
   it only when a SMART self-test has completed, and the rig's disks have no
   SMART; it waits for a rig disk that has (an emulated SATA or NVMe one).
   `updates.apply_offline_updates`: no page calls it; the Updates page
   installs with `packages.update`.

The duplex route left is `docker.logs.follow_all`. `docker-objects.spec.ts`
reads on the Logs tab a line a container writes while the tab follows, but
the route ends as failed more often than not when the page closes it
([Backlog](./backlog.md#visible-bugs)), and a run counts it only when it
ends as completed. It is in the count for good once that is fixed.

## The journal check does not fail on a LinuxIO error

The check after every test fails on a denial, a crash or a panic. It does
not fail on an Error line of a LinuxIO program, because many specs cause
one on purpose (a refused request, a killed job host). It collects them
([Development](../development/development.md#routes-a-run-completed)), each
test's in a `.errors` file under `.cache/vm-routes/<distribution>/`. What is
left, after a full run on each distribution has filled those files: each
line a spec causes on purpose goes in that spec's `allowedJournal` with its
reason, a line nothing explains is a bug to look at, and then the check
fails on what is left (`journalCheck` in `vm.ts`). The run's last lines can
count them only once `frontend/config/vm-reporter.ts` changes, which the
[VM test record](../development/releases.md#the-vm-test-record) counts as
the product.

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
