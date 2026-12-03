// One device over time, to answer "why was it slow at 14:05?": its rate,
// which exit carried it and whether it was online, how that exit was doing,
// the exits' incidents, and every change of exit with its cause. A click on
// any lane picks a moment, kept in the address, and sums it up below.

import { durationFromMs, durationMs, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { useParams, useSearchParams } from "@solidjs/router";
import type { JSX } from "@solidjs/web";
import { createMemo, Errored, For, Loading, Show } from "solid-js";
import { admin } from "../../api/admin";
import { api } from "../../api/client";
import { createLive, num } from "../../api/live";
import { IncidentKind } from "../../gen/lotsman/v1/incident_pb";
import { type RouteChange, RouteChangeReason, type Sample } from "../../gen/lotsman/v1/history_pb";
import type { StatusSnapshot } from "../../gen/lotsman/v1/status_pb";
import { useI18n } from "../../i18n";
import { useConsoleI18n } from "../../i18n/console";
import { ChoiceMenu } from "../../ui/ChoiceMenu";
import { type ChartBand, LineChart } from "../../ui/LineChart";
import { LiveError } from "../LiveError";
import { userPath } from "./devices";
import {
  exitAt,
  exitLatency,
  exitSegments,
  exitsUsed,
  exitTrouble,
  incidentsIn,
  lastChangeBefore,
  offline,
  openAt,
  sampleAt,
  seconds,
} from "./deviceTimeline";
import { historyRanges, rateSeries } from "./history";
import { incidentKind } from "./incidentLog";

const ranges = historyRanges.filter((r) => r.key !== "90d");
type RangeKey = (typeof ranges)[number]["key"];
// Literal class names, so Tailwind keeps them; the canvas takes the tokens.
const EXIT_COLORS = ["--color-series-1", "--color-series-2", "--color-series-3", "--color-series-4", "--color-series-5", "--color-series-6", "--color-series-7", "--color-series-8"];
const EXIT_DOTS = ["bg-series-1", "bg-series-2", "bg-series-3", "bg-series-4", "bg-series-5", "bg-series-6", "bg-series-7", "bg-series-8"];

export default function DeviceDiagnostics() {
  const { t } = useI18n();
  return (
    <Errored fallback={(error, reset) => <LiveError error={error()} retry={reset} />}>
      <Loading fallback={<p class="text-muted">{t.common.connecting}</p>}>
        <LiveDevice />
      </Loading>
    </Errored>
  );
}

function LiveDevice() {
  const { t, c } = useConsoleI18n();
  const params = useParams<{ peerId: string }>();
  const [search, setSearch] = useSearchParams<{ range?: string; at?: string }>();
  const status = createLive((signal) => api.status.watch({}, { signal }));
  const peer = createMemo(() => status().peers.find((p) => p.peerId === params.peerId));
  const range = (): RangeKey => (ranges.some((r) => r.key === search.range) ? (search.range as RangeKey) : "24h");
  const at = () => {
    const n = Number(search.at);
    return Number.isFinite(n) && n > 0 ? n : undefined;
  };
  return (
    <div class="space-y-4">
      <Show when={peer()} fallback={<p class="text-muted">{c.diagnostics.missing}</p>}>
        {(p) => (
          <>
            <a href={userPath(p().user)} class="text-muted hover:text-fg">
              ← {p().user}
            </a>
            <div class="flex flex-wrap items-center justify-between gap-4">
              <h1 class="text-lg font-semibold">{c.diagnostics.title(p().user, p().device)}</h1>
              <ChoiceMenu
                label={
                  <>
                    {t.admin.window}: {c.upstream.ranges[range()]}
                  </>
                }
                value={range()}
                choices={ranges.map((r) => ({ value: r.key, label: c.upstream.ranges[r.key] }))}
                onChange={(key) => setSearch({ range: key, at: undefined }, { replace: true })}
              />
            </div>
            <p class="max-w-3xl text-muted">{c.diagnostics.intro}</p>
            <Errored fallback={(error, reset) => <LiveError error={error()} retry={reset} />}>
              <Loading fallback={<p class="text-muted">{t.common.connecting}</p>}>
                <Timeline
                  peerId={params.peerId}
                  range={range()}
                  at={at()}
                  status={status()}
                  onPick={(time) => setSearch({ at: String(Math.round(time)) }, { replace: true })}
                />
              </Loading>
            </Errored>
          </>
        )}
      </Show>
    </div>
  );
}

function Timeline(props: { peerId: string; range: RangeKey; at: number | undefined; status: StatusSnapshot; onPick: (time: number) => void }) {
  const { t, fmt, c } = useConsoleI18n();
  const bounds = createMemo(() => {
    const r = ranges.find((x) => x.key === props.range)!;
    const to = Date.now();
    return { from: to - r.span, to, step: r.step };
  });
  const window = createMemo(() => [bounds().from / 1000, bounds().to / 1000] as const);
  // A moment from the address outside the window, as after the window shrank, is not picked.
  const at = () => (props.at !== undefined && props.at >= window()[0] && props.at <= window()[1] ? props.at : undefined);
  const request = () => ({ from: timestampFromMs(bounds().from), to: timestampFromMs(bounds().to), step: durationFromMs(bounds().step) });
  const peerHistory = createMemo(() => api.history.peer({ name: props.peerId, ...request() }));
  const changes = createMemo(() => api.history.routeChanges({ peerId: props.peerId, from: request().from, to: request().to }));
  const step = () => (peerHistory().step ? durationMs(peerHistory().step!) / 1000 : 60);
  const segments = createMemo(() => exitSegments(changes().changes, window()[0], window()[1]));
  const exits = createMemo(() => exitsUsed(segments()), { equals: (a, b) => a.length === b.length && a.every((x, i) => x === b[i]) });
  // An exit that has left the configuration has no history to show; it is not an error here.
  const exitHistory = createMemo(async () => {
    const [req, names] = [request(), exits()];
    const entries = await Promise.all(
      names.map(async (name) => [name, await api.history.upstream({ name, ...req }).then((r) => r.samples, () => [] as Sample[])] as const),
    );
    return new Map<string, readonly Sample[]>(entries);
  });
  const incidents = createMemo(async () => {
    const [names, [from, to]] = [exits(), window()];
    const lists = await Promise.all(names.map((upstream) => admin.incidents.list({ upstream, limit: 200 }).then((r) => r.incidents, () => [])));
    return incidentsIn(lists.flat(), names, from, to, Date.now() / 1000);
  });

  const colorOf = (exit: string) => EXIT_COLORS[exits().indexOf(exit) % EXIT_COLORS.length]!;
  const dotOf = (exit: string) => EXIT_DOTS[exits().indexOf(exit) % EXIT_DOTS.length]!;
  const exitName = (exit: string | undefined) => {
    if (exit === undefined) return c.diagnostics.unknown;
    if (exit === "") return c.diagnostics.blocked;
    const geo = props.status.upstreams.find((u) => u.name === exit)?.geo;
    return geo ? `${exit} (${fmt.country(geo)})` : exit;
  };

  const rate = createMemo(() => rateSeries(peerHistory().samples, step() * 1000));
  const times = () => rate()[0] ?? [];
  const latency = createMemo(() => [times(), exitLatency(times(), segments(), exitHistory(), step())]);
  const exitBands = createMemo<ChartBand[]>(() => [
    ...segments()
      .filter((s) => s.upstream !== undefined)
      .map((s) => ({ start: s.start, end: s.end, color: s.upstream ? colorOf(s.upstream) : "--color-bad", row: 0, rows: 2 })),
    ...offline(peerHistory().samples, step()).map((s) => ({ ...s, color: "--color-muted", alpha: 0.7, row: 1, rows: 2 })),
  ]);
  const troubleBands = createMemo<ChartBand[]>(() =>
    exitTrouble(segments(), exitHistory(), step()).map((s) => ({ start: s.start, end: s.end, color: "--color-bad", alpha: 0.15 + 0.45 * s.down })),
  );
  const incidentBands = createMemo<ChartBand[]>(() => {
    const now = Date.now() / 1000;
    return incidents().map((i, row) => ({
      start: seconds(i.started),
      end: i.ended ? seconds(i.ended) : now,
      color: i.kind === IncidentKind.DOWN ? "--color-bad" : "--color-warn",
      row,
      rows: incidents().length,
    }));
  });
  // A band lane plots nothing: one empty series gives it a y scale, so the plot area fills the lane.
  const empty = createMemo(() => [[window()[0], window()[1]], [null, null]]);
  const noSeries = createMemo(() => [{ label: "", color: "--color-line" }]);
  const rateSeriesList = createMemo(() => [
    { label: t.traffic.down, color: "--color-chart-down" },
    { label: t.traffic.up, color: "--color-chart-up" },
  ]);
  const latencySeries = createMemo(() => [{ label: c.diagnostics.latency, color: "--color-fg", sparse: true }]);
  const lane = (extra: object) => ({ axis: "date" as const, range: window(), marker: at(), onPick: props.onPick, ...extra });

  return (
    <div class="space-y-4">
      <section aria-labelledby="diag-lanes" class="space-y-4 rounded-lg border border-line bg-surface p-3">
        <h2 id="diag-lanes" class="sr-only">
          {c.diagnostics.lanes}
        </h2>
        <LineChart
          {...lane({})}
          data={rate()}
          series={rateSeriesList()}
          format={fmt.rate}
          height={140}
          caption={<span class="font-medium">{c.diagnostics.rate}</span>}
        />
        <LineChart
          {...lane({ bands: exitBands(), hideTime: true })}
          data={empty()}
          series={noSeries()}
          format={() => ""}
          height={36}
          caption={
            <span class="flex flex-wrap items-center gap-x-4 gap-y-1">
              <span class="font-medium">{c.diagnostics.exit}</span>
              <For each={exits()} keyed={(exit) => exit}>{(exit) => <Legend dot={dotOf(exit())} text={exitName(exit())} />}</For>
              <Legend dot="bg-bad" text={c.diagnostics.blocked} />
              <Legend dot="bg-muted" text={c.diagnostics.offlineLegend} />
            </span>
          }
        />
        <LineChart
          {...lane({ bands: troubleBands() })}
          data={latency()}
          series={latencySeries()}
          format={fmt.milliseconds}
          height={120}
          caption={
            <span class="flex flex-wrap items-center gap-x-4 gap-y-1">
              <span class="font-medium">{c.diagnostics.exitHealth}</span>
              <Legend dot="bg-fg" text={c.diagnostics.latency} />
              <Legend dot="bg-bad" text={c.diagnostics.unavailable} />
            </span>
          }
        />
        <Show when={incidents().length > 0}>
          <LineChart
            {...lane({ bands: incidentBands(), hideTime: true })}
            data={empty()}
            series={noSeries()}
            format={() => ""}
            height={Math.min(8 + 16 * incidents().length, 120)}
            caption={
              <span class="flex flex-wrap items-center gap-x-4 gap-y-1">
                <span class="font-medium">{c.diagnostics.incidents}</span>
                <For each={incidents()} keyed={(i) => i.id}>
                  {(i) => (
                    <Legend
                      dot={i().kind === IncidentKind.DOWN ? "bg-bad" : "bg-warn"}
                      text={`${i().upstream}: ${incidentKind(c, i().kind).label}`}
                    />
                  )}
                </For>
              </span>
            }
          />
        </Show>
      </section>

      <Moment
        at={at()}
        exit={at() === undefined ? undefined : exitAt(segments(), at()!)}
        exitName={exitName}
        peer={at() === undefined ? undefined : sampleAt(peerHistory().samples, step(), at()!)}
        exitSample={(() => {
          const t = at();
          const exit = t === undefined ? undefined : exitAt(segments(), t);
          return t !== undefined && exit ? sampleAt(exitHistory().get(exit) ?? [], step(), t) : undefined;
        })()}
        incidents={at() === undefined ? [] : incidents().filter((i) => openAt(i, at()!, Date.now() / 1000))}
        change={at() === undefined ? undefined : lastChangeBefore(changes().changes, at()!)}
        step={step()}
      />

      <Changes changes={changes().changes.filter((ch) => seconds(ch.time) >= window()[0])} exitName={exitName} onPick={props.onPick} />
    </div>
  );
}

function Legend(props: { dot: string; text: string }) {
  return (
    <span class="text-xs text-muted">
      <span aria-hidden="true" class={["mr-1 inline-block size-2 rounded-full", props.dot]} />
      {props.text}
    </span>
  );
}

function Moment(props: {
  at: number | undefined;
  exit: string | undefined;
  exitName: (exit: string | undefined) => string;
  peer: Sample | undefined;
  exitSample: Sample | undefined;
  incidents: readonly { upstream: string; kind: IncidentKind; detail: string }[];
  change: RouteChange | undefined;
  step: number;
}) {
  const { t, fmt, c } = useConsoleI18n();
  const row = (label: string, value: JSX.Element) => (
    <div class="grid gap-1 sm:grid-cols-[12rem_1fr]">
      <dt class="text-muted">{label}</dt>
      <dd>{value}</dd>
    </div>
  );
  return (
    <section aria-labelledby="diag-moment" class="space-y-3 rounded-lg border border-line bg-surface p-3">
      <h2 id="diag-moment" class="font-semibold">
        <Show when={props.at} fallback={c.diagnostics.moment}>
          {(at) => <>{c.diagnostics.momentAt(fmt.dateTime(new Date(at() * 1000)))}</>}
        </Show>
      </h2>
      <Show when={props.at !== undefined} fallback={<p class="text-muted">{c.diagnostics.pick}</p>}>
        <dl class="space-y-2">
          {row(c.diagnostics.exit, props.exitName(props.exit))}
          {row(
            c.diagnostics.device,
            <Show when={props.peer} fallback={t.common.noData}>
              {(p) => (
                <>
                  {p().online === undefined ? "" : p().online! >= 0.5 ? c.diagnostics.online : c.diagnostics.offline}
                  {p().online === undefined ? "" : " · "}
                  {t.traffic.down} {fmt.rate(num(p().downBytes) / props.step)} · {t.traffic.up} {fmt.rate(num(p().upBytes) / props.step)}
                </>
              )}
            </Show>,
          )}
          <Show when={props.exit}>
            {row(
              c.diagnostics.exitHealth,
              <Show when={props.exitSample} fallback={t.common.noData}>
                {(s) => (
                  <>
                    {c.diagnostics.availability(fmt.percent(s().upRatio))}
                    <Show when={s().latency}>{(l) => <> · {c.diagnostics.latency} {fmt.milliseconds(durationMs(l()))}</>}</Show>
                  </>
                )}
              </Show>,
            )}
          </Show>
          {row(
            c.diagnostics.incidents,
            <Show when={props.incidents.length > 0} fallback={c.diagnostics.none}>
              <ul>
                <For each={props.incidents} keyed={(i) => `${i.upstream}:${i.kind}`}>
                  {(i) => (
                    <li>
                      {i().upstream}: {incidentKind(c, i().kind).label}
                      <Show when={i().detail}>
                        <span class="block text-xs wrap-anywhere text-muted">{i().detail}</span>
                      </Show>
                    </li>
                  )}
                </For>
              </ul>
            </Show>,
          )}
          {row(
            c.diagnostics.lastChange,
            <Show when={props.change} fallback={c.diagnostics.none}>
              {(ch) => (
                <>
                  {fmt.dateTime(new Date(seconds(ch().time) * 1000))}:{" "}
                  {ch().reason === RouteChangeReason.INITIAL ? "" : `${props.exitName(ch().fromUpstream)} → `}
                  {props.exitName(ch().toUpstream)}
                  <span class="block text-xs text-muted">{c.diagnostics.reasons[ch().reason] ?? c.diagnostics.reasons[0]}</span>
                </>
              )}
            </Show>,
          )}
        </dl>
      </Show>
    </section>
  );
}

function Changes(props: { changes: readonly RouteChange[]; exitName: (exit: string | undefined) => string; onPick: (time: number) => void }) {
  const { fmt, c } = useConsoleI18n();
  const newestFirst = createMemo(() => [...props.changes].reverse());
  return (
    <section aria-labelledby="diag-changes" class="space-y-2">
      <h2 id="diag-changes" class="font-semibold">
        {c.diagnostics.changes}
      </h2>
      <Show when={newestFirst().length > 0} fallback={<p class="text-muted">{c.diagnostics.noChanges}</p>}>
        <div class="overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full text-left">
            <caption class="sr-only">{c.diagnostics.changes}</caption>
            <thead class="text-xs text-muted">
              <tr>
                <th scope="col" class="px-3 py-2 font-normal">{c.diagnostics.time}</th>
                <th scope="col" class="px-3 py-2 font-normal">{c.diagnostics.change}</th>
                <th scope="col" class="px-3 py-2 font-normal">{c.diagnostics.reason}</th>
              </tr>
            </thead>
            <tbody>
              <For each={newestFirst()} keyed={(ch) => `${ch.time?.seconds}:${ch.toUpstream}`}>
                {(ch) => (
                  <tr class="border-t border-line">
                    <td class="px-3 py-2 whitespace-nowrap">
                      <button type="button" class="underline decoration-line underline-offset-4 hover:decoration-current"
                        onClick={() => props.onPick(Math.ceil(seconds(ch().time)))}>
                        {fmt.dateTime(new Date(seconds(ch().time) * 1000))}
                      </button>
                    </td>
                    <td class="px-3 py-2">
                      {ch().reason === RouteChangeReason.INITIAL ? "" : `${props.exitName(ch().fromUpstream)} → `}
                      {props.exitName(ch().toUpstream)}
                    </td>
                    <td class="px-3 py-2 text-muted">{c.diagnostics.reasons[ch().reason] ?? c.diagnostics.reasons[0]}</td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
      </Show>
    </section>
  );
}
