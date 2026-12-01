// The host the daemon runs on: its load now, its network interfaces and the
// daemon's own process, and charts of CPU, load, memory, the uplink and
// conntrack, live for the last 15 minutes or from the history.

import { durationFromMs, durationMs, timestampFromMs } from "@bufbuild/protobuf/wkt";
import type { JSX } from "@solidjs/web";
import { createMemo, createSignal, Errored, For, Loading, Show } from "solid-js";
import { admin } from "../../api/admin";
import { createLive, num } from "../../api/live";
import type { HostSnapshot } from "../../gen/lotsman/v1/host_pb";
import { useI18n } from "../../i18n";
import { useConsoleI18n } from "../../i18n/console";
import { ChoiceMenu } from "../../ui/ChoiceMenu";
import { LineChart } from "../../ui/LineChart";
import { LiveError } from "../LiveError";
import { historyRanges } from "./history";
import { appendPoint, columns, type HostPoint, pointOf, pointsOf } from "./hostSeries";

/** The live window keeps what the stream sent in the last 15 minutes. */
const LIVE_POINTS = 15 * 60;
const windows = ["live", ...historyRanges.map((r) => r.key)] as const;
type Window = (typeof windows)[number];

export default function Server() {
  const { t } = useI18n();
  return (
    <Errored fallback={(error, reset) => <LiveError error={error()} retry={reset} />}>
      <Loading fallback={<p class="text-muted">{t.common.connecting}</p>}>
        <LiveServer />
      </Loading>
    </Errored>
  );
}

function LiveServer() {
  const { t } = useConsoleI18n();
  const snapshot = createLive((signal) => admin.host.watch({}, { signal }));
  const live = createMemo<HostPoint[]>((prev) => appendPoint(prev, pointOf(snapshot()), LIVE_POINTS));
  return (
    <div class="space-y-4">
      <h1 class="text-lg font-semibold">{t.admin.server}</h1>
      <Tiles host={snapshot()} />
      <Charts live={live()} host={snapshot()} />
      <Interfaces host={snapshot()} />
      <Daemon host={snapshot()} />
    </div>
  );
}

function Tiles(props: { host: HostSnapshot }) {
  const { fmt, c } = useConsoleI18n();
  const h = () => props.host;
  const memTotal = () => num(h().memory?.totalBytes);
  const memUsed = () => Math.max(0, memTotal() - num(h().memory?.availableBytes));
  const swapTotal = () => num(h().memory?.swapTotalBytes);
  const swapUsed = () => Math.max(0, swapTotal() - num(h().memory?.swapFreeBytes));
  const ratio = (part: number, whole: number) => (whole > 0 ? fmt.percent(part / whole) : "—");
  const load = (n: number) => fmt.count(Math.round(n * 100) / 100);
  return (
    <section aria-labelledby="server-now">
      <h2 id="server-now" class="sr-only">
        {c.server.now}
      </h2>
      <dl class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4">
        <Tile label={c.server.cpu} value={fmt.percent(h().cpuPercent / 100)} detail={c.server.cores(h().cpus)} />
        <Tile label={c.server.load} value={load(h().load1)} detail={c.server.loadDetail(load(h().load5), load(h().load15))} />
        <Tile label={c.server.memory} value={fmt.bytes(memUsed())} detail={c.server.ofTotal(ratio(memUsed(), memTotal()), fmt.bytes(memTotal()))} />
        <Show when={swapTotal() > 0}>
          <Tile label={c.server.swap} value={fmt.bytes(swapUsed())} detail={c.server.ofTotal(ratio(swapUsed(), swapTotal()), fmt.bytes(swapTotal()))} />
        </Show>
        <Show when={h().conntrack}>
          {(ct) => (
            <Tile
              label={c.server.conntrack}
              value={fmt.count(num(ct().count))}
              detail={c.server.ofTotal(ratio(num(ct().count), num(ct().max)), fmt.count(num(ct().max)))}
            />
          )}
        </Show>
        <Show when={h().disk}>
          {(d) => (
            <Tile
              label={c.server.disk}
              value={c.server.free(fmt.bytes(num(d().freeBytes)))}
              detail={c.server.ofTotal(ratio(num(d().totalBytes) - num(d().freeBytes), num(d().totalBytes)), fmt.bytes(num(d().totalBytes)))}
            />
          )}
        </Show>
        <Tile label={c.server.uptime} value={h().uptime ? fmt.duration(durationMs(h().uptime!)) : "—"} detail={h().kernel || undefined} />
        <Tile label={c.server.version} value={h().version || "—"} />
      </dl>
    </section>
  );
}

