import { describe, expect, it, vi } from "vitest";

import type { NetworkInterface, WireGuardInterface } from "@/api";
import DockerStatCard from "@/routes/_authenticated/docker/-components/cards/DockerStatCard";
import NetworkInterfaceCard from "@/routes/_authenticated/network/-components/NetworkInterfaceCard";
import WireguardInterfaceCard from "@/routes/_authenticated/network/-components/wireguard/WireguardInterfaceCard";
import DriveCard, {
  driveIcon,
} from "@/routes/_authenticated/storage/-components/disk-overview/DriveCard";
import { testNetworkInterface } from "@/test/networkInterface";
import { render, screen } from "@/test/render";

// Filled in below, once the fixture import has evaluated: the mocked useQuery
// only dereferences it when a card renders.
const mocks = vi.hoisted(() => ({
  networkInterface: undefined as NetworkInterface | undefined,
}));

vi.mock("@iconify/react", () => ({
  Icon: () => <span aria-hidden="true" />,
}));

vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  return {
    ...actual,
    useQuery: () => ({ data: mocks.networkInterface }),
  };
});

const networkInterface = testNetworkInterface({
  ipv4: ["192.0.2.1"],
  mac: "00:00:00:00:00:01",
});
mocks.networkInterface = networkInterface;

const wireguardInterface: WireGuardInterface = {
  address: "10.0.0.1/24",
  dns: [],
  hooks: { PreUp: [], PostUp: [], PreDown: [], PostDown: [] },
  host: "",
  mtu: 0,
  egressNic: "eth0",
  forwardingOff: false,
  isConnected: "Active",
  isEnabled: true,
  name: "wg0",
  peerCount: 1,
  port: 51820,
};

describe("interactive cards", () => {
  it("provides a native keyboard-activatable Docker stat trigger", async () => {
    const onClick = vi.fn();
    const { user } = render(
      <DockerStatCard
        detail="2 running"
        label="Containers"
        onClick={onClick}
        value={2}
      />,
    );

    const trigger = screen.getByRole("button", {
      name: /Containers.*2 running/i,
    });
    trigger.focus();
    await user.keyboard("{Enter}");
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  it("keeps WireGuard icon actions separate from the card trigger", async () => {
    const onSelect = vi.fn();
    const onToggle = vi.fn();
    const { user } = render(
      <WireguardInterfaceCard
        egressMaster=""
        egressMissing={false}
        handleAddPeer={vi.fn()}
        handleCheck={vi.fn()}
        handleDelete={vi.fn()}
        handleEdit={vi.fn()}
        handleMoveEgress={vi.fn()}
        handleRestoreForwarding={vi.fn()}
        handleSelectInterface={onSelect}
        handleToggleBootPersistence={vi.fn()}
        handleToggleInterface={onToggle}
        iface={wireguardInterface}
        selectedCardRef={null}
        selectedInterface={null}
      />,
    );

    await user.click(
      screen.getByRole("button", { name: "Turn interface off" }),
    );
    expect(onToggle).toHaveBeenCalledTimes(1);
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("exposes the drive summary as an expandable keyboard trigger", async () => {
    const onClick = vi.fn();
    const { user } = render(
      <DriveCard
        expanded={false}
        model="Example SSD"
        name="sda"
        onClick={onClick}
        sizeBytes={1024}
        transport="sata"
      />,
    );

    const trigger = screen.getByRole("button", {
      name: /\/dev\/sda.*Example SSD/i,
    });
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    trigger.focus();
    await user.keyboard("{Enter}");
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  it("supports keyboard activation for Network interface expansion", async () => {
    const onToggle = vi.fn();
    const { user } = render(
      <NetworkInterfaceCard
        name={networkInterface.name}
        onToggle={onToggle}
        type={networkInterface.type}
      />,
    );

    const trigger = screen.getByRole("button", { name: /eth0.*IPv4/i });
    trigger.focus();
    await user.keyboard(" ");
    expect(onToggle).toHaveBeenCalledTimes(1);
  });
});

describe("driveIcon", () => {
  it("draws solid-state drives as an M.2 stick and the rest as a platter", () => {
    expect(driveIcon("nvme")).toBe("bi:nvme");
    expect(driveIcon("sata", false)).toBe("bi:nvme");
    expect(driveIcon("sata", true)).toBe("mdi:harddisk");
    expect(driveIcon("usb")).toBe("mdi:harddisk");
    expect(driveIcon(undefined)).toBe("mdi:harddisk");
  });
});
