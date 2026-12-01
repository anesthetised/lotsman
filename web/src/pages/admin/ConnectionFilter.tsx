import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js";
import type { PeerStatus } from "../../gen/lotsman/v1/status_pb";
import { useConsoleI18n } from "../../i18n/console";
import { buttonClass } from "../../ui/button";
import { CloseIcon } from "../../ui/icons";
import { groupPeers } from "./peerGroups";

export interface Filter {
  users: readonly string[];
  peers: readonly string[];
}

/** The filter's choice as chips: a whole user, or a single device of a user not chosen as a whole. */
function chips(peers: readonly PeerStatus[], filter: Filter) {
  const users = filter.users.map((user) => ({ key: `u:${user}`, label: user, user, peerId: "" }));
  const devices = peers
    .filter((peer) => filter.peers.includes(peer.peerId) && !filter.users.includes(peer.user))
    .map((peer) => ({ key: `p:${peer.peerId}`, label: `${peer.user}/${peer.device}`, user: "", peerId: peer.peerId }));
  return [...users, ...devices].sort((a, b) => a.label.localeCompare(b.label));
}

export function ConnectionFilter(props: {
  peers: readonly PeerStatus[];
  filter: Filter;
  count: number;
  onChange: (filter: Filter) => void;
}) {
  const { c } = useConsoleI18n();
  const [query, setQuery] = createSignal("");
  const groups = createMemo(() => groupPeers(props.peers, query()));
  const active = () => props.filter.users.length > 0 || props.filter.peers.length > 0;
  const listId = createUniqueId();
  let search: HTMLInputElement | undefined;
  const chooseUser = (user: string, peers: readonly PeerStatus[], checked: boolean) => {
    const users = props.filter.users.filter((name) => name !== user);
    if (checked) users.push(user);
    props.onChange({ users, peers: props.filter.peers.filter((id) => !peers.some((peer) => peer.peerId === id)) });
  };
  const choosePeer = (user: string, id: string, checked: boolean) => {
    const selected = new Set(props.filter.peers);
    // Unchecking one device of a whole user turns the user into the rest of their devices.
    if (props.filter.users.includes(user)) {
      for (const peer of props.peers) if (peer.user === user) selected.add(peer.peerId);
    }
    if (checked) selected.add(id);
    else selected.delete(id);
    props.onChange({ users: props.filter.users.filter((name) => name !== user), peers: [...selected] });
  };
  return (
    <details class="group/filter relative w-full sm:w-auto"
      onToggle={(event) => {
        if (event.currentTarget.open) search?.focus();
        else setQuery("");
      }}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || !event.currentTarget.open) return;
        event.currentTarget.open = false;
        event.currentTarget.querySelector("summary")?.focus();
      }}>
      <summary class="flex min-h-11 cursor-pointer items-center justify-between gap-3 rounded-md border border-line bg-surface px-3 py-2 [&::-webkit-details-marker]:hidden">
        <span>{active() ? c.connections.selectedDevices(props.count) : c.connections.allPeers}</span>
        <span aria-hidden="true" class="mb-1 size-2 shrink-0 rotate-45 border-r border-b border-muted group-open/filter:mb-0 group-open/filter:-rotate-135" />
      </summary>
      <div class="right-0 z-10 mt-2 flex max-h-[min(70dvh,30rem)] w-full flex-col overflow-hidden rounded-lg border border-line bg-surface text-sm shadow-lg sm:absolute sm:top-full sm:w-96">
        <div class="shrink-0 border-b border-line p-2">
          <input type="search" class="min-h-10 w-full rounded-md border border-line bg-bg px-3" placeholder={c.connections.search}
            aria-label={c.connections.search} aria-controls={listId} value={query()}
            ref={(el) => (search = el)}
            onInput={(event) => setQuery(event.currentTarget.value)} />
        </div>
        <div id={listId} class="min-h-0 divide-y divide-line overflow-y-auto overscroll-contain">
          <For each={groups()} keyed={(group) => group.user} fallback={<p class="px-4 py-4 text-muted">{c.connections.noMatches}</p>}>
            {(group) => {
              const whole = () => props.filter.users.includes(group().user);
              const checked = (id: string) => whole() || props.filter.peers.includes(id);
              // The user's own checkbox speaks for all their devices, not only for the ones a search shows.
              const all = () => props.peers.filter((peer) => peer.user === group().user);
              const partial = () => !whole() && all().some((peer) => checked(peer.peerId));
              return (
                <div role="group" aria-label={group().user} class="py-1">
                  <label class="flex min-h-11 cursor-pointer items-center gap-3 px-4 hover:bg-bg sm:min-h-10">
                    <input type="checkbox" class="size-4 shrink-0 accent-accent" checked={whole()} prop:indeterminate={partial()}
                      aria-label={c.connections.userDevices(group().user)}
                      onChange={(event) => chooseUser(group().user, all(), event.currentTarget.checked)} />
                    <span class="min-w-0 flex-1 truncate font-semibold" title={group().user}>{group().user}</span>
                    <span class="shrink-0 text-xs text-muted tabular-nums">{all().length}</span>
                  </label>
                  <For each={group().peers} keyed={(peer) => peer.peerId}>
                    {(peer) => (
                      <label class="flex min-h-11 cursor-pointer items-center gap-3 py-1 pr-4 pl-11 hover:bg-bg sm:min-h-9">
                        <input type="checkbox" class="size-4 shrink-0 accent-accent" checked={checked(peer().peerId)}
                          onChange={(event) => choosePeer(group().user, peer().peerId, event.currentTarget.checked)} />
                        <span class="min-w-0 flex-1 wrap-anywhere">{peer().device}</span>
                        <Show when={peer().upstream}>
                          <span class="shrink-0 text-xs text-muted tabular-nums" title={c.connections.exit}>{peer().upstream}</span>
                        </Show>
                      </label>
                    )}
                  </For>
                </div>
              );
            }}
          </For>
        </div>
        <Show when={active()}>
          <div class="flex shrink-0 items-center justify-between gap-3 border-t border-line px-4 py-2">
            <span class="text-muted">{c.connections.selectedDevices(props.count)}</span>
            <button type="button" class={[...buttonClass(), "min-h-10 px-3"]} onClick={() => props.onChange({ users: [], peers: [] })}>
              {c.connections.clearFilter}
            </button>
          </div>
        </Show>
      </div>
    </details>
  );
}