function Tile(props: { label: string; value: string; detail?: string; small?: boolean }) {
  return (
    <div class="rounded-lg border border-line bg-surface px-3 py-2">
      <dt class="text-xs text-muted">{props.label}</dt>
      <dd class={["font-semibold tabular-nums", !props.small && "text-lg"]}>{props.value}</dd>
      <Show when={props.detail}>
        <dd class="text-xs text-muted">{props.detail}</dd>
      </Show>
    </div>
  );
}

function Legend(props: { color: string; text: string }) {
  return (
    <span class="tabular-nums">
      <span aria-hidden="true" class={["mr-1 inline-block size-2 rounded-full", props.color]} />
      {props.text}
    </span>
  );
}

function Charts(props: { live: HostPoint[]; host: HostSnapshot }) {
  const { t, c } = useConsoleI18n();
  const [window, setWindow] = createSignal<Window>("live");
  const label = (w: Window) => c.server.windows[w];
  return (
    <section aria-labelledby="server-charts" class="space-y-3 rounded-lg border border-line bg-surface p-3">
      <div class="flex items-center justify-between gap-4">
        <h2 id="server-charts" class="font-semibold">
          {c.server.charts}
        </h2>
        <ChoiceMenu
          label={
            <>
              {t.admin.window}: {label(window())}
            </>
          }
          value={window()}
          choices={windows.map((w) => ({ value: w, label: label(w) }))}
          onChange={setWindow}
        />
      </div>
      <Show
        when={window() === "live"}
        fallback={
          <Errored fallback={(error, reset) => <LiveError error={error()} retry={reset} />}>
            <Loading fallback={<p class="text-muted">{t.common.connecting}</p>}>
              <HistoryCharts range={window() as Exclude<Window, "live">} conntrack={props.host.conntrack !== undefined} />
            </Loading>
          </Errored>
        }
      >
        <ChartGrid points={props.live} axis="clock" conntrack={props.host.conntrack !== undefined} />
      </Show>
    </section>
  );
}

function HistoryCharts(props: { range: Exclude<Window, "live">; conntrack: boolean }) {
  const { t } = useConsoleI18n();
  const history = createMemo(() => {
    const r = historyRanges.find((x) => x.key === props.range)!;
    const to = Date.now();
    return admin.host.history({ from: timestampFromMs(to - r.span), to: timestampFromMs(to), step: durationFromMs(r.step) });
  });
  const points = createMemo(() => pointsOf(history().samples, history().step ? durationMs(history().step!) : 60_000));
  return (
    <Show when={points().length > 0} fallback={<p class="text-muted">{t.common.noData}</p>}>
      <ChartGrid points={points()} axis="date" conntrack={props.conntrack} />
    </Show>
  );
}

function ChartGrid(props: { points: HostPoint[]; axis: "clock" | "date"; conntrack: boolean }) {
  const { t, fmt, c } = useConsoleI18n();
  const last = createMemo(() => props.points.at(-1));
  const percent = (v: number) => fmt.percent(v / 100);
  const number = (v: number) => fmt.count(Math.round(v * 100) / 100);
  // Series labels follow the language, and a chart rebuilds only when they change.
  const cpuSeries = createMemo(() => [{ label: c.server.cpu, color: "--color-series-1" }]);
  const loadSeries = createMemo(() => [{ label: c.server.load, color: "--color-series-2" }]);
  const memorySeries = createMemo(() => [
    { label: c.server.memory, color: "--color-series-3" },
    { label: c.server.swap, color: "--color-series-4" },
  ]);
  const netSeries = createMemo(() => [
    { label: c.server.received, color: "--color-chart-down" },
    { label: c.server.sent, color: "--color-chart-up" },
  ]);
  const conntrackSeries = createMemo(() => [{ label: c.server.conntrack, color: "--color-series-5" }]);
  return (
    <Show when={props.points.length > 0} fallback={<p class="text-muted">{t.common.noData}</p>}>
      <div class="grid gap-4 lg:grid-cols-2">
        <LineChart
          data={columns(props.points, (p) => p.cpu)}
          axis={props.axis}
          series={cpuSeries()}
          format={percent}
          height={160}
          caption={<Caption title={c.server.cpuChart}><Legend color="bg-series-1" text={percent(last()?.cpu ?? 0)} /></Caption>}
        />
        <LineChart
          data={columns(props.points, (p) => p.load)}
          axis={props.axis}
          series={loadSeries()}
          format={number}
          height={160}
          caption={<Caption title={c.server.loadChart}><Legend color="bg-series-2" text={number(last()?.load ?? 0)} /></Caption>}
        />
        <LineChart
          data={columns(props.points, (p) => p.memoryUsed, (p) => p.swapUsed)}
          axis={props.axis}
          series={memorySeries()}
          format={fmt.bytes}
          height={160}
          caption={
            <Caption title={c.server.memoryChart}>
              <Legend color="bg-series-3" text={`${c.server.memory}: ${fmt.bytes(last()?.memoryUsed ?? 0)}`} />
              <Legend color="bg-series-4" text={`${c.server.swap}: ${fmt.bytes(last()?.swapUsed ?? 0)}`} />
            </Caption>
          }
        />
        <LineChart
          data={columns(props.points, (p) => p.rx, (p) => p.tx)}
          axis={props.axis}
          series={netSeries()}
          format={fmt.rate}
          height={160}
          caption={
            <Caption title={c.server.networkChart}>
              <Legend color="bg-chart-down" text={`${c.server.received}: ${fmt.rate(last()?.rx ?? 0)}`} />
              <Legend color="bg-chart-up" text={`${c.server.sent}: ${fmt.rate(last()?.tx ?? 0)}`} />
            </Caption>
          }
        />
        <Show when={props.conntrack}>
          <LineChart
            data={columns(props.points, (p) => p.conntrack)}
            axis={props.axis}
            series={conntrackSeries()}
            format={fmt.count}
            height={160}
            caption={<Caption title={c.server.conntrackChart}><Legend color="bg-series-5" text={fmt.count(last()?.conntrack ?? 0)} /></Caption>}
          />
        </Show>
      </div>
    </Show>
  );
}

