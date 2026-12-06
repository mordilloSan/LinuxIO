# Systemd Unit Control

`backend/common/systemd` is the one Go package LinuxIO uses to talk to the
systemd manager: start, stop, restart and reload units, enable, disable and
mask them, read their state, wait for a start or stop to finish, and tell
systemd a daemon is ready. The bridge handlers, the bridge's job host, the
`linuxio` command and other common packages (`btrfs`, `scheduledrun`,
`verbosemode`) all go through it. The `systemd.*` routes behind the Services
page live in `backend/bridge/handlers/systemd` and are described in
[Bridge Handler Patterns](./bridge_handler_patterns.md).

## Talking to the manager

Every call goes over the system D-Bus to `org.freedesktop.systemd1`, never
through `systemctl`, so a caller gets the manager's own error names instead of
parsing a command's output. Each call opens its own system-bus connection
through `dbusclient` (`backend/common/dbusclient`) and closes it when done; no
connection is kept between calls. A call whose connection closes under it is
tried once more after 150 ms (`dbusclient.RetryOnceIfClosed`).

Calls ask for no interactive authorization, so a call the manager's policy
refuses fails at once instead of waiting on a password prompt. The package
checks no privilege itself: a route whose handler changes a unit declares
`apischema.Privileged()` (see [Privilege Pattern](./privilege_pattern.md)).

A blank unit name is refused before anything reaches the bus. Other names go
to the manager as given, and the manager decides whether they are valid.

## Changing units

| Function | What it does |
|---|---|
| `StartUnit`, `StopUnit`, `RestartUnit`, `ReloadUnit` | Queue the job in `replace` mode and return once the manager has queued it, not when the unit gets there. |
| `TryRestartUnit` | Restarts a running unit, as `systemctl try-restart` does. A stopped unit is left alone, and a unit no unit file defines or that is masked returns no error, so a caller can ask for it without first checking the unit is installed. It returns once the job is queued. |
| `ReloadOrTryRestartUnit` | Reloads a running unit, restarts a running one that has no `ExecReload`, and leaves a stopped one alone. |
| `EnableUnit`, `MaskUnit` | Change the unit files for good (not for this boot only), with `force` as `systemctl enable --force` and `systemctl mask --force` use it, then reload the manager. |
| `DisableUnit`, `UnmaskUnit` | Change the unit files for good, then reload the manager. |
| `ResetFailedUnit`, `DaemonReload` | The manager's `ResetFailedUnit` and `Reload`. |

The unit-file functions reload the manager themselves (`DaemonReload`), so a
caller never sees a stale unit after enabling or masking it.

### Waiting for a start or a stop

`StartUnitAndWait` and `StopUnitAndWait` queue the job, then look at the unit
every 100 ms until its `Job` property no longer names that job. They then read
the unit's `ActiveState`: a start succeeds when it is `active`, a stop when it
is `inactive`, and anything else is an error naming the state, such as `the
unit is failed` for a oneshot whose command failed.

The state decides, not the job's result, because the job's result only comes
as a D-Bus signal, and for a start or a stop the state says the same thing. A
job that another job replaced counts as over, and the state then tells how the
unit ended.

`StartUnitAndWait` is for a unit that stays active once started: a service, or
a oneshot with `RemainAfterExit=yes`. A plain oneshot is `inactive` after a
successful run and would read as failed.

When the caller's context ends first, only the waiting stops: the job belongs
to the manager and carries on. A caller that must not leave the unit started
stops it itself. The WireGuard interfaces (`wg-quick@<name>.service`, see
[WireGuard](./wireguard.md)), the Samba settings of shared folders and the
Docker shutdown unit (see [Docker Shutdown](./docker-shutdown.md)) use these.

## Reading state

