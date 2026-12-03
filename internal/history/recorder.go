// Package history records each upstream's availability and each peer's and
// upstream's traffic a minute at a time, keeps them downsampled for as long
// as the retention says, and plans range queries over them.
//
// Directions are from the client's side, as in package traffic: down is
// towards the client.
package history

import (
	"cmp"
	"slices"
	"time"

	"github.com/anesthetised/lotsman/internal/health"
	"github.com/anesthetised/lotsman/internal/store"
	"github.com/anesthetised/lotsman/internal/traffic"
)

// Resolution is the period of the finest samples.
const Resolution = time.Minute

// UpstreamHealth is what the daemon knows of an upstream at one moment.
type UpstreamHealth struct {
	// Up is true for a healthy upstream, and false while it is down, not
	// probed yet, or degraded: reachable but failing its transfer probes. A
	// degraded upstream does not carry traffic, so it is not available; the
	// transfer probe exists to catch exactly that.
	Up      bool
	Latency time.Duration // the latest successful probe's time
	Speed   health.Speed  // the latest speed test; zero before the first
}

// Batch is one finished minute, ready to be stored.
type Batch struct {
	Time      time.Time // the minute's start
	Upstreams []store.UpstreamSample
	Peers     []store.PeerSample
}

// Recorder folds readings into minutes. It is pure: the caller supplies the
// time and the readings, once a second or so, and gets a Batch back when a
// reading falls in a later minute than the one being folded. Observe is
// called by one goroutine.
type Recorder struct {
	minute time.Time // the minute being folded; zero before the first reading
	synced bool      // a traffic sample has been seen, so the baselines are set

	// The totals as of the latest reading, kept for series that leave the
	// samples and come back: their delta is against what they held, not
	// against zero.
	peerTotals     map[int64]traffic.Counter
	upstreamTotals map[string]traffic.Counter
	// The time of each upstream's latest speed test, kept so a test counts
	// in the minute that first sees it and in no other.
	speeds map[string]time.Time

	peers     map[int64]*traffic.Counter
	upstreams map[string]*upstreamMinute
	online    map[int64]*[2]int // peer → {readings, readings that found it online} in the minute
}

// upstreamMinute is what one upstream did so far in the minute.
type upstreamMinute struct {
	ticks, up int // readings, and those that found it up
	rttSum    time.Duration
	traffic   traffic.Counter
	// Speed tests that finished in the minute, and their rates' sums.
	speedTests             int
	downRateSum, upRateSum uint64
}

// Observe folds one reading in. health is every upstream the daemon runs and
// tr its latest traffic sample. The result is the previous minute's batch,
// when now is in another minute than the last reading; the reading that
// enters a minute belongs to that minute.
//
// Bytes are the growth of the sampler's totals between readings, so a
// reading the sampler had no new sample for adds nothing and a late one adds
// both seconds. The first sample of the recorder sets the baseline: bytes
// counted before it are not this recorder's, and its first minute would
// show a spike for them. A series that appears later counts in full, as the
// sampler does, a total that went back counts as restarted, and one that is
// missing from a sample keeps its baseline.
//
// An upstream's speed test counts in the minute of the first reading that
// shows it.
func (r *Recorder) Observe(now time.Time, health map[string]UpstreamHealth, tr traffic.Snapshot) (Batch, bool) {
	minute := now.Truncate(Resolution)
	var done Batch
	var finished bool
	if !r.minute.IsZero() && !minute.Equal(r.minute) {
		done, finished = r.finish(), true
	}
	if r.peers == nil {
		r.peerTotals, r.upstreamTotals = map[int64]traffic.Counter{}, map[string]traffic.Counter{}
		r.peers, r.upstreams = map[int64]*traffic.Counter{}, map[string]*upstreamMinute{}
		r.speeds = map[string]time.Time{}
	}
	r.minute = minute

	for name, h := range health {
		u := r.upstream(name)
		u.ticks++
		if h.Up {
			u.up++
			u.rttSum += h.Latency
		}
		if sp := h.Speed; !sp.Time.IsZero() && !sp.Time.Equal(r.speeds[name]) {
			r.speeds[name] = sp.Time
			u.speedTests++
			u.downRateSum += sp.Down
			u.upRateSum += sp.Up
		}
	}
	if !tr.Time.IsZero() {
		first := !r.synced
		for id, t := range tr.Peers {
			c := r.peers[id]
			if c == nil {
				c = &traffic.Counter{}
				r.peers[id] = c
			}
			g := gained(r.peerTotals, id, counter(t), first)
			c.Down += g.Down
			c.Up += g.Up
		}
		for name, t := range tr.Upstreams {
			g := gained(r.upstreamTotals, name, counter(t), first)
			u := r.upstream(name)
			u.traffic.Down += g.Down
			u.traffic.Up += g.Up
		}
		r.synced = true
	}
	return done, finished
}

