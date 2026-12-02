package web

import (
	"net/netip"
	"time"

	"github.com/anesthetised/lotsman/internal/ratelimit"
)

// A sign-in client is an IPv4 address or an IPv6 /64, which one host
// usually holds whole.
type limiter struct {
	buckets *ratelimit.Limiter[netip.Prefix]
}

func newLimiter(burst int, interval time.Duration) *limiter {
	return &limiter{buckets: ratelimit.NewWithCapacity[netip.Prefix](interval, burst, 10000)}
}

func (l *limiter) allow(a netip.Addr, now time.Time) bool {
	return l.buckets.Allow(clientPrefix(a), now)
}

func clientPrefix(a netip.Addr) netip.Prefix {
	bits := a.BitLen()
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}
