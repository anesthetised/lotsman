import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { PeerStatusSchema } from "../../gen/lotsman/v1/status_pb";
import { groupPeers } from "./peerGroups";

const peers = [
  create(PeerStatusSchema, { peerId: "p1", user: "bob", device: "phone" }),
  create(PeerStatusSchema, { peerId: "p2", user: "alice", device: "Mac" }),
  create(PeerStatusSchema, { peerId: "p3", user: "bob", device: "laptop" }),
];

const shape = (query?: string) => groupPeers(peers, query).map((g) => [g.user, g.peers.map((p) => p.device)]);

describe("groupPeers", () => {
  it("orders users and their devices", () => {
    expect(shape()).toEqual([["alice", ["Mac"]], ["bob", ["laptop", "phone"]]]);
  });

  it("keeps all devices of a user whose name matches", () => {
    expect(shape("BO")).toEqual([["bob", ["laptop", "phone"]]]);
  });

  it("keeps only the matching devices otherwise, ignoring case", () => {
    expect(shape("mac")).toEqual([["alice", ["Mac"]]]);
    expect(shape("  phone ")).toEqual([["bob", ["phone"]]]);
  });

  it("is empty when nothing matches", () => {
    expect(shape("zzz")).toEqual([]);
  });
});
