package daemon

import (
	"github.com/anesthetised/lotsman/internal/metrics"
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

type fixedHost struct{ snap host.Snapshot }

func (f fixedHost) Read(now time.Time) host.Snapshot { s := f.snap; s.Time = now; return s }

// The host's and the daemon process's series come from the sampler's reading.
func TestHostAndProcessMetrics(t *testing.T) {
	h := newHarness(t)
	h.d.hostReader = fixedHost{host.Snapshot{
		CPUs: 4, CPUBusySeconds: 30, CPUIdleSeconds: 70, Load: [3]float64{1, 2, 3}, Uptime: time.Hour,
		Memory:     host.Memory{Total: 1000, Available: 400, SwapTotal: 100, SwapFree: 90},
		Interfaces: []host.Interface{{Name: "eth0", RxBytes: 5, TxBytes: 6, RxErrors: 1, TxErrors: 2, RxDropped: 3, TxDropped: 4}},
		Conntrack:  &host.Conntrack{Count: 7, Max: 70},
		Disk:       &host.Disk{Total: 900, Free: 300, Database: 42},
		Process:    host.Process{RSS: 123, OpenFiles: 9, CPUSeconds: 1.5},
	}}
	h.run(t)
	<-h.d.Ready()
	eventually(t, "a host reading", func() bool { _, ok := h.d.Host(); return ok })

	m := h.d.Metrics()
	eth0 := metrics.Label{Name: "interface", Value: "eth0"}
	for _, c := range []struct {
		name   string
		labels []metrics.Label
		want   float64
	}{
		{"lotsman_host_cpus", nil, 4},
		{"lotsman_host_cpu_seconds_total", []metrics.Label{{Name: "mode", Value: "busy"}}, 30},
		{"lotsman_host_cpu_seconds_total", []metrics.Label{{Name: "mode", Value: "idle"}}, 70},
		{"lotsman_host_load5", nil, 2},
		{"lotsman_host_memory_available_bytes", nil, 400},
		{"lotsman_host_swap_free_bytes", nil, 90},
		{"lotsman_host_uptime_seconds", nil, 3600},
		{"lotsman_host_network_receive_bytes_total", []metrics.Label{eth0}, 5},
		{"lotsman_host_network_transmit_dropped_total", []metrics.Label{eth0}, 4},
		{"lotsman_host_conntrack_entries", nil, 7},
		{"lotsman_host_conntrack_limit", nil, 70},
		{"lotsman_host_disk_free_bytes", nil, 300},
		{"lotsman_database_size_bytes", nil, 42},
		{"process_resident_memory_bytes", nil, 123},
		{"process_open_fds", nil, 9},
		{"process_cpu_seconds_total", nil, 1.5},
	} {
		if v, ok := metric(m, c.name, c.labels...); !ok || v != c.want {
			t.Errorf("%s%v = %v, %v; want %v", c.name, c.labels, v, ok, c.want)
		}
	}
	// The Go runtime's series need no host reading.
	for _, name := range []string{"go_goroutines", "go_memstats_alloc_bytes", "go_gc_cycles_total", "process_start_time_seconds"} {
		if v, ok := metric(m, name); !ok || v < 0 {
			t.Errorf("%s = %v, %v", name, v, ok)
		}
	}
}

// Every series the daemon writes has a family, so none loses its HELP and TYPE.
func TestEveryMetricHasAFamily(t *testing.T) {
	h := newHarness(t)
	h.d.hostReader = fixedHost{host.Snapshot{CPUs: 1, Conntrack: &host.Conntrack{}, Disk: &host.Disk{}, Interfaces: []host.Interface{{Name: "eth0"}}}}
	h.run(t)
	<-h.d.Ready()
	eventually(t, "a host reading", func() bool { _, ok := h.d.Host(); return ok })
	known := map[string]bool{}
	for _, f := range Families {
		known[f.Name] = true
	}
	for _, s := range h.d.Metrics() {
		if !known[s.Name] {
			t.Errorf("%s has no family", s.Name)
		}
	}
}