function Caption(props: { title: string; children: JSX.Element }) {
  return (
    <span class="flex flex-wrap items-center gap-x-4 gap-y-1">
      <span class="font-medium">{props.title}</span>
      {props.children}
    </span>
  );
}

function Interfaces(props: { host: HostSnapshot }) {
  const { fmt, c } = useConsoleI18n();
  return (
    <Show when={props.host.interfaces.length > 0}>
      <section aria-labelledby="server-interfaces" class="space-y-2">
        <h2 id="server-interfaces" class="font-semibold">
          {c.server.interfaces}
        </h2>
        <div class="overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full text-left">
            <caption class="sr-only">{c.server.interfaces}</caption>
            <thead class="text-xs text-muted">
              <tr>
                <th scope="col" class="px-3 py-2 font-normal">{c.server.interface}</th>
                <th scope="col" class="px-3 py-2 text-right font-normal">{c.server.received}</th>
                <th scope="col" class="px-3 py-2 text-right font-normal">{c.server.sent}</th>
                <th scope="col" class="px-3 py-2 text-right font-normal">{c.server.errors}</th>
                <th scope="col" class="px-3 py-2 text-right font-normal">{c.server.dropped}</th>
              </tr>
            </thead>
            <tbody>
              <For each={props.host.interfaces} keyed={(i) => i.name}>
                {(i) => (
                  <tr class="border-t border-line">
                    <th scope="row" class="px-3 py-2 font-medium">
                      {i().name}
                      <Show when={i().name === props.host.uplink}>
                        {" "}
                        <span class="ml-1 text-xs font-normal text-muted">{c.server.uplink}</span>
                      </Show>
                    </th>
                    <td class="px-3 py-2 text-right tabular-nums">
                      {fmt.rate(num(i().rxRate))}
                      <span class="block text-xs text-muted">{fmt.bytes(num(i().rxBytes))}</span>
                    </td>
                    <td class="px-3 py-2 text-right tabular-nums">
                      {fmt.rate(num(i().txRate))}
                      <span class="block text-xs text-muted">{fmt.bytes(num(i().txBytes))}</span>
                    </td>
                    <td class="px-3 py-2 text-right tabular-nums">{fmt.count(num(i().rxErrors) + num(i().txErrors))}</td>
                    <td class="px-3 py-2 text-right tabular-nums">{fmt.count(num(i().rxDropped) + num(i().txDropped))}</td>
                  </tr>
                )}
              </For>
            </tbody>
          </table>
        </div>
      </section>
    </Show>
  );
}

function Daemon(props: { host: HostSnapshot }) {
  const { fmt, c } = useConsoleI18n();
  const p = () => props.host.process;
  return (
    <Show when={p()}>
      {(process) => (
        <section aria-labelledby="server-daemon" class="space-y-2">
          <h2 id="server-daemon" class="font-semibold">
            {c.server.daemon}
          </h2>
          <dl class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
            <Tile label={c.server.memory} value={fmt.bytes(num(process().rssBytes))} small />
            <Tile label={c.server.cpu} value={fmt.percent(process().cpuPercent / 100)} small />
            <Tile label={c.server.goroutines} value={fmt.count(process().goroutines)} small />
            <Tile label={c.server.openFiles} value={fmt.count(process().openFiles)} small />
            <Show when={props.host.disk}>{(d) => <Tile label={c.server.database} value={fmt.bytes(num(d().databaseBytes))} small />}</Show>
          </dl>
        </section>
      )}
    </Show>
  );
}
