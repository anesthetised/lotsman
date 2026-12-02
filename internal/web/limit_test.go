package web

import (
	"net/netip"
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/ratelimit"
)

func TestSignInLimiterSaturation(t *testing.T) {
	now := time.Unix(0, 0)
	l := limiter{buckets: ratelimit.NewWithCapacity[netip.Prefix](time.Minute, 2, 2)}
	a := netip.MustParseAddr("192.0.2.1")
	b := netip.MustParseAddr("192.0.2.2")
	c := netip.MustParseAddr("192.0.2.3")
	for range 2 {
		if !l.allow(a, now) {
			t.Fatal("initial burst refused")
		}
	}
	if !l.allow(b, now) {
		t.Fatal("initial bursts refused")
	}
	if l.allow(c, now) || l.allow(a, now) {
		t.Fatal("capacity pressure admitted an extra attempt")
	}
	now = now.Add(time.Minute)
	if !l.allow(c, now) {
		t.Fatal("a refilled bucket did not make room for a new client")
	}
	if !l.allow(a, now) {
		t.Fatal("the exhausted client should have recovered one attempt")
	}
	if l.allow(a, now) {
		t.Fatal("the exhausted client should have recovered exactly one attempt")
	}
}
