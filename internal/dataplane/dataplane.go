// Package dataplane programs the host so that packets from the downstream
// interface are forwarded through the upstream chosen for each peer.
package dataplane

import (
	"context"
	"net/netip"
)

type Interface struct {
	Name string
	Addr netip.Prefix
}

type Dataplane interface {
	// Setup assigns addresses and MTU, creates a routing table per upstream and
	// installs the firewall rules (NAT, MSS clamp, fail-closed drop). Clients
	// may reach the host itself only for ping to the gateway and, when metrics
	// is valid, the TCP endpoint at that address. Upstream interfaces allow
	// replies to host-initiated flows and related control errors. Setup is idempotent so a
	// restart can reconcile leftovers from a previous run.
	Setup(down Interface, ups []Interface, mtu int, metrics netip.AddrPort) error
	// SetUpstreams makes the set of upstreams equal to ups without touching
	// the firewall table or the routes of upstreams that stay: new ones get a
	// table, route and probe rule, removed ones lose theirs. Peers routed
	// through a removed upstream must be unrouted first. Also applies mtu.
	SetUpstreams(ups []Interface, mtu int) error
	// Route makes new flows from peer leave through the upstream interface
	// with that name (one of the names given to Setup). Flows already open
	// through the peer's previous upstream stay pinned to it while that
	// upstream is alive (see SetAlive), so a move does not reset them.
	Route(peer netip.Addr, upstreamInterface string) error
	// Unroute revokes forwarding, then removes every rule of the peer, pins
	// included. Once revocation succeeds, traffic stays blocked even if rule
	// cleanup fails; callers must retry errors until cleanup completes.
	Unroute(peer netip.Addr) error
	// SetAlive marks whether flows may stay pinned to an upstream. Marking one
	// dead drops every pin to it, so those flows follow their peer's current
	// route instead of a black hole.
	SetAlive(upstreamInterface string, alive bool) error
	// Verify checks that the firewall installed by Setup is still in place
	// and, if another tool removed part of it (such as "nft flush ruleset"),
	// reinstalls that as Setup did and reports repaired. A repaired firewall
	// may admit no peer, so the caller must Route every routed peer again,
	// also when err reports that a later step of the repair failed. It is
	// cheap enough to call every health round between Setup and Teardown.
	Verify() (repaired bool, err error)
	// Watch reports, until ctx is done, changes made by anyone (Lotsman
	// included) that may have removed part of the firewall, so the caller can
	// Verify at once instead of at the next health round. A nil value means
	// "may have changed"; values are coalesced while the caller is busy. A
	// non-nil error means watching failed and changes may have been missed;
	// Watch retries on its own. The channel is closed once ctx is done and
	// everything Watch started has stopped.
	Watch(ctx context.Context) <-chan error
	// Teardown disables downstream and upstream ingress before removing firewall
	// protection, including after a failed Setup. If disabling ingress fails, the
	// firewall stays in place and the caller must retry the error.
	// It is safe to retry, including after the downstream device is closed.
	Teardown() error
}
