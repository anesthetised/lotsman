package daemon

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anesthetised/lotsman/internal/metrics"
)

func TestMetricsPeerVisibility(t *testing.T) {
	for _, tc := range []struct {
		listen   string
		detailed bool
	}{
		{"10.77.0.1:9100", false},
		{"127.0.0.1:9100", true},
		{"[::1]:9100", true},
	} {
		t.Run(tc.listen, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Metrics.Listen = tc.listen
			if _, err := h.st.CreateUser("alice"); err != nil {
				t.Fatal(err)
			}
			peer, err := h.st.AddPeer("alice", "tablet", nlRoute, h.cfg.Subnet)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.st.AddPeer("alice", "laptop", route("FR"), h.cfg.Subnet); err != nil {
				t.Fatal(err)
			}
			h.run(t)
			eventually(t, "tablet routed", func() bool {
				name, _ := h.dp.RouteOf(peer.IP)
				return name == "lm-up-nl"
			})

			rec := httptest.NewRecorder()
			metrics.Handler(Families, h.d.Metrics).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
			body := rec.Body.String()
			for _, series := range []string{
				"lotsman_users_with_devices 1",
				"lotsman_peers 2",
				"lotsman_peers_connected 0",
				"lotsman_peers_blocked 1",
				`lotsman_upstream_clients{upstream="nl"} 1`,
				`lotsman_upstream_up{upstream="nl"} 1`,
			} {
				if !strings.Contains(body, "\n"+series+"\n") {
					t.Errorf("missing aggregate sample %q", series)
				}
			}
			if !tc.detailed {
				for _, private := range []string{"alice", "tablet", "laptop", "user=", "device=", "\nlotsman_peer_"} {
					if strings.Contains(body, private) {
						t.Errorf("aggregate response contains %q", private)
					}
				}
				return
			}
			for _, name := range []string{
				"lotsman_peer_connected", "lotsman_peer_receive_bytes_total", "lotsman_peer_transmit_bytes_total",
				"lotsman_peer_last_handshake_timestamp_seconds", "lotsman_peer_upstream",
			} {
				if !strings.Contains(body, "\n"+name+`{user="alice",device="tablet"`) {
					t.Errorf("missing named sample for %s", name)
				}
			}
		})
	}
}
