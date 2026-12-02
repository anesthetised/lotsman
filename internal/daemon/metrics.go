package daemon

import (
	"net/netip"
	"runtime"
	"time"

	"github.com/anesthetised/lotsman/internal/awgconf"

	"github.com/anesthetised/lotsman/internal/health"
	"github.com/anesthetised/lotsman/internal/metrics"
	"github.com/anesthetised/lotsman/internal/store"
	"github.com/anesthetised/lotsman/internal/tunnel"
)

// Families lists every metric the daemon exposes.
var Families = []metrics.Family{
	{Name: "lotsman_build_info", Type: "gauge", Help: "Build version; always 1."},
	{Name: "lotsman_client_mtu", Type: "gauge", Help: "MTU written into client configs."},
	{Name: "lotsman_upstream_info", Type: "gauge", Help: "The upstream's kind and interface; always 1."},
	{Name: "lotsman_upstream_up", Type: "gauge", Help: "1 while the upstream passes its health probes."},
	{Name: "lotsman_upstream_flows", Type: "gauge", Help: "TCP and UDP flows a proxy upstream carried at the last health round."},
	{Name: "lotsman_upstream_flows_refused_total", Type: "counter", Help: "Flows a proxy upstream refused at its max_flows limit."},
	{Name: "lotsman_proxy_restarts_total", Type: "counter", Help: "Times a proxy upstream's helper process exited on its own, a crash included; each is restarted."},
	{Name: "lotsman_upstream_probe_latency_seconds", Type: "gauge", Help: "Latency of the last successful probe."},
	{Name: "lotsman_upstream_probes_total", Type: "counter", Help: "Probes by result."},
	{Name: "lotsman_upstream_degraded", Type: "gauge", Help: "1 while the upstream is reachable but fails its transfer probes."},
	{Name: "lotsman_upstream_transfer_seconds", Type: "gauge", Help: "Duration of the last transfer probe each way, a failed one included."},
	{Name: "lotsman_upstream_transfer_probes_total", Type: "counter", Help: "Transfer probes by direction and result."},
	{Name: "lotsman_upstream_send_errors_total", Type: "counter", Help: "Errors an AWG upstream's device logged, such as failed sends."},
	{Name: "lotsman_upstream_last_handshake_timestamp_seconds", Type: "gauge", Help: "Unix time of the last handshake with the provider; 0 if none yet."},
	{Name: "lotsman_upstream_clients", Type: "gauge", Help: "Clients whose traffic is routed through the upstream, connected or not."},
	{Name: "lotsman_upstream_active_clients", Type: "gauge", Help: "Routed clients with a handshake in the last 3 minutes."},
	{Name: "lotsman_upstream_receive_bytes_total", Type: "counter", Help: "Bytes received from the provider."},
	{Name: "lotsman_upstream_transmit_bytes_total", Type: "counter", Help: "Bytes sent to the provider."},
	{Name: "lotsman_peer_receive_bytes_total", Type: "counter", Help: "Bytes received from the client."},
	{Name: "lotsman_peer_transmit_bytes_total", Type: "counter", Help: "Bytes sent to the client."},
	{Name: "lotsman_peer_last_handshake_timestamp_seconds", Type: "gauge", Help: "Unix time of the client's last handshake; 0 if none yet."},
	{Name: "lotsman_peer_upstream", Type: "gauge", Help: "1 for the upstream the client is routed through."},
	{Name: "lotsman_reroutes_total", Type: "counter", Help: "Times a client was routed to the upstream, including the first time."},
	{Name: "lotsman_reloads_total", Type: "counter", Help: "Configuration reloads by result."},
	{Name: "lotsman_firewall_repairs_total", Type: "counter", Help: "Times firewall rules removed by another tool were reinstalled."},

	{Name: "lotsman_users_with_devices", Type: "gauge", Help: "Users that have at least one device."},
	{Name: "lotsman_peers", Type: "gauge", Help: "Client devices."},
	{Name: "lotsman_peers_connected", Type: "gauge", Help: "Client devices with a handshake in the last 3 minutes."},
	{Name: "lotsman_peers_blocked", Type: "gauge", Help: "Client devices that no upstream fits: their traffic is dropped."},
	{Name: "lotsman_peer_connected", Type: "gauge", Help: "1 while the client has a handshake in the last 3 minutes."},
	{Name: "lotsman_incidents_open", Type: "gauge", Help: "Incidents open now, by upstream and kind."},
	{Name: "lotsman_incidents_opened_total", Type: "counter", Help: "Incidents opened since the daemon started, by upstream and kind."},

	{Name: "lotsman_host_cpus", Type: "gauge", Help: "Logical CPUs of the host."},
	{Name: "lotsman_host_cpu_seconds_total", Type: "counter", Help: "CPU time of all the host's cores by mode, busy or idle."},
	{Name: "lotsman_host_load1", Type: "gauge", Help: "Load average over 1 minute."},
	{Name: "lotsman_host_load5", Type: "gauge", Help: "Load average over 5 minutes."},
	{Name: "lotsman_host_load15", Type: "gauge", Help: "Load average over 15 minutes."},
	{Name: "lotsman_host_memory_total_bytes", Type: "gauge", Help: "Physical memory."},
	{Name: "lotsman_host_memory_available_bytes", Type: "gauge", Help: "Memory available to programs without swapping."},
	{Name: "lotsman_host_swap_total_bytes", Type: "gauge", Help: "Swap space."},
	{Name: "lotsman_host_swap_free_bytes", Type: "gauge", Help: "Swap space not in use."},
	{Name: "lotsman_host_uptime_seconds", Type: "gauge", Help: "Time since the host booted."},
	{Name: "lotsman_host_network_receive_bytes_total", Type: "counter", Help: "Bytes received by a network interface, loopback excluded."},
	{Name: "lotsman_host_network_transmit_bytes_total", Type: "counter", Help: "Bytes sent by a network interface."},
	{Name: "lotsman_host_network_receive_errors_total", Type: "counter", Help: "Receive errors of a network interface."},
	{Name: "lotsman_host_network_transmit_errors_total", Type: "counter", Help: "Transmit errors of a network interface."},
	{Name: "lotsman_host_network_receive_dropped_total", Type: "counter", Help: "Packets dropped on receive by a network interface."},
	{Name: "lotsman_host_network_transmit_dropped_total", Type: "counter", Help: "Packets dropped on transmit by a network interface."},
	{Name: "lotsman_host_conntrack_entries", Type: "gauge", Help: "Entries of the connection tracking table."},
	{Name: "lotsman_host_conntrack_limit", Type: "gauge", Help: "Size limit of the connection tracking table."},
	{Name: "lotsman_host_disk_total_bytes", Type: "gauge", Help: "Size of the filesystem holding the state directory."},
	{Name: "lotsman_host_disk_free_bytes", Type: "gauge", Help: "Free space of the filesystem holding the state directory."},
	{Name: "lotsman_database_size_bytes", Type: "gauge", Help: "Size of lotsman.db with its write-ahead log."},

	{Name: "process_cpu_seconds_total", Type: "counter", Help: "CPU time the daemon used."},
	{Name: "process_resident_memory_bytes", Type: "gauge", Help: "Resident memory of the daemon."},
	{Name: "process_open_fds", Type: "gauge", Help: "Open file descriptors of the daemon."},
	{Name: "process_start_time_seconds", Type: "gauge", Help: "Unix time the daemon started."},
	{Name: "go_goroutines", Type: "gauge", Help: "Goroutines of the daemon."},
	{Name: "go_memstats_alloc_bytes", Type: "gauge", Help: "Bytes of live and not yet collected heap objects."},
	{Name: "go_memstats_heap_inuse_bytes", Type: "gauge", Help: "Heap bytes in use."},
	{Name: "go_memstats_sys_bytes", Type: "gauge", Help: "Bytes the Go runtime obtained from the system."},
	{Name: "go_gc_cycles_total", Type: "counter", Help: "Completed garbage collections."},
	{Name: "go_gc_pause_seconds_total", Type: "counter", Help: "Total time the program was paused for garbage collection."},
}

