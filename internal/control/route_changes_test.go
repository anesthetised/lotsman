package control

import (
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	lotsmanv1 "github.com/anesthetised/lotsman/api/lotsman/v1"
	"github.com/anesthetised/lotsman/internal/control/controltest"
	"github.com/anesthetised/lotsman/internal/daemon"
	"github.com/anesthetised/lotsman/internal/history"
	"github.com/anesthetised/lotsman/internal/policy"
	"github.com/anesthetised/lotsman/internal/store"
)

func TestRouteChangesMapTheRequestAndTheResponse(t *testing.T) {
	f := &fakeHistory{changes: []store.RouteChange{
		{PeerID: 7, Time: t0, To: "nl", Reason: store.RouteInitial},
		{PeerID: 7, Time: t0.Add(time.Minute), From: "nl", To: "", Reason: store.RouteExitDown},
	}}
	client := historyClient(f)
	got, err := client.RouteChanges(t.Context(), &lotsmanv1.RouteChangesRequest{PeerId: "p_7", From: timestamppb.New(t0), To: timestamppb.New(t1)})
	if err != nil {
		t.Fatal(err)
	}
	want := &lotsmanv1.RouteChangesResponse{Changes: []*lotsmanv1.RouteChange{
		{Time: timestamppb.New(t0), ToUpstream: "nl", Reason: lotsmanv1.RouteChangeReason_ROUTE_CHANGE_REASON_INITIAL},
		{Time: timestamppb.New(t0.Add(time.Minute)), FromUpstream: "nl", Reason: lotsmanv1.RouteChangeReason_ROUTE_CHANGE_REASON_EXIT_DOWN},
	}}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("response (-want +got):\n%s", diff)
	}
	if f.name != "p_7" || !f.got.From.Equal(t0) || !f.got.To.Equal(t1) {
		t.Errorf("asked %q %+v", f.name, f.got)
	}

	for _, c := range []struct {
		req  *lotsmanv1.RouteChangesRequest
		err  error
		code connect.Code
	}{
		{&lotsmanv1.RouteChangesRequest{}, nil, connect.CodeInvalidArgument},
		{&lotsmanv1.RouteChangesRequest{PeerId: "alice"}, nil, connect.CodeNotFound},
		{&lotsmanv1.RouteChangesRequest{PeerId: "p_7"}, store.ErrNotFound, connect.CodeNotFound},
		{&lotsmanv1.RouteChangesRequest{PeerId: "p_7"}, history.ErrRange, connect.CodeInvalidArgument},
	} {
		_, err := historyClient(&fakeHistory{err: c.err}).RouteChanges(t.Context(), c.req)
		if connect.CodeOf(err) != c.code {
			t.Errorf("%v with %v: %v, want %v", c.req, c.err, err, c.code)
		}
	}
}

// A device's online share reaches the API only where it is known.
func TestPeerHistoryCarriesTheOnlineShare(t *testing.T) {
	f := &fakeHistory{res: history.Result{Step: time.Minute, Samples: []store.Sample{
		{Time: t0, Down: 5, Online: 0.5, OnlineKnown: true},
		{Time: t0.Add(time.Minute), Down: 5},
	}}}
	got, err := historyClient(f).Peer(t.Context(), &lotsmanv1.HistoryRequest{Name: "p_1", From: timestamppb.New(t0)})
	if err != nil {
		t.Fatal(err)
	}
	half := float32(0.5)
	want := &lotsmanv1.HistoryResponse{Step: durationpb.New(time.Minute), Samples: []*lotsmanv1.Sample{
		{Time: timestamppb.New(t0), DownBytes: 5, Online: &half},
		{Time: timestamppb.New(t0.Add(time.Minute)), DownBytes: 5},
	}}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("response (-want +got):\n%s", diff)
	}
}

// A user reads the changes of their own devices only; another user's device
// fails as a missing one does.
func TestUserSelfRouteChanges(t *testing.T) {
	users := controltest.NewUsers(t)
	alices, _ := users.St.AddUserPeer("alice", "phone", policy.DefaultRoute(), controltest.Subnet)
	bobs, _ := users.St.AddUserPeer("bob", "phone", policy.DefaultRoute(), controltest.Subnet)
	src := newUserSource(users, daemon.Status{})
	f := &fakeHistory{changes: []store.RouteChange{{PeerID: alices.ID, Time: t0, To: "nl", Reason: store.RouteInitial}}}
	src.HistorySource = f
	_, self := userClients(src)
	alice := linkedContext(t, users, "alice")

	got, err := self.RouteChanges(alice, &lotsmanv1.RouteChangesRequest{PeerId: PeerID(alices.ID), From: timestamppb.New(t0)})
	if err != nil || len(got.GetChanges()) != 1 || got.Changes[0].ToUpstream != "nl" {
		t.Errorf("own device: %v, %v", got, err)
	}
	_, err = self.RouteChanges(alice, &lotsmanv1.RouteChangesRequest{PeerId: PeerID(bobs.ID), From: timestamppb.New(t0)})
	wantCode(t, "another user's device", err, connect.CodeNotFound)
}
