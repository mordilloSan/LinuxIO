import type { QueryKey } from "@tanstack/react-query";

import { handlerQueryPrefix, endpointQueryPrefix } from "./query-keys";

const CONTAINER_STATE_KEYS = [
  endpointQueryPrefix("docker.list_containers"),
  endpointQueryPrefix("docker.list_compose_projects"),
  endpointQueryPrefix("docker.inspect_container"),
];
const CONTAINER_IMAGE_KEYS = [
  ...CONTAINER_STATE_KEYS,
  endpointQueryPrefix("docker.list_images"),
];
const CONTAINER_CONFIGURATION_KEYS = [
  ...CONTAINER_IMAGE_KEYS,
  endpointQueryPrefix("docker.list_networks"),
  endpointQueryPrefix("docker.list_volumes"),
];
const COMPOSE_KEYS = [
  endpointQueryPrefix("docker.list_compose_projects"),
  endpointQueryPrefix("docker.list_containers"),
  endpointQueryPrefix("docker.list_images"),
  endpointQueryPrefix("docker.list_networks"),
  endpointQueryPrefix("docker.list_volumes"),
  endpointQueryPrefix("docker.get_docker_info"),
];

// A shared folder shows on the Shared folders tab beside the SMB section
// and the NFS export it is published as.
const SHARED_FOLDER_KEYS = [
  endpointQueryPrefix("shares.list_folders"),
  endpointQueryPrefix("shares.list_samba_shares"),
  endpointQueryPrefix("shares.list_nfs_shares"),
];

// A password set in LinuxIO can also change who signs in to shared folders.
const ACCOUNT_USER_KEYS = [
  endpointQueryPrefix("accounts.list_users"),
  endpointQueryPrefix("accounts.get_user_details"),
  endpointQueryPrefix("shares.list_samba_users"),
];

// Filebrowser listing caches. Fresh transfers refresh the listing via their
// onComplete handlers; these entries cover tasks that finish after a page reload.
const FILEBROWSER_LISTING_KEYS = [
  endpointQueryPrefix("filebrowser.list_directory"),
  endpointQueryPrefix("filebrowser.directory_children"),
  endpointQueryPrefix("filebrowser.dir_size"),
  endpointQueryPrefix("filebrowser.subfolders"),
];
// A trashed folder's size goes with the list: the next item trashed may take
// the name of one purged or restored. What the Trash takes on disk changes
// with every one of its jobs.
const TRASH_LIST_KEYS = [
  endpointQueryPrefix("filebrowser.trash_list"),
  endpointQueryPrefix("filebrowser.trash_size"),
  endpointQueryPrefix("filebrowser.trash_usage"),
];
const FILEBROWSER_PERMISSION_KEYS = [
  endpointQueryPrefix("filebrowser.resource_stat"),
];

const INDEXER_KEYS = [
  endpointQueryPrefix("indexer.get_status"),
  endpointQueryPrefix("filebrowser.search"),
  endpointQueryPrefix("filebrowser.dir_size"),
  endpointQueryPrefix("filebrowser.subfolders"),
];

const UNIT_KEYS = [
  endpointQueryPrefix("systemd.list_services"),
  endpointQueryPrefix("systemd.list_sockets"),
  endpointQueryPrefix("systemd.list_timers"),
  endpointQueryPrefix("systemd.get_unit_info"),
];
const SCHEDULE_KEYS = [
  ...UNIT_KEYS,
  endpointQueryPrefix("schedules.list"),
  endpointQueryPrefix("schedules.get"),
];

// A plugin or marketplace change moves a plugin between the installed list
// and the catalogue search.
const ASSISTANT_PLUGIN_KEYS = [
  endpointQueryPrefix("assistant.list_plugins"),
  endpointQueryPrefix("assistant.search_plugins"),
];

// The datetime handler prefix covers get_timezone/get_ntp_status/get_ntp_servers.
const DATETIME_KEYS: QueryKey[] = [
  handlerQueryPrefix("datetime"),
  endpointQueryPrefix("system.get_server_time"),
];

