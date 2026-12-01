package control

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	lotsmanv1 "github.com/anesthetised/lotsman/api/lotsman/v1"
	"github.com/anesthetised/lotsman/api/lotsman/v1/lotsmanv1connect"
	"github.com/anesthetised/lotsman/internal/history"
	"github.com/anesthetised/lotsman/internal/host"
)

// HostSource is what HostService reads: the daemon, or a fake in tests.
type HostSource interface {
	// Host is the latest snapshot; ok is false before the first.
	Host() (s host.Snapshot, ok bool)
	// Version is Lotsman's.
	Version() string
	HostHistory(r history.Range) (history.HostResult, error)
}

type hostService struct{ src Source }

func (s hostService) Watch(ctx context.Context, req *lotsmanv1.WatchHostRequest, stream lotsmanv1connect.HostServiceWatchServerStream) error {
	interval, err := watchInterval(req.GetInterval())
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.src.Ready():
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		// The sampler starts with the daemon; until its first reading there is
		// nothing to send, and the next tick asks again.
		if snap, ok := s.src.Host(); ok {
			if err := stream.Send(hostSnapshot(snap, s.src.Version())); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (s hostService) History(_ context.Context, req *lotsmanv1.HostHistoryRequest) (*lotsmanv1.HostHistoryResponse, error) {
	r, err := historyRange(&lotsmanv1.HistoryRequest{From: req.GetFrom(), To: req.GetTo(), Step: req.GetStep()})
	if err != nil {
		return nil, err
	}
	res, err := s.src.HostHistory(r)
	switch {
	case errors.Is(err, history.ErrRange):
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	case err != nil:
		return nil, connect.NewError(connect.CodeInternal, "history is unavailable")
	}
	out := &lotsmanv1.HostHistoryResponse{Step: durationpb.New(res.Step), Samples: make([]*lotsmanv1.HostSample, len(res.Samples))}
	for i, h := range res.Samples {
		out.Samples[i] = &lotsmanv1.HostSample{
			Time: timestamppb.New(h.Time), CpuPercent: float32(h.CPU), Load1: float32(h.Load1),
			MemoryUsedBytes: h.MemUsed, SwapUsedBytes: h.SwapUsed, Conntrack: h.Conntrack,
			UplinkRxBytes: h.RxBytes, UplinkTxBytes: h.TxBytes, ProcessRssBytes: h.ProcessRSS,
		}
	}
	return out, nil
}

// hostSnapshot maps a reading to the API. A part the host does not offer stays unset.
func hostSnapshot(s host.Snapshot, version string) *lotsmanv1.HostSnapshot {
	out := &lotsmanv1.HostSnapshot{
		Time: timestamppb.New(s.Time), Kernel: s.Kernel, Version: version, Uptime: duration(s.Uptime),
		Cpus: uint32(s.CPUs), CpuPercent: float32(s.CPUPercent),
		Load1: float32(s.Load[0]), Load5: float32(s.Load[1]), Load15: float32(s.Load[2]),
		Uplink: s.Uplink,
		Memory: &lotsmanv1.HostMemory{
			TotalBytes: s.Memory.Total, AvailableBytes: s.Memory.Available,
			SwapTotalBytes: s.Memory.SwapTotal, SwapFreeBytes: s.Memory.SwapFree,
		},
		Process: &lotsmanv1.HostProcess{
			RssBytes: s.Process.RSS, CpuPercent: float32(s.Process.CPUPercent),
			Goroutines: uint32(s.Process.Goroutines), OpenFiles: uint32(s.Process.OpenFiles),
		},
	}
	for _, i := range s.Interfaces {
		out.Interfaces = append(out.Interfaces, &lotsmanv1.HostInterface{
			Name: i.Name, RxBytes: i.RxBytes, TxBytes: i.TxBytes, RxRate: i.RxRate, TxRate: i.TxRate,
			RxErrors: i.RxErrors, TxErrors: i.TxErrors, RxDropped: i.RxDropped, TxDropped: i.TxDropped,
		})
	}
	if c := s.Conntrack; c != nil {
		out.Conntrack = &lotsmanv1.HostConntrack{Count: c.Count, Max: c.Max}
	}
	if d := s.Disk; d != nil {
		out.Disk = &lotsmanv1.HostDisk{TotalBytes: d.Total, FreeBytes: d.Free, DatabaseBytes: d.Database}
	}
	return out
}
