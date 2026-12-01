package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/anesthetised/lotsman/internal/history"
	"github.com/anesthetised/lotsman/internal/host"
)

// Version is Lotsman's version.
func (d *Daemon) Version() string { return d.version }

// Host is the latest reading of the machine the daemon runs on; ok is false
// before the first, a second or so after the daemon starts.
func (d *Daemon) Host() (s host.Snapshot, ok bool) {
	d.hostMu.Lock()
	defer d.hostMu.Unlock()
	return d.hostSnap, d.hostOK
}

// sampleHost reads the host every second until the returned function stops
// it, and writes each finished minute to the store. A write that fails is
// logged and its minute is lost, as with the other history.
func (d *Daemon) sampleHost(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	reader := d.hostReader
	if reader == nil {
		reader = host.NewProc(d.config().StateDir)
	}
	sampler := &host.Sampler{Reader: reader}
	var rec history.HostRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(history.Interval)
		defer tick.Stop()
		for {
			now := time.Now()
			snap := sampler.Sample(now)
			d.hostMu.Lock()
			d.hostSnap, d.hostOK = snap, true
			d.hostMu.Unlock()
			if minute, at, ok := rec.Observe(now, snap); ok {
				if err := d.store.AddHostSample(at, minute); err != nil {
					d.log.Error("history: host write failed, the minute is lost", "minute", at, "err", err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// HostHistory is the host's history, planned by history.Resolve:
// history.ErrRange for a range it cannot answer.
func (d *Daemon) HostHistory(r history.Range) (history.HostResult, error) {
	plan, err := history.Resolve(r, time.Now(), d.Retention().MinuteRetention)
	if err != nil {
		return history.HostResult{}, err
	}
	samples, err := d.store.HostSamples(plan.From, plan.To, plan.Step)
	if err != nil {
		return history.HostResult{}, fmt.Errorf("host history: %w", err)
	}
	return history.HostResult{Step: plan.Step, Samples: samples}, nil
}
