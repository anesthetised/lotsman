// Pure helpers of the connections filter: peers grouped by user, narrowed by a search.

import type { PeerStatus } from "../../gen/lotsman/v1/status_pb";

export interface PeerGroup {
  user: string;
  peers: PeerStatus[];
}

/**
 * Groups peers by user, users and devices in alphabetical order. A query keeps
 * the users whose name contains it with all their devices, and otherwise only
 * the devices whose name contains it; case is ignored.
 */
export function groupPeers(peers: readonly PeerStatus[], query = ""): PeerGroup[] {
  const needle = query.trim().toLocaleLowerCase();
  const has = (text: string) => text.toLocaleLowerCase().includes(needle);
  const byUser = new Map<string, PeerStatus[]>();
  for (const peer of peers) {
    byUser.set(peer.user, [...(byUser.get(peer.user) ?? []), peer]);
  }
  const groups: PeerGroup[] = [];
  for (const [user, members] of byUser) {
    const shown = has(user) ? members : members.filter((peer) => has(peer.device));
    if (shown.length > 0) {
      groups.push({ user, peers: shown.sort((a, b) => a.device.localeCompare(b.device)) });
    }
  }
  return groups.sort((a, b) => a.user.localeCompare(b.user));
}