/** What the filter chose, each as a chip that removes itself. */
export function FilterChips(props: { peers: readonly PeerStatus[]; filter: Filter; onChange: (filter: Filter) => void }) {
  const { c } = useConsoleI18n();
  const items = createMemo(() => chips(props.peers, props.filter));
  const remove = (item: { user: string; peerId: string }) =>
    props.onChange({
      users: props.filter.users.filter((name) => name !== item.user),
      peers: props.filter.peers.filter((id) => id !== item.peerId),
    });
  return (
    <Show when={items().length > 0}>
      <ul class="flex flex-wrap gap-2" aria-label={c.connections.chosen}>
        <For each={items()} keyed={(item) => item.key}>
          {(item) => (
            <li class="flex min-h-9 items-center gap-1 rounded-full border border-line bg-surface py-0.5 pr-1 pl-3 text-sm">
              <span class="wrap-anywhere" title={item().user ? c.connections.userDevices(item().user) : undefined}>{item().label}</span>
              <button type="button" class="flex size-7 shrink-0 items-center justify-center rounded-full text-muted hover:bg-bg hover:text-fg"
                aria-label={c.connections.removeChip(item().label)} onClick={() => remove(item())}>
                <CloseIcon />
              </button>
            </li>
          )}
        </For>
      </ul>
    </Show>
  );
}
