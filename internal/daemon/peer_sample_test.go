package daemon

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/awgconf"
	"github.com/anesthetised/lotsman/internal/config"
	"github.com/anesthetised/lotsman/internal/store"
	"github.com/anesthetised/lotsman/internal/tunnel"
)

type samplingDevice struct {
	*tunnel.Device
	read   func() ([]tunnel.PeerStatus, error)
	closed bool
}

func (s *samplingDevice) Peers() ([]tunnel.PeerStatus, error) { return s.read() }
func (s *samplingDevice) Close()                              { s.closed = true }

func TestSharedDownstreamSample(t *testing.T) {
	d := New(Deps{Config: &config.Config{Metrics: config.Metrics{Listen: "127.0.0.1:9100"}}})
	peer := store.Peer{ID: 1, User: "alice", Device: "phone", PublicKey: awgconf.Key{1}, IP: netip.MustParseAddr("10.77.0.2")}
	d.devicePeers[peer.PublicKey] = peer
	d.assignments[peer.IP] = "nl"
	handshake := time.Now().Add(-time.Minute)
	reads, locked := 0, 0
	var readErr error
	dev := &samplingDevice{}
	dev.read = func() ([]tunnel.PeerStatus, error) {
		reads++
		if dev.closed {
			t.Fatal("read after downstream close")
		}
		if d.mu.TryLock() {
			d.mu.Unlock()
		} else {
			locked++
		}
		return []tunnel.PeerStatus{{PublicKey: peer.PublicKey, LastHandshake: handshake, TxBytes: 32, RxBytes: 64}}, readErr
	}
	d.down = dev
	d.sampler.Source = d
	snap := d.sampler.Sample()
	if c := snap.Peers[peer.ID]; c.DownBytes != 32 || c.UpBytes != 64 {
		t.Errorf("traffic = %+v", c)
	}
	for range 4 {
		st := d.Status()
		if len(st.Peers) != 1 || st.Peers[0].LastHandshake != handshake || st.Peers[0].Upstream != d.assignments[peer.IP] {
			t.Fatalf("status = %+v", st.Peers)
		}
		st.Peers[0].User = "changed by a reader"
		if d.Status().Peers[0].User != peer.User {
			t.Fatal("status shared writable peer metadata")
		}
		m := d.daemonMetrics()
		for name, want := range map[string]float64{"lotsman_peers_connected": 1, "lotsman_peer_receive_bytes_total": 64, "lotsman_peer_transmit_bytes_total": 32, "lotsman_peer_last_handshake_timestamp_seconds": float64(handshake.Unix())} {
			if got, ok := metric(m, name); !ok || got != want {
				t.Errorf("%s = %v, present %v; want %v", name, got, ok, want)
			}
		}
		d.assignments[peer.IP] = "de"
	}
	if reads != 1 || locked != 0 {
		t.Errorf("one tick with four metrics and eight status reads: %d downstream scans, %d under daemon mutex; want 1, 0", reads, locked)
	}

	readErr = errors.New("device unavailable")
	if got := d.sampler.Sample(); len(got.Peers) != 0 || got.Total.UpBytes != 64 {
		t.Errorf("traffic on read failure = %+v", got)
	}
	if p := d.Status().Peers[0]; !p.LastHandshake.IsZero() || p.Upstream != "de" {
		t.Errorf("peer after failed read = %+v", p)
	}
	m := d.daemonMetrics()
	if _, ok := metric(m, "lotsman_peer_receive_bytes_total"); ok {
		t.Error("raw byte counter reported after failed read")
	}
	if got, ok := metric(m, "lotsman_peers_connected"); !ok || got != 0 {
		t.Errorf("connected after failed read = %v, present %v", got, ok)
	}
	d.stop()
	if !dev.closed {
		t.Fatal("downstream still open after stop")
	}
	if got := d.Counters(); len(got.Peers) > 0 {
		t.Errorf("peer counters after shutdown = %+v", got.Peers)
	}
}

// A delayed device read must neither block a route update nor publish the old
// owner's bytes or handshake against a newly assigned row at the same address.
func TestPendingDownstreamSample(t *testing.T) {
	d := New(Deps{Config: &config.Config{Metrics: config.Metrics{Listen: "127.0.0.1:9100"}}})
	old := store.Peer{ID: 1, User: "alice", PublicKey: awgconf.Key{1}, IP: netip.MustParseAddr("10.77.0.2")}
	current := store.Peer{ID: 2, User: "bob", PublicKey: awgconf.Key{2}, IP: old.IP}
	d.devicePeers[old.PublicKey] = old
	reading, resume := make(chan struct{}), make(chan struct{})
	readDone := make(chan struct{})
	dev := &samplingDevice{}
	dev.read = func() ([]tunnel.PeerStatus, error) {
		close(reading)
		<-resume
		return []tunnel.PeerStatus{{PublicKey: old.PublicKey, RxBytes: 123, LastHandshake: time.Now()}}, nil
	}
	d.down = dev
	go func() {
		defer close(readDone)
		d.Counters()
	}()
	<-reading
	if !d.mu.TryLock() {
		close(resume)
		<-readDone
		t.Fatal("in-flight downstream read prevented a route update")
	}
	delete(d.devicePeers, old.PublicKey)
	d.devicePeers[current.PublicKey] = current
	d.assignments[current.IP] = "de"
	d.mu.Unlock()
	checkNewOwner := func() {
		t.Helper()
		st := d.Status()
		if len(st.Peers) != 1 || st.Peers[0].ID != current.ID || st.Peers[0].Upstream != "de" || !st.Peers[0].LastHandshake.IsZero() {
			t.Errorf("replacement status = %+v", st.Peers)
		}
		if v, ok := metric(d.daemonMetrics(), "lotsman_peer_receive_bytes_total"); !ok || v != 0 {
			t.Errorf("replacement receive bytes = %v, present %v; want zero", v, ok)
		}
	}
	checkNewOwner()
	close(resume)
	<-readDone
	checkNewOwner()
}

func TestStopWaitsForDownstreamRead(t *testing.T) {
	d := New(Deps{Config: &config.Config{}})
	reading, resume := make(chan struct{}), make(chan struct{})
	readDone, stopped := make(chan struct{}), make(chan struct{})
	dev := &samplingDevice{}
	dev.read = func() ([]tunnel.PeerStatus, error) {
		close(reading)
		<-resume
		if dev.closed {
			t.Error("device closed during peer read")
		}
		return nil, nil
	}
	d.down = dev
	go func() {
		defer close(readDone)
		d.Counters()
	}()
	<-reading
	go func() {
		defer close(stopped)
		d.stop()
	}()
	select {
	case <-stopped:
		t.Error("shutdown completed during peer read")
	case <-time.After(25 * time.Millisecond):
	}
	close(resume)
	<-readDone
	<-stopped
	if !dev.closed {
		t.Fatal("device not closed after peer read")
	}
}