// Metrics is the current snapshot for the Prometheus endpoint.
func (d *Daemon) Metrics() []metrics.Sample {
	return append(d.daemonMetrics(), d.hostMetrics()...)
}

func sample(name string, value float64, labels ...metrics.Label) metrics.Sample {
	return metrics.Sample{Name: name, Labels: labels, Value: value}
}

// daemonMetrics are the upstreams', clients' and incidents' series, read under d.mu.
func (d *Daemon) daemonMetrics() []metrics.Sample {
	d.mu.Lock()
	defer d.mu.Unlock()

	out := []metrics.Sample{
		sample("lotsman_build_info", 1, metrics.Label{Name: "version", Value: d.version}),
		sample("lotsman_client_mtu", float64(d.appliedClientMTU)),
		sample("lotsman_reloads_total", float64(d.reloads[0]), metrics.Label{Name: "result", Value: "ok"}),
		sample("lotsman_reloads_total", float64(d.reloads[1]), metrics.Label{Name: "result", Value: "error"}),
		sample("lotsman_firewall_repairs_total", float64(d.repairs)),
	}

	now := time.Now()
	handshakes := d.downstreamHandshakes()
	clients, active := map[string]int{}, map[string]int{}
	for key, p := range d.devicePeers {
		name, ok := d.assignments[p.IP]
		if !ok {
			continue
		}
		clients[name]++
		if now.Sub(handshakes[key]) < ActiveWindow {
			active[name]++
		}
	}
	for key, n := range d.incidentsOpened {
		labels := []metrics.Label{{Name: "upstream", Value: key.upstream}, {Name: "kind", Value: string(key.kind)}}
		out = append(out,
			sample("lotsman_incidents_opened_total", float64(n), labels...),
			sample("lotsman_incidents_open", boolean(d.incidents[key] != nil), labels...))
	}
	for _, u := range d.ups {
		up := metrics.Label{Name: "upstream", Value: u.Name}
		out = append(out,
			sample("lotsman_upstream_info", 1, up, metrics.Label{Name: "kind", Value: u.Kind}, metrics.Label{Name: "interface", Value: u.InterfaceName()}),
			sample("lotsman_upstream_up", boolean(u.Tracker.State() == health.Up), up),
			sample("lotsman_upstream_degraded", boolean(d.degraded(u)), up),
			sample("lotsman_upstream_probe_latency_seconds", u.Tracker.Latency().Seconds(), up),
			sample("lotsman_upstream_clients", float64(clients[u.Name]), up),
			sample("lotsman_upstream_active_clients", float64(active[u.Name]), up),
			sample("lotsman_reroutes_total", float64(d.reroutes[u.Name]), up),
		)
		if c := d.probes[u.Name]; c != nil {
			out = append(out,
				sample("lotsman_upstream_probes_total", float64(c[0]), up, metrics.Label{Name: "result", Value: "ok"}),
				sample("lotsman_upstream_probes_total", float64(c[1]), up, metrics.Label{Name: "result", Value: "fail"}),
			)
		}
		for _, kind := range []store.IncidentKind{probeDownload, probeUpload} {
			probe := metrics.Label{Name: "probe", Value: string(kind)}
			if c := d.transferCounts[transferCount{u.Name, kind}]; c != nil {
				out = append(out,
					sample("lotsman_upstream_transfer_probes_total", float64(c[0]), up, probe, metrics.Label{Name: "result", Value: "ok"}),
					sample("lotsman_upstream_transfer_probes_total", float64(c[1]), up, probe, metrics.Label{Name: "result", Value: "fail"}),
				)
			}
			if t := d.transfers[u]; t != nil && t.probes[kind] != nil {
				out = append(out, sample("lotsman_upstream_transfer_seconds", t.probes[kind].last.Seconds(), up, probe))
			}
		}
		if u.Key == nil {
			count, _ := u.errs.read()
			out = append(out, sample("lotsman_upstream_send_errors_total", float64(count), up))
		}
		st := u.link.Stats() // a proxy link's counters are the health round's: no helper request under d.mu
		if p := st.Peer; p != nil {
			out = append(out,
				sample("lotsman_upstream_last_handshake_timestamp_seconds", unixOrZero(p.LastHandshake), up),
				sample("lotsman_upstream_receive_bytes_total", float64(p.RxBytes), up),
				sample("lotsman_upstream_transmit_bytes_total", float64(p.TxBytes), up),
			)
		}
		if u.Key != nil {
			out = append(out, sample("lotsman_proxy_restarts_total", float64(d.restarts[u.Name]), up))
		}
		if f := st.Flows; f != nil {
			out = append(out,
				sample("lotsman_upstream_flows", float64(f.Flows), up),
				sample("lotsman_upstream_flows_refused_total", float64(f.Refused), up),
			)
		}
	}

	if d.down == nil {
		return out
	}
	status := map[awgconf.Key]tunnel.PeerStatus{}
	if peers, err := d.down.Peers(); err == nil {
		for _, p := range peers {
			status[p.PublicKey] = p
		}
	}
	users, connected, blocked := map[string]bool{}, 0, 0
	listen, _ := netip.ParseAddrPort(d.cfg.Metrics.Listen) // validated by config; zero when disabled
	includePeerNames := listen.Addr().IsLoopback()
	for key, p := range d.devicePeers {
		users[p.User] = true
		name, routed := d.assignments[p.IP]
		if !routed {
			blocked++
		}
		st, hasStatus := status[key]
		online := !st.LastHandshake.IsZero() && now.Sub(st.LastHandshake) < ActiveWindow
		if online {
			connected++
		}
		if !includePeerNames {
			continue
		}
		labels := []metrics.Label{{Name: "user", Value: p.User}, {Name: "device", Value: p.Device}}
		out = append(out, sample("lotsman_peer_connected", boolean(online), labels...))
		if hasStatus {
			out = append(out,
				sample("lotsman_peer_receive_bytes_total", float64(st.RxBytes), labels...),
				sample("lotsman_peer_transmit_bytes_total", float64(st.TxBytes), labels...),
				sample("lotsman_peer_last_handshake_timestamp_seconds", unixOrZero(st.LastHandshake), labels...),
			)
		}
		if routed {
			out = append(out, sample("lotsman_peer_upstream", 1, append(labels, metrics.Label{Name: "upstream", Value: name})...))
		}
	}
	return append(out,
		sample("lotsman_users_with_devices", float64(len(users))),
		sample("lotsman_peers", float64(len(d.devicePeers))),
		sample("lotsman_peers_connected", float64(connected)),
		sample("lotsman_peers_blocked", float64(blocked)),
	)
}