func (r *Recorder) upstream(name string) *upstreamMinute {
	u := r.upstreams[name]
	if u == nil {
		u = &upstreamMinute{}
		r.upstreams[name] = u
	}
	return u
}

// finish returns the folded minute and starts a new one. Every series seen
// in the minute gets a row, idle or not, so a missing minute means the daemon
// was not running. An upstream's row follows its health readings; traffic
// without any, which a configured upstream never has, gets no row.
func (r *Recorder) finish() Batch {
	b := Batch{Time: r.minute}
	for name, u := range r.upstreams {
		if u.ticks == 0 {
			continue
		}
		s := store.UpstreamSample{Name: name, UpRatio: float64(u.up) / float64(u.ticks), Down: u.traffic.Down, Up: u.traffic.Up,
			SpeedTests: u.speedTests, DownRateSum: u.downRateSum, UpRateSum: u.upRateSum}
		if u.up > 0 {
			s.RTT = u.rttSum / time.Duration(u.up)
		}
		b.Upstreams = append(b.Upstreams, s)
	}
	for id, c := range r.peers {
		p := store.PeerSample{PeerID: id, Down: c.Down, Up: c.Up}
		if o := r.online[id]; o != nil && o[0] > 0 {
			p.Online, p.OnlineKnown = float64(o[1])/float64(o[0]), true
		}
		b.Peers = append(b.Peers, p)
	}
	slices.SortFunc(b.Upstreams, func(a, b store.UpstreamSample) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(b.Peers, func(a, b store.PeerSample) int { return cmp.Compare(a.PeerID, b.PeerID) })
	r.peers, r.upstreams, r.online = map[int64]*traffic.Counter{}, map[string]*upstreamMinute{}, nil
	return b
}

// ObserveOnline folds in which peers had a recent handshake at the reading
// Observe just took, into the minute that reading belongs to. A peer gets an
// online share only in a minute it also has traffic readings for.
func (r *Recorder) ObserveOnline(online map[int64]bool) {
	if r.minute.IsZero() {
		return
	}
	if r.online == nil {
		r.online = map[int64]*[2]int{}
	}
	for id, on := range online {
		o := r.online[id]
		if o == nil {
			o = &[2]int{}
			r.online[id] = o
		}
		o[0]++
		if on {
			o[1]++
		}
	}
}

func counter(t traffic.Traffic) traffic.Counter {
	return traffic.Counter{Down: t.DownBytes, Up: t.UpBytes}
}

// gained is how much a series grew since the previous reading, and records
// the new total. first is the recorder's first sample.
func gained[K comparable](totals map[K]traffic.Counter, key K, cur traffic.Counter, first bool) traffic.Counter {
	prev, known := totals[key]
	totals[key] = cur
	switch {
	case !known && first:
		return traffic.Counter{}
	case !known, cur.Down < prev.Down || cur.Up < prev.Up:
		return cur
	}
	return traffic.Counter{Down: cur.Down - prev.Down, Up: cur.Up - prev.Up}
}
