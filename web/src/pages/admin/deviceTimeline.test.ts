import { create } from "@bufbuild/protobuf";
import { durationFromMs, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, it } from "vitest";
import { RouteChangeReason, RouteChangeSchema, SampleSchema } from "../../gen/lotsman/v1/history_pb";
import { IncidentSchema } from "../../gen/lotsman/v1/incident_pb";
import { exitAt, exitLatency, exitSegments, exitsUsed, exitTrouble, incidentsIn, lastChangeBefore, offline, openAt } from "./deviceTimeline";

const change = (t: number, from: string, to: string) =>
  create(RouteChangeSchema, { time: timestampFromMs(t * 1000), fromUpstream: from, toUpstream: to, reason: RouteChangeReason.EXIT_DOWN });
const sample = (t: number, fields: object = {}) => create(SampleSchema, { time: timestampFromMs(t * 1000), upRatio: 1, ...fields });

describe("device timeline", () => {
  const changes = [change(50, "", "nl"), change(200, "nl", "de"), change(300, "de", ""), change(400, "", "nl")];

  it("cuts the window by the changes, starting from the change before it", () => {
    expect(exitSegments(changes, 100, 350)).toEqual([
      { start: 100, end: 200, upstream: "nl" },
      { start: 200, end: 300, upstream: "de" },
      { start: 300, end: 350, upstream: "" },
    ]);
  });

  it("leaves the time before the first change unknown", () => {
    expect(exitSegments([change(200, "", "nl")], 100, 300)).toEqual([
      { start: 100, end: 200, upstream: undefined },
      { start: 200, end: 300, upstream: "nl" },
    ]);
    expect(exitSegments([], 0, 10)).toEqual([{ start: 0, end: 10, upstream: undefined }]);
  });

  it("answers the exit at a moment and the exits used", () => {
    const segs = exitSegments(changes, 100, 500);
    expect([exitAt(segs, 150), exitAt(segs, 250), exitAt(segs, 320), exitAt(segs, 450)]).toEqual(["nl", "de", "", "nl"]);
    expect(exitsUsed(segs)).toEqual(["nl", "de"]);
    expect(lastChangeBefore(changes, 250)?.toUpstream).toBe("de");
    expect(lastChangeBefore(changes, 10)).toBeUndefined();
  });

  it("follows the latency and the trouble of whichever exit carried the device", () => {
    const segs = exitSegments(changes, 0, 360);
    const history = new Map([
      ["nl", [sample(120, { latency: durationFromMs(20) }), sample(180, { latency: durationFromMs(25), upRatio: 0.5 })]],
      ["de", [sample(240, { latency: durationFromMs(80) })]],
    ]);
    expect(exitLatency([120, 240, 300], segs, history, 60)).toEqual([20, 80, null]);
    expect(exitTrouble(segs, history, 60)).toEqual([{ start: 180, end: 200, down: 0.5 }]);
  });

  it("marks steps the device was mostly offline, and only where that is known", () => {
    expect(offline([sample(0, { online: 0.2 }), sample(60, { online: 1 }), sample(120)], 60)).toEqual([{ start: 0, end: 60 }]);
  });

  it("keeps the incidents of the device's exits that overlap the window", () => {
    const incident = (upstream: string, start: number, end?: number) =>
      create(IncidentSchema, { upstream, started: timestampFromMs(start * 1000), ended: end === undefined ? undefined : timestampFromMs(end * 1000) });
    const all = [incident("nl", 10, 20), incident("nl", 90, 150), incident("de", 100), incident("us", 100)];
    const kept = incidentsIn(all, ["nl", "de"], 100, 200, 500);
    expect(kept.map((i) => i.upstream)).toEqual(["nl", "de"]);
    expect(openAt(kept[1]!, 400, 500)).toBe(true);
    expect(openAt(kept[0]!, 160, 500)).toBe(false);
  });
});