func boolean(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func unixOrZero(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.Unix())
}

// hostMetrics are the host's, the daemon process's and the Go runtime's series. The host's are the
// sampler's latest reading, so a scrape reads no files.
func (d *Daemon) hostMetrics() []metrics.Sample {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	out := []metrics.Sample{
		sample("process_start_time_seconds", float64(d.started.Unix())),
		sample("go_goroutines", float64(runtime.NumGoroutine())),
		sample("go_memstats_alloc_bytes", float64(mem.Alloc)),
		sample("go_memstats_heap_inuse_bytes", float64(mem.HeapInuse)),
		sample("go_memstats_sys_bytes", float64(mem.Sys)),
		sample("go_gc_cycles_total", float64(mem.NumGC)),
		sample("go_gc_pause_seconds_total", float64(mem.PauseTotalNs)/1e9),
	}
	h, ok := d.Host()
	if !ok {
		return out
	}
	mode := func(m string) metrics.Label { return metrics.Label{Name: "mode", Value: m} }
	out = append(out,
		sample("process_cpu_seconds_total", h.Process.CPUSeconds),
		sample("process_resident_memory_bytes", float64(h.Process.RSS)),
		sample("process_open_fds", float64(h.Process.OpenFiles)),
		sample("lotsman_host_cpus", float64(h.CPUs)),
		sample("lotsman_host_cpu_seconds_total", h.CPUBusySeconds, mode("busy")),
		sample("lotsman_host_cpu_seconds_total", h.CPUIdleSeconds, mode("idle")),
		sample("lotsman_host_load1", h.Load[0]),
		sample("lotsman_host_load5", h.Load[1]),
		sample("lotsman_host_load15", h.Load[2]),
		sample("lotsman_host_memory_total_bytes", float64(h.Memory.Total)),
		sample("lotsman_host_memory_available_bytes", float64(h.Memory.Available)),
		sample("lotsman_host_swap_total_bytes", float64(h.Memory.SwapTotal)),
		sample("lotsman_host_swap_free_bytes", float64(h.Memory.SwapFree)),
		sample("lotsman_host_uptime_seconds", h.Uptime.Seconds()),
	)
	for _, i := range h.Interfaces {
		l := metrics.Label{Name: "interface", Value: i.Name}
		out = append(out,
			sample("lotsman_host_network_receive_bytes_total", float64(i.RxBytes), l),
			sample("lotsman_host_network_transmit_bytes_total", float64(i.TxBytes), l),
			sample("lotsman_host_network_receive_errors_total", float64(i.RxErrors), l),
			sample("lotsman_host_network_transmit_errors_total", float64(i.TxErrors), l),
			sample("lotsman_host_network_receive_dropped_total", float64(i.RxDropped), l),
			sample("lotsman_host_network_transmit_dropped_total", float64(i.TxDropped), l),
		)
	}
	if c := h.Conntrack; c != nil {
		out = append(out, sample("lotsman_host_conntrack_entries", float64(c.Count)), sample("lotsman_host_conntrack_limit", float64(c.Max)))
	}
	if dk := h.Disk; dk != nil {
		out = append(out,
			sample("lotsman_host_disk_total_bytes", float64(dk.Total)),
			sample("lotsman_host_disk_free_bytes", float64(dk.Free)),
			sample("lotsman_database_size_bytes", float64(dk.Database)),
		)
	}
	return out
}
