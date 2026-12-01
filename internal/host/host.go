// Package host reads what the machine the daemon runs on is doing: CPU, load,
// memory, network, conntrack, disk and the daemon's own process. It reads
// procfs through an fs.FS, so tests feed it files, and it turns counters into
// rates between two samples.
package host

import (
	"time"
)

// Memory is /proc/meminfo, in bytes.
type Memory struct {
	Total, Available, SwapTotal, SwapFree uint64
}

// Used is the memory programs hold: total less what is available.
func (m Memory) Used() uint64 { return sub(m.Total, m.Available) }

// SwapUsed is the swap in use.
func (m Memory) SwapUsed() uint64 { return sub(m.SwapTotal, m.SwapFree) }

// Interface is one network interface: kernel counters since boot and the
// rates between the last two samples.
type Interface struct {
	Name                 string
	RxBytes, TxBytes     uint64
	RxRate, TxRate       uint64 // bytes per second
	RxErrors, TxErrors   uint64
	RxDropped, TxDropped uint64
}

// Conntrack is the connection tracking table's fill.
type Conntrack struct{ Count, Max uint64 }

// Disk is the filesystem of the state directory and the database on it.
type Disk struct{ Total, Free, Database uint64 }

// Process is the daemon itself.
type Process struct {
	RSS        uint64
	CPUPercent float64 // of one core
	CPUSeconds float64 // CPU time since the process started
	Goroutines int
	OpenFiles  int
}

// Snapshot is the host at one moment. A pointer that is nil, or an empty
// Kernel, means the host does not offer it, such as a kernel without
// conntrack. Percentages and rates are 0 until a second sample exists.
type Snapshot struct {
	Time       time.Time
	Kernel     string
	Uptime     time.Duration
	CPUs       int
	CPUPercent float64 // the whole host, 0..100
	// CPU time of all cores since boot, in seconds, split as busy and idle.
	CPUBusySeconds, CPUIdleSeconds float64
	Load                           [3]float64
	Memory                         Memory
	Interfaces                     []Interface // loopback left out, sorted by name
	Uplink                         string      // the interface of the default route
	Conntrack                      *Conntrack
	Disk                           *Disk
	Process                        Process
	// Rated is true when the percentages and rates were computed, that is,
	// from the second sample on.
	Rated bool

	// Raw counters the next sample is compared with.
	cpuTotal, cpuIdle, procTicks uint64
}

// UplinkInterface is the uplink's entry, or the zero Interface when there is none.
func (s Snapshot) UplinkInterface() Interface {
	for _, i := range s.Interfaces {
		if i.Name == s.Uplink {
			return i
		}
	}
	return Interface{}
}

// Reader takes one reading: counters filled in, rates zero.
type Reader interface {
	Read(now time.Time) Snapshot
}

// Sampler turns a Reader's readings into snapshots with rates. It is used by
// one goroutine.
type Sampler struct {
	Reader Reader
	prev   Snapshot
	have   bool
}

// Sample reads once and fills the rates against the previous sample. A
// counter that went down, such as after an interface was recreated, gives a
// rate of 0 for that step.
func (s *Sampler) Sample(now time.Time) Snapshot {
	cur := s.Reader.Read(now)
	if s.have {
		fill(&cur, s.prev)
	}
	s.prev, s.have = cur, true
	return cur
}

func fill(cur *Snapshot, prev Snapshot) {
	secs := cur.Time.Sub(prev.Time).Seconds()
	if secs <= 0 {
		return
	}
	cur.Rated = true
	if total := sub(cur.cpuTotal, prev.cpuTotal); total > 0 && cur.cpuTotal >= prev.cpuTotal {
		busy := total - sub(cur.cpuIdle, prev.cpuIdle)
		cur.CPUPercent = 100 * float64(busy) / float64(total)
	}
	if cur.procTicks >= prev.procTicks {
		cur.Process.CPUPercent = 100 * float64(cur.procTicks-prev.procTicks) / clockTicks / secs
	}
	before := make(map[string]Interface, len(prev.Interfaces))
	for _, i := range prev.Interfaces {
		before[i.Name] = i
	}
	for n := range cur.Interfaces {
		i := &cur.Interfaces[n]
		if p, ok := before[i.Name]; ok {
			i.RxRate = rate(i.RxBytes, p.RxBytes, secs)
			i.TxRate = rate(i.TxBytes, p.TxBytes, secs)
		}
	}
}

// clockTicks is the kernel's USER_HZ, 100 on every Linux the daemon runs on.
const clockTicks = 100

func rate(cur, prev uint64, secs float64) uint64 {
	if cur < prev {
		return 0
	}
	return uint64(float64(cur-prev) / secs)
}

func sub(a, b uint64) uint64 {
	if b > a {
		return 0
	}
	return a - b
}
