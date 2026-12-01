package host

import (
	"testing"
	"testing/fstest"
	"time"
)

const stat1 = `cpu  100 0 100 700 100 0 0 0 0 0
cpu0 50 0 50 350 50 0 0 0 0 0
cpu1 50 0 50 350 50 0 0 0 0 0
intr 12345
`

const stat2 = `cpu  150 0 150 800 100 0 0 0 0 0
cpu0 100 0 100 375 75 0 0 0 0 0
cpu1 100 0 100 375 75 0 0 0 0 0
`

func netDev(rx, tx int) string {
	return "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"    lo: 999 9 0 0 0 0 0 0 999 9 0 0 0 0 0 0\n" +
		"  eth0: " + itoa(rx) + " 10 1 2 0 0 0 0 " + itoa(tx) + " 10 3 4 0 0 0 0\n" +
		"   lm0: 50 1 0 0 0 0 0 0 60 1 0 0 0 0 0 0\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

const route = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0101A8C0	0003	0	0	200	00000000	0	0	0
wlan0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
eth0	0001A8C0	00000000	0001	0	0	200	00FFFFFF	0	0	0
`

func fakeFS(stat string, rx, tx int, selfTicks string) fstest.MapFS {
	return fstest.MapFS{
		"proc/stat":                 {Data: []byte(stat)},
		"proc/loadavg":              {Data: []byte("0.52 0.40 0.30 1/200 1234\n")},
		"proc/uptime":               {Data: []byte("3600.50 7000.00\n")},
		"proc/meminfo":              {Data: []byte("MemTotal:  1000 kB\nMemFree: 100 kB\nMemAvailable:  400 kB\nSwapTotal: 200 kB\nSwapFree: 150 kB\n")},
		"proc/net/dev":              {Data: []byte(netDev(rx, tx))},
		"proc/net/route":            {Data: []byte(route)},
		"proc/sys/kernel/osrelease": {Data: []byte("6.8.0-test\n")},
		"proc/sys/net/netfilter/nf_conntrack_count": {Data: []byte("42\n")},
		"proc/sys/net/netfilter/nf_conntrack_max":   {Data: []byte("65536\n")},
		"proc/self/stat":                 {Data: []byte(selfTicks)},
		"proc/self/fd/0":                 {Data: nil},
		"proc/self/fd/1":                 {Data: nil},
		"var/lib/lotsman/lotsman.db":     {Data: make([]byte, 1000)},
		"var/lib/lotsman/lotsman.db-wal": {Data: make([]byte, 24)},
	}
}

// A command name with spaces and a parenthesis must not shift the fields.
const self1 = "1 (lotsman (x) y) S 1 1 1 0 -1 0 0 0 0 0 10 5 0 0 20 0 8 0 100 1000 25 0 0\n"
const self2 = "1 (lotsman (x) y) S 1 1 1 0 -1 0 0 0 0 0 60 55 0 0 20 0 8 0 100 1000 30 0 0\n"

func proc(f fstest.MapFS) *Proc {
	return &Proc{FS: f, StateDir: "/var/lib/lotsman", PageSize: 4096, Goroutines: func() int { return 7 },
		Statfs: func(string) (uint64, uint64, error) { return 1000, 400, nil }}
}

func TestReadParsesProcfs(t *testing.T) {
	s := proc(fakeFS(stat1, 1000, 2000, self1)).Read(time.Unix(100, 0))

	if s.Kernel != "6.8.0-test" || s.Uptime != 3600500*time.Millisecond || s.CPUs != 2 {
		t.Fatalf("kernel, uptime, cpus = %q, %v, %d", s.Kernel, s.Uptime, s.CPUs)
	}
	if s.Load != [3]float64{0.52, 0.40, 0.30} {
		t.Fatalf("load = %v", s.Load)
	}
	if want := (Memory{Total: 1000 << 10, Available: 400 << 10, SwapTotal: 200 << 10, SwapFree: 150 << 10}); s.Memory != want {
		t.Fatalf("memory = %+v", s.Memory)
	}
	if s.Memory.Used() != 600<<10 || s.Memory.SwapUsed() != 50<<10 {
		t.Fatalf("used = %d, swap used = %d", s.Memory.Used(), s.Memory.SwapUsed())
	}
	if s.Uplink != "wlan0" { // the lowest metric of the default routes
		t.Fatalf("uplink = %q", s.Uplink)
	}
	if len(s.Interfaces) != 2 || s.Interfaces[0].Name != "eth0" || s.Interfaces[1].Name != "lm0" {
		t.Fatalf("interfaces = %+v (loopback is left out)", s.Interfaces)
	}
	if e := s.Interfaces[0]; e.RxBytes != 1000 || e.TxBytes != 2000 || e.RxErrors != 1 || e.RxDropped != 2 || e.TxErrors != 3 || e.TxDropped != 4 {
		t.Fatalf("eth0 = %+v", e)
	}
	if s.Conntrack == nil || *s.Conntrack != (Conntrack{Count: 42, Max: 65536}) {
		t.Fatalf("conntrack = %+v", s.Conntrack)
	}
	if s.Disk == nil || *s.Disk != (Disk{Total: 1000, Free: 400, Database: 1024}) {
		t.Fatalf("disk = %+v", s.Disk)
	}
	if s.Process.RSS != 25*4096 || s.Process.Goroutines != 7 || s.Process.OpenFiles != 2 {
		t.Fatalf("process = %+v", s.Process)
	}
	if s.CPUBusySeconds != 2 || s.CPUIdleSeconds != 8 || s.Process.CPUSeconds != 0.15 {
		t.Fatalf("cpu seconds = %v busy, %v idle, process %v", s.CPUBusySeconds, s.CPUIdleSeconds, s.Process.CPUSeconds)
	}
	if s.CPUPercent != 0 || s.Interfaces[0].RxRate != 0 {
		t.Fatal("the first reading has no rates")
	}
}

func TestSamplerFillsRates(t *testing.T) {
	f := fakeFS(stat1, 1000, 2000, self1)
	p := proc(f)
	sp := &Sampler{Reader: p}
	sp.Sample(time.Unix(100, 0))

	f["proc/stat"] = &fstest.MapFile{Data: []byte(stat2)}
	f["proc/net/dev"] = &fstest.MapFile{Data: []byte(netDev(3000, 2500))}
	f["proc/self/stat"] = &fstest.MapFile{Data: []byte(self2)}
	s := sp.Sample(time.Unix(102, 0))

	// 200 jiffies passed (1000 -> 1200) and 100 of them were idle (800 -> 900).
	if s.CPUPercent != 50 {
		t.Fatalf("cpu = %v, want 50", s.CPUPercent)
	}
	if e := s.Interfaces[0]; e.RxRate != 1000 || e.TxRate != 250 {
		t.Fatalf("eth0 rates = %d, %d, want 1000, 250", e.RxRate, e.TxRate)
	}
	// 100 ticks of the process in 2 s at 100 Hz is half a core.
	if s.Process.CPUPercent != 50 {
		t.Fatalf("process cpu = %v, want 50", s.Process.CPUPercent)
	}
}

func TestCounterThatWentBackIsNotARate(t *testing.T) {
	f := fakeFS(stat1, 5000, 5000, self1)
	sp := &Sampler{Reader: proc(f)}
	sp.Sample(time.Unix(100, 0))
	f["proc/net/dev"] = &fstest.MapFile{Data: []byte(netDev(100, 100))}
	if e := sp.Sample(time.Unix(101, 0)).Interfaces[0]; e.RxRate != 0 || e.TxRate != 0 {
		t.Fatalf("rates after a reset = %d, %d", e.RxRate, e.TxRate)
	}
}

func TestMissingFilesLeaveTheirPartEmpty(t *testing.T) {
	s := (&Proc{FS: fstest.MapFS{}}).Read(time.Unix(1, 0))
	if s.Kernel != "" || s.CPUs != 0 || s.Conntrack != nil || s.Disk != nil || s.Uplink != "" || len(s.Interfaces) != 0 {
		t.Fatalf("snapshot of nothing = %+v", s)
	}
}

func TestUplinkInterface(t *testing.T) {
	s := Snapshot{Uplink: "eth0", Interfaces: []Interface{{Name: "lm0"}, {Name: "eth0", RxBytes: 9}}}
	if got := s.UplinkInterface(); got.RxBytes != 9 {
		t.Fatalf("uplink = %+v", got)
	}
	if got := (Snapshot{Uplink: "x"}).UplinkInterface(); got.Name != "" {
		t.Fatalf("missing uplink = %+v", got)
	}
}
