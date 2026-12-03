import { Icon } from "@iconify/react";
import { motion } from "motion/react";
import type { RefObject } from "react";
import { type CSSProperties } from "react";

import type { WireGuardInterface } from "@/api";
import FrostedCard from "@/components/cards/FrostedCard";
import AppActionIconButton from "@/components/ui/AppActionIconButton";
import AppAlert, { AppAlertTitle } from "@/components/ui/AppAlert";
import AppButton from "@/components/ui/AppButton";
import Chip from "@/components/ui/AppChip";
import AppDivider from "@/components/ui/AppDivider";
import AppTypography from "@/components/ui/AppTypography";
import {
  getWireguardStatusColor,
  SEMANTIC_STATUS_COLORS,
} from "@/constants/statusColors";
import { CARD_PADDING_SM, GAP_SM } from "@/theme/constants";

export type WireguardInterfaceAction =
  | "add-peer"
  | "check"
  | "delete"
  | "disable"
  | "down"
  | "enable"
  | "forward"
  | "move"
  | "up";

interface InterfaceCardProps {
  /**
   * The bridge or bond the interface's NIC became part of, "" when it is
   * part of none: the NAT rules name the port and match nothing.
   */
  egressMaster: string;
  /** The NIC in the NAT rules no longer exists. */
  egressMissing: boolean;
  handleAddPeer: (name: string) => void;
  handleCheck: (name: string) => void;
  handleDelete: (name: string) => void;
  handleEdit: (name: string) => void;
  handleMoveEgress: (name: string, nic: string) => void;
  handleRestoreForwarding: (name: string) => void;
  handleSelectInterface: (iface: WireGuardInterface) => void;
  handleToggleBootPersistence: (name: string, isEnabled: boolean) => void;
  handleToggleInterface: (name: string, status: "up" | "down") => void;
  iface: WireGuardInterface;
  pendingAction?: WireguardInterfaceAction;
  selectedCardRef: RefObject<HTMLDivElement> | null;
  selectedInterface: string | null;
}

const cardStyle: CSSProperties = {
  padding: CARD_PADDING_SM,
  display: "flex",
  flexDirection: "column",
  height: "100%",
  position: "relative",
};

