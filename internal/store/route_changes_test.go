package store

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/anesthetised/lotsman/internal/policy"
)

func TestRouteChangesInARangeStartWithTheStateBefore(t *testing.T) {
	s := open(t)
	for _, c := range []RouteChange{
		{PeerID: 1, Time: at(0, 10), To: "nl", Reason: RouteInitial},
		{PeerID: 1, Time: at(1, 5), From: "nl", To: "de", Reason: RouteExitDown},
		{PeerID: 2, Time: at(1, 6), To: "nl", Reason: RouteInitial},
		{PeerID: 1, Time: at(1, 20), From: "de", To: "nl", Reason: RouteBetter},
		{PeerID: 1, Time: at(2, 0), From: "nl", Reason: RouteExitDown},
	} {
		if err := s.AddRouteChange(c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RouteChanges(1, at(1, 0), at(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	want := []RouteChange{
		{PeerID: 1, Time: at(0, 10), To: "nl", Reason: RouteInitial},
		{PeerID: 1, Time: at(1, 5), From: "nl", To: "de", Reason: RouteExitDown},
		{PeerID: 1, Time: at(1, 20), From: "de", To: "nl", Reason: RouteBetter},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
	if got, _ := s.RouteChanges(3, at(0, 0), at(3, 0)); len(got) != 0 {
		t.Errorf("a device without changes has %v", got)
	}
}

// Expiry keeps each device's latest change, so its exit stays known, and
// drops everything of a device that is gone.
func TestRouteChangesExpireButKeepEachDevicesLatest(t *testing.T) {
	s := open(t)
	if _, err := s.CreateUser("alice"); err != nil {
		t.Fatal(err)
	}
	p, err := s.AddPeer("alice", "phone", policy.DefaultRoute(), subnet)
	if err != nil {
		t.Fatal(err)
	}
	gone := p.ID + 100
	for _, c := range []RouteChange{
		{PeerID: p.ID, Time: at(0, 0), To: "nl", Reason: RouteInitial},
		{PeerID: p.ID, Time: at(0, 30), From: "nl", To: "de", Reason: RouteExitDown},
		{PeerID: gone, Time: at(0, 40), To: "nl", Reason: RouteInitial},
	} {
		if err := s.AddRouteChange(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Compact(at(5, 0), time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	got, _ := s.RouteChanges(p.ID, at(4, 0), at(5, 0))
	if len(got) != 1 || got[0].To != "de" {
		t.Fatalf("after expiry %+v, want only the latest change", got)
	}
	if n := countRows(t, s, "route_changes"); n != 1 {
		t.Fatalf("%d rows left, want the kept device's latest", n)
	}
}

func TestPeerOnlineIsAveragedAndUnknownInOldRows(t *testing.T) {
	s := open(t)
	mustAdd(t, s, at(1, 0), nil, []PeerSample{{PeerID: 4, Down: 1, Online: 1, OnlineKnown: true}})
	mustAdd(t, s, at(1, 1), nil, []PeerSample{{PeerID: 4, Down: 1, Online: 0, OnlineKnown: true}})
	mustAdd(t, s, at(1, 2), nil, []PeerSample{{PeerID: 4, Down: 1}}) // unknown, as rows from before
	got, err := s.PeerSamples(4, at(1, 0), at(1, 4), 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].OnlineKnown || got[0].Online != 0.5 || got[1].OnlineKnown {
		t.Fatalf("samples = %+v", got)
	}
	// Folding into hours keeps the mean.
	if err := s.Compact(at(3, 0), time.Hour, 1000*time.Hour); err != nil {
		t.Fatal(err)
	}
	got, _ = s.PeerSamples(4, at(1, 0), at(2, 0), time.Hour)
	if len(got) != 1 || !got[0].OnlineKnown || got[0].Online != 0.5 {
		t.Fatalf("hour = %+v", got)
	}
}
