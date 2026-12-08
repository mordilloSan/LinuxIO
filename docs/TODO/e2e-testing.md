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
Ubuntu, on 2026-12-07, the specs completed 105 of the 219 mutation routes, 6
of the 13 duplex routes and 98 of the 140 call routes. The root suites call
the Go code of many of the others (btrfs above all) and count for nothing
there: what is missing is the route as a page calls it, with its privilege
check, its job and its record.

The mutation routes left, by area, in the order to write their specs. Each
spec presses the page's own control where there is one, reads the result on
the VM itself, and puts back what it changed.

1. **Storage, 51 routes.** The largest gap, and the one where a wrong
   request costs data.
   - Pools and subvolumes on the VM's spare disks: `btrfs_pool_mount`,
     `btrfs_pool_destroy`, `btrfs_device_add`, `btrfs_device_remove`,
     `btrfs_device_grow`, `btrfs_set_label`, `btrfs_set_compression`,
     `btrfs_set_quotas`, `btrfs_qgroup_limit`, `btrfs_balance_cancel`,
     `btrfs_scrub_cancel`, `btrfs_auto_rebuild`, the three `btrfs_spare_*`,
     `set_btrfs_maintenance`, and the ten `btrfs_subvolume_*` and
     `btrfs_snapshot_*` routes.
   - Replication between two pools of one VM: the four
     `btrfs_replication_*` routes.
   - Disks: `disk_initialize`, the four `partition_*` routes,
     `unmount_filesystem`, `run_smart_test` (the rig's SCSI disks answer
     SMART or the test says they do not).
   - LVM and md: `create_lv`, `resize_lv`, `delete_lv`, the four
     `md_member_*` routes and `md_sync_action`.
   - Network mounts, from an export and a share of the VM itself:
     `mount_nfs`, `remount_nfs`, `unmount_nfs`, `mount_cifs`, `remount_cifs`,
     `unmount_cifs`.
2. **Docker, 11.** The stack actions (`compose_up`, `compose_stop`,
   `compose_restart`, `compose_down`, `delete_stack`), `edit_container`,
   `update_container` from the page (the root suite covers its Go code),
   `start_all_stopped`, `stop_all_running`, `system_prune`,
   `clear_icon_cache`.
3. **Network, 9.** On the second card the rig attaches (`nic-attach`), never
   on the card the browser reaches the VM through: `set_ipv4`,
   `set_ipv4_manual`, `set_ipv6`, `set_mtu`, `set_optional`,
   `enable_connection`, `disable_connection`, `create_bridge`,
   `restore_bridge_hook`.
4. **Shares, 8.** The NFS and Samba shares outside a shared folder
   (`create_`, `update_` and `delete_` of each), `remove_samba_user`, and
   `allow_selinux`, which `shared-folders.spec.ts` presses on Fedora only.
5. **WireGuard, 5.** `add_peer`, `update_peer`, `remove_peer`,
   `update_interface`, `disable_interface`.
6. **Memory, 3.** `set_swappiness`, `drain_swap`, `move_swap_file` (the
   root suite covers their Go code).
7. **The rest, 27.** `alerts.dismiss`, `alerts.mark_seen`,
   `alerts.test_notifications`; `monitoring.set_config`,
   `monitoring.restart`, `monitoring.refresh_smart`,
   `monitoring.maintain_database`; `power.set_profile`, `power.start`,
   `power.disable`; `indexer.set_config`, `indexer.set_timer_interval`;
   `system.dismiss_failed_login_alert`, `system.dismiss_unclean_shutdown`;
   `config.set_ui`; `schedules.disable`; `updates.apply_offline_updates`;
   `virt.reboot` and `virt.shutdown`, which need a guest that answers ACPI,
   and `virt.template_download` and `virt.template_delete`, which download
   an image; and the six `assistant.*` plugin and marketplace routes, which
   need the Claude CLI signed in and stay the owner's to run.

The duplex routes left are the log followers (`docker.logs.follow`,
`docker.logs.follow_all`, `logs.general.follow`), `container.open`,
`virt.console_open`, `filebrowser.download_stream` and `assistant.open`.

## The journal check reads no LinuxIO error

The check after every test fails on a denial, a crash or a panic. It does
not fail on an Error line of a LinuxIO program, because many specs cause
one on purpose (a refused request, a killed job host). To add it, each such
spec first needs its expected lines in `allowedJournal`; then the check
can read priority 3 of the `linuxio-*` identifiers.

## Fedora's package tests

`jobs-phase2.spec.ts` skips its three package-update tests on Fedora: their
fixtures (`fixtures/slow-package.sh`, `fixtures/many-updates.sh`) build DEB
packages and an apt source. They need RPM twins: a package whose scriptlet
sleeps, and a repository with many updates. The copy test of
`jobs-phase5a.spec.ts` skips there too, since a copy on btrfs is a clone
that leaves no job record; it needs a copy between two filesystems. The
seven tests of `swap-files.spec.ts` skip as well: they start from no swap
and an ext4 root, and Fedora has a btrfs root and `zram0`, so they need
steps of their own there. Every other skip is for something the
distribution or its kernel does not have
([Development](../development/development.md#what-skips-and-why)).

## Nothing runs the VM suites on a schedule

`make test-vm-all` is run by hand. GitHub's hosted runners have no nested
KVM to count on, so a scheduled run needs a self-hosted runner on a machine
with libvirt, or a systemd timer on the owner's machine that runs the target
and reports its recap. Not decided.

## Not planned

- A second browser suite that signs in on the developer's own host: the VM
  specs sign in for real, on a machine that can be thrown away.
- More distributions, and Cockpit's test framework: see
  [Rejected](./rejected.md).
