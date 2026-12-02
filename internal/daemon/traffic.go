package daemon

import (
	"context"
	"time"

	"github.com/anesthetised/lotsman/internal/awgconf"
	"github.com/anesthetised/lotsman/internal/traffic"
)

// TrafficInterval is how often the daemon samples its byte counters. Every
// reader shares the samples, so it does not grow with the viewers.
const TrafficInterval = time.Second

// CountersFunc reads an interface's byte counters as the kernel keeps them,
// as traffic.InterfaceCounters does.
type CountersFunc func(iface string) (rx, tx uint64, err error)

// A newly installed peer starts with zero bytes and no handshake. A peer
// included in a sample but absent from the device read has no raw metrics.
type peerSample struct {
	bytes       traffic.Counter
	handshake   time.Time
	unavailable bool
}

// Counters reads the byte counters of every peer, from the downstream
// device, and of every upstream, from its interface. An upstream's
// interface counts what crosses it whatever the kind, so AWG and proxy
// upstreams compare, and survives a helper's restart. It implements
// traffic.Source.
func (d *Daemon) Counters() traffic.Reading {
	peers, ifaces := d.sampleDownstream()
	r := traffic.Reading{Peers: peers, Upstreams: map[string]traffic.Counter{}}
	if d.interfaceCounters == nil {
		return r
	}
	for name, iface := range ifaces {
		// An interface missing for now is left out; its upstream keeps its
		// total in the sampler.
		if rx, tx, err := d.interfaceCounters(iface); err == nil {
			// The kernel transmits into the upstream's TUN what the clients
			// send.
			r.Upstreams[name] = traffic.Counter{Down: rx, Up: tx}
		}
	}
	return r
}

// sampleDownstream reads the device once per traffic tick. Only the mapping
// to store IDs and publication need d.mu. sampleMu keeps the device alive
// across the unlocked read, including for a caller stepping Counters manually.
func (d *Daemon) sampleDownstream() (map[int64]traffic.Counter, map[string]string) {
	d.sampleMu.Lock()
	defer d.sampleMu.Unlock()
	d.mu.Lock()
	down := d.down
	if d.stopped || down == nil {
		d.mu.Unlock()
		return map[int64]traffic.Counter{}, nil
	}
	ids := make(map[awgconf.Key]int64, len(d.devicePeers))
	for key, p := range d.devicePeers {
		ids[key] = p.ID
	}
	ifaces := make(map[string]string, len(d.ups))
	for _, u := range d.ups {
		ifaces[u.Name] = u.InterfaceName()
	}
	d.mu.Unlock()

	samples := make(map[int64]peerSample, len(ids))
	for _, id := range ids {
		samples[id] = peerSample{unavailable: true}
	}
	counters := make(map[int64]traffic.Counter, len(ids))
	if peers, err := down.Peers(); err == nil {
		for _, p := range peers {
			if id, ok := ids[p.PublicKey]; ok {
				c := traffic.Counter{Down: p.TxBytes, Up: p.RxBytes}
				counters[id] = c
				samples[id] = peerSample{bytes: c, handshake: p.LastHandshake}
			}
		}
	}
	d.mu.Lock()
	d.peerSamples = samples
	d.mu.Unlock()
	return counters, ifaces
}

// Traffic is the latest sample of every peer's and upstream's bytes and
// rates; empty before the daemon runs.
func (d *Daemon) Traffic() traffic.Snapshot { return d.sampler.Latest() }

// sampleTraffic samples the counters every TrafficInterval until the
// returned function stops it.
func (d *Daemon) sampleTraffic(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	d.sampler.Source = d
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.sampler.Run(ctx, TrafficInterval)
	}()
	return func() {
		cancel()
		<-done
	}
}
