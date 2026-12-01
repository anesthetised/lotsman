// Rate history of the gateway's devices, kept by the overview as live snapshots
// arrive, and the chart columns drawn from it. Pure, so the filtering is tested.

export interface Rate {
  down: number;
  up: number;
}

/** One status snapshot: the gateway's own total and each peer's rate by peer id. */
export interface RateSample {
  /** Unix seconds. */
  time: number;
  total: Rate;
  peers: ReadonlyMap<string, Rate>;
}

/** Appends a sample, keeping the last `max`. Returns a new array. */
export function appendSample(history: readonly RateSample[] | undefined, sample: RateSample, max: number): RateSample[] {
  return [...(history ?? []), sample].slice(-max);
}

/**
 * Columns of the total-rate chart: `[time, down, up]`. Without a filter it is
 * the gateway's own total, which counts bytes of removed peers too; with
 * `visible` set it is the sum over those peers.
 */
export function totalColumns(history: readonly RateSample[], visible?: ReadonlySet<string>): number[][] {
  const sum = (s: RateSample, direction: keyof Rate) => {
    if (!visible) return s.total[direction];
    let total = 0;
    for (const id of visible) total += s.peers.get(id)?.[direction] ?? 0;
    return total;
  };
  return [history.map((s) => s.time), history.map((s) => sum(s, "down")), history.map((s) => sum(s, "up"))];
}

/** Columns of the per-device chart: `[time, ...one column per id]`; null where a peer was not in the snapshot. */
export function deviceColumns(history: readonly RateSample[], ids: readonly string[], direction: keyof Rate): (number | null)[][] {
  return [history.map((s) => s.time), ...ids.map((id) => history.map((s) => s.peers.get(id)?.[direction] ?? null))];
}
