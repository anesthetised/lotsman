// Pure helpers of a device's diagnostics: which exit carried it when, from
// its log of exit changes, and what the history says at one moment.

import { durationMs, timestampMs } from "@bufbuild/protobuf/wkt";
import type { RouteChange, Sample } from "../../gen/lotsman/v1/history_pb";
import type { Incident } from "../../gen/lotsman/v1/incident_pb";

/** A stretch of time on one exit: "" is blocked, undefined is unknown (before the log begins). */
export interface ExitSegment {
  start: number; // unix seconds
  end: number;
  upstream: string | undefined;
}

const sec = (t: { seconds: bigint } | undefined) => (t ? timestampMs(t as Parameters<typeof timestampMs>[0]) / 1000 : 0);

/**
 * Cuts [from, to] into stretches by the changes, which are in time order and
 * may start with the latest change before `from`. Time before the first
 * change is unknown.
 */
export function exitSegments(changes: readonly RouteChange[], from: number, to: number): ExitSegment[] {
  const out: ExitSegment[] = [];
  let start = from;
  let current: string | undefined;
  for (const c of changes) {
    const t = sec(c.time);
    if (t <= from) {
      current = c.toUpstream;
      continue;
    }
    if (t >= to) break;
    if (t > start) out.push({ start, end: t, upstream: current });
    start = t;
    current = c.toUpstream;
  }
  out.push({ start, end: to, upstream: current });
  return out.filter((s) => s.end > s.start);
}

/** The exit at time t: "" blocked, undefined unknown or outside the segments. */
export function exitAt(segments: readonly ExitSegment[], t: number): string | undefined {
  return segments.find((s) => s.start <= t && t < s.end)?.upstream ?? segments.at(-1)?.upstream;
}

/** The exits the device used in the segments, in order of first use. */
export function exitsUsed(segments: readonly ExitSegment[]): string[] {
  return [...new Set(segments.map((s) => s.upstream).filter((u): u is string => !!u))];
}

/** The sample whose step holds t, by its start time and the step. */
export function sampleAt(samples: readonly Sample[], stepSeconds: number, t: number): Sample | undefined {
  return samples.find((s) => {
    const start = sec(s.time);
    return start <= t && t < start + stepSeconds;
  });
}

/**
 * For each history step (by the device's sample times), the latency in ms
 * of the exit that carried the device then, or null when it was blocked,
 * unknown or the exit was down the whole step.
 */
export function exitLatency(
  times: readonly number[],
  segments: readonly ExitSegment[],
  history: ReadonlyMap<string, readonly Sample[]>,
  stepSeconds: number,
): (number | null)[] {
  return times.map((t) => {
    const exit = exitAt(segments, t);
    if (!exit) return null;
    const s = sampleAt(history.get(exit) ?? [], stepSeconds, t);
    return s?.latency ? durationMs(s.latency) : null;
  });
}

/** Stretches in which the exit that carried the device was not fully up, with the share it was down. */
export function exitTrouble(
  segments: readonly ExitSegment[],
  history: ReadonlyMap<string, readonly Sample[]>,
  stepSeconds: number,
): { start: number; end: number; down: number }[] {
  const out: { start: number; end: number; down: number }[] = [];
  for (const seg of segments) {
    if (!seg.upstream) continue;
    for (const s of history.get(seg.upstream) ?? []) {
      const start = Math.max(sec(s.time), seg.start);
      const end = Math.min(sec(s.time) + stepSeconds, seg.end);
      if (end > start && s.upRatio < 1) out.push({ start, end, down: 1 - s.upRatio });
    }
  }
  return out;
}

/** Stretches the device was offline: its online share in a step below a half. Steps without a share are left out. */
export function offline(samples: readonly Sample[], stepSeconds: number): { start: number; end: number }[] {
  return samples
    .filter((s) => s.online !== undefined && s.online < 0.5)
    .map((s) => ({ start: sec(s.time), end: sec(s.time) + stepSeconds }));
}

/** Incidents of the given exits that overlap [from, to], open ones lasting until `now`. */
export function incidentsIn(incidents: readonly Incident[], exits: readonly string[], from: number, to: number, now: number): Incident[] {
  return incidents.filter((i) => {
    const start = sec(i.started);
    const end = i.ended ? sec(i.ended) : now;
    return exits.includes(i.upstream) && start < to && end > from;
  });
}

/** Whether an incident was open at t. */
export function openAt(i: Incident, t: number, now: number): boolean {
  return sec(i.started) <= t && t < (i.ended ? sec(i.ended) : now);
}

/** The latest change at or before t, if the log has one. */
export function lastChangeBefore(changes: readonly RouteChange[], t: number): RouteChange | undefined {
  return changes.filter((c) => sec(c.time) <= t).at(-1);
}

export { sec as seconds };
