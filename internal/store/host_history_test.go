package store

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestHostSamplesRoundTripAndCoarserStep(t *testing.T) {
	s := open(t)
	for i, h := range []HostSample{
		{CPU: 10, Load1: 0.5, MemUsed: 100, SwapUsed: 0, Conntrack: 10, RxBytes: 1000, TxBytes: 10, ProcessRSS: 50},
		{CPU: 30, Load1: 1.5, MemUsed: 200, SwapUsed: 10, Conntrack: 20, RxBytes: 3000, TxBytes: 30, ProcessRSS: 70},
	} {
		if err := s.AddHostSample(at(1, i), h); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.HostSamples(at(1, 0), at(1, 2), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Time != at(1, 0) || got[1].CPU != 30 {
		t.Fatalf("by the minute = %+v", got)
	}

	got, err = s.HostSamples(at(1, 0), at(1, 2), 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	want := []HostSample{{Time: at(1, 0), CPU: 20, Load1: 1, MemUsed: 150, SwapUsed: 5, Conntrack: 15, RxBytes: 4000, TxBytes: 40, ProcessRSS: 60}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("by two minutes (-want +got):\n%s", diff)
	}
}

func TestHostMinuteWrittenTwiceKeepsBothByteCounts(t *testing.T) {
	s := open(t)
	for _, h := range []HostSample{{CPU: 10, RxBytes: 5}, {CPU: 40, RxBytes: 7}} {
		if err := s.AddHostSample(at(1, 0), h); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.HostSamples(at(1, 0), at(1, 1), time.Minute)
	if len(got) != 1 || got[0].CPU != 40 || got[0].RxBytes != 12 {
		t.Fatalf("sample = %+v, want the later cpu and 12 bytes", got)
	}
}

func TestHostCompactFoldsMinutesIntoHoursAndExpires(t *testing.T) {
	s := open(t)
	// Two hours of minutes, the first at 10% and 100 bytes a minute, the second at 30% and 300.
	for m := 0; m < 120; m++ {
		cpu, rx := 10.0, uint64(100)
		if m >= 60 {
			cpu, rx = 30, 300
		}
		if err := s.AddHostSample(at(0, m), HostSample{CPU: cpu, Load1: 1, MemUsed: 100, RxBytes: rx}); err != nil {
			t.Fatal(err)
		}
	}
	// Everything before 02:00 is older than the minute retention.
	if err := s.Compact(at(2, 0).Add(time.Hour), time.Hour, 1000*time.Hour); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, "host_samples"); n != 0 {
		t.Fatalf("%d minute rows left", n)
	}
	if n := countRows(t, s, "host_hour_samples"); n != 2 {
		t.Fatalf("%d hour rows, want 2", n)
	}
	got, err := s.HostSamples(at(0, 0), at(2, 0), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	want := []HostSample{
		{Time: at(0, 0), CPU: 10, Load1: 1, MemUsed: 100, RxBytes: 6000},
		{Time: at(1, 0), CPU: 30, Load1: 1, MemUsed: 100, RxBytes: 18000},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("hours (-want +got):\n%s", diff)
	}

	// The hours expire with the other history.
	if err := s.Compact(at(2, 0).Add(2000*time.Hour), time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, "host_hour_samples"); n != 0 {
		t.Fatalf("%d hour rows after expiry", n)
	}
}
