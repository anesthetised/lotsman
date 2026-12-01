package control

import (
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	lotsmanv1 "github.com/anesthetised/lotsman/api/lotsman/v1"
	"github.com/anesthetised/lotsman/api/lotsman/v1/lotsmanv1connect"
	"github.com/anesthetised/lotsman/internal/daemon"
	"github.com/anesthetised/lotsman/internal/history"
	"github.com/anesthetised/lotsman/internal/host"
	"github.com/anesthetised/lotsman/internal/store"
)

type fakeHost struct {
	mu   sync.Mutex
	snap host.Snapshot
	ok   bool
	res  history.HostResult
	err  error
	got  history.Range
}

func (f *fakeHost) Host() (host.Snapshot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap, f.ok
}
func (f *fakeHost) Version() string { return "v1.2.3" }
func (f *fakeHost) HostHistory(r history.Range) (history.HostResult, error) {
	f.got = r
	return f.res, f.err
}

func hostClient(h HostSource) lotsmanv1connect.HostServiceClient {
	src := newFakeSource(daemon.Status{})
	src.HostSource = h
	return lotsmanv1connect.NewHostServiceClient(connect.NewClient(connectinprocess.New(NewServer(src))))
}

func TestHostWatchWaitsForTheFirstReadingAndMapsIt(t *testing.T) {
	f := &fakeHost{}
	client := hostClient(f)
	stream, err := client.Watch(t.Context(), &lotsmanv1.WatchHostRequest{Interval: durationpb.New(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	// Nothing is sent until the sampler has read; then the snapshot follows.
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	f.snap = host.Snapshot{
		Time: t0, Kernel: "6.8", Uptime: time.Hour, CPUs: 2, CPUPercent: 12.5, Load: [3]float64{0.5, 0.25, 0.125},
		Memory:     host.Memory{Total: 1000, Available: 400, SwapTotal: 10, SwapFree: 5},
		Uplink:     "eth0",
		Interfaces: []host.Interface{{Name: "eth0", RxBytes: 9, TxBytes: 8, RxRate: 7, TxRate: 6, RxErrors: 1, TxErrors: 2, RxDropped: 3, TxDropped: 4}},
		Conntrack:  &host.Conntrack{Count: 5, Max: 50},
		Disk:       &host.Disk{Total: 100, Free: 40, Database: 3},
		Process:    host.Process{RSS: 77, CPUPercent: 1.5, Goroutines: 9, OpenFiles: 11},
	}
	f.ok = true
	f.mu.Unlock()

	got, err := stream.Receive()
	if err != nil {
		t.Fatal(err)
	}
	want := &lotsmanv1.HostSnapshot{
		Time: timestamppb.New(t0), Kernel: "6.8", Version: "v1.2.3", Uptime: durationpb.New(time.Hour), Cpus: 2, CpuPercent: 12.5,
		Load1: 0.5, Load5: 0.25, Load15: 0.125, Uplink: "eth0",
		Memory:     &lotsmanv1.HostMemory{TotalBytes: 1000, AvailableBytes: 400, SwapTotalBytes: 10, SwapFreeBytes: 5},
		Interfaces: []*lotsmanv1.HostInterface{{Name: "eth0", RxBytes: 9, TxBytes: 8, RxRate: 7, TxRate: 6, RxErrors: 1, TxErrors: 2, RxDropped: 3, TxDropped: 4}},
		Conntrack:  &lotsmanv1.HostConntrack{Count: 5, Max: 50},
		Disk:       &lotsmanv1.HostDisk{TotalBytes: 100, FreeBytes: 40, DatabaseBytes: 3},
		Process:    &lotsmanv1.HostProcess{RssBytes: 77, CpuPercent: 1.5, Goroutines: 9, OpenFiles: 11},
	}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("snapshot (-want +got):\n%s", diff)
	}
}

func TestHostSnapshotLeavesUnreadableThingsUnset(t *testing.T) {
	got := hostSnapshot(host.Snapshot{Time: t0}, "dev")
	if got.Conntrack != nil || got.Disk != nil || len(got.Interfaces) != 0 {
		t.Fatalf("snapshot = %v", got)
	}
}

func TestHostHistoryMapsTheRequestAndTheResponse(t *testing.T) {
	f := &fakeHost{res: history.HostResult{Step: time.Minute, Samples: []store.HostSample{
		{Time: t0, CPU: 12.5, Load1: 0.5, MemUsed: 600, SwapUsed: 5, Conntrack: 7, RxBytes: 100, TxBytes: 10, ProcessRSS: 50},
	}}}
	client := hostClient(f)
	got, err := client.History(t.Context(), &lotsmanv1.HostHistoryRequest{From: timestamppb.New(t0), To: timestamppb.New(t1), Step: durationpb.New(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	want := &lotsmanv1.HostHistoryResponse{Step: durationpb.New(time.Minute), Samples: []*lotsmanv1.HostSample{{
		Time: timestamppb.New(t0), CpuPercent: 12.5, Load1: 0.5, MemoryUsedBytes: 600, SwapUsedBytes: 5, Conntrack: 7,
		UplinkRxBytes: 100, UplinkTxBytes: 10, ProcessRssBytes: 50,
	}}}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("response (-want +got):\n%s", diff)
	}
	if !f.got.From.Equal(t0) || !f.got.To.Equal(t1) || f.got.Step != time.Minute {
		t.Errorf("asked %+v", f.got)
	}
}

func TestHostHistoryErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code connect.Code
	}{
		{history.ErrRange, connect.CodeInvalidArgument},
		{errUnavailable, connect.CodeInternal},
	} {
		_, err := hostClient(&fakeHost{err: tc.err}).History(t.Context(), &lotsmanv1.HostHistoryRequest{})
		if connect.CodeOf(err) != tc.code {
			t.Errorf("%v: code = %v, want %v", tc.err, connect.CodeOf(err), tc.code)
		}
	}
}

var errUnavailable = errString("disk on fire")

type errString string

func (e errString) Error() string { return string(e) }
