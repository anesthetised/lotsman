package host

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Proc reads a Linux host from procfs. FS is rooted at the filesystem root,
// as os.DirFS("/"), so paths are "proc/stat" and the like. Every file that
// cannot be read leaves its part of the snapshot empty: a host without
// conntrack still has a snapshot.
type Proc struct {
	FS fs.FS
	// StateDir holds lotsman.db; Statfs reports the size and free bytes of
	// the filesystem under a path. Both are optional.
	StateDir string
	Statfs   func(path string) (total, free uint64, err error)
	// Goroutines is runtime.NumGoroutine when nil.
	Goroutines func() int
	// PageSize is os.Getpagesize() when 0.
	PageSize int
}

// NewProc reads the real /proc.
func NewProc(stateDir string) *Proc {
	return &Proc{FS: os.DirFS("/"), StateDir: stateDir, Statfs: statfs}
}

// Read implements Reader.
func (p *Proc) Read(now time.Time) Snapshot {
	s := Snapshot{Time: now}
	if b := p.file("proc/sys/kernel/osrelease"); b != nil {
		s.Kernel = strings.TrimSpace(string(b))
	}
	s.Uptime = parseUptime(p.file("proc/uptime"))
	s.CPUs, s.cpuTotal, s.cpuIdle = parseStat(p.file("proc/stat"))
	s.CPUBusySeconds, s.CPUIdleSeconds = float64(s.cpuTotal-s.cpuIdle)/clockTicks, float64(s.cpuIdle)/clockTicks
	s.Load = parseLoad(p.file("proc/loadavg"))
	s.Memory = parseMeminfo(p.file("proc/meminfo"))
	s.Interfaces = parseNetDev(p.file("proc/net/dev"))
	s.Uplink = parseDefaultRoute(p.file("proc/net/route"))
	s.Conntrack = p.conntrack()
	s.Disk = p.disk()
	s.Process = p.process(&s)
	return s
}

func (p *Proc) file(name string) []byte {
	b, err := fs.ReadFile(p.FS, name)
	if err != nil {
		return nil
	}
	return b
}

func (p *Proc) conntrack() *Conntrack {
	count, ok1 := parseUint(p.file("proc/sys/net/netfilter/nf_conntrack_count"))
	max, ok2 := parseUint(p.file("proc/sys/net/netfilter/nf_conntrack_max"))
	if !ok1 || !ok2 {
		return nil
	}
	return &Conntrack{Count: count, Max: max}
}

func (p *Proc) disk() *Disk {
	if p.StateDir == "" || p.Statfs == nil {
		return nil
	}
	total, free, err := p.Statfs(p.StateDir)
	if err != nil {
		return nil
	}
	d := &Disk{Total: total, Free: free}
	dir := strings.TrimPrefix(p.StateDir, "/")
	for _, name := range []string{"lotsman.db", "lotsman.db-wal", "lotsman.db-shm"} {
		if info, err := fs.Stat(p.FS, dir+"/"+name); err == nil {
			d.Database += uint64(info.Size())
		}
	}
	return d
}

func (p *Proc) process(host *Snapshot) Process {
	pr := Process{Goroutines: runtime.NumGoroutine()}
	if p.Goroutines != nil {
		pr.Goroutines = p.Goroutines()
	}
	ticks, rssPages := parseSelfStat(p.file("proc/self/stat"))
	host.procTicks = ticks
	pr.CPUSeconds = float64(ticks) / clockTicks
	page := p.PageSize
	if page == 0 {
		page = os.Getpagesize()
	}
	pr.RSS = rssPages * uint64(page)
	if entries, err := fs.ReadDir(p.FS, "proc/self/fd"); err == nil {
		pr.OpenFiles = len(entries)
	}
	return pr
}

// parseStat reads the cpu line of /proc/stat: the jiffies of all states and
// those spent idle (idle and iowait), and counts the cpuN lines.
func parseStat(b []byte) (cpus int, total, idle uint64) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) == 0:
		case f[0] == "cpu":
			// user nice system idle iowait irq softirq steal; guest time is already in user.
			for i, v := range f[1:] {
				n, _ := strconv.ParseUint(v, 10, 64)
				if i < 8 {
					total += n
				}
				if i == 3 || i == 4 {
					idle += n
				}
			}
		case strings.HasPrefix(f[0], "cpu"):
			cpus++
		}
	}
	return cpus, total, idle
}

func parseLoad(b []byte) (load [3]float64) {
	f := strings.Fields(string(b))
	for i := 0; i < 3 && i < len(f); i++ {
		load[i], _ = strconv.ParseFloat(f[i], 64)
	}
	return load
}

func parseUptime(b []byte) time.Duration {
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	secs, _ := strconv.ParseFloat(f[0], 64)
	return time.Duration(secs * float64(time.Second))
}

func parseMeminfo(b []byte) Memory {
	var m Memory
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest) // "  1234 kB"
		if len(f) == 0 {
			continue
		}
		kb, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			continue
		}
		switch name {
		case "MemTotal":
			m.Total = kb << 10
		case "MemAvailable":
			m.Available = kb << 10
		case "SwapTotal":
			m.SwapTotal = kb << 10
		case "SwapFree":
			m.SwapFree = kb << 10
		}
	}
	return m
}

// parseNetDev reads /proc/net/dev, leaving out the loopback interface.
func parseNetDev(b []byte) []Interface {
	var out []Interface
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		name = strings.TrimSpace(name)
		if !ok || name == "lo" {
			continue
		}
		// rx: bytes packets errs drop fifo frame compressed multicast; tx: bytes packets errs drop ...
		f := strings.Fields(rest)
		if len(f) < 12 {
			continue
		}
		n := func(i int) uint64 { v, _ := strconv.ParseUint(f[i], 10, 64); return v }
		out = append(out, Interface{Name: name, RxBytes: n(0), RxErrors: n(2), RxDropped: n(3), TxBytes: n(8), TxErrors: n(10), TxDropped: n(11)})
	}
	slices.SortFunc(out, func(a, b Interface) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// parseDefaultRoute returns the interface of the default route of /proc/net/route
// with the lowest metric.
func parseDefaultRoute(b []byte) string {
	best, metric := "", uint64(0)
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		// Iface Destination Gateway Flags RefCnt Use Metric Mask
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		m, _ := strconv.ParseUint(f[6], 10, 64)
		if best == "" || m < metric {
			best, metric = f[0], m
		}
	}
	return best
}

// parseSelfStat returns utime+stime in clock ticks and the resident set in
// pages from /proc/self/stat. The command name is in parentheses and may
// hold spaces, so fields count from the last ")".
func parseSelfStat(b []byte) (ticks, rssPages uint64) {
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, 0
	}
	f := strings.Fields(s[i+1:]) // f[0] is field 3 (state)
	field := func(n int) uint64 {
		if n-3 >= len(f) {
			return 0
		}
		v, _ := strconv.ParseUint(f[n-3], 10, 64)
		return v
	}
	return field(14) + field(15), field(24)
}

func parseUint(b []byte) (uint64, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return v, err == nil
}
