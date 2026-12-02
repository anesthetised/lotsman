# Architecture

Lotsman is a self-hosted AmneziaWG gateway. Users connect with the official Amnezia client;
Lotsman terminates their tunnel and forwards traffic into one of several upstreams, AmneziaWG tunnels,
Outline (Shadowsocks) servers or VLESS + REALITY servers (the operator's own provider subscriptions),
chosen by each device's route and live health.

```
user (Amnezia app) ──AWG2──▶ [lm0 TUN] ──kernel policy routing──▶ [lm-up-N TUN] ──AWG2──▶ provider ──▶ internet
                             downstream device (server)            upstream device N (client)
                                    ▲                                    ▲
                                    └──────── lotsman daemon ────────────┘
                                  peers, rules, health, selection, CLI
```

## Decisions

| Decision | Choice | Why |
|---|---|---|
| Role | Data plane: Lotsman is in the packet path | Zero custom clients — only the official Amnezia app. Latency and a shared exit IP are accepted costs. |
| AWG runtime | `amneziawg-go` embedded as a library | No open-source AWG 2.0 kernel module exists (see below), so crypto is userspace regardless. |
| Forwarding | Kernel: real TUNs, policy routing (`ip rule`/tables), nftables | NAT, conntrack and MSS clamping come from the kernel; the Go code stays small. Linux only. |
| Preference | One peer per device, with a route on the gateway, within the user's allowed exits | A device's exit changes without a new key or client config, and the tunnel never reconnects; see [Routes and rights](#routes-and-rights-161). |
| State | YAML for upstreams, SQLite for users, their rights and devices | Operators edit and version the YAML; users, devices and routes change at runtime (CLI and web panel) and apply without a restart. |
| Fail-closed | Mandatory | User traffic must never leave via the host's own IP. nftables admits only authorized peers from `lm0` into an `lm-up-*`; all other forwarding from `lm0` is dropped. |
| Host firewalls | Accept rules inserted into foreign forward chains | Docker's `FORWARD DROP` and ufw would otherwise silently drop forwarded traffic; same approach as Tailscale. |
| Proxy upstreams | A userspace TCP/IP stack per upstream on its own TUN, flows re-originated through a pluggable dialer (Shadowsocks, VLESS + REALITY through embedded xray-core), each in its own unprivileged helper process | Keeps kernel routing, pinning and fail-closed identical for every upstream kind; a panic in the stack takes down one upstream, not the gateway; see [Proxy upstreams](#proxy-upstreams-outline). |
| Control API | `lotsman.v1` over Connect on a root-owned unix socket, `/run/lotsman/control.sock` | One typed API for the web panel and, through it, the browser. Linux checks socket permissions and peer credentials. See [Control API](#control-api-127). |
| Web panel | `lotsman web`, a separate unprivileged process that forwards the same API with a scope per RPC | A bug in the browser-facing code runs as `lotsman-web`, not root, and never sees `lotsman.db`; see [Web panel](#web-panel-132). |

## AmneziaWG implementation notes (verified 2026-09-17)

- `github.com/amnezia-vpn/amneziawg-go/v3` is pinned to the tag **v3.1.20261116** (AWG 3.1,
  updated 2026-11-18). It stores `device.headers.*` atomically and applies `IpcSet` header and
  padding changes under a lock, so the v0.2.19 data race (headers rewritten by any `IpcSet` while
  the receive goroutine reads them) is gone, and I1–I5 are atomic pointers, so changing them
  during a handshake does not race either. The runtime also shifts a queued packet when S4
  changes between the TUN read and encryption, so a device configured after creation pads even
  its first packet (no TUN wrapper needed; `TestFirstPacketCarriesTransportPadding` guards it).
  With no 3.x keys the runtime is AWG 2.0 on the wire; `TestAWG2RuntimeInterop` checks this against v0.2.19, a test-only dependency.
- AWG 3.x keys, accepted on upstreams: `HeaderProtectionKey` and `RandomTrailers` must match the
  server; `ContentPaddingAddition`, `RekeyAfterTime`, `RekeyTimeout`, `RejectAfterTime`,
  `KeepaliveTimeout`, `MaxHandshakeAttempts` and `DisableCookies` are local. Header protection
  encrypts in place and trailers stay within the peer's UDP window, so neither changes the
  handshake-size checks; the client MTU subtracts the `ContentPaddingAddition` upper bound.
  `[Peer] PersistentKeepalive` is a `Range` too (UAPI `persistent_keepalive_interval`, parsed by the
  same `UintRange.FromString`).
- The public `amneziawg-linux-kernel-module` implements 1.5 parameters only; the 2.0 module is
  distributed as a binary PPA without sources. Not a dependency Lotsman can take.
- UAPI device keys for 2.0: `jc`, `jmin`, `jmax`, `s1`..`s4` (uint16), `h1`..`h4` (single value or
  `a-b` range), `i1`..`i5` (tag chains: `<b 0x..>`, `<r n>`, `<rd n>`, `<rc n>`, `<t>`). Everything
  else is stock WireGuard UAPI. `IpcGet` echoes these keys plus `last_handshake_time_sec`,
  `rx_bytes`, `tx_bytes` per peer.
- Verified in a spike: two devices in one process (server + client), both on `tun/netstack`, handshake
  and TCP transport with `S4` padding work; a mismatched `S4` blocks transport, so parameters are
  enforced, not decorative.
- `tun/netstack` (gVisor) is available and needs no privileges — the `tunnel` package can be tested on
  macOS without root. Only `dataplane/linux` needs Linux and `NET_ADMIN`.
- `S4` pads every transport message; it reduces effective MTU on both hops.
- **Plain WireGuard stays supported.** With no obfuscation parameters amneziawg-go defaults to the
  stock message types 1–4, zero padding and no junk, i.e. it is WireGuard on the wire. A provider
  that hands out a plain WireGuard config works as an upstream unchanged; `TestPlainWireGuardInterop`
  proves it against an untouched `wireguard-go`. The downstream speaks one configurable generation
  (`awg`, default 3), because obfuscation parameters, including the header protection key and
  random trailers, are per device, not per peer. Client configs carry only the shared AWG 3 keys;
  client-local ones (content padding, timings, cookies) stay at their defaults, so the client MTU
  is unchanged.

## Downstream socket binding

Downstream socket binding honors the configured numeric address and family via
`tunnel.NewBound`; upstreams continue to use `tunnel.New` and the default AWG bind.
The address bind keeps one UDP socket, captures it in each receiver across reopen,
and sends every buffer supplied by AWG even though its receive batch size is one.
Wildcards are family-specific, mapped IPv4 addresses are normalized, and native
IPv6 zones are retained. Binding failures propagate instead of widening exposure.
It omits default-bind batching, offloads and sticky-source caching; throughput
equivalence has not been measured. On Linux the socket gets StdNetBind's 7 MiB
send and receive buffers (`SO_RCVBUF`/`SO_SNDBUF`, then the `FORCE` variants past
`rmem_max`/`wmem_max`); a failure to set them is ignored. A concrete listen
address fixes reply source; wildcard replies follow host routing.

## MTU

Lotsman takes the smallest packet limit on the downstream and upstream hops.
The downstream budget is `1500 − 80 − S4_down`. For an AWG upstream, the limit is the smaller
of its TUN MTU and the outer path budget `1500 − 80 − S4_up − ContentPaddingAddition.Hi`.
When the outer budget is smaller and ordinary WireGuard alignment applies, Lotsman rounds
that budget down to a multiple of 16. Proxy upstreams contribute their TUN MTU.

The 80-byte allowance covers IPv6 (40), UDP (8), WireGuard transport header (16), and Poly1305
tag (16). Both AWG hops assume a 1500-byte outer path and use the IPv6 allowance for either
address family. Random trailers depend on the datagrams exchanged with the peer.
Lotsman sets the resulting MTU on `lm0` and the daemon writes that applied value into client
configs. At startup, before the first dataplane setup, the daemon reports the downstream limit.
On reload it keeps reporting the last applied MTU until the dataplane accepts an update.
nftables also clamps TCP MSS to the route MTU.

## Forwarding authorization and shutdown

Approved on 2026-10-16 for #14 and #8. The nftables `authorized_peers` set starts
empty. `Route` grants access only after installing routing rules; `Unroute` revokes
access before deleting them. This separates forwarding permission from route
selection without adding deny-rule priorities or changing live-flow pinning.
Both outgoing requests and established replies require an authorized peer.

Linux `Teardown` first sets the downstream link down, then removes its rules,
routes and firewall state. It retains the downstream name before configuring the
link so a partially failed setup can also be stopped. If finding or disabling the
link fails, protection stays intact and the error is returned; an already absent
link is safe to clean up. Keeping this step inside `Teardown` avoids a separate
quiesce API and makes the ordering apply to every caller.

The daemon keeps upstream TUNs open through cleanup because route ownership is
proved against their interfaces. On a teardown error it closes downstream first
and retries once while upstreams still exist, then closes upstreams. Persistent
errors are logged; a later start reconciles owned leftovers.

## Failover semantics

Health probes bind to both the provider source address and its TUN interface.
Priority-4000 rules select `from <provider>/32 oif lm-up-<name> lookup <table>`;
providers with overlapping tunnel IPs therefore remain independently observable.
The output-interface selector applies to locally originated device-bound sockets,
not forwarded client traffic. Peer and live-flow pin rules retain their existing
selectors. Ordinary provider transport sockets and endpoint DNS resolution remain
on host routing.

Cleanup recognizes the old source-only probe shape for upgrades. It checks a
qualified rule's interface against the owned table and rejects ambiguous probe
deletions before removing routes: Linux treats omitted deletion selectors as
wildcards, so blindly deleting a legacy rule could delete a foreign qualified one.
Uninstall inspects rules before removing interface ownership evidence and handles
detached crash-leftover interfaces explicitly.

Switching a peer to another upstream changes the exit IP of *new* flows only. Existing flows are
pinned: every new flow leaving through an upstream gets a conntrack mark equal to that upstream's
routing table (`stamp_mark` chain, `ct mark set oifname map @pinmark`); later packets carry the mark
into routing (`restore_mark` chain, `meta mark set ct mark`); and when a peer moves off an upstream
that is still alive, a per-peer rule `from <peer> fwmark <table> lookup <table>` (priority 3000,
ahead of the plain `from <peer>` rule) keeps those flows on it. Forwarding and replies require
the peer and upstream interface to be authorized together. `Unroute` removes those pairs before
deleting the peer's rules, so stale pins and main-table routes cannot grant access. Losing an
upstream removes its pins. Narrowing a peer's exit permissions clears its pins before re-routing.

### Throughput health (#87)

Blocking often degrades a path instead of cutting it: TCP flows freeze after 15–20 KB or crawl,
while a handshake and a DNS answer still pass. The optional transfer probe (`health.transfer`)
therefore downloads `min_bytes` from an operator-chosen URL through each upstream, bound like the
reachability probes, and requires it within `timeout`. Decided 2026-11-16:

- An absolute threshold (bytes within a time) rather than one relative to the upstream's own
  history: a freeze is absolute, and a history-based baseline would learn a slow path as normal.
- A separate *degraded* state with the reachability hysteresis (`down_after`, `up_after`) on its
  own results, so one slow sample does not flap. Reachability stays the separate signal
  (`upstream_up`).
- Selection: a degraded upstream is a last resort (`policy.Select` tries healthy, not degraded
  upstreams in every tier of the route first, then the degraded ones by the same rules): slow connectivity
  beats a blocked client.
- Pinning: `alive` (what `SetAlive` gets) is up and either not degraded or still some peer's
  route. A frozen path holds old flows hostage as surely as a dead one, so once every peer has
  moved away its pins are released to the peers' new routes; while it is a last resort it stays
  alive, otherwise its own clients' flows would be cut every round. Peers moving changes this
  answer without a probe result, so `Reconcile` re-evaluates it after routing.
- Probes run beside the health round, not in it: at most one per upstream, never under the daemon
  lock, only while the upstream is up, and every `interval` ±20% drawn per upstream and probe, so
  the probes neither delay the 15 s round nor form a fixed period. After a failure and while
  degraded, a fifth of `interval` (at least `health.interval`), so a freeze is confirmed and a
  recovery seen in minutes, at extra cost only while the upstream fails. Run waits for them on
  shutdown.
- No built-in URL: any default would be a single third party every installation calls, and a
  recognisable signature. The URL's host is resolved by the host resolver; only the connection
  goes through the upstream, as for an AWG endpoint lookup.

### Exit checks and incidents (#167)

Decided 2026-11-20; see [Incidents](OPERATIONS.md#incidents) for the operator's view.

- **Upload probe.** With `health.transfer.upload_url` the transfer probe also POSTs
  `upload_bytes` of random data after the download, on the same schedule. Each direction keeps its
  own tracker (`transferState.probes`, keyed by the incident kind it opens), and either one down
  makes the upstream degraded, so selection and pinning above are unchanged. Separate trackers
  rather than one for both: an incident names the direction that fails, and a path that only
  loses uploads must not recover by passing downloads.
- **Speed test** (`health.speed`). `daemon/speed.go` downloads and uploads `bytes` through each
  upstream every `interval` ±20%, through the same function seams as the probes
  (`TransferFunc`, `UploadFunc`). Only informational: no state, route or incident. One test at a
  time across the gateway, since tests in parallel would measure the host's shared link, and none
  beside the same upstream's transfer probe. The latest result is in `Status` (and so in
  `UpstreamStatus.speed`); `UpstreamHealth` hands it to the history recorder, which counts a test
  in the minute that first sees it. History rows keep `speed_tests`, `down_rate_sum` and
  `up_rate_sum` (migration 8) rather than an average, so rows add up exactly when they fold or a
  minute is written twice, and a step's rate is the sum over its tests divided by their count.
- **Send errors.** `tunnel.New` takes a callback for every error amneziawg-go's logger reports;
  for an AWG upstream it feeds the upstream's `deviceErrors`. Once a minute `checkSendErrors`
  takes the count's growth to a `sendErrorWindow`: above `incidents.send_errors_per_minute` is
  trouble, five minutes in a row at or below it ends it. The device log is the only place these
  errors surface; the probes' small exchanges rarely hit them.
- **Incidents.** Table `incidents` (migration 8): `upstream`, `kind`, `started`, `ended` (NULL while
  open; unix seconds), `detail`, `devices`, with a partial unique index that keeps one of a kind
  open per upstream. The daemon keeps what is open in memory (`d.incidents`) and calls
  `setIncident` where it already observes each condition: the reachability round and a link's exit
  (`down`), `finishTransfer` (`download`, `upload`), `checkSendErrors` (`send_errors`). It is
  level-triggered (the observed state, not a transition flag), so a store write that fails is
  retried at the next observation. Each change is written at once under `d.mu`, like the key
  cache: one small local statement. At start the daemon closes whatever an earlier run left open,
  since it cannot know whether the trouble lasted; `Store.Compact` expires closed incidents with
  the hour samples. `IncidentService.List` reads the store; `UpstreamStatus.incidents` comes from
  memory and is cleared in a user's snapshot.

## Routes and rights (#161)

Decided 2026-11-19; replaces profiles and upstream tags. A device is one tunnel with its own
route; the operator sets per-user rights.

- **Labels.** An upstream has two required labels, `geo` (ISO 3166-1 alpha-2, which the panel
  names with `Intl.DisplayNames`) and `provider`. Free-form tags are gone: grouping by anything
  else is out of scope, and two fixed labels are what a user can read and pick from.
- **Route.** `policy.Route` is `{fastest, strict, countries}`, a country `{geo, providers}` with
  no providers meaning every provider there. `Route.Tiers` compiles it into `policy.Select`'s
  preference tiers, each tier a set of `{geo, provider}` matches that are OR'ed: one tier per
  country in order, or with `fastest` a single tier of every country; then, unless `strict`, a
  tier matching any upstream; a route without countries is that one tier. `Select` itself is
  unchanged: the first tier with a healthy upstream, the degraded last resort, stickiness, then
  latency and name. The route lives in `policy` with its compilation, its validation against the
  upstreams and its CLI form (`String`); `config` cannot hold it, because `policy` already depends
  on `config.Upstream`.
- **Exits.** A user's `exits` (upstream names; empty means all) narrow the candidates before
  `Select` (`policy.Exits`), so `strict: false` falls back only within them. A name the config no
  longer has is ignored, and a list of only such names allows nothing: a restriction never turns
  into "every upstream" by itself.
- **Validation on write.** CLI and API check every route against the running (or, for the CLI,
  the configured) upstreams the user's exits allow: every country has one, every provider one in
  that country, nothing is listed twice. A stored route may go stale after an upstream is removed;
  it then matches less, so a reload never refuses a config over routes, and a device left without
  a match is blocked as any device without a healthy upstream is.
- **Storage.** `peers` has `route` as JSON (read and written whole) and `UNIQUE (user_id,
  device)`; `users` has `edit_routes`, `show_providers` and `exits` (JSON). Migration 7 drops
  `profiles`, `profile_tiers`, every peer and its rows in `peer_samples` and `peer_hour_samples`:
  nothing was in production, so devices are added again rather than converted. Users and their
  links stay, and the peers' `AUTOINCREMENT` counter carries over, so a `peer_id` from before
  never names a new device.

## Proxy upstreams (Outline)

Decided 2026-11-16 for #61; the stack is protocol-neutral so VLESS (#86) can reuse it.

**Context.** Shadowsocks (what Outline servers speak) is a TCP/UDP proxy, not an L3 tunnel. Lotsman's
guarantees (per-upstream TUN `lm-up-<name>`, policy routing, conntrack flow pinning, nftables
fail-closed) all hang on the kernel routing client packets into an interface.

**Decision.** Every proxy upstream gets an ordinary kernel TUN, created like an AWG one, and a
gVisor netstack (`internal/proxy`) on it. The stack accepts every destination (promiscuous mode
plus spoofing, IPv4 only), terminates each TCP connection and UDP flow, and re-originates it
through a `Dialers` value: a `transport.StreamDialer` and `transport.PacketListener` from the
Outline SDK (`golang.getoutline.org/sdk`, `transport/shadowsocks`), plus an optional closer. A
`proxy.Key` parses an access key and builds the dialers for a resolved server address: `Server()`
is the `host:port` the daemon resolves, `Dialers(addr)` connects only to that address. Keys so far
are `ss://` and Outline's `transport:` configs (Shadowsocks, also over WebSocket), static or fetched
from an `ssconf://` URL. The daemon sees either kind through
one small `link` interface (`Up`, `Close`, `SetServer`, `Stats`), so loading, reload, health,
routing and status stay one code path.

Alternatives rejected: the SDK's `network/lwip2transport` (cgo, one process-wide instance, so at
most one Outline upstream); external processes such as outline-cli or sing-box (not embedded, and
sing-box is GPL); the SDK's `x/configurl` for key parsing (pulls quic-go, websocket and HTTP/2, and
its API is unstable; the `ss://` grammar is small enough to own).

**Details.**

- Channel link endpoint, not `fdbased`: amneziawg-go's `tun.Device` already handles the Linux TUN's
  virtio-net header and GRO/GSO batching, and is what the AWG devices use. Feeding the stack from
  it through `link/channel` keeps one TUN implementation, and lets the daemon tests run the stack on
  netstack TUNs without privileges, as they do for AWG.
- Dial before handshake: the TCP forwarder dials the server first and completes the client's
  handshake only on success (a reset after at most 10 s otherwise), so an unreachable server looks
  refused, not hung. A flow ends with a half-close when either side ends cleanly, and with a reset
  to the client when the server side fails. Each flow has its own context, alive as long as the
  flow, because a dialer may keep using it after returning (VLESS returns before reaching the
  server); the dial timeout cancels it only while the dial is pending.
- No ICMP: the stack does not answer pings for the addresses it impersonates, so reachability is
  never faked. ICMP errors about its own flows are processed.
- UDP: one proxy session per client 4-tuple, closed after 1 minute idle (10 s for port 53); replies
  are accepted only from the flow's destination, the only source the stack can answer from.
- Limits: at most `max_flows` flows (TCP still dialing included, default 4096) per upstream; a
  refused TCP flow is reset, a refused UDP packet dropped, both counted. Closing the stack aborts
  every endpoint, including handshakes whose client went away (they would otherwise wait minutes
  for SYN-ACK retransmissions).
- Address: every proxy TUN has `192.0.0.8/32`, the IPv4 dummy address of RFC 7600, meant for a host
  that needs a source address and has none. It is the source of probes and, after masquerading, of
  client flows inside the stack. Sharing one address is safe because probe rules select by
  interface too (see [Failover semantics](#failover-semantics)), the same property that lets AWG
  providers hand out overlapping addresses; the client subnet may not contain it.
- MTU: the TUN is 1500 and enters the client MTU computation without overhead, so it never lowers it; the
  outer path is the kernel's TCP and UDP to the server.
- Endpoint: a hostname server is resolved up front like an AWG endpoint, never per flow, and
  re-resolved when probes fail; new dialers are swapped in atomically and apply to new flows.
- Dynamic keys (`ssconf://`): loading stays offline and keeps only the URL; the key is fetched in
  the same unlocked phase as the endpoint lookup (start, reload, reopen) and when probes fail, at
  most every 5 minutes per upstream so a dead server does not become a request stream to the
  provider. A changed key goes to the running link through `SetServer`, the same path as a moved
  endpoint, so no TUN or stack is reopened. Response formats follow the Outline client
  (outline-apps `client/go/outline/parse.go`, `doParseTunnelConfig`): an `ss://` string, the legacy
  Shadowsocks object, a `transport:` config (below), or a provider `error`. The last good response is cached per upstream in the
  state directory under a SHA-256 fingerprint of the URL, so a restart while the URL is blocked
  still has a key, and a key never serves a URL it did not come from. Redirects are followed only
  to `https://`; the Outline client follows any.
- WebSocket transports (2026-11-16, #61 slice 4): Outline's `transport:` configs are parsed by our
  own reader (`internal/proxy/transport.go`) of the subset of the Outline client's config language
  that reaches a Shadowsocks server (outline-apps `client/go/outline/configregistry`: `registry.go`
  `NewDefaultTransportProvider`, `config_tcpudp.go`, `config_shadowsocks.go`,
  `config_dial_endpoint.go`, `config_websocket.go`): `tcpudp`, `shadowsocks`, `dial` and
  `websocket` endpoints; every other `$type` is refused naming the type, never quoting values. A
  missing or `direct` `udp` leaves the key without UDP (never UDP around the server), so health
  fails over UDP and the upstream stays down. TCP and UDP must name the same host because
  `Server()` is one address: the daemon resolves the WebSocket URL's host (or the endpoint's
  `endpoint` override) up front as for plain Shadowsocks; `Dialers(addr)` connects to `addr` (UDP on
  its own port), and TLS server name, certificate check and HTTP `Host` use the URL's host. The
  wire format follows outline-ss-server (`cmd/outline-ss-server/main.go`, websocket-stream and
  websocket-packet listeners) and the SDK it uses (`x/websocket`, `gorillaConn`): one WebSocket per
  TCP connection, its bytes in binary messages; one per UDP flow, one datagram per message; a close
  frame is a half-close (sent on `CloseWrite`, read as end of stream, not echoed). Library:
  `github.com/gorilla/websocket` v1.5.3 (BSD-2, no dependencies), the one the Outline SDK and server
  use. `github.com/coder/websocket` was preferred but cannot half-close: it answers a received close
  frame and closes, and its `Close` waits for the peer's while discarding data. The SDK's own
  `x/websocket` would add the `golang.getoutline.org/sdk/x` module (122 more module-graph edges,
  Psiphon, quic-go, … in its `go.mod`), force the SDK from v0.0.23 to v0.1.0, and is a v0.x API, for
  the same gorilla code underneath. Gorilla added 1 module-graph edge and about 230 KB to the
  stripped amd64 binary (parser included). The helper passes `SSL_CERT_FILE`/`SSL_CERT_DIR` on from
  the daemon's environment, so wss:// servers are verified against the same roots as `ssconf://`.
- Health: a TCP handshake proves nothing through a proxy (the stack completes it itself, and
  outline-ss-server keeps a wrong-key connection open silently), so a proxy upstream passes a round
  only when DNS queries to a `health.dns` resolver are answered over UDP and over TCP. Latency is
  the UDP query's, one round trip to the resolver like the AWG handshake probe.

**Addendum: helper processes (2026-11-16, #91).** A panic in any goroutine ends a Go process, and
the stack runs third-party code that parses what the network sends: gVisor, the Outline SDK and,
with #86, xray-core (whose spike panicked on a non-REALITY certificate, i.e. under MITM, which is
when blocking happens). In process, one such panic would take down the gateway: the listener, every
AWG upstream and every client. So every proxy upstream's stack runs in a child process of the same
binary (`lotsman proxy-helper`, hidden), one per upstream; Shadowsocks too, so there is one model.

- Split: the daemon keeps everything that needs privileges or global state: it creates the TUN
  (`d.newTUN`), owns policy, health probes, the dataplane and metrics. The helper gets the TUN
  descriptor as fd 3 and runs only the stack and the dialer. The TUN stays open in the daemon, so
  the interface, its routes and rules survive a helper's death; packets routed in meanwhile are
  dropped by the kernel.
- What crosses the boundary: fd 3 (TUN), fd 4 (one end of a Unix socket pair, the control
  connection) and stderr. Over fd 4, request/response frames of a 4-byte big-endian length and a
  JSON object (at most 64 KiB): `open` {access key text, resolved server, `max_flows`, log level},
  then `server` {key text, resolved server} for a moved server or a rotated key, `max_flows` and
  `stats` (the flow counters). Closing the connection tells the helper to stop. The key travels
  only there, never in argv or the environment, which other processes can read through `/proc`.
  The daemon sends key text, never a parsed key: a static key file's contents or a dynamic key's
  response as fetched. The helper parses either with `proxy.ParseSpecKey`: a `vless://` link, or
  what `proxy.ParseConfig` reads, which loading uses for a static Outline key file too; on `server`
  only when the text changed.
  The helper logs slog JSON records to stderr, and the daemon re-logs each with its level
  and attributes plus the upstream's name; other lines (a panic and its trace) are logged as errors,
  each cut at 4 KiB. Stderr rather than the control connection, because a panic or a fatal runtime
  error writes there regardless, and one ordered stream keeps the protocol strictly
  request/response.
- Crash handling: the daemon reaps every helper. One that exits on its own after it was up marks the
  upstream down at once (not after `down_after` rounds), drops its flow pins and reroutes its
  clients in the same step, and counts `lotsman_proxy_restarts_total`; the exit status and the
  panic's first line are logged. It is then "not up" like a device whose `Up` failed: the health
  round brings it up again, the first attempt immediately, and after an exit within a minute of
  starting the next start is held back 1 s, doubling to 1 min. Back up, it needs `up_after`
  successful probes like any down upstream. A helper that does not answer a request within 2 s
  (10 s for `open`) is killed, which counts as a crash. A helper whose stack stopped because
  reading the TUN failed exits with status 1, which counts as a crash too, so a stack that can no
  longer carry traffic is restarted instead of idling. On stop and reload the connection is closed
  and the helper killed if it has not exited within 5 s.
- Lifecycle: `Pdeathsig` (SIGKILL) kills helpers if the daemon dies; helpers are started from one
  goroutine locked to a thread that never exits, because Linux sends that signal when the thread
  that forked exits (go.dev/issue/27505). Helpers ignore SIGINT, SIGTERM and SIGHUP, so stopping the
  service or Ctrl-C reaches them only through the daemon. `/proc/self/exe` is executed, so an
  upgrade that replaced the binary on disk still starts the daemon's own version.
- Privileges: a root daemon starts helpers as the system user `lotsman-proxy` (its uid and primary
  gid, looked up at each start; no supplementary groups), or as uid and gid 65534 with a warning
  logged once when the user does not exist or resolves to root, so
  exec leaves them no capabilities (no file capabilities on the binary); they need only the
  inherited descriptor and outbound sockets. The environment is empty but for `SSL_CERT_FILE` and
  `SSL_CERT_DIR` when the daemon has them (TLS roots for wss:// keys), and the working directory `/`.
  A helper makes itself non-dumpable, so other processes of its user cannot read its memory, which
  holds the key. The dedicated user (#97) also keeps other services from signalling it: with
  uid 65534 they could kill it, which the daemon handles as a crash. The install creates the user
  and records it in the manifest, so uninstall removes it. systemd's `DynamicUser=` does not fit:
  it allocates a user for the service's own main process, the daemon, which must stay root to
  program `/proc/sys`, nftables and routes, and it has no way to hand a second uid to a child the
  daemon starts itself. The systemd unit's bounding set gains `CAP_SETUID` and
  `CAP_SETGID` for the switch. A non-root daemon starts helpers as its own user, inheriting its
  ambient capabilities.
- Health is unchanged: probes still leave the daemon through the TUN, so they measure the helper end
  to end. Tests keep the in-process runner (`proxy.InProcess`): netstack TUNs have no descriptor to
  pass, and the daemon's logic is the same behind the `proxy.Runner` seam.

Alternatives rejected: `recover` in every goroutine (third-party goroutines, and runtime fatal
errors such as concurrent map writes, cannot be recovered); a separate binary (two artifacts to keep
in step); `fdbased` I/O in the helper instead of amneziawg-go's TUN (see above); logs over the
control connection (stderr is needed for panics anyway).

**Cost.** Measured in the slice-1 spike (#61) in a privileged container on one host: a single bulk
TCP flow through kernel TUN, gVisor and Shadowsocks moved about 2 Gbit/s, and the TUN plus stack
added roughly 1.5–4 ns of CPU per byte over the Shadowsocks client alone. The provider leg is
expected to remain the bottleneck, as for AWG (see [Throughput](#throughput-2026-09-17)).

**Addendum: VLESS upstreams (2026-11-16, #86).** VLESS with REALITY and XTLS Vision (Xray) disguises
itself as TLS to a real third-party site, where Shadowsocks is increasingly caught by its
fully-encrypted look; a route can fail over between the two. VLESS is the stack's second dialer:
`kind: vless`, a static `vless://` share link, TCP transport, UDP as XUDP.

| Option | For | Against |
|---|---|---|
| **A. Embed `github.com/xtls/xray-core` (chosen)** | REALITY, Vision and the uTLS fingerprints are maintained upstream and move with every Xray release; MPL-2.0 is file-level copyleft | A heavy module set and +7 MB; xray needs a newer gVisor than amneziawg-go pinned; Xray's `v26.x` tags are not Go versions |
| B. sing-box as a library | Cleaner Go API | GPL-3.0, already rejected for Outline |
| C. Own client on `refraction-networking/utls` and `xtls/reality` | Small | REALITY's handshake and fingerprints would have to track Xray release by release; a mistake there is exactly what gets detected |

- Embedding: per upstream one `core.Instance` built from proto structs (dispatcher, outbound
  manager, policy, one VLESS outbound with REALITY over TCP), not from Xray's JSON loader
  (`infra/conf`, which links every protocol); no inbound, DNS server or routing. The server and
  every target are IP addresses, so the instance never resolves a name. A `vless://` link is
  parsed by Lotsman (`proxy.ParseVLESS`), and its REALITY and VLESS fields are checked and
  normalized exactly as `infra/conf` does (`transport_security.go` `REALITYConfig.Build`, client
  branch; `vless.go`): Xray's client trusts its config, and the spike crashed the process in
  REALITY's crawler, which runs when the server presents a real certificate, because a config
  built without the loader lacks `spiderY`. A test runs that path in child processes with and
  without the normalization, and a fuzz test checks that every key that parses has it.
- Behaviour the stack absorbs: a VLESS dial returns before the server is reached, so the client's
  handshake completes and a dead server surfaces as an error on the flow, which the relay turns into
  a reset; each flow's context lives as long as the flow (the dialer keeps it); Xray's
  `DialUDP` socket does not end its mux connection on `Close`, so the dialer cancels the flow's
  context too; Xray's policy timeouts (5 min idle, 1–2 s after either direction ends) are raised to
  1 h so idle sessions and half-closed flows survive. VLESS carries no half-close to the target.
  Plain Vision refuses UDP to port 443 (QUIC), so browsers fall back to TCP; the
  `xtls-rprx-vision-udp443` flow allows it.
- Process-global state in Xray: its log handler (bridged to slog by `proxy.LogXray`, with Xray's
  per-flow info messages as debug and errors and warnings rate-limited to one per kind per minute),
  `internet.InitSystemDialer` (overwritten by every instance; unused, since the system dialer has no
  options here), REALITY's crawler cache and `XRAY_*` environment variables (helpers run with an
  empty environment). With one helper per upstream (#91) each instance has a process to itself;
  in process, as in tests, several instances work side by side, and the last VLESS stack started
  receives the log of all.
- Keys: VLESS links are static. `proxy.ParseSpecKey` routes `vless://` text to `ParseVLESS` and
  everything else to `ParseConfig`, which stays Outline's format, so an Outline dynamic key never
  yields a VLESS upstream, and the kind in the config decides which parser loading uses.
- Versions: xray-core v26.11.9 is pinned as `v1.260327.1-0.20261109052709-676eaf66f8f0`, the
  pseudo-version of the release tag's commit; `go get -u` and Dependabot do not see Xray releases,
  so they are bumped by hand (routine in OPERATIONS.md, "Updating Xray"). gVisor rises to xray's
  `v0.0.0-20260122175437-89a5d21be8f0` for everything (one API change: the UDP forwarder handler
  returns whether it handled the packet); amneziawg-go, the wireguard netstack used in tests and
  the proxy stack pass with it. `klauspost/compress` is raised to v1.20.2 for GO-2026-6865.
- Cost: the static linux/amd64 binary grows from 16.0 MB to 23.3 MB (+7.3 MB, +45%); linked modules
  from 26 to 45, among them grpc, protobuf, quic-go, gopher-lua, miekg/dns, utls and reality, which
  Xray's core packages import though nothing here uses them at run time. It also links
  `golang.org/x/crypto/x509roots/fallback`, a root bundle Go uses only on a host without system
  roots. In the spike, one bulk flow through TUN, gVisor and VLESS moved 4.2–4.4 Gbit/s up and
  2.8 Gbit/s down in a container; the stack, not VLESS, is the bottleneck.
- Licenses of the new modules: MPL-2.0 (xray-core, reality, gopher-luar; file-level copyleft,
  satisfied as long as their files are used unmodified), BSD (utls, miekg/dns, netipx, protobuf,
  x/ packages; klauspost/compress BSD and Apache-2.0), Apache-2.0 (grpc, go-proxyproto) and MIT
  (quic-go, gopher-lua, blake3, go-brrr, cpuid), plus `juju/ratelimit` under LGPL-3.0 with
  Canonical's exception that allows
  conveying a statically linked combined work without the relinking materials of LGPL section 4d
  and 4e.
- Upstream issue: Xray's Vision server shares per-connection state between the two directions
  without synchronization; the race detector reports it in the in-process test server every run
  (the client side is not affected in our tests). Test files that run that server carry a `!race`
  build constraint until it is fixed upstream; the report is drafted, and filing it waits for the
  owner. The gRPC test server runs no Vision, so its tests run under the race detector.

**Addendum: VLESS over gRPC (2026-11-18, #122).** Providers also hand out VLESS + REALITY over gRPC,
which Vision cannot run over, so such links carry no flow. `type=grpc` selects Xray's
`transport/internet/grpc` (importing it registers the dialer) with the same REALITY settings;
`serviceName`, `authority` and `mode` (`gun`, or `multi` for `multiMode`) map to its `Config`, and
the keepalive, window and user-agent fields keep Xray's client defaults (zero), as a share link
cannot set them. They are checked as `infra/conf` does (`GRPCConfig.Build` accepts any service name
and authority; `StreamConfig.Build` allows REALITY over RAW, XHTTP and gRPC). `alpn` is accepted
and ignored: Xray's REALITY settings have no ALPN, the ClientHello offers the fingerprint's.

- Every flow of an upstream is a stream in one HTTP/2 connection, which Xray keeps in a
  process-global map keyed by the outbound's stream settings and never closes; an instance replaced
  on reload or a server move leaves its connection to grpc-go, which closes it after 30 minutes
  without streams. Without keepalive pings a connection that stalls without a reset is noticed by
  the probes, not by gRPC.
- UDP: without Vision, Xray sends UDP to ports 53 and 443 as plain VLESS UDP and to other ports as
  XUDP; each socket of the dialer is one destination, so both work.
- Cost: the static linux/amd64 binary grows from 23.6 MB to 30.3 MB (+6.7 MB, +28%): Xray's gRPC
  package links grpc-go's HTTP/2 client and server, of which the core packages had linked only a
  few. One new module, `google.golang.org/genproto/googleapis/rpc` (Apache-2.0, gRPC's status
  protos).

## Control API (#127)

`lotsman serve` serves the control API, the protobuf package `lotsman.v1` in `api/lotsman/v1/` (one
file per service), over Connect on the unix socket `/run/lotsman/control.sock`. The web panel
(`lotsman web`, #132) is its client and forwards it to browsers with a scope per RPC. Every service
of the agreed contract is registered; until the issue that implements an RPC lands, it answers
`unimplemented`. `StatusService.Watch` streams a full `StatusSnapshot` at once and then every
`interval` (default and minimum 1 s; shorter is raised to 1 s, an invalid duration is
`invalid_argument`), built from the daemon's `Status` plus the upstreams' `geo` and `provider`,
each peer's tunnel address and the client MTU. A stream opened before the first reconcile
waits for it, so no client sees an empty gateway. `peer_id` is `p_<row id>` of the store's peer:
opaque to clients and unchanged by renames.

`UserService` and `UserSelfService` validate routes and exits themselves, against the daemon's
running `Upstreams` (`policy.Route.Validate`, `policy.ValidateExits`), since only they know whose
call it is, and apply through the daemon's `AddPeer`, `SetRoute`, `SetRights`, `RemovePeer` and
`RemoveUser`, which store and reconcile. `Route` maps 1:1 onto `policy.Route`. Errors become
codes: a refused route or exit list is `invalid_argument` with the reason, `store.ErrExists`
`already_exists`, `store.ErrNotFound` `not_found`, and anything else `internal` with no detail, so
database paths and SQL never reach the browser. `ConnectionService.Watch` (#131) gives
each stream its own `flows.Meter` over conntrack, the client subnet and the daemon's `PeerRoutes`
under their `peer_id`s, with the same interval rules and readiness wait as `StatusService.Watch`;
rates are deltas between that stream's snapshots. Sources and destinations are `IP:port`, or the
bare IP for ICMP. An unknown `peer_id` is `not_found`; a failed conntrack read ends the stream
with `unavailable`, and a build without conntrack (not Linux) answers `failed_precondition`, since
retrying cannot help there.

- The control socket grants full control of the gateway. The file is `0660 root:lotsman-web`.
  On Linux the daemon also uses `SO_PEERCRED` to admit only UID 0 or the `lotsman-web`
  account before serving HTTP. The daemon trusts the `Lotsman-Account` header over that socket.
  The panel sets it and drops any value supplied by a browser.
- Lifecycle: the socket is created only after the instance locks (#114) are held, so a refused
  second `serve` never touches the running daemon's socket. It is bound inside a temporary
  `0700` directory, given its mode and group, and renamed into place, so it is never reachable
  with the wrong ones and a socket left by a crashed daemon is replaced in one step. One that still
  accepts connections (a daemon in another network namespace, which the locks allow) is refused,
  and `serve` fails. On shutdown request contexts end with the daemon's, so open streams close, and
  the socket is removed before the locks are released.
- Without the `lotsman-web` group the socket is created `0600` (root only) and the daemon logs a
  warning, instead of failing to start: the gateway does not need the panel, and an install without
  one must not break. The group is looked up at start, so creating it later needs a restart.
- Transport: HTTP/1.1 and h2c (cleartext HTTP/2) on the socket, no TLS; Connect, gRPC and gRPC-Web
  all work. Under systemd, `RuntimeDirectory=lotsman` provides `/run/lotsman` (`ProtectSystem=strict`
  makes `/run` read-only otherwise) and `CAP_CHOWN` lets the daemon hand the socket to the group.

| Option | For | Against |
|---|---|---|
| **A. connect-go v2 (chosen)** | Stable since 2026-10; plain-message handler signatures, stream interfaces that tests can fake, an in-process transport for tests; its only dependencies, protobuf and go-cmp, are already ours | Six weeks old; part of the ecosystem (otelconnect, grpchealth) still targets v1, and we use none of it |
| B. connect-go v1 | Mature, still maintained | A new API would start on the version its maintainers are moving away from; a migration later |
| C. grpc-go | Already linked by xray (#122) | Browsers cannot speak it without a proxy; the panel would translate every RPC |

Code generation: `just gen` runs `buf generate` with `protoc-gen-go` and `protoc-gen-connect-go`;
the generated code is committed, and `just lint` (so CI) runs `just gen-check`, which fails when
the protos are unformatted, break buf's `STANDARD` lint rules or differ from the committed code.
The lint exceptions are the request and response naming rules: the agreed contract shares messages
between RPCs. The TypeScript client (#135) is another plugin in `buf.gen.yaml`.

| Tooling option | For | Against |
|---|---|---|
| **A. Plugins in `go.mod`, buf in its own `tools/go.mod` (chosen)** | Pinned, reproducible, nothing installed globally; the plugins come from modules the binary already links, so `go.mod` gains two `tool` lines and they always match the runtime | A second module to bump by hand; run as `go tool -modfile=tools/go.mod buf` |
| B. Everything in `go.mod` | One file | buf adds about 75 modules to `go.mod` and moves `google.golang.org/protobuf` to a pre-release pseudo-version for the daemon too, as tools share the module graph |
| C. buf's remote plugins | No local plugins | Network and BSR rate limits on every generation; versions pinned only by name |
| D. protoc from the system | Common | Not pinned; one more thing to install on every machine and in CI |

Cost: the static linux/amd64 binary grows from 30.3 MB to 31.0 MB (+0.7 MB, +2.3%; 30,265,504 to
30,970,016 bytes, `just build`). One new module, `connectrpc.com/connect/v2` (Apache-2.0);
`google.golang.org/protobuf` was already linked.

## Web panel (#132)

`lotsman web` runs as the system user `lotsman-web` (unit `deploy/lotsman-web.service`: no
capabilities, `ProtectSystem=strict`, `StateDirectory=lotsman-web`). Its primary group is
`lotsman-web`, which is what lets it connect to the control socket; it cannot read `lotsman.yaml`
or `lotsman.db`. It listens on loopback behind the operator's TLS reverse proxy.

```
browser ──https──▶ reverse proxy ──http──▶ lotsman web ──Connect, unix socket──▶ lotsman serve
                                           scopes, origin,          (trusts its peer)
                                           passkeys, sessions,
                                           links (#134), UI
```

- Forwarding: `/api/<procedure>` goes to `<procedure>` on the socket through
  `httputil.ReverseProxy` over a unix-socket transport, with `FlushInterval: -1` so each stream
  message is passed on at once. The panel forwards bytes, not messages: it needs no code per RPC,
  and the daemon stays the only place that decodes and validates them. The scope table
  (`internal/web.Scopes`) is keyed by procedure name; a test compares it with the descriptors, so
  a new RPC without a scope fails CI, and a procedure missing from the table is refused at run time.
- Scopes: operator (every service but `UserSelfService`), user (`UserSelfService`), internal
  (`UserSelfService.ResolveLink`: the panel resolves links itself; a browser never reaches it) and
  public (none yet). An `Authenticator` interface decides operator and user: `OperatorAuth`
  (#133, below) checks operator sessions, and `WithLinks` adds users by their links (see
  [User links](#user-links-134)). There is no bypass flag: integration tests replace the
  authenticator inside their own test binary.
- What reaches the daemon: only the RPC protocol headers (`Content-Type`, `Content-Encoding`,
  `Accept-Encoding`, `Te`, `Connect-*`, `Grpc-*`, `X-Grpc-Web`). Cookies, credentials, forwarded
  addresses and any `Lotsman-*` header from the browser are dropped; for user-scope calls the panel
  then sets `Lotsman-Account` to the account generation it resolved. An allowlist keeps future
  trusted headers from being forwarded by default.
- Browser checks: API and `/auth/` calls and every non-GET/HEAD request need `Origin` equal to `public_url`'s
  origin; `Host` is never used, so DNS rebinding and a spoofed `Host` get nowhere. Plain page loads
  carry no `Origin` and serve only the public UI. `X-Forwarded-For` is read only when the peer is in
  `trusted_proxies`, walking back from the last hop to the first untrusted address; the result is
  in the request context for rate limits (#133, #134) and logs. Every response carries a
  `default-src 'self'` CSP with nothing inline and `frame-ancestors 'none'`, `X-Frame-Options:
  DENY`, `Referrer-Policy: no-referrer`, `nosniff` and `Cross-Origin-Opener-Policy: same-origin`;
  API responses are `no-store`.
- Limits: only POST reaches the API (no RPC is marked idempotent, so Connect never uses GET); a
  request body is read whole, at most 64 KiB within 10 s, before forwarding (the API has no client
  streams). The server has `ReadHeaderTimeout` 10 s and `IdleTimeout` 2 min but no `ReadTimeout`
  or `WriteTimeout`: on HTTP/1 either would end long-running `Watch` streams, so the body read and
  each static file write get their own deadlines instead.
- UI: `internal/web/dist` is embedded with `//go:embed all:dist`; git tracks only its `.gitkeep`.
  Without `index.html` every page is a placeholder generated in Go, so `go build` needs no Node.
  An existing file is served as is (`assets/` with a one-year immutable cache, as Vite hashes those
  names); any other path without an extension gets `index.html` (`no-cache`), so client routes such
  as `/u` load the app; a missing path with an extension is a 404 rather than HTML in place
  of a script.
- State: `web.db` (SQLite, `0600`) in the state directory: the `passkeys`, `sessions` and
  `enrollments` tables of #133. A database from a newer panel is refused rather than misread.

| Option | For | Against |
|---|---|---|
| **A. Reverse proxy of the HTTP stream (chosen)** | No code per RPC; protocol-agnostic (Connect, gRPC-Web); the daemon's errors and streams pass through unchanged | The panel cannot filter inside messages; the daemon must enforce per-user limits, as #134 plans anyway |
| B. Re-implementing each service as a Connect client of the daemon | Could reshape or filter responses in the panel | One handler per RPC, written twice; a second place to validate; stream plumbing per RPC |

| Config option | For | Against |
|---|---|---|
| **A. `/etc/lotsman/web.yaml`, `0640 root:lotsman-web` (chosen)** | The panel sees only its own settings; same format and strict parsing as `lotsman.yaml`; room for #133's session settings | A second file to install |
| B. A `web:` section in `lotsman.yaml`, given to the panel with systemd `LoadCredential=` | One file | The panel would read the daemon's whole config, which is root's alone on purpose; couples the two parsers |
| C. Flags in the unit | No file | Lists such as `trusted_proxies` in a command line; every setting change edits the unit |

Cost: the static linux/amd64 binary grows by about 0.2 MB (30,982,304 to 31,174,816 bytes, +0.6%,
without a built UI). No new module: `net/http/httputil`, `embed` and the already linked
`modernc.org/sqlite` and `connectrpc.com/connect/v2`.

## Operator sign-in (#133)

Operators sign in to the panel with passkeys (WebAuthn, `github.com/go-webauthn/webauthn`), and the
panel keeps their sessions in `web.db`. It is the panel's own concern: the endpoints are small JSON
handlers under `/auth/`, not `lotsman.v1`, and the daemon never sees an operator.

- Identity: every passkey is an operator of its own, with a random 32-byte WebAuthn user handle
  and the name given at enrollment; all are equal. The RP ID is `public_url`'s host and the only
  accepted origin is its origin, never `Host`; an IP address is refused at config load, as browsers
  refuse it as an RP ID. Credentials are discoverable (sign-in needs no user name), user
  verification is required at registration and at every sign-in, and attestation is `none`, so any
  authenticator works and no vendor list is kept. The library's credential record is stored as
  JSON with the credential ID and user handle as columns; each sign-in stores the new signature
  counter, and a counter that goes back (a cloned key) refuses the sign-in.
- Enrollment: `lotsman web enroll` (on the host, as root or `lotsman-web`; it writes `web.db`
  directly and hands files it creates to the state directory's owner) or an operator in the console
  issues a token: 256 random bits, SHA-256 in `enrollments`, 15 minutes, single use. The link is
  `<public_url>/enroll#<token>`: the fragment never leaves the browser, so proxies and logs never
  see it. The token is checked when the ceremony begins (unknown `404`, used or expired `410`) and
  spent in the same transaction that stores the passkey, so of two ceremonies begun with one link
  only the first to finish gets in. Enrolling signs the browser in.
- Ceremonies: the WebAuthn session data of a begun ceremony stays in memory, keyed by its
  challenge, for 5 minutes, at most 1024 at once. The finish request is matched by the challenge
  inside the signed client data, so no extra ID or cookie ties the two requests; a ceremony is
  taken once, whether it then passes or not, so a replayed response finds nothing. A restart drops
  open ceremonies; the browser starts again.
- Sessions: a 256-bit random ID in `__Host-lotsman-session` (`HttpOnly; Secure; SameSite=Strict;
  Path=/`, Max-Age 12 h); `sessions` keeps its SHA-256, the passkey, and when it was created and
  last used. It ends after 1 h idle or 12 h in all, on logout, and with its passkey (`ON DELETE
  CASCADE`). A request refreshes the last use at most once a minute. `Authenticator.Operator`
  looks the session up on every operator RPC. Operator `Watch` streams revalidate every 30 s, with
  a 5 s lookup deadline, without refreshing last use. Signing in ends the browser's previous
  session; expired rows are deleted on ordinary lookup and at sign-in.
- Rate limit: a token bucket per client address (`ClientAddr`, so `trusted_proxies` applies; an
  IPv6 /64 is one client): 10 ceremony begins, sign-in and enrollment alike, then one per 30 s.
  Only begins count, since a finish needs a begun ceremony. At most 10,000 clients are remembered.
  At capacity a new client waits for a tracked bucket to refill.
- Endpoints, all `POST` with a JSON body: `session` (whether signed in, and as which passkey; signed
  out is a `200`, so a page that asks logs no error), `login/begin|finish`, `enroll/begin|finish`,
  `logout`, and, for a signed-in operator, `passkeys`, `passkeys/revoke` and `enrollments` (issue a
  link). Responses are `no-store`.
- CSRF: no extra token. A forged cross-site request needs three things to fail open, and each holds
  alone: the session cookie is `SameSite=Strict`, so a request started by another site carries no
  session; every `/auth/` and `/api/` request must carry `Origin` equal to `public_url`'s, which
  browsers set on every POST and a page cannot forge; and the bodies must be `application/json`
  (Connect's `application/proto` or `application/json` on `/api/`), which no HTML form can send and
  which needs a CORS preflight the panel never grants. A GET changes nothing: there are no GET
  endpoints under `/auth/` or `/api/`. Sign-in itself cannot be forged across sites, as the
  browser binds the WebAuthn response to the page's origin and the panel checks it.

| Library option | For | Against |
|---|---|---|
| **A. `go-webauthn/webauthn` v0.18.2 (chosen)** | The maintained Go RP library (Authelia and Gitea use it); full ceremony checks (origin, RP ID hash, flags, counter, backup flags); passkey (discoverable) login built in | Heavy: 9 new modules (CBOR, MessagePack, TPM, JWT and metadata-service support) for formats we never request; +2.5 MB binary |
| B. Our own verifier for `none` attestation and ES256/EdDSA/RS256 | A few hundred lines and a CBOR decoder; far smaller binary | Security-critical parsing to write and keep right; the spec's corner cases (flags, extensions, counters) are ours to get right |
| C. A wrapper such as `egregors/passkey` | Ready HTTP handlers | Still go-webauthn underneath, plus its own session and storage model that fits web.db badly |

| Ceremony state option | For | Against |
|---|---|---|
| **A. In memory, keyed by challenge (chosen)** | Nothing to clean up; a replay finds nothing; no cookie or ID round trip | Lost on restart (the browser retries) and per process (the panel is one process) |
| B. A table in `web.db` | Survives restarts | Rows and writes for every attempt, unauthenticated, so the rate limit then also guards the disk |
| C. A signed cookie | Stateless | Single use needs server state anyway; a key to manage |

Frontend: `web/src/api/webauthn.ts` converts the JSON options and credentials by hand (base64url)
instead of `PublicKeyCredential.parseCreationOptionsFromJSON` and `toJSON`, which older Safari and
Firefox lack, and instead of a dependency such as `@simplewebauthn/browser` for 60 lines. Pages:
`/login`, `/enroll#<token>`, `/admin/passkeys`; the console checks `/auth/session` before it
renders, and an operator RPC answering `unauthenticated` sends the browser to `/login?next=…`
(only `/admin` paths are returned to). In the fake mode (`VITE_FAKE_API=1`) `src/api/fakeAuth.ts`
answers `/auth/` in memory with real `navigator.credentials` prompts, checking the client data
but not signatures, so the Playwright tests drive Chromium's virtual authenticator through the same
code; it starts signed in as `dev` and accepts the enrollment token `dev` once.

Cost: the static linux/amd64 binary grows by 2.5 MB (31,236,256 to 33,751,200 bytes, +8.1%,
without a built UI). New modules: `github.com/go-webauthn/webauthn` (BSD-3-Clause) and its
`go-webauthn/x`, `fxamacker/cbor/v2`, `x448/float16`, `tinylib/msgp`, `philhofer/fwd`,
`google/go-tpm`, `golang-jwt/jwt/v5`, `go-viper/mapstructure/v2`. No new standard-library package.

## User links (#134)

A user reaches their page through a secret link, `<public_url>/u#<token>`, which grants their
configs and changes to their devices, so it is handled like a private key. The token is in the
fragment, as in the operators' enrollment link: browsers never send a fragment, so the token
reaches neither the reverse proxy's access log nor the panel with the page request.

- Store: `user_links(user, token_hash, created, revoked)`, the store's migration after the history
  tables. A token is 32 random bytes in unpadded base64url (43 characters); only its SHA-256 is
  kept, and the token is shown once, on issue. Issuing rotates: the user's live row is revoked and a
  new one added in one transaction, so a user has at most one live link (a partial unique index
  enforces it). Revoked rows stay as a record. Removing the user removes their links (`ON DELETE
  CASCADE`), so a name reused later inherits nothing. `lotsman user link NAME [-url URL] [-revoke]`
  and `UserService.IssueLink`/`RevokeLink` are the two ways in; both use the same store calls.
- Browser to panel: the page (route `/u`) takes the token from `location.hash`, keeps it in
  memory only (no storage; it stays in the address bar, as the link is a bookmark) and sends it on
  every call as `Authorization: Bearer <token>`. A missing or malformed token shows a message and
  calls nothing. The panel's `Links` authenticator resolves it with
  `UserSelfService.ResolveLink` (internal scope) and sets `Lotsman-Account`; the header allowlist
  drops `Authorization` and any browser `Lotsman-*`. The account generation is the digest of its
  first issued link. Rotation retains that row and deletion removes it. A resolved generation is
  cached for 30 s, keyed by the bearer token's SHA-256 (at most 1024 entries). A failed resolution
  drops the entry. A user call that is
  still running, a Watch stream, re-checks its link every 30 s and is cancelled once it no longer
  resolves, so revoking also ends open streams within a minute. Failed resolutions count per
  client address (an IPv6 `/64`): 10 at once, then one every 6 s. The limiter tracks at most 1024
  addresses and defers new uncached clients at capacity until a bucket refills. Past the limit the panel refuses
  (`resource_exhausted`) without asking the daemon. With 256-bit tokens this protects the daemon from
  load, not the tokens from guessing. A malformed token never reaches the daemon; a daemon that does
  not answer is `unavailable` and counts as no failure.
- Daemon: `UserSelfService` verifies the `Lotsman-Account` generation against the store. A missing,
  repeated or unknown generation is `unauthenticated`. Device access uses that account's snapshot
  and non-reused device IDs. Another user's peer is `not_found` with the same message as a
  missing one, never `permission_denied`, so a `peer_id` does not reveal whether it exists.
  `AddDevice` enforces `users.max_devices` (default 5; `0` refuses every addition with
  `permission_denied`) and a per-user token bucket of 10 additions, then one every 6 minutes; the
  count and the add happen under one lock. `AddDevice` and `SetRoute` apply the user's
  [rights](#routes-and-rights-161): without `edit_routes` a route is `permission_denied` (an
  `AddDevice` without one gets the default route), without `show_providers` a route naming
  providers is `invalid_argument`, and the route must fit the user's exits. Mutations go through
  `Daemon.AddPeer`, `SetRoute`, `RemovePeer` and `RemoveUser`: the store calls the CLI makes, then
  a reconcile in place of the CLI's SIGUSR1, so a new device can connect, or a rerouted one has
  moved, when the call returns. Before the daemon's first round they wake the round instead.
  Configs are `ClientConfig`, as `device show` prints them. Names from the API must be printable
  UTF-8 of at most 64 bytes, and a user's has no `/` (the CLI's `USER/DEVICE`).
- The user's `Watch` is the operator's snapshot narrowed: the user's own peers, and their allowed
  exits (`policy.Allows`) plus any upstream a peer of theirs is still routed through, as briefly
  after their exits change. Other users' peers make up an upstream's `routed`, `active` and
  `traffic`, so those stay unset; `total` is the sum of the user's peers. Without `show_providers`
  every upstream's `provider` is empty, and `Get` drops the providers of routes the operator gave
  them. The user is read again for every snapshot, so changed rights apply to the next one; the
  stream ends with `unauthenticated` once the user is removed.
- History: `UpstreamHistory` serves the upstreams that `Watch` shows (the same `userUpstreams`
  over the daemon's status and the user's exits) with `up_ratio` and `latency` only, as an
  upstream's bytes are every user's traffic; `PeerHistory` serves the user's own peers. Both take
  `HistoryService`'s request checks and error mapping (`historyRange`, `historyResponse`) and ask
  the daemon before checking the name, so any name the user may not see fails exactly as a missing
  one: `not_found` with the same message, and `invalid_argument` first for a bad range.
- Tokens are never logged, and no error repeats one: the daemon does not log requests, and the
  panel's messages name the client address only.

| Browser credential option | For | Against |
|---|---|---|
| **A. `Authorization: Bearer` from the page's address (chosen)** | The link stays a bookmark with no sign-in step; no other site can make a browser send the header, so there is nothing to forge (CSRF); apart from operators' cookies | The token is in the address bar and the browser's history, as with any bookmarkable secret link |
| B. Exchange the link for a session cookie | The address could drop the token after the first load | A sign-in step and session state in `web.db`; cookies ride along on cross-site requests, so CSRF defences are needed; mixes with operator sessions |

| Token place option | For | Against |
|---|---|---|
| **A. Fragment, `/u#<token>` (chosen)** | Browsers never send it, so it stays out of proxy access logs and the page request; the same as the enrollment link | Only the page's script can read it, which it must anyway to send the header |
| B. Path, `/u/<token>` | Readable by the server, if it ever needed that | Every page load writes the token to the reverse proxy's access log unless the operator excludes the path |

| Limit option | For | Against |
|---|---|---|
| **A. In the daemon (chosen)** | One place validates everything, whatever the client; the limit holds if the panel is replaced | Kept in memory, so a daemon restart refills the buckets |
| B. In the panel | The panel already sees every browser call | The panel forwards bytes and cannot see what a call adds; the daemon would trust a limit it cannot check |

## Traffic counters (#129)

`StatusService.Watch` carries each peer's and each upstream's bytes since the daemon started and
their rates, plus a gateway total. Directions are from the client's side: down is towards the
client.

- Peers: the downstream device's per-peer counters, from the same UAPI dump that `Status` and the
  metrics read. They count the tunnel's packets as sent and received, so encrypted, with AWG's
  overhead.
- Upstreams, every kind: the kernel's counters of the upstream's TUN, `lm-up-<name>`, read over
  netlink (`traffic.InterfaceCounters`). The kernel transmits into the TUN what the clients send
  (up) and receives from it what the AWG device or proxy stack writes back (down). Netlink, not
  `/sys/class/net`, because sysfs shows the network namespace it was mounted in, not the daemon's.
  The counts include the upstream's health probes: DNS and handshake probes are a few hundred
  bytes a round, a transfer probe (#87) shows as a burst.
- Total: every peer's bytes, peers removed since included; its rates are the current peers' sum.

| Option for upstreams | For | Against |
|---|---|---|
| **A. The kernel's counters of the upstream's TUN (chosen)** | One meaning for every kind, so AWG and proxy upstreams compare; the daemon holds the TUN, so the counters survive a helper's crash; no change to the helper protocol and no helper request every second | Counts probes; IP bytes, not the provider's wire bytes |
| B. Byte counters in the helper's relay, over the `stats` request | Exactly what the flows carried | A helper request per upstream every second, which waits up to 2 s for a stuck helper; counters restart with each helper; payload bytes, unlike AWG; a protocol change |
| C. The provider peer's counters for AWG (as the metrics), B for proxies | Reuses an existing source for AWG | Two meanings of bytes side by side in one table |

The helper still reports only flow counts; nothing in it changed.

**Sampler.** `internal/traffic` holds the logic behind a `Source` interface (`Daemon.Counters`
in production, a fake in tests). One sampler per daemon reads the counters each second
(`TrafficInterval`). `Run` starts it and stops it before closing the devices. The sampler reads
the downstream device outside the daemon mutex and publishes the peer counters and handshakes
for status and metrics. Watches combine that sample with current routes and account data.
The number of downstream device reads stays the same as viewers connect. A traffic series'
total is the sum of the deltas between readings:

- the first reading of a series counts in full: the daemon creates its devices, so their counters
  start with it, and a peer or upstream added later gained its bytes since the previous sample;
- a counter that goes back restarted (an interface recreated on reload, a peer re-added): what it
  holds is new, and the total keeps growing;
- a series missing from a reading, such as an upstream whose interface is being recreated, leaves
  the snapshot but not the sampler, so it keeps its total when it comes back. Peer rows and
  upstream names are few, so they are never forgotten;
- rates divide by the time since the series' previous reading, on `time.Now`'s monotonic clock, so
  a wall-clock step changes nothing; no elapsed time means no rate rather than a huge one.

A rate is over the daemon's last 1 s sample, whatever the stream's interval. The panel asks for
1 s; a stream at 5 s gets 1 s rates every 5 s, not 5 s averages. A peer or upstream the sampler
has not read yet, such as one added since its last sample, has no `traffic` in the snapshot, and
`total` is unset before the first sample. `lotsman status` is unchanged: it reads the status file
the daemon writes every health round, where a rate would be stale.

**Cost of the original traffic sampler.** Measured in the Linux test container (Docker on an Apple M1 Max, arm64,
`BenchmarkTrafficSample` and `BenchmarkInterfaceCounters`): one sample of a gateway with 50 peers
and two upstreams takes about 0.2 ms, 85 % of it the downstream device's UAPI dump, plus about
0.1 ms per upstream for the netlink read. That is under 0.05 % of one core with a handful of
upstreams. The static linux/amd64 binary grows by 24 KB (30,982,304 to 31,006,880 bytes); no new
module.

## History (#130)

`HistoryService.Upstream` and `.Peer` return an upstream's availability and latency and an upstream's
or peer's traffic over a time range, as samples of a step. The daemon writes them itself, in
`lotsman.db`, so the panel never opens it. Peers are keyed by the store's row id, which
`AUTOINCREMENT` never reuses (migration 4); the API name is `p_<id>` (`control.PeerID`).

**Writer.** `internal/history`: a `Recorder` (pure: time and readings in, finished minutes out) behind
a `Writer` that reads the daemon once a second, next to the traffic sampler: the upstreams' health
(`Daemon.UpstreamHealth`) and the sampler's latest totals (`Daemon.Traffic`). Each reading adds
to the current wall-clock minute; the first reading of the next minute makes the writer store the
finished one, in one transaction (`Store.AddSamples`): about 55 small rows for 5 upstreams and 50 peers.

- Bytes are the growth of the sampler's totals between readings, summed, so they are bytes per
  minute, not counters, and a skipped or doubled reading loses nothing. The first sample the
  recorder sees is a baseline, not traffic, so a recorder started against totals that already
  held bytes does not show them as one minute's spike; a daemon restart starts the sampler and the
  recorder from zero together. A series that first appears later counts in full, as in the
  sampler. A total that goes back counts as a restart (no unsigned underflow). A series missing
  from a sample, such as an upstream whose interface is recreated, keeps its baseline and
  returns with a plain delta; a removed peer's bytes up to its last reading are in the minute it
  left.
- Every upstream the daemon runs and every peer in the sample gets a row each minute, idle or
  not, so a missing minute means the daemon was not running. The minute being folded when the
  daemon stops is not written; a restart loses under a minute. A failed write loses its minute
  and is logged.
- `up_ratio` is the share of the minute's readings that found the upstream up, and the latency
  the mean of the latest probe time over those. **Degraded counts as not up** (as does unknown,
  until the first probe): a degraded upstream handshakes but carries nothing, which the transfer
  probe exists to catch, and calling it up would hide the outages users feel. The alternative,
  counting it as up, matches the tracker's `State` but turns the chart green exactly when it is
  not. A reading is a second, so ratios are exact to 1/60.
- `lotsman_upstream_up`'s own definition is unchanged; only the history uses this one.

**Schema** (migration 5): `upstream_samples(upstream, ts, up_ratio, rtt_ms, down_bytes, up_bytes)`
and `peer_samples(peer_id, ts, down_bytes, up_bytes)` for minutes, and the same two with
`_hour_` in the name (`upstream_hour_samples`, `peer_hour_samples`) for hours; `ts` is the unix
second a period starts at; `rtt_ms` is NULL when the upstream was never up in the period. Every
table is `WITHOUT ROWID` with the primary key `(series, ts)`, so a range of one series is one
contiguous scan and no second index is kept.

| Option | For | Against |
|---|---|---|
| **A. A table per resolution (chosen)** | No resolution column in every row; retention and the fold are whole-table range deletes; a query reads minute and hour rows in one `UNION ALL` without caring which is which | Four tables, two copies of each statement |
| B. One table with a `res` column in the key | Two tables, one set of statements | A byte in every row; the fold updates a table it also reads; every query needs `res` in its filter |
| C. Dense peer rows (chosen) against rows only where there was traffic | A gap always means "daemon not running"; the client never guesses whether a missing minute was idle | About 50 rows a minute of zeros while peers are offline: tens of MB over 90 days (see below); a sparse table would be smaller |
| D. `up_ratio` as seconds up and seconds seen | Exact weighting of partial minutes | Two columns, and the fold and the query need both; partial minutes are a restart's first and last |

**Compaction.** `Store.Compact`, run at start and then hourly by the writer: in one transaction,
minute rows that started before `floor_hour(now − minute_retention)` fold into hour rows (bytes
add, `up_ratio` and latency average) and are deleted, and hour rows that started before
`now − hour_retention` are deleted. Whole hours only, so no hour is ever half minutes and half
folded, and a query that mixes both counts every minute once. A second run finds nothing to do, and a
crash leaves either the old rows or the new ones. A minute that turns up after its hour was folded
(a clock step) merges into the hour row, adding the bytes and averaging the ratios. The retention is
read at each run, so a reload applies. A removed peer's rows are not deleted with it; they age
out, and are not served (the peer is unknown to `Peer`).

**Queries.** `history.Resolve` plans a range at `now`: the finest step kept is one minute while the
range starts within `minute_retention` of now, and an hour otherwise (so a range that reaches
past it is hours throughout, including the recent part, summed from minute rows). The step the
client asks for is rounded up to a multiple of that, and again until the range fits in 2000
samples; `from` and `to` widen to whole steps, so every sample covers a full step, and `to` unset
is now. `from` unset, `to` not after `from` or a negative step is `InvalidArgument`
(`history.ErrRange`); an upstream the daemon does not run or a peer the store does not have is
`NotFound`, as is a name that is no `p_<digits>`. A step sums the bytes and takes the mean of the
up ratio and latency over the rows in it, an hour row weighing sixty minutes. A step without a
row is left out of the response. The current minute is not stored yet, so a chart's last point
is up to a minute and a bit old.

The query is a Go API, `Daemon.UpstreamHistory(name, history.Range)` and `Daemon.PeerHistory(id,
history.Range)`; the handlers in `internal/control/history.go` only map it, and the user-scoped
history RPCs of #134 call the same two and then check that the user may see the name.

**Cost.** Measured on an Apple M1 Max with a throwaway test, 90 days of 5 upstreams and 50 peers (random byte
counts of the size a busy peer moves, so the integers are not shorter than in practice), filled
a minute at a time with hourly compactions: 14.4 MiB of live pages (3,681 pages of 4 KiB; 1.3 MiB
upstream minutes, 0.3 MiB upstream hours, 10.5 MiB peer minutes, 2.2 MiB peer hours), 18.9 MiB on
disk counting the WAL before its checkpoint. That is about 21 bytes a peer minute row and 22 a peer
hour row. A peer's week by minute (1,680 samples after the 2000 cap's step of 6 min) takes 7 ms to
query, a day by the minute 2 ms, 90 days by 2 h 7 ms. A compaction that folds an hour averaged
107 ms (up to 0.7 s) and one with nothing to fold, which is the scan of the minute tables, 73 ms:
an hourly cost of about 0.003 % of a core on that machine, and the minute writer waits behind it for
at most that long. A 1 vCPU VPS is slower by a small factor, not by an order of magnitude. A
minute's transaction is about 55 rows; the writer's own work is a map update per series per
second.

## Open items

- [x] The official Amnezia client (macOS) connects to a Lotsman downstream device on a real host
      and exits through a provider AmneziaWG upstream (2026-09-17).
- [x] Throughput measured (below).

## Throughput (2026-09-17)

Host: VPS, 2 vCPU Xeon E5-2630 v4 @ 2.2 GHz, Debian 13, one AmneziaWG provider upstream.
Client: macOS with the Amnezia app over a residential line. `iperf3 -P 4`, 8 s; HTTPS via Cloudflare
speed endpoints, 50 MB.

| Leg | Down | Up |
|---|---|---|
| A. Client → host directly, no VPN (`iperf3`) | 78 Mbit/s | 331 Mbit/s |
| B. Client → host through the Lotsman tunnel, one encapsulation (`iperf3` to `lm0`) | 46 Mbit/s | 133 Mbit/s |
| C. Client → internet through the whole chain (HTTPS) | 11 Mbit/s | 66 Mbit/s |
| Host → internet through the provider upstream only (HTTPS, source bound to the tunnel address) | 17 Mbit/s | 82 Mbit/s |
| Host → internet directly (HTTPS) | 594 Mbit/s | — |

Reading: the provider leg is the bottleneck (17 Mbit/s down through the provider against 594 direct
from the same host); Lotsman adds no measurable limit on top of it. The daemon peaked at 4 % of one
core during the tests, so userspace double encryption is far from being the constraint at these
rates. Leg A shows the residential line itself caps downloads below 80 Mbit/s. Client MTU in this
setup was 1260 at the time of measurement.
