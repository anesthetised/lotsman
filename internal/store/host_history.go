package store

import (
	"time"
)

// HostSample is the host's minute: the gauges as means over it and the
// uplink's bytes as sums.
type HostSample struct {
	Time              time.Time // the minute's start; set by queries, AddHostSample takes it as an argument
	CPU, Load1        float64
	MemUsed, SwapUsed uint64
	Conntrack         uint64
	RxBytes, TxBytes  uint64
	ProcessRSS        uint64
}

// AddHostSample writes one minute of the host. A minute that is written
// twice, such as after the clock stepped back, keeps the later gauges and
// the bytes of both.
func (s *Store) AddHostSample(ts time.Time, h HostSample) error {
	_, err := s.db.Exec(`INSERT INTO host_samples (ts, cpu, load1, mem_used, swap_used, conntrack, rx_bytes, tx_bytes, rss)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (ts) DO UPDATE SET cpu = excluded.cpu, load1 = excluded.load1, mem_used = excluded.mem_used,
			swap_used = excluded.swap_used, conntrack = excluded.conntrack, rss = excluded.rss,
			rx_bytes = rx_bytes + excluded.rx_bytes, tx_bytes = tx_bytes + excluded.tx_bytes`,
		ts.Unix(), h.CPU, h.Load1, int64(h.MemUsed), int64(h.SwapUsed), int64(h.Conntrack), int64(h.RxBytes), int64(h.TxBytes), int64(h.ProcessRSS))
	return err
}

// HostSamples returns the host's history in [from, to) as samples of step,
// which must be a multiple of the minute and align from and to to it. Steps
// with no sample are left out. A step is the mean of the gauges and the sum
// of the bytes over the rows in it, an hour row counting as the sixty
// minutes it folded.
func (s *Store) HostSamples(from, to time.Time, step time.Duration) ([]HostSample, error) {
	rows, err := s.db.Query(`SELECT bucket, SUM(cpu * w) / SUM(w), SUM(load1 * w) / SUM(w),
			CAST(ROUND(SUM(mem_used * w) / SUM(w)) AS INTEGER), CAST(ROUND(SUM(swap_used * w) / SUM(w)) AS INTEGER),
			CAST(ROUND(SUM(conntrack * w) / SUM(w)) AS INTEGER), SUM(rx_bytes), SUM(tx_bytes),
			CAST(ROUND(SUM(rss * w) / SUM(w)) AS INTEGER)
		FROM (
			SELECT ts - ts % ?1 AS bucket, cpu, load1, mem_used, swap_used, conntrack, rx_bytes, tx_bytes, rss, 1 AS w
				FROM host_samples WHERE ts >= ?2 AND ts < ?3
			UNION ALL
			SELECT ts - ts % ?1, cpu, load1, mem_used, swap_used, conntrack, rx_bytes, tx_bytes, rss, 60
				FROM host_hour_samples WHERE ts >= ?2 AND ts < ?3
		) GROUP BY bucket ORDER BY bucket`, int64(step/time.Second), from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostSample
	for rows.Next() {
		var bucket, mem, swap, conntrack, rx, tx, rss int64
		var h HostSample
		if err := rows.Scan(&bucket, &h.CPU, &h.Load1, &mem, &swap, &conntrack, &rx, &tx, &rss); err != nil {
			return nil, err
		}
		h.Time = time.Unix(bucket, 0).UTC()
		h.MemUsed, h.SwapUsed, h.Conntrack, h.RxBytes, h.TxBytes, h.ProcessRSS = uint64(mem), uint64(swap), uint64(conntrack), uint64(rx), uint64(tx), uint64(rss)
		out = append(out, h)
	}
	return out, rows.Err()
}
