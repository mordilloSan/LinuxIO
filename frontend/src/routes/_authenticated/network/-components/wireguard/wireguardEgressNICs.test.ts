import { describe, expect, it } from "vitest";

import type { NetworkInterface } from "@/api";
import { testNetworkInterface } from "@/test/networkInterface";

import {
  getEgressMaster,
  getEgressNICOptions,
  isEgressMissing,
} from "./wireguardEgressNICs";

const networkInterface = (
  overrides: Partial<NetworkInterface>,
): NetworkInterface =>
  testNetworkInterface({ name: "enp1s0", speed: "1 Gbps", ...overrides });

describe("getEgressNICOptions", () => {
  it("includes wireless and conventionally named Ethernet interfaces", () => {
    const options = getEgressNICOptions([
      networkInterface({
        ipv4: ["192.168.1.20/24"],
        name: "wlp2s0",
        type: "wifi",
      }),
      networkInterface({ name: "eth0" }),
    ]);

    expect(options).toEqual([
      { name: "wlp2s0", label: "wlp2s0 (192.168.1.20/24)" },
      { name: "eth0", label: "eth0 (no IPv4 address)" },
    ]);
  });

  it("excludes virtual, loopback, and addressless interfaces", () => {
    const options = getEgressNICOptions([
      networkInterface({ name: "veth1234" }),
      networkInterface({ name: "docker0" }),
      networkInterface({ name: "br-app" }),
      networkInterface({ ipv4: ["192.168.122.1/24"], name: "virbr0" }),
      networkInterface({ name: "vnet0" }),
      networkInterface({ name: "lo", type: "loopback" }),
      networkInterface({ mac: "", name: "enp2s0" }),
    ]);

    expect(options).toEqual([]);
  });

  it("puts the card holding the gateway first, a host bridge included", () => {
    // The LAN card is a port of br-enp2s0, which holds the address and the
    // default route; libvirt's NAT bridge and the VM's tap are not ways out.
    const options = getEgressNICOptions([
      networkInterface({ name: "enp2s0" }),
      networkInterface({
        gateway: "192.168.1.1",
        ipv4: ["192.168.1.66/24"],
        name: "br-enp2s0",
      }),
      networkInterface({ ipv4: ["192.168.122.1/24"], name: "virbr0" }),
      networkInterface({ name: "vnet0" }),
      networkInterface({ ipv4: ["10.0.0.5/24"], name: "enp3s0" }),
    ]);

    expect(options).toEqual([
      { name: "br-enp2s0", label: "br-enp2s0 (192.168.1.66/24)" },
      { name: "enp3s0", label: "enp3s0 (10.0.0.5/24)" },
      { name: "enp2s0", label: "enp2s0 (no IPv4 address)" },
    ]);
  });
});

describe("getEgressMaster", () => {
  const bridged = [
    networkInterface({ name: "enp2s0", master: "bond0" }),
    networkInterface({ name: "bond0", master: "br0" }),
    networkInterface({
      name: "br0",
      gateway: "192.168.1.1",
      ipv4: ["192.168.1.20/24"],
    }),
    networkInterface({ name: "enp3s0" }),
    networkInterface({ name: "enp4s0", master: "ovs-system" }),
    networkInterface({ name: "ovs-system" }),
    networkInterface({
      name: "enp5s0",
      ipv4: ["10.0.0.2/24"],
      master: "vrf-blue",
    }),
    networkInterface({ name: "vrf-blue", ipv4: ["10.0.0.1/32"] }),
  ];

  it("names the device a port's traffic leaves by, through a bond to its bridge", () => {
    expect(getEgressMaster(bridged, "enp2s0")).toBe("br0");
    expect(getEgressMaster(bridged, "bond0")).toBe("br0");
  });

  it("names none for a card on its own, one not listed, or no list", () => {
    expect(getEgressMaster(bridged, "enp3s0")).toBe("");
    expect(getEgressMaster(bridged, "br0")).toBe("");
    expect(getEgressMaster(bridged, "eth9")).toBe("");
    expect(getEgressMaster(bridged, "")).toBe("");
    expect(getEgressMaster(undefined, "enp2s0")).toBe("");
  });

  it("names none when the master has no IPv4 address to leave by", () => {
    expect(getEgressMaster(bridged, "enp4s0")).toBe("");
  });

  it("names none for a VRF's member, which keeps its address and its rules", () => {
    expect(getEgressMaster(bridged, "enp5s0")).toBe("");
  });

  it("ends on a list whose masters loop, and never names the card itself", () => {
    const loop = [
      networkInterface({ name: "a", master: "b" }),
      networkInterface({ name: "b", master: "a", ipv4: ["10.0.0.2/24"] }),
      networkInterface({ name: "c" }),
    ];
    expect(getEgressMaster(loop, "a")).not.toBe("a");
  });
});

describe("isEgressMissing", () => {
  const list = [networkInterface({ name: "enp2s0" })];

  it("is true only for a name a known list does not hold", () => {
    expect(isEgressMissing(list, "br-enp2s0")).toBe(true);
    expect(isEgressMissing(list, "enp2s0")).toBe(false);
    expect(isEgressMissing(list, "")).toBe(false);
    expect(isEgressMissing(undefined, "br-enp2s0")).toBe(false);
  });
});
