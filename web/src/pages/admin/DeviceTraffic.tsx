// The gateway's devices: a rate chart with one line per device, and a list to
// pick which devices the charts show. The picks also filter the overview's
// total-rate chart, so "how much does this device use" is one click away.

import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js";
import { num } from "../../api/live";
import type { PeerStatus } from "../../gen/lotsman/v1/status_pb";
import { useConsoleI18n } from "../../i18n/console";
import { devicePath } from "./devices";
import { ChoiceMenu } from "../../ui/ChoiceMenu";
import { LineChart } from "../../ui/LineChart";
import { deviceColumns, type RateSample } from "./deviceRates";

/** One class per series colour, spelled out so Tailwind sees them. */
const swatches = ["bg-series-1", "bg-series-2", "bg-series-3", "bg-series-4", "bg-series-5", "bg-series-6", "bg-series-7", "bg-series-8"];
const colors = swatches.map((_, i) => `--color-series-${i + 1}`);

/** The devices in a stable order, each with its colour; the chart and the list agree on it. */
export function orderDevices(peers: readonly PeerStatus[]) {
  return [...peers]
    .sort((a, b) => a.user.localeCompare(b.user) || a.device.localeCompare(b.device) || a.peerId.localeCompare(b.peerId))
    .map((peer, i) => ({ peer, swatch: swatches[i % swatches.length]!, color: colors[i % colors.length]! }));
}

export function DeviceTraffic(props: {
  peers: readonly PeerStatus[];
  /** Rate history, already cut to the chart's window. */
  history: readonly RateSample[];
  /** Peers the operator switched off. */
  hidden: ReadonlySet<string>;
  onHiddenChange: (hidden: ReadonlySet<string>) => void;
}) {
  const { t, fmt, c } = useConsoleI18n();
  const [direction, setDirection] = createSignal<"down" | "up">("down");
  const tableId = createUniqueId();
  const devices = createMemo(() => orderDevices(props.peers));
  const shown = createMemo(() => devices().filter((d) => !props.hidden.has(d.peer.peerId)));
  // A stable array while the shown devices stay the same: a new one rebuilds the plot.
  const series = createMemo(
    () => shown().map((d) => ({ label: `${d.peer.user}/${d.peer.device}`, color: d.color })),
    { equals: (a, b) => a.length === b.length && a.every((s, i) => s.label === b[i]!.label && s.color === b[i]!.color) },
  );
  const columns = createMemo(() => deviceColumns(props.history, shown().map((d) => d.peer.peerId), direction()));

  const setVisible = (id: string, visible: boolean) => {
    const hidden = new Set(props.hidden);
    if (visible) hidden.delete(id);
    else hidden.add(id);
    props.onHiddenChange(hidden);
  };
  const allShown = () => props.hidden.size === 0 || devices().every((d) => !props.hidden.has(d.peer.peerId));
  const noneShown = () => shown().length === 0;
  const toggleAll = () => props.onHiddenChange(allShown() ? new Set(devices().map((d) => d.peer.peerId)) : new Set());

  return (
    <section aria-labelledby={`${tableId}-title`} class="space-y-3">
      <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <h2 id={`${tableId}-title`} class="text-base font-semibold">
          {c.devices.title}
        </h2>
        <div class="flex flex-wrap items-center gap-3">
          <span class="text-muted tabular-nums">{c.devices.showing(shown().length, devices().length)}</span>
          <ChoiceMenu
            label={
              <>
                {c.devices.direction}: {direction() === "down" ? t.traffic.down : t.traffic.up}
              </>
            }
            value={direction()}
            choices={[
              { value: "down", label: t.traffic.down },
              { value: "up", label: t.traffic.up },
            ]}
            onChange={setDirection}
          />
        </div>
      </div>

      <Show when={devices().length > 0} fallback={<p class="rounded-lg border border-line bg-surface p-4 text-muted">{c.devices.none}</p>}>
        <div class="rounded-lg border border-line bg-surface p-3">
          <Show
            when={!noneShown()}
            fallback={
              <p class="flex h-[180px] items-center justify-center text-muted">{c.devices.noneShown}</p>
            }
          >
            <LineChart
              data={columns()}
              series={series()}
              format={fmt.rate}
              height={180}
              caption={<span class="font-medium">{c.devices.chart}</span>}
            />
          </Show>
        </div>

        <div class="overflow-x-auto rounded-lg border border-line bg-surface">
          <table class="w-full min-w-[36rem]">
            <caption class="sr-only">{c.devices.caption}</caption>
            <thead class="text-left text-xs text-muted">
              <tr>
                <th scope="col" class="px-3 py-2 font-medium">
                  <label class="flex min-h-8 cursor-pointer items-center gap-3">
                    <input
                      type="checkbox"
                      class="size-4 accent-accent"
                      aria-label={c.devices.selectAll}
                      checked={allShown()}
                      prop:indeterminate={!allShown() && !noneShown()}
                      onChange={toggleAll}
                    />
                    {c.devices.device}
                  </label>
                </th>
                <th scope="col" class="px-3 py-2 font-medium">{c.devices.exit}</th>
                <th scope="col" class="px-3 py-2 text-right font-medium">{t.traffic.down}</th>
                <th scope="col" class="px-3 py-2 text-right font-medium">{t.traffic.up}</th>
              </tr>
            </thead>
            <tbody>
              <For each={devices()} keyed={(d) => d.peer.peerId}>
                {(d) => {
                  const visible = () => !props.hidden.has(d().peer.peerId);
                  return (
                    <tr class="border-t border-line">
                      <th scope="row" class="px-3 py-0 text-left font-normal">
                        <label class="flex min-h-10 cursor-pointer items-center gap-3">
                          <input
                            type="checkbox"
                            class="size-4 accent-accent"
                            checked={visible()}
                            onChange={(event) => setVisible(d().peer.peerId, event.currentTarget.checked)}
                          />
                          <span aria-hidden="true" class={["size-2.5 shrink-0 rounded-full", d().swatch, !visible() && "opacity-30"]} />
                          <span class={["min-w-0 wrap-anywhere", !visible() && "text-muted"]}>
                            {d().peer.user}/{d().peer.device}
                          </span>
                        </label>
                        <a href={devicePath(d().peer.peerId)} class="mb-1.5 ml-7 inline-block text-xs font-normal text-muted underline decoration-line underline-offset-4 hover:text-fg">
                          {c.diagnostics.open}
                          <span class="sr-only"> {d().peer.user}/{d().peer.device}</span>
                        </a>
                      </th>
                      <td class="px-3 py-1.5">
                        <Show when={d().peer.upstream} fallback={<span class="text-muted">{c.devices.blocked}</span>}>
                          {(name) => (
                            <a href={`/admin/upstreams/${encodeURIComponent(name())}`} class="text-accent underline-offset-2 hover:underline">
                              {name()}
                            </a>
                          )}
                        </Show>
                      </td>
                      <td class="px-3 py-1.5 text-right tabular-nums">{fmt.rate(num(d().peer.traffic?.downRate))}</td>
                      <td class="px-3 py-1.5 text-right tabular-nums">{fmt.rate(num(d().peer.traffic?.upRate))}</td>
                    </tr>
                  );
                }}
              </For>
            </tbody>
          </table>
        </div>
      </Show>
    </section>
  );
}
