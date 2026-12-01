package history

import (
	"time"

	"github.com/anesthetised/lotsman/internal/host"
	"github.com/anesthetised/lotsman/internal/store"
)

// HostRecorder folds the host's snapshots into minutes, as Recorder does for
// upstreams and peers: the caller supplies the time and a snapshot about
// once a second and gets the previous minute back when one falls in a later
// minute. Observe is called by one goroutine.
type HostRecorder struct {
	minute time.Time

	// Sums of the gauges over the minute's snapshots; the CPU's over the rated ones only.
	n, rated                  int
	cpu, load                 float64
	mem, swap, conntrack, rss float64
	rx, tx                    uint64
	uplink                    string // whose counters the bytes below are taken from
	lastRx, lastTx            uint64
	haveBase                  bool
}

// Observe folds one snapshot in. The uplink's bytes are the growth of its
// counters; the first snapshot, a new uplink and a counter that went back
// only set the baseline.
func (r *HostRecorder) Observe(now time.Time, s host.Snapshot) (store.HostSample, time.Time, bool) {
	minute := now.Truncate(Resolution)
	var done store.HostSample
	var doneAt time.Time
	var finished bool
	if !r.minute.IsZero() && !minute.Equal(r.minute) {
		done, doneAt, finished = r.finish(), r.minute, true
	}
	r.minute = minute

	r.n++
	r.load += s.Load[0]
	r.mem += float64(s.Memory.Used())
	r.swap += float64(s.Memory.SwapUsed())
	r.rss += float64(s.Process.RSS)
	if s.Conntrack != nil {
		r.conntrack += float64(s.Conntrack.Count)
	}
	if s.Rated {
		r.rated++
		r.cpu += s.CPUPercent
	}
	if up := s.UplinkInterface(); up.Name != "" {
		if r.haveBase && r.uplink == up.Name && up.RxBytes >= r.lastRx && up.TxBytes >= r.lastTx {
			r.rx += up.RxBytes - r.lastRx
			r.tx += up.TxBytes - r.lastTx
		}
		r.uplink, r.lastRx, r.lastTx, r.haveBase = up.Name, up.RxBytes, up.TxBytes, true
	} else {
		r.haveBase = false
	}
	return done, doneAt, finished
}

func (r *HostRecorder) finish() store.HostSample {
	n := float64(r.n)
	out := store.HostSample{
		Load1: r.load / n, MemUsed: uint64(r.mem / n), SwapUsed: uint64(r.swap / n),
		Conntrack: uint64(r.conntrack / n), ProcessRSS: uint64(r.rss / n), RxBytes: r.rx, TxBytes: r.tx,
	}
	if r.rated > 0 {
		out.CPU = r.cpu / float64(r.rated)
	}
	r.n, r.rated, r.cpu, r.load, r.mem, r.swap, r.conntrack, r.rss, r.rx, r.tx = 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
	return out
}

// HostResult is a planned answer over the host's history.
type HostResult struct {
	Step    time.Duration
	Samples []store.HostSample
}