const InterfaceCard = ({
  egressMaster,
  egressMissing,
  iface,
  selectedInterface,
  selectedCardRef,
  handleSelectInterface,
  handleToggleInterface,
  handleToggleBootPersistence,
  handleDelete,
  handleEdit,
  handleAddPeer,
  handleCheck,
  handleMoveEgress,
  handleRestoreForwarding,
  pendingAction,
}: InterfaceCardProps) => {
  const isActive = iface.isConnected === "Active";
  // Up, with peers that connect and reach nothing behind the server: the
  // card must not look healthy. Not while it is coming up, when the list can
  // be read before LinuxIO has turned the interface's own switch on.
  const notForwarding =
    isActive &&
    iface.forwardingOff &&
    pendingAction !== "up" &&
    pendingAction !== "move";
  // The same from the peers' side, for another reason: the NIC in the NAT
  // rules is now a port, and nothing leaves by a port, or it is gone.
  const wrongNic = egressMaster !== "" || egressMissing;
  const nicProblem = egressMaster
    ? `${iface.egressNic} is now part of ${egressMaster}`
    : `${iface.egressNic} no longer exists`;
  const unhealthy = notForwarding || (isActive && wrongNic);
  const statusColor = unhealthy
    ? SEMANTIC_STATUS_COLORS.warning
    : getWireguardStatusColor(iface.isConnected);
  const statusLabel = notForwarding
    ? "Not forwarding"
    : unhealthy
      ? "Wrong NIC"
      : isActive
        ? "Active"
        : "Inactive";
  const isSelected = iface.name === selectedInterface;
  const actionBusy = Boolean(pendingAction);
  const togglePending = pendingAction === "up" || pendingAction === "down";
  const bootPending = pendingAction === "enable" || pendingAction === "disable";
  const detailsId = `wg-card-${iface.name.replace(/[^a-zA-Z0-9_-]/g, "-")}`;

  return (
    <motion.div
      animate={{ opacity: 1, y: 0 }}
      initial={{ opacity: 0, y: -20 }}
      layout
      transition={{ duration: 0.3 }}
    >
      <FrostedCard
        accent
        hoverLift={!isSelected}
        ref={isSelected ? selectedCardRef : null}
        style={{
          ...cardStyle,
          /*
            The resting line comes from `accent` above, already the theme's
            primary colour at a hint. Selecting takes it to full strength
            rather than standing it down the way the user, unit, container and
            interface cards do: this dashboard keeps every card in the grid
            and opens the detail below it, so a selected interface is still
            wrapped in a SortableCard and can still be held. The line stays
            live because the affordance does.
          */
          ...(isSelected && { borderBottomColor: "var(--fc-accent)" }),
          transition:
            "transform var(--hover-lift-duration) var(--hover-lift-ease), box-shadow var(--hover-lift-duration) var(--hover-lift-ease), border-color var(--app-transition-duration-fast) var(--app-easing-standard)",
        }}
      >
        {/* Status chip top-right */}
        <div style={{ position: "absolute", top: 12, right: 12 }}>
          <Chip
            color={statusColor}
            label={statusLabel}
            labelStyle={{ paddingInline: 6 }}
            size="xsmall"
            variant="soft"
          />
        </div>

        <AppButton
          aria-controls={detailsId}
          aria-expanded={isSelected}
          aria-label={`${isSelected ? "Collapse" : "Expand"} ${iface.name}`}
          color="inherit"
          fullWidth
          onClick={() => handleSelectInterface(iface)}
          style={{
            alignItems: "stretch",
            color: "inherit",
            flexDirection: "column",
            justifyContent: "flex-start",
            padding: 0,
            textAlign: "left",
          }}
        >
          {/* Icon + name */}
          <div
            style={{
              display: "flex",
              alignItems: "center",
              gap: GAP_SM,
              // Room for the status chip, whose warning label is longer.
              paddingRight: unhealthy ? 116 : 72,
            }}
          >
            <Icon
              color={statusColor}
              height={32}
              icon="mdi:shield-lock-outline"
              width={32}
            />
            <AppTypography
              fontWeight={600}
              noWrap
              title={iface.name}
              variant="subtitle1"
            >
              {iface.name}
            </AppTypography>
          </div>

          {/* Address + stats */}
          <div id={detailsId} style={{ marginTop: GAP_SM }}>
            <AppTypography
              color="text.secondary"
              noWrap
              style={{
                display: "block",
                fontFamily: "var(--app-font-mono)",
              }}
              variant="body2"
            >
              {iface.address}
            </AppTypography>
            <div style={{ display: "flex", gap: 8, marginTop: 2 }}>
              <AppTypography color="text.secondary" variant="body2">
                Port {iface.port}
              </AppTypography>
              <AppTypography color="text.secondary" variant="body2">
                {iface.peerCount} peer{iface.peerCount === 1 ? "" : "s"}
              </AppTypography>
            </div>
          </div>
        </AppButton>

        {notForwarding && (
          <AppAlert severity="warning" style={{ marginTop: 12 }}>
            <AppAlertTitle>Peers can&apos;t reach your network</AppAlertTitle>
            IPv4 forwarding is off for this interface, so peers connect but
            reach nothing beyond this server.
            <div style={{ marginTop: 8 }}>
              <AppButton
                aria-busy={pendingAction === "forward"}
                disabled={actionBusy}
                onClick={() => handleRestoreForwarding(iface.name)}
                size="small"
                variant="contained"
              >
                {pendingAction === "forward"
                  ? "Turning on…"
                  : "Turn on forwarding"}
              </AppButton>
            </div>
          </AppAlert>
        )}

        {wrongNic && (
          <AppAlert severity="warning" style={{ marginTop: 12 }}>
            <AppAlertTitle>Peers can&apos;t reach your network</AppAlertTitle>
            {nicProblem}, so this interface&apos;s firewall rules match nothing:
            peers connect but reach nothing beyond this server.
            {isActive && " Changing the NIC restarts the interface."}
            <div style={{ marginTop: 8 }}>
              {egressMaster ? (
                <AppButton
                  aria-busy={pendingAction === "move"}
                  disabled={actionBusy}
                  onClick={() => handleMoveEgress(iface.name, egressMaster)}
                  size="small"
                  variant="contained"
                >
                  {pendingAction === "move"
                    ? "Changing…"
                    : `Use ${egressMaster}`}
                </AppButton>
              ) : (
                <AppButton
                  disabled={actionBusy}
                  onClick={() => handleEdit(iface.name)}
                  size="small"
                  variant="contained"
                >
                  Choose a NIC
                </AppButton>
              )}
            </div>
          </AppAlert>
        )}

        <AppDivider style={{ marginBlock: 12 }} />

        {/* Actions */}
        <div
          aria-busy={actionBusy}
          aria-label={`Actions for ${iface.name}`}
          role="group"
          style={{ display: "flex", gap: 2, marginTop: "auto" }}
        >
          <AppActionIconButton
            ariaLabel={
              togglePending
                ? `${pendingAction === "up" ? "Turning interface on" : "Turning interface off"} ${iface.name}`
                : isActive
                  ? "Turn interface off"
                  : "Turn interface on"
            }
            color={isActive ? statusColor : undefined}
            disabled={actionBusy}
            icon="mdi:power"
            iconSize={20}
            label={isActive ? "Turn Off" : "Turn On"}
            loading={togglePending}
            onClick={() => {
              handleToggleInterface(iface.name, isActive ? "down" : "up");
            }}
          />
          <AppActionIconButton
            ariaLabel={
              bootPending
                ? `${pendingAction === "enable" ? "Enabling boot persistence" : "Disabling boot persistence"} ${iface.name}`
                : iface.isEnabled
                  ? "Disable boot persistence"
                  : "Enable boot persistence"
            }
            color={
              iface.isEnabled ? "var(--app-palette-primary-main)" : undefined
            }
            disabled={actionBusy}
            icon="mdi:restart"
            iconSize={20}
            label={
              iface.isEnabled
                ? "Disable Boot Persistence"
                : "Enable Boot Persistence"
            }
            loading={bootPending}
            onClick={() => {
              handleToggleBootPersistence(iface.name, iface.isEnabled);
            }}
          />
          <AppActionIconButton
            ariaLabel="Edit interface"
            disabled={actionBusy}
            icon="mdi:pencil"
            iconSize={20}
            label="Edit Interface"
            onClick={() => {
              handleEdit(iface.name);
            }}
          />
          <AppActionIconButton
            ariaLabel={
              pendingAction === "add-peer"
                ? `Adding peer to ${iface.name}`
                : "Add peer"
            }
            disabled={actionBusy}
            icon="mdi:plus"
            iconSize={20}
            label="Add Peer"
            loading={pendingAction === "add-peer"}
            onClick={() => {
              handleAddPeer(iface.name);
            }}
          />
          <AppActionIconButton
            ariaLabel={
              pendingAction === "check"
                ? `Checking the connection of ${iface.name}`
                : "Check connection"
            }
            disabled={actionBusy || !isActive}
            icon="mdi:lan-check"
            iconSize={20}
            label="Check Connection"
            loading={pendingAction === "check"}
            onClick={() => {
              handleCheck(iface.name);
            }}
          />
          <AppActionIconButton
            ariaLabel={
              pendingAction === "delete"
                ? `Deleting interface ${iface.name}`
                : "Delete interface"
            }
            color="var(--app-palette-error-main)"
            disabled={actionBusy}
            icon="mdi:delete"
            iconSize={20}
            label="Delete Interface"
            loading={pendingAction === "delete"}
            onClick={() => {
              handleDelete(iface.name);
            }}
          />
        </div>
      </FrostedCard>
    </motion.div>
  );
};

export default InterfaceCard;
