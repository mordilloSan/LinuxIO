# Watched conditions

Most [alerts](./alerts.md) report the outcome of something LinuxIO ran: an
update, a job, a snapshot. A watched condition is the other kind: a state of
the host that nothing reports by itself. Swap fills, a filesystem fills, an md
array loses a disk, a service fails, a disk starts to fail, and nobody is
signed in. `linuxio-worker check` looks for these on a timer and raises an
alert while the condition holds.

Btrfs pool health is watched the same way by its own, older timer
(`linuxio-worker health`, [Btrfs management](./btrfs.md#filesystem-health))
and is not part of this runner.

## How it runs

```text
linuxio-check.timer    OnBootSec=3min, OnUnitActiveSec=5min, WantedBy=linuxio.target
linuxio-check.service  Type=oneshot, ExecStart=/usr/libexec/linuxio/linuxio-worker check
                       TimeoutStartSec=3min
```

Both are package units and both are `PartOf=linuxio.target`, so `linuxio stop`
stops the timer with the rest. The package enables the timer at install, and
at the upgrade that first brings it ([Packaging](./packaging.md#upgrade)).

One run goes through the checks in `hostcheck.All()`
(`backend/common/hostcheck`) and runs those that are due. Each check has its
own interval, from five minutes to a day. The run holds
`/var/lib/linuxio/checks.json.lock`, so two runs never overlap.

`/var/lib/linuxio/checks.json` (`root:root` `0600`, written through
`atomicfile`) holds when each check last ran and what a check must remember
between runs: a disk's error counts, which units had failed, since when the
clock is unsynchronized.
A file that is missing or does not parse is an empty one: every check is due
and starts with nothing remembered. The file also names the LinuxIO version
that wrote it, and another version runs every check at once: an upgrade is
what ends the alert of a release that can be installed, which would otherwise
stay until the next daily look.

Why this process raises them:

- Not the bridge. It exists only while someone is signed in, and a session
  without sudo cannot write the alert store.
- Not `linuxio-monitoring`. It would become a new writer of the alert store,
  with its sandbox opened for that, and every check would stop when it does.
- Not a command of `linuxio`, which holds admin commands only. What a timer
  runs as root is a word of `linuxio-worker`
  ([Process and systemd architecture](./process-systemd-architecture.md)).

## Rules every check follows

A check is a function that says what holds now, one observation per thing it
watches. The runner does the rest, so every check behaves the same:

- **One alert per thing.** Alerts have the source `host` and the key
  `<check>` or `<check>.<thing>` (`host/md.md0`,
  `host/units.nginx.service`), so two full filesystems are two alerts and each
  clears by itself. The thing is a name a reboot keeps: a filesystem's mount
  point, a pool's UUID and a disk's serial number, not a device number or a
  device name. A name the alert store's key alphabet would change
  (capitals, other characters, more than 64 characters) gets a hash of the
  whole name appended, so two things never share an alert.
- **Raised while it holds, resolved when it is gone.** An alert of the check
  that the check no longer reports is resolved. Each alert links to the page
  that shows the condition.
- **A value at the line does not flip.** A check with a limit raises at it and
  clears only under a lower one; between the two the alert stays as it is.
  The level an alert is at is its occurrence in the alert store, so a change
  of level is a new occurrence and is delivered again, and the same level seen
  again is not. A level it comes back to is sent at most twice an hour
  ([Alerts](./alerts.md#delivery)).
- **A check that cannot read its data changes nothing.** It neither raises nor
  resolves, as [Alerts](./alerts.md) asks of every source, and it is run again
  at the next run instead of after its interval, as is one whose alert could
  not be stored. A failed check fails the run: `linuxio-check.service` ends
  failed and its log names the check. A check whose data source is simply not
  there (`linuxio-monitoring` not running, no `timedated`, a PackageKit that
  is absent or busy) is skipped without failing the run.
- **Whoever can cause a condition cannot multiply its alerts.** A check whose
  things a local user or a remote client can make more of (units started per
  connection) reports them as one alert.
- **Limits are fixed.** They are constants in the code and listed below.
  There are no number fields to validate or explain.

## Settings

Each check can be switched off; nothing else about it can be set. Where a
level goes (bell, email, webhook) is the levels grid of
[Alerts](./alerts.md#notification-settings).

The choice is the `checks` member of `/var/lib/linuxio/notifications.json`:

```text
checks    check ID -> { "off": true }                 absent: the check is on
          "units"  -> { "ignore": ["foo.service"] }   units the failed-service check skips
```

Only what differs from the default is stored. An unknown check ID, an
`ignore` list on a check other than `units`, more than 200 ignored units or a
unit name with a space or a control character is refused. The bridge sends
every check in `alerts.get_notifications`, and `alerts.set_notifications`
with `checks` replaces the stored choice; without it the stored one is kept.

A check that is switched off is not run, and the next run resolves its
alerts and forgets what it remembered.

The Notifications tab of Settings shows them in the card **Watched
conditions**: one row per check with its switch and what raises it in one
line, and under *Service failed* the field **Ignored units**, unit names
separated by spaces or commas. A template's name (`sshd@.service`) leaves out
all its instances.

## The checks

Levels are LinuxIO's three: notice (`info`), warning, alert (`error`).

| Check (ID) | Raised | Cleared | Level | Reads | Every |
|---|---|---|---|---|---|
| Overflow nearly full (`swap`) | All swap together is 80% used or more; or one zram device is, while other swap stands behind it | Below 70% | warning | `/proc/swaps` | 5 min |
| Filesystem nearly full (`filesystem`) | Space or inodes of a mounted filesystem, a btrfs pool included, at 85%, 90% or 95%; space and inodes are two alerts | One point under the level it is at lowers it; under 84% clears it; also when the filesystem is unmounted | notice at 85%, warning at 90%, alert at 95% | `/proc/self/mountinfo`, the btrfs mounts with their pool's UUID (`btrfs.ListMounts`), and `fstatfs` on the mount point | 5 min |
| RAID array degraded (`md`) | An md array runs without one or more of its disks | The array is whole again, or gone | alert; warning while it rebuilds | `/sys/block/md*/md/degraded`, `sync_action` and `array_state` | 5 min |
| Service failed (`units`) | A system unit is in the `failed` state and not on the ignore list; the instances of one template are one alert | The unit is neither failed nor starting again, or gone | warning; alert for a unit whose name starts with `linuxio` | systemd over D-Bus (`backend/common/systemd`) | 5 min |
| Disk failing (`smart`) | The drive's overall health is failed, an NVMe critical warning other than temperature is set, the last self-test failed, or a count of bad sectors grew since the last check | Health passed, no warning, the last self-test passed, and no count grew for 24 hours | alert for failed health and the NVMe warning; warning for the rest | The SMART data `linuxio-monitoring` collected, over its `api.sock` | 30 min |
| Too hot (`temperature`) | A sensor is at its own critical limit, or a disk at the limit its drive reports | 3 °C under the limit; for an NVMe disk, when the drive drops its warning | alert for a sensor; warning for a disk | Sensors and disk temperatures from `linuxio-monitoring`, over its `api.sock` | 5 min |
| Clock not synchronized (`ntp`) | Time synchronization is on and the clock has not been synchronized for an hour | Synchronized, or synchronization switched off | warning | `org.freedesktop.timedate1` over D-Bus | 30 min |
| Certificate expiring (`certificate`) | LinuxIO's HTTPS certificate ends within 14 days, or has ended | The certificate on disk is valid for longer | warning | The certificate file | 30 min |
| SSH logins failing (`ssh-logins`) | The SSH server refused 50 or more logins in the last 24 hours | Fewer than 25 | warning | The journal, through `journalctl` | 30 min |
| LinuxIO release available (`release`) | PackageKit lists an update of the `linuxio` package | PackageKit lists none | notice; a newer version is a new occurrence | PackageKit's `GetUpdates` over D-Bus | daily, and at once after an upgrade |

Notes on single checks:

- **Overflow.** A host with no swap raises nothing. A zram device alone is
  the whole swap and is covered by the total; it gets an alert of its own,
  *Overflow nearly full: zram0*, only when other swap stands behind it, since
  that is when "what no longer fits goes to the slower swap" is true. The
  reader of `/proc/swaps` is `backend/common/swapinfo`, shared with the
  [Memory overflow](./memory.md) dialog.
- **Filesystem.** Filesystems on a block device and btrfs pools, mounted
  read-write, each once however often it is mounted, under its first mount
  point; not tmpfs, overlays or network filesystems. The percentage is
  `df`'s: used of what an ordinary user can use. The check opens the mount
  point with `O_PATH` and compares the handle's device number with the mount
  table's before it reads, so a path that changed in between is not measured
  as the filesystem. A mount point that is gone resolves the alert; one that
  cannot be opened for another reason leaves it as it is.
- **Btrfs pools** are one alert a pool, under its UUID, whatever is mounted
  of it, and the alert links to the pool's page. It names the pool's own
  mount point, and LinuxIO's mount of the top level only when the pool has no
  other. The figure is what the pool stores, of that and the room the kernel
  counts for more data in the pool's profile (`statfs`), which is close to
  the bar on the pool's page; a subvolume has no device number the mount
  table knows, so the opened handle is asked which pool it is on instead
  (`btrfs.UUIDOf`), and a path that leads to another filesystem by now is
  skipped. A pool counts no
  inodes. Its metadata running out with nothing left to grow into is the
  btrfs health check's `btrfs/space` ([Btrfs](./btrfs.md#filesystem-health)).
- **Service failed.** Units whose failed run LinuxIO already reports are
  left out, so nothing is reported twice: `linuxio-schedule-*` and the units
  of the run-record hook (Docker update, snapshots, replication, recycle
  bins, resync, rebuild, the distribution's automatic update;
  `scheduledrun.KindOf`). The alert links to the unit on the Services page.
  The failed instances of one template (`sshd@.service`, `wg-quick@.service`)
  share one alert: it names the instance while it is one, and says *Several
  `<template>` units failed* when there are more, delivered once however many
  follow. A socket that starts a unit per connection would otherwise give
  whoever connects an alert and an email each time. LinuxIO's own sign-in
  units never get there: `linuxio-auth@.service` is unloaded when its session
  ends, also when its bridge was killed
  ([Process and systemd architecture](./process-systemd-architecture.md)). A unit that is starting again after it failed (`activating`)
  still counts as failed until that start ends, so a oneshot unit that fails
  at every run of its timer is one alert, not one a run; the check remembers
  which units had failed for that. A user's own session units (`user@`,
  `user-runtime-dir@`) are left out: their user can fail and start them at
  will.
- **RAID array.** While the array rebuilds (`sync_action` is `recover` or
  `reshape`) the alert is a warning, *RAID array md0 is rebuilding*: that is
  also how `mdadm` builds a new RAID 5 and changes a level, where no disk is
  to be replaced. An array with no count clears its alert when its level has
  no redundancy (RAID 0, linear), and keeps the alert it had, raising no new
  one, when it is assembled and not running (`array_state` is `inactive`).
- **Disk failing.** The counts are reallocated, pending and offline
  uncorrectable sectors of an ATA disk (attributes 5, 197 and 198), media
  errors of an NVMe disk and the grown defect list of a SCSI disk. The first
  time a disk is seen its counts are only noted: a disk that has had 8
  reallocated sectors for years raises nothing, and a ninth does. A disk is
  known by its serial number, so a new name after a reboot is the same disk;
  the alert is then delivered again, since its title names the device. What
  is wrong is the occurrence, not its figures: a count that keeps growing is
  one delivery, and a further reason another. A disk the daemon did not
  report this time (asleep, or a failed read) keeps its alert while
  `/sys/block/<name>` exists and the name is not another disk's by now, as
  after a swap. md arrays are not disks here.
- **Disk failing and too hot.** `linuxio-monitoring` polls the disks with
  `smartctl` and leaves a sleeping disk asleep; a second poller would wake
  them, so these two read what it collected
  ([Monitoring](./monitoring.md)). When it does not answer they change
  nothing, and *Service failed* reports `linuxio-monitoring.service` if it
  failed.
- **Too hot.** A sensor counts when the kernel gives it a critical limit
  (`tempN_crit`). A disk's limit is its own: the NVMe temperature bit of the
  critical warning, or the threshold of ATA attribute 190 (airflow
  temperature), which a drive stores as 100 minus the limit in °C. A disk
  that reports neither raises nothing.
- **Clock.** The hour is counted from the first check that found
  synchronization on and the clock unsynchronized, so an alert comes between
  one and two hours after the clock lost its source.
- **Certificate.** LinuxIO has one certificate, the self-signed one the web
  server manages (`/var/lib/linuxio/webserver/certificates`), renewed 30 days
  ahead when the web server starts. The alert therefore means that it has not
  started since, and says to run `linuxio restart`. The folder is the web
  server's own, so the file is opened without following a link and without
  waiting on a FIFO, and must be a regular file. A missing file raises
  nothing: the web server creates it.
- **SSH logins.** Counted are the lines that begin with `Failed ` (`Failed
  password for …`, `Failed publickey for …`) from processes named `sshd`,
  `sshd-session` or `sshd-auth` that run as root, by the journal's own trusted
  fields, so a line another user writes with `logger -t sshd` is not counted.
- **Release.** It reads PackageKit's cache and refreshes nothing, so it sees a
  release only after the package lists were refreshed (the distribution's
  timer, or the Updates page). A lookup that fails, as while a package
  manager holds its lock during an update, is tried again at the next run and
  does not fail the unit: the Updates page is where PackageKit's errors show. The lookup is the one behind `control.version`
  (`packagekit.FindUpdateByName`).

A message says which limit was passed, not the current figure: the alert
store does not rewrite an occurrence it already has, so a figure would be the
one of the first run that saw it.

## Adding a check

One file in `backend/common/hostcheck` with a `Check` (ID, interval, `Run`),
its entry in `All()`, its ID in `alerts.CheckIDs`
(`backend/common/alerts/settings.go`), its row in `watchedConditions`
(`NotificationSettingsSection.tsx`) and its row in the table above.
`TestAllCoversTheSettingsChecks` fails when the first three disagree. It
needs no unit and no word of `linuxio-worker`.

`Run` reads under `env.Root`, returns `ErrUnavailable` for a source that is
not there and any other error for a read that failed, uses `env.level` for a
limit and `env.State` for what it must remember. The package imports only
`backend/common`, as every worker does.

## Tests

- `backend/common/hostcheck`: the runner (due, off, a failed check, the state
  file, keys) and every check against a fixture `/proc` and `/sys`, a fake
  unit list, a fake daemon payload, a fake PackageKit answer and a generated
  certificate. `make test-go` covers them.
- `backend/common/alerts/settings_test.go` and
  `backend/bridge/handlers/alerts/operations_test.go`: storing and validating
  `checks`. `backend/common/alerts/deliver_test.go`: an alert that clears and
  comes back is sent twice an hour, the second time saying it is the last.
- `backend/webserver/tlsserver/certificate_test.go`: the certificate the
  check reads is the one the web server manages.
- `NotificationSettingsSection.test.tsx`: the card, a check switched off and
  the ignored units.
- `packaging/scripts/tests`: both units are part of `linuxio.target` and
  enabled by the packages.
- `frontend/src/test/vm/watched-conditions.spec.ts`, in the test VM: the
  timer is enabled and active as the package installs it; a run by the unit
  raises an alert for a filesystem and a btrfs pool filled past 95% and for a failed unit,
  drops the filesystem's when its check is switched off on the settings page,
  and resolves both when their cause is gone; and a session whose bridge is
  killed leaves no `linuxio-auth@` unit behind, failed or not, and no alert. Run it with
  `make test-vm-browser VMS=1 PLAYWRIGHT_ARGS=watched-conditions.spec.ts`.

## Known limits

- A check that is switched off keeps its alerts until the next run, up to
  five minutes. The settings page says so.
- A condition that comes and goes between two runs is not seen.
- The alert store holds 200 alerts. A host with more standing conditions
  than that has the oldest of the lowest level dropped and raised again at
  every run.
- A check that hangs in the kernel (a filesystem that stopped answering)
  holds the run until systemd ends it after three minutes; the checks after
  it in the list do not run, and nothing is remembered, until it answers
  again.
- The hour of *Clock not synchronized* is kept across a reboot, so a host
  that was unsynchronized when it shut down and still is at its first check
  after boot is reported then.
- Two disks that report the same serial number, as behind some USB docks,
  are one disk to *Disk failing*.
- A failed instance unit stays loaded until `systemctl reset-failed`, so
  *Several … units failed* stays until then.
- A service that is not a oneshot and fails at every run of its timer is
  `active` while it runs, so its alert clears then and each failure is
  delivered, at most twice an hour.
- An alert that clears and comes back is in the bell each time, and is sent
  by email or webhook at most twice an hour for one occurrence
  ([Alerts](./alerts.md#delivery)); a third within the hour, also a real
  one, is only in the bell. The limit is per alert and level: someone who
  can bring a condition and take it away without sudo, as by plugging in a
  full disk the desktop mounts, has two sent an hour for each level, and as
  many again for each new name: a filesystem's alert is named by its mount
  point or its pool's UUID, which whoever made the filesystem chose.
- A pool whose first writable mount has another filesystem mounted over it
  is not read through its other mounts, and is not watched until that one is
  gone.
- A crashed bridge raises no alert: its sign-in unit is unloaded with the
  session, and its end is in the journal.
- *Disk failing* and *Too hot* read nothing while `linuxio-monitoring` is not
  running, and a disk's SMART data is as old as the daemon's last poll.
- A sensor with no critical limit and a disk that reports no temperature
  limit are not watched for heat.
- *SSH logins failing* counts what OpenSSH logs as `Failed …`; a connection
  dropped before authentication is not counted, and neither is another SSH
  server.
- A failed check raises no alert of its own. It fails
  `linuxio-check.service`, which the same run cannot report; `systemctl
  status linuxio-check.service` and the Services page show it.
