package history

import (
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/host"
	"github.com/anesthetised/lotsman/internal/store"
)

func hostSnap(cpu float64, rated bool, rx, tx uint64) host.Snapshot {
	return host.Snapshot{
		CPUPercent: cpu, Rated: rated, Load: [3]float64{cpu / 10},
		Memory: host.Memory{Total: 1000, Available: 400, SwapTotal: 100, SwapFree: 50},
		Uplink: "eth0", Interfaces: []host.Interface{{Name: "eth0", RxBytes: rx, TxBytes: tx}},
		Conntrack: &host.Conntrack{Count: 10}, Process: host.Process{RSS: 80},
	}
}

func TestHostRecorderAveragesGaugesAndSumsUplinkBytes(t *testing.T) {
	var r HostRecorder
	t0 := time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)
	// The first snapshot is unrated: its CPU of 0 must not drag the mean down.
	if _, _, ok := r.Observe(t0, hostSnap(0, false, 1000, 100)); ok {
		t.Fatal("a minute finished at the first snapshot")
	}
	r.Observe(t0.Add(time.Second), hostSnap(20, true, 1500, 150))
	r.Observe(t0.Add(2*time.Second), hostSnap(40, true, 2500, 250))

	got, at, ok := r.Observe(t0.Add(time.Minute), hostSnap(5, true, 2600, 260))
	if !ok || !at.Equal(t0) {
		t.Fatalf("finished = %v at %v", ok, at)
	}
	want := store.HostSample{CPU: 30, Load1: 2, MemUsed: 600, SwapUsed: 50, Conntrack: 10, ProcessRSS: 80, RxBytes: 1500, TxBytes: 150}
	if got != want {
		t.Fatalf("minute = %+v, want %+v", got, want)
	}

	// The reading that finished the minute belongs to the next one, bytes included.
	got, _, ok = r.Observe(t0.Add(2*time.Minute), hostSnap(5, true, 2700, 270))
	if !ok || got.RxBytes != 100 || got.CPU != 5 {
		t.Fatalf("second minute = %+v", got)
	}
}

func TestHostRecorderBytesSurviveCounterResetAndUplinkChange(t *testing.T) {
	var r HostRecorder
	t0 := time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)
	r.Observe(t0, hostSnap(1, true, 5000, 500))
	r.Observe(t0.Add(time.Second), hostSnap(1, true, 100, 10)) // counter went back: baseline only
	moved := hostSnap(1, true, 9999, 999)
	moved.Uplink, moved.Interfaces[0].Name = "wlan0", "wlan0"
	r.Observe(t0.Add(2*time.Second), moved) // another uplink: baseline only
	r.Observe(t0.Add(3*time.Second), func() host.Snapshot {
		s := moved
		s.Interfaces = []host.Interface{{Name: "wlan0", RxBytes: 10099, TxBytes: 1009}}
		return s
	}())

	got, _, _ := r.Observe(t0.Add(time.Minute), hostSnap(1, true, 1, 1))
	if got.RxBytes != 100 || got.TxBytes != 10 {
		t.Fatalf("bytes = %d, %d, want 100, 10", got.RxBytes, got.TxBytes)
	}
}
