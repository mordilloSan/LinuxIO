import { describe, expect, it, vi } from "vitest";

import type { WireGuardInterface } from "@/api";
import { render, screen } from "@/test/render";

import WireguardInterfaceCard from "./WireguardInterfaceCard";

const wg0: WireGuardInterface = {
  address: "10.0.0.1/24",
  dns: [],
  egressNic: "eth0",
  forwardingOff: false,
  hooks: { PreUp: [], PostUp: [], PreDown: [], PostDown: [] },
  host: "",
  isConnected: "Active",
  isEnabled: true,
  mtu: 0,
  name: "wg0",
  peerCount: 1,
  port: 51820,
};

const renderCard = (
  iface: WireGuardInterface,
  egressMaster = "",
  egressMissing = false,
) => {
  const onEdit = vi.fn();
  const onCheck = vi.fn();
  const onMove = vi.fn();
  const onRestore = vi.fn();
  const onSelect = vi.fn();
  const view = render(
    <WireguardInterfaceCard
      egressMaster={egressMaster}
      egressMissing={egressMissing}
      handleAddPeer={vi.fn()}
      handleCheck={onCheck}
      handleDelete={vi.fn()}
      handleEdit={onEdit}
      handleMoveEgress={onMove}
      handleRestoreForwarding={onRestore}
      handleSelectInterface={onSelect}
      handleToggleBootPersistence={vi.fn()}
      handleToggleInterface={vi.fn()}
      iface={iface}
      selectedCardRef={null}
      selectedInterface={null}
    />,
  );
  return { ...view, onCheck, onEdit, onMove, onRestore, onSelect };
};

// An interface that is up while the server forwards nothing looks healthy
// from every other sign: its peers connect and handshake.
describe("WireGuard interface card, forwarding", () => {
  it("says so and offers the fix when an interface that is up does not forward", async () => {
    const { user, onRestore, onSelect } = renderCard({
      ...wg0,
      forwardingOff: true,
    });

    expect(screen.getByText("Not forwarding")).toBeInTheDocument();
    expect(screen.queryByText("Active")).not.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Peers can't reach your network",
    );

    await user.click(
      screen.getByRole("button", { name: "Turn on forwarding" }),
    );
    expect(onRestore).toHaveBeenCalledWith("wg0");
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("shows no warning for an interface that forwards", () => {
    renderCard(wg0);

    expect(screen.getByText("Active")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows no warning for an interface that is down", () => {
    renderCard({ ...wg0, forwardingOff: true, isConnected: "Inactive" });

    expect(screen.getByText("Inactive")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

// A NIC that became a bridge's port (the VM bridge handoff does it) leaves the
// NAT rules naming a device nothing leaves by, and the interface still looks up.
describe("WireGuard interface card, NIC that became a port", () => {
  it("says so and offers the bridge", async () => {
    const { user, onMove, onSelect } = renderCard(wg0, "br-eth0");

    expect(screen.getByText("Wrong NIC")).toBeInTheDocument();
    expect(screen.queryByText("Active")).not.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "eth0 is now part of br-eth0",
    );
    expect(screen.getByRole("alert")).toHaveTextContent(
      "restarts the interface",
    );

    await user.click(screen.getByRole("button", { name: "Use br-eth0" }));
    expect(onMove).toHaveBeenCalledWith("wg0", "br-eth0");
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("offers it for an interface that is down too, which restarts nothing", () => {
    renderCard({ ...wg0, isConnected: "Inactive" }, "br-eth0");

    expect(screen.getByText("Inactive")).toBeInTheDocument();
    expect(screen.getByRole("alert")).not.toHaveTextContent("restarts");
    expect(screen.getByRole("button", { name: "Use br-eth0" })).toBeEnabled();
  });
});

// A NIC that was renamed or unplugged, or a bridge that was removed: there is
// no device to offer, so the card sends the admin to the NIC field.
describe("WireGuard interface card, NIC that is gone", () => {
  it("says so and opens the edit dialog", async () => {
    const { user, onEdit, onMove } = renderCard(wg0, "", true);

    expect(screen.getByText("Wrong NIC")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "eth0 no longer exists",
    );

    await user.click(screen.getByRole("button", { name: "Choose a NIC" }));
    expect(onEdit).toHaveBeenCalledWith("wg0");
    expect(onMove).not.toHaveBeenCalled();
  });
});

describe("WireGuard interface card, connection check", () => {
  it("checks an interface that is up", async () => {
    const { user, onCheck } = renderCard(wg0);

    await user.click(screen.getByRole("button", { name: "Check connection" }));
    expect(onCheck).toHaveBeenCalledWith("wg0");
  });

  it("cannot check an interface that is down", () => {
    renderCard({ ...wg0, isConnected: "Inactive" });

    expect(
      screen.getByRole("button", { name: "Check connection" }),
    ).toBeDisabled();
  });
});
