import { describe, expect, test } from "vitest";
import { appendSample, deviceColumns, totalColumns, type RateSample } from "./deviceRates";

const sample = (time: number, total: [number, number], peers: Record<string, [number, number]>): RateSample => ({
  time,
  total: { down: total[0], up: total[1] },
  peers: new Map(Object.entries(peers).map(([id, [down, up]]) => [id, { down, up }])),
});

const history = [
  sample(1, [100, 10], { a: [60, 6], b: [30, 3] }),
  sample(2, [200, 20], { a: [120, 12], b: [60, 6], c: [10, 1] }),
];

describe("appendSample", () => {
  test("keeps the last max samples and leaves the input alone", () => {
    const next = appendSample(history, sample(3, [0, 0], {}), 2);
    expect(next.map((s) => s.time)).toEqual([2, 3]);
    expect(history).toHaveLength(2);
    expect(appendSample(undefined, history[0]!, 5)).toHaveLength(1);
  });
});

describe("totalColumns", () => {
  test("uses the gateway's total without a filter", () => {
    expect(totalColumns(history)).toEqual([[1, 2], [100, 200], [10, 20]]);
  });

  test("sums the visible peers, counting an absent one as zero", () => {
    expect(totalColumns(history, new Set(["a", "c"]))).toEqual([[1, 2], [60, 130], [6, 13]]);
    expect(totalColumns(history, new Set())).toEqual([[1, 2], [0, 0], [0, 0]]);
  });
});

describe("deviceColumns", () => {
  test("gives one column per id, null where the peer was missing", () => {
    expect(deviceColumns(history, ["c", "a"], "down")).toEqual([[1, 2], [null, 10], [60, 120]]);
    expect(deviceColumns(history, ["b"], "up")).toEqual([[1, 2], [3, 6]]);
  });
});
