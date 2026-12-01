// Turning the host's snapshots and history samples into chart columns.

import { timestampMs } from "@bufbuild/protobuf/wkt";
import { num } from "../../api/live";
import type { HostSample, HostSnapshot } from "../../gen/lotsman/v1/host_pb";

/** What the charts plot at one moment; rates are bytes per second on the uplink. */
export interface HostPoint {
  time: number; // unix seconds
  cpu: number; // 0..100
  load: number;
  memoryUsed: number;
  swapUsed: number;
  conntrack: number;
  rx: number;
  tx: number;
}


/** The point of a live snapshot; the rates are those of its uplink interface. */
export function pointOf(s: HostSnapshot): HostPoint {
  const uplink = s.interfaces.find((i) => i.name === s.uplink);
  return {
    time: s.time ? timestampMs(s.time) / 1000 : 0,
    cpu: s.cpuPercent,
    load: s.load1,
    memoryUsed: Math.max(0, num(s.memory?.totalBytes) - num(s.memory?.availableBytes)),
    swapUsed: Math.max(0, num(s.memory?.swapTotalBytes) - num(s.memory?.swapFreeBytes)),
    conntrack: num(s.conntrack?.count),
    rx: num(uplink?.rxRate),
    tx: num(uplink?.txRate),
  };
}

/** The points of history samples; the bytes of a step become the rate over it. */
export function pointsOf(samples: readonly HostSample[], stepMs: number): HostPoint[] {
  const secs = stepMs / 1000;
  return samples.map((s) => ({
    time: s.time ? timestampMs(s.time) / 1000 : 0,
    cpu: s.cpuPercent,
    load: s.load1,
    memoryUsed: num(s.memoryUsedBytes),
    swapUsed: num(s.swapUsedBytes),
    conntrack: num(s.conntrack),
    rx: num(s.uplinkRxBytes) / secs,
    tx: num(s.uplinkTxBytes) / secs,
  }));
}

/** Appends a point and keeps the last `max`. */
export function appendPoint(history: readonly HostPoint[] | undefined, point: HostPoint, max: number): HostPoint[] {
  return [...(history ?? []), point].slice(-max);
}

/** uPlot columns: the time and one column per selected value. */
export function columns(points: readonly HostPoint[], ...values: ((p: HostPoint) => number)[]): number[][] {
  return [points.map((p) => p.time), ...values.map((value) => points.map(value))];
}