const BTRFS_DEVICE_KEYS = [
  endpointQueryPrefix("storage.btrfs_list"),
  endpointQueryPrefix("storage.get_topology"),
  endpointQueryPrefix("storage.get_drive_info"),
];
// Pools change what is mounted, so the live filesystem list refreshes too.
const BTRFS_POOL_KEYS = [
  ...BTRFS_DEVICE_KEYS,
  endpointQueryPrefix("storage.btrfs_pools_offline"),
  endpointQueryPrefix("monitoring.get_live"),
];
// Members joining or leaving an md array change the block-device tree too.
const MD_MEMBER_KEYS = [
  endpointQueryPrefix("storage.md_list"),
  endpointQueryPrefix("storage.get_topology"),
];

const VM_KEYS = [
  endpointQueryPrefix("virt.list"),
  endpointQueryPrefix("virt.get"),
];

const NETWORK_BRIDGE_KEYS = [
  endpointQueryPrefix("network.get_network_info"),
  endpointQueryPrefix("network.get_bridge_options"),
  endpointQueryPrefix("virt.networks"),
];

// Each memory change returns the new swap status; the Memory dialog refetches
// it so a session that did not start the change sees the new host too.
const MEMORY_STATUS_KEYS = [endpointQueryPrefix("memory.get_swap_status")];

/**
 * Single source of truth for which query caches a completed operation makes
 * stale, keyed by route.
 *
 * Consumed from direct and Task lifecycles:
 * - `useCallMutation` and `.useMutation` use the
 *   entry as the default `invalidates` for operations started and awaited
 *   locally.
 * - `useRecoveredTasks` applies the entry when a task reaches a terminal state
 *   on the events stream. Repeating a local invalidation is intentionally
 *   harmless and preserves freshness when the local handler detached.
 *
 * Routes without an entry invalidate nothing by default — their call sites
 * own invalidation explicitly (conditional logic, cache writes, refetches).
 */
