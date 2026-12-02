package ratelimit

import (
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := New[string](time.Minute, 3)
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		if !l.Allow("alice", now) {
			t.Fatalf("event %d of the burst refused", i+1)
		}
	}
	if !l.Exhausted("alice", now) || l.Allow("alice", now) {
		t.Fatal("event past the burst allowed")
	}
	if l.Exhausted("bob", now) || !l.Allow("bob", now) {
		t.Error("alice's limit applied to bob")
	}
	// Exhausted takes nothing: a check is not an event.
	for range 10 {
		l.Exhausted("carol", now)
	}
	if !l.Allow("carol", now) {
		t.Error("checks used up carol's tokens")
	}

	if l.Allow("alice", now.Add(59*time.Second)) {
		t.Error("allowed before a token came back")
	}
	if !l.Allow("alice", now.Add(time.Minute)) || l.Allow("alice", now.Add(time.Minute)) {
		t.Error("want exactly one event a minute later")
	}
	// A long rest refills to the burst, no further.
	later := now.Add(time.Hour)
	for i := range 3 {
		if !l.Allow("alice", later) {
			t.Fatalf("event %d after a rest refused", i+1)
		}
	}
	if l.Allow("alice", later) {
		t.Error("the bucket filled past the burst")
	}
	// A clock that steps back takes nothing away and gives nothing.
	if l.Allow("alice", later.Add(-time.Hour)) {
		t.Error("a clock step back refilled the bucket")
	}
}

func TestCapacityAndRetry(t *testing.T) {
	const capacity = 2
	l := NewWithCapacity[int](time.Minute, 2, capacity)
	now := time.Unix(0, 0)
	for range 2 {
		if !l.Allow(0, now) {
			t.Fatal("initial allowance refused for key 0")
		}
	}
	if !l.Allow(1, now) {
		t.Fatal("initial allowance refused for key 1")
	}
	later := now.Add(15 * time.Second)
	for key := 2; key < 12; key++ {
		if !l.Exhausted(key, later) || l.Allow(key, later) {
			t.Fatalf("admitted key %d while saturated", key)
		}
		if w := l.Wait(key, later); w != 45*time.Second {
			t.Fatalf("new key wait = %s, want 45s", w)
		}
	}
	if !l.Exhausted(0, later) || l.Wait(0, later) != 45*time.Second {
		t.Fatal("existing budget changed under pressure")
	}
	if !l.Allow(1, later) {
		t.Fatal("remaining token in a tracked bucket refused")
	}
	if w := l.Wait(2, later); w != 105*time.Second {
		t.Fatalf("new key wait after using the remaining token = %s, want 105s", w)
	}

	later = now.Add(2 * time.Minute)
	for key := 2; key < 12; key++ {
		if l.Exhausted(key, later) || l.Wait(key, later) != 0 {
			t.Fatal("a non-consuming check took a recovered slot")
		}
	}
	if !l.Allow(2, later) || !l.Allow(3, later) || l.Allow(4, later) {
		t.Fatal("recovered slots did not admit exactly two new clients")
	}
	if n := len(l.buckets); n != capacity {
		t.Errorf("kept %d buckets, want %d", n, capacity)
	}
}

func TestWait(t *testing.T) {
	now := time.Unix(0, 0)
	l := New[string](time.Minute, 1)
	if w := l.Wait("a", now); w != 0 {
		t.Errorf("wait with a token = %s, want 0", w)
	}
	l.Allow("a", now)
	if w := l.Wait("a", now.Add(15*time.Second)); w != 45*time.Second {
		t.Errorf("wait a quarter in = %s, want 45s", w)
	}
}
