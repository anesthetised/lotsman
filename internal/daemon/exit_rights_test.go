package daemon

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/config"
	"github.com/anesthetised/lotsman/internal/dataplane"
	"github.com/anesthetised/lotsman/internal/dataplane/fake"
	"github.com/anesthetised/lotsman/internal/health"
	"github.com/anesthetised/lotsman/internal/store"
)

func TestWithdrawExitWithHealthyReplacement(t *testing.T) {
	for _, test := range []struct {
		name           string
		exits          []string
		moveBeforehand bool
	}{
		{"current exit, previously unrestricted", nil, false},
		{"previous pin, unchanged assignment", []string{"nl", "de"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dp := fake.New()
			d := New(Deps{Dataplane: dp, Config: &config.Config{}, Log: quiet})
			for _, cfg := range []config.Upstream{{Name: "de", Geo: "DE"}, {Name: "nl", Geo: "NL"}} {
				u := &Upstream{Upstream: cfg, Tracker: health.NewTracker(1, 1)}
				u.Tracker.Observe(true, time.Millisecond)
				d.ups = append(d.ups, u)
				dp.Ups = append(dp.Ups, dataplane.Interface{Name: u.InterfaceName()})
				if err := dp.SetAlive(u.InterfaceName(), true); err != nil {
					t.Fatal(err)
				}
			}
			peer := store.Peer{IP: netip.MustParseAddr("192.0.2.2"), Route: route("DE", "NL")}
			if err := d.route(peer, test.exits); err != nil {
				t.Fatal(err)
			}
			if got, _ := dp.RouteOf(peer.IP); got != "lm-up-de" {
				t.Fatalf("initial upstream = %q", got)
			}
			if test.moveBeforehand {
				peer.Route = euRoute
				if err := d.route(peer, test.exits); err != nil {
					t.Fatal(err)
				}
				if !dp.PinnedTo(peer.IP, "lm-up-de") {
					t.Fatal("changing the route preference lost the healthy DE pin")
				}
			}
			exits := []string{"nl"}
			d.dp = &failingUnroute{Dataplane: dp, failures: 2}
			for range 2 {
				if err := d.route(peer, exits); !errors.Is(err, errUnroute) {
					t.Fatalf("pending revocation error = %v, want %v", err, errUnroute)
				}
			}
			d.dp = &flakyDataplane{Dataplane: dp, routeFailures: 1}
			if err := d.route(peer, exits); err == nil {
				t.Fatal("replacement route failure reported success")
			}
			if _, routed := dp.RouteOf(peer.IP); routed || dp.IsAllowed(peer.IP) || dp.PinnedTo(peer.IP, "lm-up-de") {
				t.Fatal("failed replacement left forwarding state after revocation")
			}
			if err := d.route(peer, exits); err != nil {
				t.Fatal(err)
			}
			if got, _ := dp.RouteOf(peer.IP); got != "lm-up-nl" || !dp.IsAllowed(peer.IP) || dp.PinnedTo(peer.IP, "lm-up-de") {
				t.Errorf("after revocation: route %q, allowed %t, forbidden DE pin %t", got, dp.IsAllowed(peer.IP), dp.PinnedTo(peer.IP, "lm-up-de"))
			}
		})
	}
}
