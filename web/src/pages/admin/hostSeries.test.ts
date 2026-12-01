import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, it } from "vitest";
import { HostSampleSchema, HostSnapshotSchema } from "../../gen/lotsman/v1/host_pb";
import { appendPoint, columns, pointOf, pointsOf } from "./hostSeries";

describe("host series", () => {
  it("takes the uplink's rates and the used memory from a snapshot", () => {
    const point = pointOf(
      create(HostSnapshotSchema, {
        time: timestampFromMs(5000),
        cpuPercent: 12,
        load1: 0.5,
        uplink: "eth0",
        memory: { totalBytes: 1000n, availableBytes: 400n, swapTotalBytes: 100n, swapFreeBytes: 60n },
        conntrack: { count: 7n, max: 100n },
        interfaces: [
          { name: "lm0", rxRate: 1n, txRate: 2n },
          { name: "eth0", rxRate: 300n, txRate: 40n },
        ],
      }),
    );
    expect(point).toEqual({ time: 5, cpu: 12, load: 0.5, memoryUsed: 600, swapUsed: 40, conntrack: 7, rx: 300, tx: 40 });
  });

  it("is zero where the host has no uplink, conntrack or memory", () => {
    const point = pointOf(create(HostSnapshotSchema, { time: timestampFromMs(1000) }));
    expect(point).toMatchObject({ memoryUsed: 0, swapUsed: 0, conntrack: 0, rx: 0, tx: 0 });
  });

  it("turns the bytes of a step into a rate", () => {
    const [p] = pointsOf([create(HostSampleSchema, { time: timestampFromMs(60_000), uplinkRxBytes: 6000n, uplinkTxBytes: 600n, memoryUsedBytes: 9n })], 60_000);
    expect(p).toMatchObject({ time: 60, rx: 100, tx: 10, memoryUsed: 9 });
  });

  it("keeps the last points and lays them out in columns", () => {
    const points = [1, 2, 3].reduce<ReturnType<typeof appendPoint>>(
      (h, t) => appendPoint(h, { time: t, cpu: t * 10, load: 0, memoryUsed: 0, swapUsed: 0, conntrack: 0, rx: 0, tx: 0 }, 2),
      [],
    );
    expect(columns(points, (p) => p.cpu)).toEqual([[2, 3], [20, 30]]);
  });
});
