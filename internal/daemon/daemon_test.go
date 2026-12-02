package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amnezia-vpn/amneziawg-go/v3/tun"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun/netstack"

	"github.com/anesthetised/lotsman/internal/awgconf"
	"github.com/anesthetised/lotsman/internal/config"
	"github.com/anesthetised/lotsman/internal/dataplane/fake"
	"github.com/anesthetised/lotsman/internal/health"
	"github.com/anesthetised/lotsman/internal/metrics"
	"github.com/anesthetised/lotsman/internal/policy"
	"github.com/anesthetised/lotsman/internal/proxy"
	"github.com/anesthetised/lotsman/internal/store"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// providerConf writes a provider-style config for an upstream whose tunnel address is addr.
func providerConf(t testing.TB, dir, name, addr string, mtu int) string {
	t.Helper()
	key, _ := awgconf.GeneratePrivateKey()
	peer, _ := awgconf.GeneratePrivateKey()
	// A hostname endpoint, as providers often hand out; LoadUpstream resolves it.
	conf := &awgconf.Config{
		Interface: awgconf.Interface{
			PrivateKey: key, Addresses: []netip.Prefix{netip.MustParsePrefix(addr)}, MTU: mtu,
			Params: awgconf.Params{S1: 5, S2: 6, S3: 7, S4: 8, H1: awgconf.Range{Lo: 10, Hi: 10}, H2: awgconf.Range{Lo: 20, Hi: 20}, H3: awgconf.Range{Lo: 30, Hi: 30}, H4: awgconf.Range{Lo: 40, Hi: 40}},
		},
		Peers: []awgconf.Peer{{PublicKey: peer.Public(), Endpoint: "localhost:51820", AllowedIPs: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}}},
	}
	path := filepath.Join(dir, name+".conf")
	if err := os.WriteFile(path, []byte(conf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadUpstream(t *testing.T) {
	// Loading never resolves: it must work while DNS fails.
	dns := &fakeResolver{hosts: map[string]string{}}
	useResolver(t, dns)
	dir := t.TempDir()
	h := config.Health{DownAfter: 2, UpAfter: 1}
	good := providerConf(t, dir, "good", "10.8.0.2/32", 0)
	u, err := LoadUpstream(config.Upstream{Name: "good", Conf: good}, h)
	if err != nil {
		t.Fatal(err)
	}
	if u.Addr.String() != "10.8.0.2/32" || u.MTU != 1420 || u.Conf.Peers[0].Endpoint != "localhost:51820" {
		t.Errorf("upstream = %+v", u)
	}
	if !strings.Contains(u.Source, "localhost:51820") {
		t.Errorf("Source should be the file as written, got %q", u.Source)
	}
	if err := u.Resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "upstream good: resolve endpoint") {
		t.Errorf("Resolve with failing DNS: %v", err)
	}
	dns.set("localhost", "127.0.0.1")
	if err := u.Resolve(context.Background()); err != nil || u.Conf.Peers[0].Endpoint != "127.0.0.1:51820" || u.Endpoint != "localhost:51820" {
		t.Errorf("Resolve: %v, endpoint %q resolved %q", err, u.Endpoint, u.Conf.Peers[0].Endpoint)
	}

	bad := map[string]string{
		"split tunnel": strings.Replace(mustRead(t, good), "0.0.0.0/0", "10.0.0.0/8", 1),
		"no peer":      strings.Split(mustRead(t, good), "\n[Peer]")[0],
		"no ipv4":      strings.Replace(mustRead(t, good), "10.8.0.2/32", "fd00::2/128", 1),
		"no endpoint":  strings.Replace(mustRead(t, good), "Endpoint = localhost:51820\n", "", 1),
		"bad port":     strings.Replace(mustRead(t, good), "localhost:51820", "localhost:banana", 1),
	}
	for name, content := range bad {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, "bad.conf")
			os.WriteFile(path, []byte(content), 0o600)
			if _, err := LoadUpstream(config.Upstream{Name: "bad", Conf: path}, h); err == nil {
				t.Error("expected error")
			}
		})
	}

	t.Run("ip endpoint is kept", func(t *testing.T) {
		content := strings.Replace(mustRead(t, good), "localhost:51820", "192.0.2.1:51820", 1)
		path := filepath.Join(dir, "ip.conf")
		os.WriteFile(path, []byte(content), 0o600)
		u, err := LoadUpstream(config.Upstream{Name: "ip", Conf: path}, h)
		if err != nil {
			t.Fatal(err)
		}
		if u.Conf.Peers[0].Endpoint != "192.0.2.1:51820" {
			t.Errorf("endpoint = %q", u.Conf.Peers[0].Endpoint)
		}
	})
}

