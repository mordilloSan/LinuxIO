import type { NetworkInterface } from "@/api";

// Links that carry traffic only between the host and its containers or VMs:
// Docker's bridges and veth pairs, libvirt's NAT bridge and VM taps.
const internalPrefixes = ["veth", "docker", "br-", "virbr", "vnet"];

// The way out first: a card with an IPv4 gateway, then one with an address.
const rank = (nic: NetworkInterface) => {
  const hasIPv4 = Array.isArray(nic.ipv4) && nic.ipv4.length > 0;
  if (hasIPv4 && nic.gateway) return 0;
  return hasIPv4 ? 1 : 2;
};

/**
 * The cards a WireGuard interface's traffic can leave by, best first, so the
 * first is the default. An internal link is left out unless it holds a
 * gateway: a bridge the LAN card is a port of (`br-enp2s0`) is the way out,
 * and its port, which has no address of its own, is listed last.
 */
export const getEgressNICOptions = (
  data: NetworkInterface[] | undefined,
): { name: string; label: string }[] => {
  if (!Array.isArray(data)) return [];

  return data
    .filter(
      (nic) =>
        (nic.type === "ethernet" || nic.type === "wifi") &&
        nic.mac &&
        (nic.gateway ||
          !internalPrefixes.some((prefix) => nic.name.startsWith(prefix))),
    )
    .toSorted((a, b) => rank(a) - rank(b))
    .map((nic) => ({
      name: nic.name,
      label: `${nic.name} (${nic.ipv4?.[0] ?? "no IPv4 address"})`,
    }));
};

/**
 * The bridge or bond that holds a WireGuard interface's card as a port, or
 * "" when there is none to offer. The peers' traffic leaves by that device,
 * so the NAT rules, which name the port, match nothing. A bond that is itself
 * a bridge's port is followed to the bridge.
 *
 * The list does not say what kind of device a master is, so addresses decide:
 * a bridge's or bond's port has none and its master has one. A VRF's member
 * keeps its own and its rules still match, and nothing is routed out by Open
 * vSwitch's `ovs-system` or a bridge that only joins VMs, which hold none.
 */
export const getEgressMaster = (
  data: NetworkInterface[] | undefined,
  nic: string,
): string => {
  if (!Array.isArray(data)) return "";
  const find = (name: string) => data.find((entry) => entry.name === name);
  if (find(nic)?.ipv4?.length) return "";

  let top = "";
  // No chain is longer than the list, so a list that loops cannot hold the page.
  for (let hops = 0; hops < data.length; hops++) {
    const master = find(top || nic)?.master;
    if (!master) break;
    top = master;
  }
  return top !== nic && find(top)?.ipv4?.length ? top : "";
};

/**
 * Whether the card a WireGuard interface's NAT rules name is gone: renamed,
 * unplugged, or a bridge that was removed. The list holds every device the
 * kernel has, so a name it lacks matches nothing. False while there is no
 * list to judge by.
 */
export const isEgressMissing = (
  data: NetworkInterface[] | undefined,
  nic: string,
): boolean =>
  Array.isArray(data) &&
  nic !== "" &&
  !data.some((entry) => entry.name === nic);