export const OPERATION_QUERY_INVALIDATIONS: Record<string, QueryKey[]> = {
  // Package-update streams may detach when the Updates layout unmounts; the
  // global tasks event owner performs this invalidation on terminal state.
  // control.version carries the pending linuxio update the banner names.
  "packages.update": [
    endpointQueryPrefix("updates.get_updates_basic"),
    endpointQueryPrefix("control.version"),
  ],
  // The banner refreshes in the background, away from the Updates page.
  "updates.refresh_cache": [
    endpointQueryPrefix("updates.get_updates_basic"),
    endpointQueryPrefix("control.version"),
  ],

  "filebrowser.index": INDEXER_KEYS,
  "filebrowser.copy_batch": FILEBROWSER_LISTING_KEYS,
  "filebrowser.move_batch": FILEBROWSER_LISTING_KEYS,
  "filebrowser.delete_batch": FILEBROWSER_LISTING_KEYS,
  "filebrowser.trash_batch": [...FILEBROWSER_LISTING_KEYS, ...TRASH_LIST_KEYS],
  "filebrowser.trash_restore": [
    ...FILEBROWSER_LISTING_KEYS,
    ...TRASH_LIST_KEYS,
  ],
  "filebrowser.trash_purge": TRASH_LIST_KEYS,
  "filebrowser.chmod_batch": FILEBROWSER_PERMISSION_KEYS,
  "filebrowser.upload": FILEBROWSER_LISTING_KEYS,
  "filebrowser.upload_batch": FILEBROWSER_LISTING_KEYS,

  "docker.start_container": CONTAINER_STATE_KEYS,
  "docker.stop_container": CONTAINER_STATE_KEYS,
  "docker.restart_container": CONTAINER_STATE_KEYS,
  "docker.pause_container": CONTAINER_STATE_KEYS,
  "docker.unpause_container": CONTAINER_STATE_KEYS,
  "docker.kill_container": CONTAINER_STATE_KEYS,
  "docker.start_all_stopped": CONTAINER_STATE_KEYS,
  "docker.stop_all_running": CONTAINER_STATE_KEYS,
  "docker.remove_container": CONTAINER_IMAGE_KEYS,
  "docker.create_container": CONTAINER_CONFIGURATION_KEYS,
  "docker.edit_container": CONTAINER_CONFIGURATION_KEYS,
  "docker.update_container": CONTAINER_IMAGE_KEYS,
  "docker.check_updates": CONTAINER_IMAGE_KEYS,
  "docker.check_container_update": CONTAINER_IMAGE_KEYS,
  "docker.delete_image": [endpointQueryPrefix("docker.list_images")],
  "docker.create_network": [endpointQueryPrefix("docker.list_networks")],
  "docker.connect_network": [
    endpointQueryPrefix("docker.list_networks"),
    endpointQueryPrefix("docker.list_containers"),
  ],
  "docker.delete_network": [endpointQueryPrefix("docker.list_networks")],
  "docker.disconnect_network": [
    endpointQueryPrefix("docker.list_networks"),
    endpointQueryPrefix("docker.list_containers"),
  ],
  "docker.create_volume": [endpointQueryPrefix("docker.list_volumes")],
  "docker.delete_volume": [endpointQueryPrefix("docker.list_volumes")],
  "docker.compose_up": COMPOSE_KEYS,
  "docker.compose_down": COMPOSE_KEYS,
  "docker.compose_stop": COMPOSE_KEYS,
  "docker.compose_restart": COMPOSE_KEYS,
  "docker.compose": COMPOSE_KEYS,
  "docker.apply_daemon_storage": [
    ...COMPOSE_KEYS,
    endpointQueryPrefix("docker.get_daemon_config"),
  ],
  "docker.delete_stack": COMPOSE_KEYS,
  "docker.system_prune": [
    endpointQueryPrefix("docker.list_containers"),
    endpointQueryPrefix("docker.list_images"),
    endpointQueryPrefix("docker.list_volumes"),
    endpointQueryPrefix("docker.list_networks"),
    endpointQueryPrefix("docker.get_docker_info"),
  ],
  "docker.set_container_auto_update": [
    endpointQueryPrefix("docker.get_container_auto_update"),
  ],

  "accounts.create_user": ACCOUNT_USER_KEYS,
  // A deleted user loses their rows in the shared folders' access.
  "accounts.delete_user": [...ACCOUNT_USER_KEYS, ...SHARED_FOLDER_KEYS],
  "accounts.modify_user": ACCOUNT_USER_KEYS,
  "accounts.lock_user": ACCOUNT_USER_KEYS,
  "accounts.unlock_user": ACCOUNT_USER_KEYS,
  "accounts.change_password": ACCOUNT_USER_KEYS,
  "accounts.create_group": [endpointQueryPrefix("accounts.list_groups")],
  "accounts.delete_group": [
    endpointQueryPrefix("accounts.list_groups"),
    ...SHARED_FOLDER_KEYS,
  ],
  "accounts.modify_group_members": [
    endpointQueryPrefix("accounts.list_groups"),
    ...ACCOUNT_USER_KEYS,
  ],
  "accounts.terminate_session": [
    endpointQueryPrefix("accounts.get_user_details"),
  ],

  "systemd.start_service": UNIT_KEYS,
  "systemd.stop_service": UNIT_KEYS,
  "systemd.restart_service": UNIT_KEYS,
  "systemd.reload_service": UNIT_KEYS,
  "systemd.enable_service": UNIT_KEYS,
  "systemd.disable_service": UNIT_KEYS,
  "systemd.mask_service": UNIT_KEYS,
  "systemd.unmask_service": UNIT_KEYS,
  "systemd.reset_failed_service": UNIT_KEYS,

  "schedules.create": SCHEDULE_KEYS,
  "schedules.update": SCHEDULE_KEYS,
  // Deleting a schedule resolves its "finished" notice.
  "schedules.delete": [...SCHEDULE_KEYS, endpointQueryPrefix("alerts.list")],
  "schedules.enable": SCHEDULE_KEYS,
  "schedules.disable": SCHEDULE_KEYS,
  "schedules.run_now": SCHEDULE_KEYS,
  "schedules.stop": SCHEDULE_KEYS,

  // The frontend replaces the alerts.list cache from each mutation result.
  "alerts.mark_seen": [],
  "alerts.mark_all_seen": [],
  "alerts.dismiss": [],
  // The levels grid decides which notices the bell lists and counts.
  "alerts.set_notifications": [
    endpointQueryPrefix("alerts.get_notifications"),
    endpointQueryPrefix("alerts.list"),
  ],
  "alerts.test_notifications": [],

  "network.set_ipv4": [
    endpointQueryPrefix("network.get_network_info"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "network.set_ipv4_manual": [
    endpointQueryPrefix("network.get_network_info"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "network.set_optional": [endpointQueryPrefix("network.get_network_info")],
  "network.set_mtu": [
    endpointQueryPrefix("network.get_network_info"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "network.enable_connection": [
    endpointQueryPrefix("network.get_network_info"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "network.disable_connection": [
    endpointQueryPrefix("network.get_network_info"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "network.create_bridge": NETWORK_BRIDGE_KEYS,
  // Both answers carry the hook's state and its warning.
  "network.restore_bridge_hook": [
    endpointQueryPrefix("network.get_bridge_options"),
    endpointQueryPrefix("virt.preflight"),
  ],
  "network.start_bridge_handoff": NETWORK_BRIDGE_KEYS,
  "network.confirm_bridge_handoff": NETWORK_BRIDGE_KEYS,
  "network.revert_bridge_handoff": NETWORK_BRIDGE_KEYS,

  "hostname.set_hostname": [endpointQueryPrefix("system.get_host_info")],
  "system.dismiss_unclean_shutdown": [
    endpointQueryPrefix("system.get_health_summary"),
  ],
  "system.dismiss_failed_login_alert": [
    endpointQueryPrefix("system.get_health_summary"),
  ],

  "assistant.install_plugin": ASSISTANT_PLUGIN_KEYS,
  "assistant.uninstall_plugin": ASSISTANT_PLUGIN_KEYS,
  "assistant.set_plugin_enabled": ASSISTANT_PLUGIN_KEYS,
  "assistant.add_marketplace": ASSISTANT_PLUGIN_KEYS,
  "assistant.remove_marketplace": ASSISTANT_PLUGIN_KEYS,
  "assistant.update_marketplace": ASSISTANT_PLUGIN_KEYS,

  "datetime.set_timezone": DATETIME_KEYS,
  "datetime.set_ntp": DATETIME_KEYS,
  "datetime.set_ntp_servers": DATETIME_KEYS,
  "datetime.set_server_time": DATETIME_KEYS,

  "shares.save_rsync": [endpointQueryPrefix("shares.get_rsync"), ...UNIT_KEYS],
  "shares.stop_rsync": [endpointQueryPrefix("shares.get_rsync"), ...UNIT_KEYS],
  "shares.create_nfs_share": [endpointQueryPrefix("shares.list_nfs_shares")],
  "shares.update_nfs_share": [endpointQueryPrefix("shares.list_nfs_shares")],
  "shares.delete_nfs_share": [endpointQueryPrefix("shares.list_nfs_shares")],
  "shares.create_samba_share": [
    endpointQueryPrefix("shares.list_samba_shares"),
  ],
  "shares.update_samba_share": [
    endpointQueryPrefix("shares.list_samba_shares"),
  ],
  "shares.delete_samba_share": [
    endpointQueryPrefix("shares.list_samba_shares"),
  ],
  // A shared folder is a subvolume with a size limit and a snapshot rule.
  "shares.create_folder": [
    ...SHARED_FOLDER_KEYS,
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.btrfs_snapshot_rules"),
    endpointQueryPrefix("storage.btrfs_settings"),
    endpointQueryPrefix("storage.get_topology"),
    ...FILEBROWSER_LISTING_KEYS,
  ],
  "shares.update_folder": SHARED_FOLDER_KEYS,
  "shares.delete_folder": [
    ...SHARED_FOLDER_KEYS,
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.btrfs_snapshots"),
    endpointQueryPrefix("storage.btrfs_snapshot_rules"),
    endpointQueryPrefix("storage.btrfs_replication_jobs"),
    endpointQueryPrefix("storage.get_topology"),
    ...FILEBROWSER_LISTING_KEYS,
  ],
  "shares.remove_samba_user": [endpointQueryPrefix("shares.list_samba_users")],
  "shares.set_smb_settings": [endpointQueryPrefix("shares.get_smb_settings")],
  "shares.allow_selinux": [endpointQueryPrefix("shares.get_selinux")],

  "storage.mount_cifs": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_cifs_mounts"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.unmount_cifs": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_cifs_mounts"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.remount_cifs": [
    endpointQueryPrefix("storage.list_cifs_mounts"),
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.mount_nfs": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_nfs_mounts"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.unmount_nfs": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_nfs_mounts"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.remount_nfs": [
    endpointQueryPrefix("storage.list_nfs_mounts"),
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.create_lv": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_lvs"),
    endpointQueryPrefix("storage.list_vgs"),
  ],
  "storage.resize_lv": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_lvs"),
    endpointQueryPrefix("storage.list_vgs"),
  ],
  "storage.delete_lv": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_lvs"),
    endpointQueryPrefix("storage.list_vgs"),
  ],
  "storage.unmount_filesystem": [
    endpointQueryPrefix("storage.get_topology"),
    endpointQueryPrefix("storage.list_nfs_mounts"),
    endpointQueryPrefix("storage.list_cifs_mounts"),
    endpointQueryPrefix("monitoring.get_live"),
  ],
  "storage.run_smart_test": [endpointQueryPrefix("monitoring.get_live")],
  // A new subvolume is a new folder, which the folder picker lists.
  "storage.btrfs_subvolume_create": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
    ...FILEBROWSER_LISTING_KEYS,
  ],
  "storage.btrfs_subvolume_create_in": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
    ...FILEBROWSER_LISTING_KEYS,
  ],
  "storage.btrfs_subvolume_delete": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_subvolume_set_readonly": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_subvolume_set_default": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_snapshot_create": [
    endpointQueryPrefix("storage.btrfs_snapshots"),
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_snapshot_delete": [
    endpointQueryPrefix("storage.btrfs_snapshots"),
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_snapshot_rollback": [
    endpointQueryPrefix("storage.btrfs_snapshots"),
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_snapshot_rule_set": [
    endpointQueryPrefix("storage.btrfs_snapshot_rules"),
  ],
  "storage.btrfs_snapshot_rule_delete": [
    endpointQueryPrefix("storage.btrfs_snapshot_rules"),
  ],
  "storage.btrfs_snapshot_run_now": [
    endpointQueryPrefix("storage.btrfs_snapshot_rules"),
    endpointQueryPrefix("storage.btrfs_snapshots"),
  ],
  "storage.btrfs_replication_job_set": [
    endpointQueryPrefix("storage.btrfs_replication_jobs"),
  ],
  "storage.btrfs_replication_job_delete": [
    endpointQueryPrefix("storage.btrfs_replication_jobs"),
  ],
  "storage.btrfs_replication_run": [
    endpointQueryPrefix("storage.btrfs_replication_jobs"),
    endpointQueryPrefix("storage.btrfs_snapshots"),
  ],
  "storage.btrfs_set_quotas": [
    endpointQueryPrefix("storage.btrfs_settings"),
    endpointQueryPrefix("storage.btrfs_subvolumes"),
    endpointQueryPrefix("storage.btrfs_snapshots"),
  ],
  "storage.btrfs_set_compression": [
    endpointQueryPrefix("storage.btrfs_settings"),
    endpointQueryPrefix("storage.btrfs_list"),
    endpointQueryPrefix("storage.get_topology"),
  ],
  "storage.btrfs_qgroup_limit": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
  ],
  "storage.btrfs_subvolume_set_compression": [
    endpointQueryPrefix("storage.btrfs_subvolumes"),
  ],
  "storage.btrfs_device_add": BTRFS_DEVICE_KEYS,
  "storage.btrfs_device_remove": BTRFS_DEVICE_KEYS,
  "storage.btrfs_device_replace": BTRFS_DEVICE_KEYS,
  "storage.btrfs_balance": BTRFS_DEVICE_KEYS,
  "storage.btrfs_balance_cancel": BTRFS_DEVICE_KEYS,
  "storage.btrfs_scrub_start": BTRFS_DEVICE_KEYS,
  "storage.btrfs_scrub_cancel": BTRFS_DEVICE_KEYS,
  "storage.btrfs_device_grow": BTRFS_DEVICE_KEYS,
  "storage.btrfs_set_label": BTRFS_DEVICE_KEYS,
  // The spare is part of the pool's read model and reserved in the inventory.
  "storage.btrfs_spare_set": BTRFS_DEVICE_KEYS,
  "storage.btrfs_spare_delay": BTRFS_DEVICE_KEYS,
  "storage.btrfs_spare_clear": BTRFS_DEVICE_KEYS,
  "storage.btrfs_auto_rebuild": BTRFS_DEVICE_KEYS,
  "storage.btrfs_pool_create": BTRFS_POOL_KEYS,
  "storage.btrfs_pool_destroy": BTRFS_POOL_KEYS,
  "storage.btrfs_pool_mount": BTRFS_POOL_KEYS,
  "storage.partition_create": BTRFS_POOL_KEYS,
  "storage.partition_format": BTRFS_POOL_KEYS,
  "storage.partition_delete": BTRFS_POOL_KEYS,
  "storage.partition_mount": BTRFS_POOL_KEYS,
  "storage.disk_initialize": BTRFS_POOL_KEYS,
  "storage.md_sync_action": [endpointQueryPrefix("storage.md_list")],
  "storage.md_member_fail": MD_MEMBER_KEYS,
  "storage.md_member_remove": MD_MEMBER_KEYS,
  "storage.md_member_add": MD_MEMBER_KEYS,
  "storage.md_member_replace": MD_MEMBER_KEYS,
  "storage.set_btrfs_maintenance": [
    endpointQueryPrefix("storage.get_btrfs_maintenance"),
  ],
  "monitoring.refresh_smart": [endpointQueryPrefix("monitoring.get_live")],

  "updates.set_auto_updates": [endpointQueryPrefix("updates.get_auto_updates")],
  "logging.set_debug": [endpointQueryPrefix("logging.get_debug")],

  "memory.set_swap_mode": MEMORY_STATUS_KEYS,
  "memory.set_swappiness": MEMORY_STATUS_KEYS,
  "memory.drain_swap": MEMORY_STATUS_KEYS,
  "memory.create_swap_file": MEMORY_STATUS_KEYS,
  "memory.resize_swap_file": MEMORY_STATUS_KEYS,
  "memory.remove_swap_file": MEMORY_STATUS_KEYS,
  "memory.move_swap_file": MEMORY_STATUS_KEYS,

  "wireguard.add_interface": [endpointQueryPrefix("wireguard.list_interfaces")],
  "wireguard.update_interface": [
    endpointQueryPrefix("wireguard.list_interfaces"),
    endpointQueryPrefix("wireguard.list_peers"),
  ],
  "wireguard.remove_interface": [
    endpointQueryPrefix("wireguard.list_interfaces"),
  ],
  "wireguard.up_interface": [endpointQueryPrefix("wireguard.list_interfaces")],
  "wireguard.down_interface": [
    endpointQueryPrefix("wireguard.list_interfaces"),
  ],
  "wireguard.enable_interface": [
    endpointQueryPrefix("wireguard.list_interfaces"),
  ],
  "wireguard.disable_interface": [
    endpointQueryPrefix("wireguard.list_interfaces"),
  ],
  "wireguard.restore_forwarding": [
    endpointQueryPrefix("wireguard.list_interfaces"),
  ],
  "wireguard.add_peer": [
    endpointQueryPrefix("wireguard.list_interfaces"),
    endpointQueryPrefix("wireguard.list_peers"),
  ],
  "wireguard.update_peer": [
    endpointQueryPrefix("wireguard.list_interfaces"),
    endpointQueryPrefix("wireguard.list_peers"),
  ],
  "wireguard.remove_peer": [
    endpointQueryPrefix("wireguard.list_interfaces"),
    endpointQueryPrefix("wireguard.list_peers"),
  ],

  "virt.create": [...VM_KEYS, endpointQueryPrefix("virt.templates")],
  "virt.template_download": [endpointQueryPrefix("virt.templates")],
  "virt.template_delete": [endpointQueryPrefix("virt.templates")],
  "virt.unused_disk_delete": [endpointQueryPrefix("virt.unused_disks")],
  "virt.start": VM_KEYS,
  "virt.shutdown": VM_KEYS,
  "virt.reboot": VM_KEYS,
  "virt.force_off": VM_KEYS,
  "virt.suspend": VM_KEYS,
  "virt.resume": VM_KEYS,
  "virt.update": VM_KEYS,
  "virt.set_autostart": VM_KEYS,
};