// fakeResolver answers hostname lookups from a map the test controls.
type fakeResolver struct {
	mu    sync.Mutex
	hosts map[string]string
}

func (r *fakeResolver) set(host, ip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hosts[host] = ip
}

func (r *fakeResolver) lookup(_ context.Context, _ string, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ip, ok := r.hosts[host]; ok {
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	}
	return nil, errors.New("no such host")
}

func useResolver(t testing.TB, r *fakeResolver) {
	t.Helper()
	old := lookupNetIP
	lookupNetIP = r.lookup
	t.Cleanup(func() { lookupNetIP = old })
}

func TestRefreshEndpoint(t *testing.T) {
	dns := &fakeResolver{hosts: map[string]string{"vpn.provider.test": "192.0.2.1"}}
	useResolver(t, dns)
	dir := t.TempDir()
	path := providerConf(t, dir, "p", "10.8.0.2/32", 0)
	content := strings.Replace(mustRead(t, path), "localhost:51820", "vpn.provider.test:51820", 1)
	os.WriteFile(path, []byte(content), 0o600)
	h := config.Health{DownAfter: 2, UpAfter: 1}
	u, err := LoadUpstream(config.Upstream{Name: "p", Conf: path}, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u.Endpoint != "vpn.provider.test:51820" || u.Conf.Peers[0].Endpoint != "192.0.2.1:51820" {
		t.Fatalf("loaded endpoint = %q resolved %q", u.Endpoint, u.Conf.Peers[0].Endpoint)
	}
	tn, _, _ := netstack.CreateNetTUN([]netip.Addr{u.Addr.Addr()}, nil, 1400)
	if err := u.open(tn, quiet, proxy.InProcess, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(u.link.Close)

	// As the daemon does: resolve without the lock, then apply.
	refresh := func() (bool, error) {
		resolved, err := resolveEndpoint(context.Background(), u.Endpoint)
		if err != nil {
			return false, err
		}
		return u.SetEndpoint(resolved)
	}
	if changed, err := refresh(); err != nil || changed {
		t.Errorf("unchanged DNS: changed=%v err=%v", changed, err)
	}
	dns.set("vpn.provider.test", "192.0.2.2")
	if changed, err := refresh(); err != nil || !changed {
		t.Fatalf("changed DNS: changed=%v err=%v", changed, err)
	}
	if peer := u.link.Stats().Peer; peer == nil || peer.Endpoint != "192.0.2.2:51820" {
		t.Errorf("device endpoint not updated: %+v", peer)
	}
	if u.Conf.Peers[0].Endpoint != "192.0.2.2:51820" {
		t.Errorf("Conf endpoint not updated: %q", u.Conf.Peers[0].Endpoint)
	}

	// A literal IP endpoint is never re-resolved.
	dns.set("vpn.provider.test", "192.0.2.3")
	u.Endpoint = "192.0.2.2:51820"
	if changed, err := refresh(); err != nil || changed {
		t.Errorf("literal endpoint: changed=%v err=%v", changed, err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	id, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "identity.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("identity file: %v, mode %v", err, info.Mode())
	}
	p := id.Params
	if p.S1 < 15 || p.S1 > 100 || p.S4 < 8 || p.S4 > 16 || p.Jc != 0 || p.I[0] != "" {
		t.Errorf("params out of range or client-only params set: %+v", p)
	}
	ranges := []awgconf.Range{p.H1, p.H2, p.H3, p.H4}
	for i := range ranges {
		for j := i + 1; j < len(ranges); j++ {
			if ranges[i].Lo <= ranges[j].Hi && ranges[j].Lo <= ranges[i].Hi {
				t.Errorf("H%d and H%d overlap: %v %v", i+1, j+1, ranges[i], ranges[j])
			}
		}
		if ranges[i].Lo <= 4 {
			t.Errorf("H%d collides with WireGuard message types: %v", i+1, ranges[i])
		}
	}

	again, err := LoadOrCreateIdentity(dir)
	if err != nil || again != id {
		t.Errorf("reload changed identity: %v\n%+v\n%+v", err, id, again)
	}

	os.WriteFile(filepath.Join(dir, "identity.json"), []byte("{"), 0o600)
	if _, err := LoadOrCreateIdentity(dir); err == nil {
		t.Error("corrupt identity accepted")
	}
}

func TestClientConfig(t *testing.T) {
	cfg, err := config.Parse([]byte("endpoint: 203.0.113.10:51820\nupstreams: [{name: a, conf: /x, geo: NL, provider: acme}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := newIdentity()
	peerKey, _ := awgconf.GeneratePrivateKey()
	peer := store.Peer{PrivateKey: peerKey, PublicKey: peerKey.Public(), IP: netip.MustParseAddr("10.77.0.9")}

	c := ClientConfig(cfg, id, peer, 1380)
	parsed, err := awgconf.Parse(strings.NewReader(c.String()))
	if err != nil {
		t.Fatalf("rendered client config does not parse: %v\n%s", err, c)
	}
	i := parsed.Interface
	if i.PrivateKey != peerKey || i.Addresses[0].String() != "10.77.0.9/32" || i.MTU != 1380 || i.DNS[0].String() != "1.1.1.1" {
		t.Errorf("interface = %+v", i)
	}
	if i.S1 != id.Params.S1 || i.S4 != id.Params.S4 || i.H1 != id.Params.H1 || i.H4 != id.Params.H4 {
		t.Errorf("shared params not copied: %+v", i.Params)
	}
	if i.Jc == 0 || i.I[0] == "" {
		t.Errorf("client junk missing: %+v", i.Params)
	}
	p := parsed.Peers[0]
	if p.PublicKey != id.PrivateKey.Public() || p.Endpoint != "203.0.113.10:51820" || p.AllowedIPs[0].String() != "0.0.0.0/0" || p.PersistentKeepalive != (awgconf.Range{Lo: 25, Hi: 25}) {
		t.Errorf("peer = %+v", p)
	}
}

// harness runs a daemon on netstack devices with a fake dataplane and a probe
// whose results the test controls per upstream interface.
type harness struct {
	d       *Daemon
	st      *store.Store
	dp      *fake.Dataplane
	cfg     *config.Config
	dir     string
	mu      sync.Mutex
	healthy map[string]bool // interface → its probes pass
	dnsDown map[string]bool // "interface network" → DNS probes fail although healthy
	probed  map[string]int  // "interface tcp-connect" or "interface dns-udp <source> <target>" → calls
}

// Let the kernel assign the test listener a port when it binds.
const harnessListen = "listen: 127.0.0.1:0\n"

const harnessConfig = harnessListen + `endpoint: 203.0.113.10:51820
state_dir: %s
upstreams:
  - {name: nl, conf: %s/nl.conf, geo: NL, provider: acme}
  - {name: de, conf: %s/de.conf, geo: DE, provider: acme}
health: {interval: 30ms, probe: 1.1.1.1:443, down_after: 2, up_after: 1}
`

// Routes of the harness's devices: nl only, or NL then DE.
var (
	nlRoute = route("NL")
	euRoute = route("NL", "DE")
)

// route is a strict route through the countries in order.
func route(geos ...string) policy.Route {
	r := policy.Route{Strict: true}
	for _, g := range geos {
		r.Countries = append(r.Countries, policy.Country{Geo: g})
	}
	return r
}

func newHarness(t testing.TB) *harness {
	t.Helper()
	// Provider endpoints are localhost; keep lookups off the system resolver,
	// which can exceed the lookup timeout on a loaded CI runner.
	useResolver(t, &fakeResolver{hosts: map[string]string{"localhost": "127.0.0.1"}})
	dir := t.TempDir()
	providerConf(t, dir, "nl", "10.8.0.2/32", 1400)
	providerConf(t, dir, "de", "10.9.0.2/32", 0)
	cfg, err := config.Parse([]byte(fmt.Sprintf(harnessConfig, dir, dir, dir)))
	if err != nil {
		t.Fatal(err)
	}
	id, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "lotsman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	h := &harness{st: st, dp: fake.New(), cfg: cfg, dir: dir, healthy: map[string]bool{}, dnsDown: map[string]bool{}, probed: map[string]int{}}
	h.setHealthy("lm-up-nl", true)
	h.setHealthy("lm-up-de", true)
	probe := func(_ context.Context, iface string, _ netip.Addr, _ netip.AddrPort, _ time.Duration) (time.Duration, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.probed[iface+" tcp-connect"]++
		if h.healthy[iface] {
			return time.Millisecond, nil
		}
		return 0, errors.New("probe failed")
	}
	probeDNS := func(_ context.Context, network, iface string, source netip.Addr, target netip.AddrPort, _ time.Duration) (time.Duration, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.probed[fmt.Sprintf("%s dns-%s %s %s", iface, network, source, target)]++
		if h.healthy[iface] && !h.dnsDown[iface+" "+network] {
			return 2 * time.Millisecond, nil
		}
		return 0, errors.New("dns probe failed")
	}
	// Devices run on netstack; the address only matters for the downstream gateway.
	newTUN := func(name string, mtu int) (tun.Device, error) {
		addr := netip.MustParseAddr("10.77.0.1")
		if name != DownstreamInterface {
			addr = netip.MustParseAddr("10.0.0.1")
		}
		tn, _, err := netstack.CreateNetTUN([]netip.Addr{addr}, nil, mtu)
		return tn, err
	}
	h.d = New(Deps{Version: "test", Config: cfg, Identity: id, Store: st, Dataplane: h.dp, NewTUN: newTUN, Probe: probe, ProbeDNS: probeDNS, Log: quiet})
	return h
}

// run starts the daemon and makes the test wait for it to stop, so the
// listen port is free again before the next test starts its own daemon.
func (h *harness) run(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.d.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func (h *harness) setHealthy(iface string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.healthy[iface] = ok
}

// metric finds one sample by name and a subset of labels; ok is false if absent.
func metric(samples []metrics.Sample, name string, want ...metrics.Label) (float64, bool) {
	for _, s := range samples {
		if s.Name != name {
			continue
		}
		has := map[metrics.Label]bool{}
		for _, l := range s.Labels {
			has[l] = true
		}
		match := true
		for _, l := range want {
			if !has[l] {
				match = false
			}
		}
		if match {
			return s.Value, true
		}
	}
	return 0, false
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDaemon(t *testing.T) {
	h := newHarness(t)
	h.cfg.Metrics.Listen = "127.0.0.1:9100"
	h.st.CreateUser("alice")
	nlPeer, _ := h.st.AddPeer("alice", "nl", nlRoute, h.cfg.Subnet)
	euPeer, _ := h.st.AddPeer("alice", "eu", euRoute, h.cfg.Subnet)

	stop := h.run(t)

	routedVia := func(peer netip.Addr, want string) func() bool {
		return func() bool { got, _ := h.dp.RouteOf(peer); return got == want }
	}
	eventually(t, "initial routing", func() bool {
		return routedVia(nlPeer.IP, "lm-up-nl")() && routedVia(euPeer.IP, "lm-up-nl")()
	})
	if h.dp.MTU != 1400 || h.dp.Down.Name != DownstreamInterface || len(h.dp.Ups) != 2 {
		t.Errorf("dataplane setup = %+v", h.dp)
	}
	if got := h.d.ClientMTU(); got != 1400 { // nl's interface MTU is the limiting hop
		t.Errorf("ClientMTU = %d", got)
	}
	if peers, _ := h.d.down.Peers(); len(peers) != 2 {
		t.Errorf("downstream device has %d peers", len(peers))
	}
	m := h.d.Metrics()
	up := metrics.Label{Name: "upstream", Value: "nl"}
	if v, ok := metric(m, "lotsman_upstream_up", up); !ok || v != 1 {
		t.Errorf("upstream_up{nl} = %v, %v", v, ok)
	}
	if v, ok := metric(m, "lotsman_upstream_probes_total", up, metrics.Label{Name: "result", Value: "ok"}); !ok || v < 1 {
		t.Errorf("probes_total{nl,ok} = %v, %v", v, ok)
	}
	if v, ok := metric(m, "lotsman_upstream_clients", up); !ok || v != 2 {
		t.Errorf("upstream_clients{nl} = %v, %v", v, ok)
	}
	if v, ok := metric(m, "lotsman_peer_upstream", metrics.Label{Name: "user", Value: "alice"}, metrics.Label{Name: "device", Value: "eu"}, up); !ok || v != 1 {
		t.Errorf("peer_upstream{alice,eu,nl} = %v, %v", v, ok)
	}
	if _, ok := metric(m, "lotsman_peer_last_handshake_timestamp_seconds", metrics.Label{Name: "device", Value: "nl"}); !ok {
		t.Error("per-peer handshake metric missing")
	}
	if v, ok := metric(m, "lotsman_client_mtu"); !ok || v != 1400 {
		t.Errorf("client_mtu = %v, %v", v, ok)
	}
	if v, _ := metric(m, "lotsman_build_info", metrics.Label{Name: "version", Value: "test"}); v != 1 {
		t.Error("build_info missing or wrong version")
	}
	// Both devices are routed and none has shaken hands.
	for name, want := range map[string]float64{"lotsman_users_with_devices": 1, "lotsman_peers": 2, "lotsman_peers_connected": 0, "lotsman_peers_blocked": 0} {
		if v, ok := metric(m, name); !ok || v != want {
			t.Errorf("%s = %v, %v; want %v", name, v, ok, want)
		}
	}
	if v, ok := metric(m, "lotsman_peer_connected", metrics.Label{Name: "user", Value: "alice"}, metrics.Label{Name: "device", Value: "eu"}); !ok || v != 0 {
		t.Errorf("peer_connected{alice,eu} = %v, %v", v, ok)
	}

	// NL dies: the eu device falls back to DE, the nl-only device is blocked.
	h.setHealthy("lm-up-nl", false)
	eventually(t, "failover to de", routedVia(euPeer.IP, "lm-up-de"))
	eventually(t, "nl-only peer blocked", func() bool { _, ok := h.dp.RouteOf(nlPeer.IP); return !ok })
	st := h.d.Status()
	if st.Upstreams[0].State != health.Down || st.Upstreams[1].State != health.Up || st.Upstreams[1].Routed != 1 || st.Upstreams[1].Active != 0 {
		t.Errorf("status = %+v", st.Upstreams)
	}
	if len(st.Peers) != 2 || st.Peers[0].Device != "eu" || st.Peers[0].Upstream != "de" || st.Peers[1].Device != "nl" || st.Peers[1].Upstream != "" {
		t.Errorf("peers = %+v", st.Peers)
	}
	// The control API identifies peers by their store row and shows the upstreams' grouping.
	if p := st.Peers[0]; p.ID != euPeer.ID || p.Address != euPeer.IP {
		t.Errorf("eu peer id, address = %d, %v; want %d, %v", p.ID, p.Address, euPeer.ID, euPeer.IP)
	}
	if u := st.Upstreams[1]; u.Geo != "DE" {
		t.Errorf("de geo = %q", u.Geo)
	}
	if v, ok := metric(h.d.Metrics(), "lotsman_upstream_active_clients", metrics.Label{Name: "upstream", Value: "de"}); !ok || v != 0 {
		t.Errorf("active_clients{de} = %v, %v (no handshake in tests)", v, ok)
	}
	m = h.d.Metrics()
	if v, _ := metric(m, "lotsman_upstream_up", up); v != 0 {
		t.Error("upstream_up{nl} still 1 after it died")
	}
	if v, ok := metric(m, "lotsman_peers_blocked"); !ok || v != 1 {
		t.Errorf("peers_blocked = %v, %v; want the nl-only device", v, ok)
	}
	if v, ok := metric(m, "lotsman_reroutes_total", metrics.Label{Name: "upstream", Value: "de"}); !ok || v != 1 {
		t.Errorf("reroutes_total{de} = %v, %v", v, ok)
	}
	if v, ok := metric(m, "lotsman_upstream_probes_total", up, metrics.Label{Name: "result", Value: "fail"}); !ok || v < 2 {
		t.Errorf("probes_total{nl,fail} = %v, %v", v, ok)
	}

	if h.dp.PinnedTo(euPeer.IP, "lm-up-nl") {
		t.Error("flows pinned to the dead upstream")
	}

	// NL recovers: the preferred tier wins again, and the flows the eu peer
	// opened through DE stay there because DE is still alive.
	h.setHealthy("lm-up-nl", true)
	eventually(t, "return to nl", func() bool {
		return routedVia(euPeer.IP, "lm-up-nl")() && routedVia(nlPeer.IP, "lm-up-nl")()
	})
	if !h.dp.PinnedTo(euPeer.IP, "lm-up-de") {
		t.Error("flows not pinned to the alive previous upstream")
	}

	// Removing a peer from the store removes it from the device and the kernel.
	h.st.DeletePeer("alice", "nl")
	eventually(t, "peer removal", func() bool {
		peers, _ := h.d.down.Peers()
		_, routed := h.dp.RouteOf(nlPeer.IP)
		return len(peers) == 1 && !routed
	})

	stop()
	if !h.dp.TornDown {
		t.Error("dataplane not torn down")
	}
}

func TestProbeFailureReresolvesEndpoint(t *testing.T) {
	h := newHarness(t)
	dns := &fakeResolver{hosts: map[string]string{"localhost": "127.0.0.1"}}
	useResolver(t, dns)
	// Providers may assign identical tunnel addresses. Only DE will fail.
	providerConf(t, h.dir, "de", "10.8.0.2/32", 0)
	h.run(t)
	eventually(t, "start", h.dp.Ready)

	dns.set("localhost", "127.0.0.2")
	h.setHealthy("lm-up-de", false) // de starts failing its probes
	eventually(t, "only de down and endpoint re-resolved despite shared source", func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.ups[1].Tracker.State() == health.Down &&
			h.d.ups[0].Tracker.State() == health.Up &&
			h.d.ups[1].Conf.Peers[0].Endpoint == "127.0.0.2:51820"
	})
	h.d.mu.Lock()
	nl := h.d.ups[0].Conf.Peers[0].Endpoint
	h.d.mu.Unlock()
	if nl != "127.0.0.1:51820" {
		t.Errorf("healthy upstream was re-resolved: %q", nl)
	}
}

// A device follows its route, and its user's exits narrow the route,
// fallback included; both apply on the next reconcile.
func TestRouteAndExits(t *testing.T) {
	h := newHarness(t)
	phone, _ := h.st.AddUserPeer("alice", "phone", route("DE"), h.cfg.Subnet)
	open, _ := h.st.AddUserPeer("alice", "open", policy.Route{Countries: []policy.Country{{Geo: "DE"}}}, h.cfg.Subnet)
	h.run(t)
	routedVia := func(p store.Peer, want string) func() bool {
		return func() bool { got, _ := h.dp.RouteOf(p.IP); return got == want }
	}
	eventually(t, "initial routing", func() bool { return routedVia(phone, "lm-up-de")() && routedVia(open, "lm-up-de")() })

	// A new route applies without touching the device's tunnel.
	if _, err := h.st.SetRoute("alice", "phone", route("NL")); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.dp.RouteOf(phone.IP); got != "lm-up-nl" {
		t.Errorf("phone after its new route: %q, want lm-up-nl", got)
	}

	// Exits without DE: the strict device is blocked, the other falls back
	// to an allowed exit.
	if _, err := h.st.SetRights("alice", store.Rights{Exits: []string{"nl"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SetRoute("alice", "phone", route("DE")); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, ok := h.dp.RouteOf(phone.IP); ok {
		t.Errorf("strict phone routed via %q outside its exits", got)
	}
	if got, _ := h.dp.RouteOf(open.IP); got != "lm-up-nl" {
		t.Errorf("falling back device: %q, want lm-up-nl", got)
	}

	// Only stale exits: nothing is allowed, fallback or not.
	if _, err := h.st.SetRights("alice", store.Rights{Exits: []string{"gone"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, ok := h.dp.RouteOf(open.IP); ok {
		t.Errorf("device routed via %q with only stale exits", got)
	}
}

func TestReload(t *testing.T) {
	h := newHarness(t)
	h.st.CreateUser("alice")
	euPeer, _ := h.st.AddPeer("alice", "eu", euRoute, h.cfg.Subnet)
	h.run(t)
	ctx := context.Background()
	routedVia := func(want string) func() bool {
		return func() bool { got, _ := h.dp.RouteOf(euPeer.IP); return got == want }
	}
	eventually(t, "initial routing", routedVia("lm-up-nl"))

	// Reloading an unchanged config must not replace anything, even when the
	// provider file uses a hostname that LoadUpstream resolves to an IP.
	h.st.CreateUser("carol")
	if _, err := os.Stat(filepath.Join(h.dir, "nl.conf")); err != nil {
		t.Fatal(err)
	}
	same, _ := config.Parse([]byte(fmt.Sprintf(harnessConfig, h.dir, h.dir, h.dir)))
	before := h.d.Status().Upstreams
	h.d.mu.Lock()
	nlDevice := h.d.ups[0].link
	h.d.mu.Unlock()
	if err := h.d.Reload(ctx, same); err != nil {
		t.Fatal(err)
	}
	h.d.mu.Lock()
	sameDevice := h.d.ups[0].link == nlDevice
	h.d.mu.Unlock()
	if !sameDevice {
		t.Error("unchanged upstream was replaced on reload")
	}
	if got, _ := h.dp.RouteOf(euPeer.IP); got != "lm-up-nl" {
		t.Errorf("peer moved on a no-op reload: %q", got)
	}
	if after := h.d.Status().Upstreams; after[0].State != before[0].State {
		t.Errorf("health state lost on no-op reload: %v -> %v", before[0].State, after[0].State)
	}

	expiry := time.Date(2030, 2, 3, 10, 34, 56, 0, time.UTC)
	if err := h.st.SetUpstreamExpiry("nl", expiry); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reconcile(); err != nil {
		t.Fatal(err)
	}
	h.d.mu.Lock()
	sameDevice = h.d.ups[0].link == nlDevice
	h.d.mu.Unlock()
	if !sameDevice || !h.d.Status().Upstreams[0].ExpiresAt.Equal(expiry) {
		t.Error("subscription expiry should update without replacing the link")
	}
	broken, _ := config.Parse([]byte(fmt.Sprintf(harnessConfig, h.dir, h.dir, h.dir)))
	broken.Upstreams[0].Conf = filepath.Join(h.dir, "missing.conf")
	if err := h.d.Reload(ctx, broken); err == nil {
		t.Fatal("missing replacement config was accepted")
	}
	if got := h.d.Status().Upstreams[0].ExpiresAt; !got.Equal(expiry) {
		t.Errorf("expiry of retained upstream = %v, want %v", got, expiry)
	}

	// Settings that need a restart reject the reload as a whole.
	bad, _ := config.Parse([]byte(strings.Replace(fmt.Sprintf(harnessConfig, h.dir, h.dir, h.dir), harnessListen, "listen: 0.0.0.0:1\n", 1)))
	if err := h.d.Reload(ctx, bad); err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("listen change accepted: %v", err)
	}

	// Drop NL from the config: its peers move to DE, its device is gone.
	providerConf(t, h.dir, "fi", "10.10.0.2/32", 0)
	h.setHealthy("lm-up-fi", true)
	cfg2, err := config.Parse([]byte(fmt.Sprintf(harnessListen+`endpoint: 203.0.113.10:51820
state_dir: %s
upstreams:
  - {name: de, conf: %s/de.conf, geo: DE, provider: acme}
  - {name: fi, conf: %s/fi.conf, geo: FI, provider: acme}
health: {interval: 30ms, probe: 1.1.1.1:443, down_after: 1, up_after: 1}
`, h.dir, h.dir, h.dir)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SetRoute("alice", "eu", route("FI", "DE")); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reload(ctx, cfg2); err != nil {
		t.Fatal(err)
	}
	eventually(t, "rerouted to the new preferred upstream", routedVia("lm-up-fi"))
	names := []string{}
	for _, u := range h.dp.Ups {
		names = append(names, u.Name)
	}
	if strings.Join(names, ",") != "lm-up-de,lm-up-fi" {
		t.Errorf("dataplane upstreams after reload = %v", names)
	}
	st := h.d.Status()
	if len(st.Upstreams) != 2 || st.Upstreams[0].Name != "de" || st.Upstreams[1].Name != "fi" || st.Upstreams[1].Routed != 1 {
		t.Errorf("status after reload = %+v", st.Upstreams)
	}
	// Both upstreams leave 1412 bytes before 16-byte alignment.
	if want := min(1408, 1500-80-int(h.d.id.Params.S4)); h.dp.MTU != want {
		t.Errorf("mtu after reload = %d, want %d", h.dp.MTU, want)
	}

	// Same upstream with a changed provider config is replaced, not kept.
	providerConf(t, h.dir, "fi", "10.11.0.2/32", 1300)
	h.setHealthy("lm-up-fi", true)
	if err := h.d.Reload(ctx, cfg2); err != nil {
		t.Fatal(err)
	}
	eventually(t, "still routed after replacing fi", routedVia("lm-up-fi"))
	if h.dp.MTU != 1300 {
		t.Errorf("mtu after replacing fi = %d, want 1300", h.dp.MTU)
	}

	// Removing the last upstream a route names is no error: the route
	// matches less, and a device left without an exit is blocked.
	cfg3, err := config.Parse([]byte(fmt.Sprintf(harnessListen+"endpoint: 203.0.113.10:51820\nstate_dir: %s\nupstreams: [{name: de, conf: %s/de.conf, geo: DE, provider: acme}]\n", h.dir, h.dir)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SetRoute("alice", "eu", route("FI")); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reload(ctx, cfg3); err != nil {
		t.Fatalf("reload leaving a route without upstreams: %v", err)
	}
	eventually(t, "blocked without an exit", func() bool { _, ok := h.dp.RouteOf(euPeer.IP); return !ok })
}

// Upstreams opened by a reload (added or replaced) must use the incoming health
// thresholds, like the ones it retains.
func TestReloadAppliesIncomingThresholdsToNewUpstreams(t *testing.T) {
	for _, downAfter := range []int{1, 3} { // the harness starts with 2
		t.Run(fmt.Sprintf("down_after %d", downAfter), func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			t.Cleanup(h.d.stop)
			if err := h.d.start(ctx); err != nil {
				t.Fatal(err)
			}
			providerConf(t, h.dir, "de", "10.9.0.3/32", 0)  // replaced
			providerConf(t, h.dir, "fi", "10.10.0.2/32", 0) // added
			text := fmt.Sprintf(harnessConfig, h.dir, h.dir, h.dir)
			text = strings.Replace(text, "  - {name: de,", "  - {name: fi, conf: "+h.dir+"/fi.conf, geo: FI, provider: acme}\n  - {name: de,", 1)
			text = strings.Replace(text, "down_after: 2", fmt.Sprintf("down_after: %d", downAfter), 1)
			cfg, err := config.Parse([]byte(text))
			if err != nil {
				t.Fatal(err)
			}
			if err := h.d.Reload(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			for _, iface := range []string{"lm-up-nl", "lm-up-de", "lm-up-fi"} {
				h.setHealthy(iface, false)
			}
			states := func() map[string]health.State {
				out := map[string]health.State{}
				for _, u := range h.d.Status().Upstreams {
					out[u.Name] = u.State
				}
				return out
			}
			for round := 1; round <= downAfter; round++ {
				h.d.probeAll(ctx)
				want := health.Unknown
				if round == downAfter {
					want = health.Down
				}
				for name, got := range states() {
					if got != want {
						t.Errorf("after %d failed probes %s is %v, want %v", round, name, got, want)
					}
				}
			}
			if len(states()) != 3 {
				t.Fatalf("upstreams = %v, want nl, fi, de", states())
			}
		})
	}
}

// Rounds reports every round after the first. After a reload that shortens
// health.interval, rounds follow at the new cadence at once; a loop that
// slept the old hour would not report a second round within the test's time.
func TestRoundsFollowReloadedInterval(t *testing.T) {
	h := newHarness(t)
	slow, err := config.Parse([]byte(strings.Replace(fmt.Sprintf(harnessConfig, h.dir, h.dir, h.dir), "interval: 30ms", "interval: 1h", 1)))
	if err != nil {
		t.Fatal(err)
	}
	h.d.cfg = slow
	h.run(t)
	select {
	case <-h.d.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not become ready")
	}
	select {
	case <-h.d.Rounds():
		t.Fatal("the first round is reported by Ready, not by Rounds")
	case <-time.After(50 * time.Millisecond):
	}

	if err := h.d.Reload(context.Background(), h.cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		select {
		case <-h.d.Rounds():
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d after the reload did not follow the new 30ms interval", i+1)
		}
	}
}
