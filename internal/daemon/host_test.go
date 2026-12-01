package daemon

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/history"
	"github.com/anesthetised/lotsman/internal/host"
	"github.com/anesthetised/lotsman/internal/store"
)

type countingHost struct{ reads atomic.Int64 }

func (c *countingHost) Read(now time.Time) host.Snapshot {
	n := c.reads.Add(1)
	return host.Snapshot{Time: now, CPUs: 4, Load: [3]float64{float64(n)}}
}

// The daemon reads the host as it runs and serves the latest reading.
func TestHostIsSampledWhileTheDaemonRuns(t *testing.T) {
	h := newHarness(t)
	reader := &countingHost{}
	h.d.hostReader = reader
	if _, ok := h.d.Host(); ok {
		t.Fatal("a host reading before the daemon ran")
	}
	h.run(t)
	<-h.d.Ready()
	eventually(t, "a host reading", func() bool { s, ok := h.d.Host(); return ok && s.CPUs == 4 })
}

// The host's minutes written by the sampler come back through HostHistory.
func TestHostHistoryServesStoredMinutes(t *testing.T) {
	h := newHarness(t)
	minute := time.Now().Truncate(time.Minute).Add(-10 * time.Minute)
	if err := h.st.AddHostSample(minute, storeHost(25)); err != nil {
		t.Fatal(err)
	}
	res, err := h.d.HostHistory(history.Range{From: minute, To: minute.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 1 || res.Samples[0].CPU != 25 || res.Step != time.Minute {
		t.Fatalf("history = %+v", res)
	}
	if _, err := h.d.HostHistory(history.Range{From: minute, To: minute.Add(-time.Hour)}); err == nil {
		t.Error("a backwards range was served")
	}
}

func storeHost(cpu float64) store.HostSample { return store.HostSample{CPU: cpu} }
