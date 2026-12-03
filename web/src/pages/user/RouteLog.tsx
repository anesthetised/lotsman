// A device's recent changes of exit on the user's own page: when the exit
// changed, to what, and why in plain words. Exits are named as everywhere
// on this page: the country, and the provider only when the user may see it.

import { timestampFromMs, timestampMs } from "@bufbuild/protobuf/wkt";
import { createMemo, For, Show } from "solid-js";
import { useI18n } from "../../i18n";
import { useUser } from "./context";

const WEEK = 7 * 24 * 3600 * 1000;
const seconds = (t: Parameters<typeof timestampMs>[0] | undefined) => (t ? timestampMs(t) / 1000 : 0);
/** The newest changes shown; the rest of the week is not needed to see what just happened. */
const SHOWN = 10;

export function RouteLog(props: { peerId: string; heading: string }) {
  const { t, fmt } = useI18n();
  const ctx = useUser();
  const log = createMemo(() => {
    const to = Date.now();
    return ctx.self.routeChanges({ peerId: props.peerId, from: timestampFromMs(to - WEEK), to: timestampFromMs(to) });
  });
  const changes = createMemo(() => {
    const since = (Date.now() - WEEK) / 1000;
    return log().changes.filter((c) => seconds(c.time) >= since).reverse().slice(0, SHOWN);
  });
  const name = (upstream: string) => {
    if (upstream === "") return t.routeLog.blocked;
    const u = ctx.upstream(upstream);
    if (!u) return t.routeLog.other;
    return [fmt.country(u.geo), ctx.rights().showProviders ? u.provider : ""].filter(Boolean).join(" · ");
  };
  return (
    <section aria-labelledby={props.heading} class="space-y-2 border-t border-line pt-3">
      <h4 id={props.heading} class="font-medium">
        {t.routeLog.title}
      </h4>
      <Show when={changes().length > 0} fallback={<p class="text-sm text-muted">{t.routeLog.none}</p>}>
        <ol class="space-y-1.5 text-sm">
          <For each={changes()} keyed={(c) => `${c.time?.seconds}:${c.toUpstream}`}>
            {(c) => (
              <li class="grid gap-x-3 sm:grid-cols-[11rem_1fr]">
                <time class="text-muted tabular-nums" datetime={new Date(seconds(c().time) * 1000).toISOString()}>
                  {fmt.dateTime(new Date(seconds(c().time) * 1000))}
                </time>
                <span>
                  → <span class="font-medium">{name(c().toUpstream)}</span>
                  <span class="block text-xs text-muted">{t.routeLog.reasons[c().reason] ?? ""}</span>
                </span>
              </li>
            )}
          </For>
        </ol>
      </Show>
    </section>
  );
}