| Function | What it returns |
|---|---|
| `GetActiveState` | The unit's `ActiveState`; `inactive` for a unit that is not loaded and `unknown` when the state cannot be read. |
| `GetUnitFileState` | The unit-file state, such as `enabled` or `masked`. For a unit no unit file defines (its package is not installed) the error wraps both `ErrNoUnitFile` and the manager's own bus error, so callers can match either. |
| `GetUnitStates` | `LoadState`, `ActiveState` and `SourcePath` for each name, loading a unit the manager has unloaded after it stopped, so a unit with no file reads `not-found` instead of failing. `SourcePath` is the file a generator made the unit from, such as `/etc/fstab` for a mount. A name the manager refuses as invalid is left out of the result. |
| `UnitStopPropagatedFrom` | The units whose stop the manager passes on to this one (`StopPropagatedFrom=`, systemd 249 and later), such as the device of a mount made from `/etc/fstab`. An older manager without the property is an error. |
| `ManagerVersion` | systemd's version as a number: 259 for `259.9-0ubuntu0.1`. |
| `GetInvocationID` | The unit's `InvocationID` as hex, or empty for a unit that is not loaded or has never run. |
| `GetInactiveExitTimestamp` | When the unit last left `inactive`: the start of its current run, also from its own `ExecStopPost=` commands; the zero time for a unit that is not loaded (systemd unloads a finished unit nothing holds, so after its run it reads zero) or has never run. |
| `UnitRunsInvocation` | Whether the unit's current invocation is the given one and the unit is `activating`, `active`, `reloading` or `deactivating`. |
| `GetSocketState` | For a loaded socket unit: whether a job is pending, and otherwise its `ActiveState` and `Result` (`resources` when it could not open its listening socket, as when the address is in use). |
| `ListUnitsWithPrefix` | The loaded units whose names start with the prefix, with their description and states. |
| `SystemStopping` | Whether the manager's `SystemState` is `stopping`, which is how a host shutting down looks to a unit it is stopping. It is false when the state cannot be read. |
| `GetTimerInterval` | A timer's repeat interval from its monotonic settings: `OnUnitActiveSec=` when set, otherwise `OnActiveSec=`. A disabled or masked timer reads zero, and a timer with neither is an error. |

systemd gives a unit a new `InvocationID` at every start (systemd 232 and
later). A caller that started a unit keeps the ID to tell its own run from a
later restart: the job host uses `UnitRunsInvocation` to check that a
scheduled run it has on record as running is still running.
`UnitRunsInvocation` answers false only for a
unit that is not loaded or runs another invocation; any other failure, such as
a manager that is re-executing, is an error, so a caller never takes "could
not ask" for "not running".

The btrfs package reads `GetUnitStates`, `UnitStopPropagatedFrom` and
`ManagerVersion` to decide how a pool's mount is bound to its disks (see
[Btrfs](./btrfs.md), "Pools"). `linuxio status` lists the `linuxio*` units
with `ListUnitsWithPrefix`, and `linuxio restart` reads the web socket with
`GetSocketState` to start it again when it could not listen.

## Unit names for paths

`EscapePath` names a path as `systemd-escape --path` does, which is how
systemd names the mount, swap and device units of a path: repeated slashes and
`.` parts collapse, the outer slashes go, inner slashes become `-`, and every
byte outside `[A-Za-z0-9:_.]` becomes `\xNN`, as does a leading `.`. `/` is
`-`. A relative path and a path with a `..` part are refused, as systemd
refuses them.

## Telling systemd a daemon is ready

`Notify` sends an `sd_notify` state string, such as `READY=1`, to the socket
in `NOTIFY_SOCKET`, including an abstract socket (`@` prefix). It does nothing
when the variable is unset, so the same code runs outside systemd. The job host
(`backend/bridge/internal/jobshost`) sends `READY=1` and `STOPPING=1` through
it.

## Tests

The unit tests in `backend/common/systemd` start a private `dbus-daemon` with a
fake systemd manager (`backend/common/dbusclient/testdbus`) and check which
manager methods each function calls and with which arguments, how the waiting
functions end (state, replaced job, cancelled context), invocation and socket
state, unit states, version parsing and the missing-unit-file error.
`escape_test.go` checks `EscapePath` against systemd's naming and refusals,
`notify_test.go` writes to real datagram sockets, and `timers_test.go` the
interval choice. They need `dbus-daemon` on the machine.

Run them with `make test-go GO_TEST_PKGS=./common/systemd/...`, or with the
rest of the backend through `make check-backend-quiet`. A real systemd is
reached only through the callers' root suites in the test VM, such as
`make test-vm-memory`.

## Known limits

- `ListUnitsWithPrefix` sees only the units the manager has loaded: an installed unit that nothing has started or referenced is not listed.
