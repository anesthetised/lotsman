package daemon

import (
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/history"
	"github.com/anesthetised/lotsman/internal/store"
)

func reasons(t *testing.T, h *harness, id int64) []store.RouteChange {
	t.Helper()
	got, err := h.d.RouteChanges(id, history.Range{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The daemon logs each device's first placement and every change of exit
// with its cause: here nl going down moves one device to de and blocks the
// other, and nl coming back returns them.
func TestRouteChangesAreLoggedWithTheirCause(t *testing.T) {
	h := newHarness(t)
	h.st.CreateUser("alice")
	nlPeer, _ := h.st.AddPeer("alice", "nl", nlRoute, h.cfg.Subnet)
	euPeer, _ := h.st.AddPeer("alice", "eu", euRoute, h.cfg.Subnet)
	h.run(t)
	<-h.d.Ready()

	h.setHealthy("lm-up-nl", false)
	eventually(t, "eu fails over and nl is blocked", func() bool { return len(reasons(t, h, euPeer.ID)) == 2 && len(reasons(t, h, nlPeer.ID)) == 2 })
	h.setHealthy("lm-up-nl", true)
	eventually(t, "both return to nl", func() bool { return len(reasons(t, h, euPeer.ID)) == 3 && len(reasons(t, h, nlPeer.ID)) == 3 })

	type step struct {
		from, to string
		reason   store.RouteReason
	}
	shape := func(cs []store.RouteChange) []step {
		var out []step
		for _, c := range cs {
			out = append(out, step{c.From, c.To, c.Reason})
		}
		return out
	}
	wantEU := []step{{"", "nl", store.RouteInitial}, {"nl", "de", store.RouteExitDown}, {"de", "nl", store.RouteBetter}}
	if got := shape(reasons(t, h, euPeer.ID)); !equalSteps(got, wantEU) {
		t.Errorf("eu changes = %+v, want %+v", got, wantEU)
	}
	wantNL := []step{{"", "nl", store.RouteInitial}, {"nl", "", store.RouteExitDown}, {"", "nl", store.RouteAvailable}}
	if got := shape(reasons(t, h, nlPeer.ID)); !equalSteps(got, wantNL) {
		t.Errorf("nl changes = %+v, want %+v", got, wantNL)
	}
}

func equalSteps[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A changed route is the cause, not the health of the exit it leaves.
func TestRouteChangeByTheOperatorIsLoggedAsSuch(t *testing.T) {
	h := newHarness(t)
	h.st.CreateUser("alice")
	p, _ := h.st.AddPeer("alice", "phone", nlRoute, h.cfg.Subnet)
	h.run(t)
	<-h.d.Ready()
	if _, err := h.d.SetRoute("alice", "phone", route("DE")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the change is logged", func() bool { return len(reasons(t, h, p.ID)) == 2 })
	if c := reasons(t, h, p.ID)[1]; c.From != "nl" || c.To != "de" || c.Reason != store.RouteChanged {
		t.Errorf("change = %+v, want nl → de for the route", c)
	}
}

func TestRouteChangesOfAnUnknownDevice(t *testing.T) {
	h := newHarness(t)
	if _, err := h.d.RouteChanges(999, history.Range{From: time.Now().Add(-time.Hour)}); err != store.ErrNotFound {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}
