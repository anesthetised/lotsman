// The fake daemon's host: a made-up machine whose load follows slow waves of
// the clock, so history and live values agree at any moment and tests can
// assert on them. It has two cores, 1 GiB of memory, an uplink and conntrack.

import { create } from "@bufbuild/protobuf";
import { durationFromMs, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { type HostHistoryResponse, HostHistoryResponseSchema, HostSampleSchema, type HostSnapshot, HostSnapshotSchema } from "../gen/lotsman/v1/host_pb";
import { historyStep } from "./simulation";

const MINUTE = 60_000;
const MIB = 1024 * 1024;
const TOTAL_MEMORY = 1024 * MIB;
const SWAP_TOTAL = 512 * MIB;
const BOOT = Date.UTC(2026, 10, 1);

/** The load at time t (ms): a mean with two slow waves and a quick one. */
function load(t: number) {
  const wave = (period: number, phase = 0) => Math.sin((t / period) * 2 * Math.PI + phase);
  const cpu = Math.min(100, Math.max(1, 25 + 15 * wave(20 * MINUTE) + 8 * wave(3 * MINUTE, 1) + 3 * wave(17_000)));
  const memory = (380 + 60 * wave(90 * MINUTE) + 10 * wave(7 * MINUTE)) * MIB;
  const swap = Math.max(0, 20 + 15 * wave(3 * 60 * MINUTE, 2)) * MIB;
  const rx = Math.max(0, 2_500_000 + 1_800_000 * wave(11 * MINUTE) + 400_000 * wave(23_000)); // bytes per second
  const tx = rx * 0.18;
  const conntrack = Math.round(900 + 400 * wave(30 * MINUTE) + 60 * wave(9 * MINUTE));
  return { cpu, memory, swap, rx, tx, conntrack, load1: (cpu / 100) * 2 * 0.9, rss: (48 + 6 * wave(40 * MINUTE)) * MIB };
}

/** What the daemon would report at `now`, its counters counting from the made-up boot. */
export function hostSnapshot(now: number): HostSnapshot {
  const l = load(now);
  const up = now - BOOT;
  return create(HostSnapshotSchema, {
    time: timestampFromMs(now),
    kernel: "6.8.0-fake",
    version: "dev",
    uptime: durationFromMs(up),
    cpus: 2,
    cpuPercent: l.cpu,
    load1: l.load1,
    load5: l.load1 * 0.9,
    load15: l.load1 * 0.8,
    memory: { totalBytes: BigInt(TOTAL_MEMORY), availableBytes: BigInt(Math.round(TOTAL_MEMORY - l.memory)), swapTotalBytes: BigInt(SWAP_TOTAL), swapFreeBytes: BigInt(Math.round(SWAP_TOTAL - l.swap)) },
    uplink: "eth0",
    interfaces: [
      { name: "eth0", rxBytes: BigInt(Math.round((up / 1000) * 2.5e6)), txBytes: BigInt(Math.round((up / 1000) * 4.5e5)), rxRate: BigInt(Math.round(l.rx)), txRate: BigInt(Math.round(l.tx)), rxErrors: 0n, txErrors: 0n, rxDropped: 12n, txDropped: 0n },
      { name: "lm0", rxBytes: BigInt(Math.round((up / 1000) * 4.4e5)), txBytes: BigInt(Math.round((up / 1000) * 2.4e6)), rxRate: BigInt(Math.round(l.tx)), txRate: BigInt(Math.round(l.rx)), rxErrors: 0n, txErrors: 0n, rxDropped: 0n, txDropped: 0n },
    ],
    conntrack: { count: BigInt(l.conntrack), max: 65536n },
    disk: { totalBytes: BigInt(20_000 * MIB), freeBytes: BigInt(12_000 * MIB), databaseBytes: BigInt(14 * MIB) },
    process: { rssBytes: BigInt(Math.round(l.rss)), cpuPercent: l.cpu * 0.15, goroutines: 142, openFiles: 63 },
  });
}

/** The host's history in [from, to], the step planned as the daemon does. */
export function hostHistory(from: number, to: number, now: number, wanted = 0): HostHistoryResponse {
  const step = historyStep(from, to, now, wanted);
  const samples = [];
  for (let t = Math.ceil(from / step) * step; t <= to; t += step) {
    const l = load(t + Math.min(step, MINUTE) / 2);
    samples.push(
      create(HostSampleSchema, {
        time: timestampFromMs(t),
        cpuPercent: l.cpu,
        load1: l.load1,
        memoryUsedBytes: BigInt(Math.round(l.memory)),
        swapUsedBytes: BigInt(Math.round(l.swap)),
        conntrack: BigInt(l.conntrack),
        uplinkRxBytes: BigInt(Math.round((l.rx * step) / 1000)),
        uplinkTxBytes: BigInt(Math.round((l.tx * step) / 1000)),
        processRssBytes: BigInt(Math.round(l.rss)),
      }),
    );
  }
  return create(HostHistoryResponseSchema, { step: durationFromMs(step), samples });
}
