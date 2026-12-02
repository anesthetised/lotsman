// Package ratelimit limits events per key, such as a user or a client
// address, with a token bucket for each.
package ratelimit

import (
	"container/heap"
	"math"
	"sync"
	"time"
)

// Limiter allows burst events at once per key, and then one more every
// interval. Time is passed in, so callers and tests choose the clock.
type Limiter[K comparable] struct {
	every    time.Duration
	maxDebt  time.Duration // time to refill burst-1 tokens
	capacity int

	mu      sync.Mutex
	buckets map[K]*bucket[K]
	byFull  refillHeap[K]
}

type bucket[K comparable] struct {
	key    K
	at     time.Time // last event, to handle a clock stepping back
	fullAt time.Time // when all spent tokens have been replenished
	index  int       // in byFull
}

// New remembers up to 1024 keys.
func New[K comparable](every time.Duration, burst int) *Limiter[K] {
	return NewWithCapacity[K](every, burst, 1024)
}

// NewWithCapacity refuses new keys at capacity until a tracked bucket is full.
// The interval, burst and capacity must be positive and the full refill time
// must fit in a time.Duration.
func NewWithCapacity[K comparable](every time.Duration, burst, capacity int) *Limiter[K] {
	if every <= 0 || burst <= 0 || capacity <= 0 {
		panic("ratelimit: interval, burst and capacity must be positive")
	}
	if time.Duration(burst) > math.MaxInt64/every {
		panic("ratelimit: full refill duration overflows")
	}
	return &Limiter[K]{
		every: every, maxDebt: time.Duration(burst-1) * every, capacity: capacity,
		buckets: make(map[K]*bucket[K]),
	}
}

// Allow takes one event's token for key and reports whether there was one.
func (l *Limiter[K]) Allow(key K, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if l.wait(b, now) > 0 {
		return false
	}
	if b != nil {
		if now.Before(b.at) {
			now = b.at
		}
		if b.fullAt.Before(now) {
			b.fullAt = now
		}
		b.at = now
		b.fullAt = b.fullAt.Add(l.every)
		heap.Fix(&l.byFull, b.index)
		return true
	}

	if len(l.buckets) == l.capacity {
		// wait established that this bucket is full. Reuse its heap slot.
		b = l.byFull[0]
		delete(l.buckets, b.key)
		*b = bucket[K]{key: key, at: now, fullAt: now.Add(l.every)}
		heap.Fix(&l.byFull, 0)
	} else {
		b = &bucket[K]{key: key, at: now, fullAt: now.Add(l.every)}
		heap.Push(&l.byFull, b)
	}
	l.buckets[key] = b
	return true
}

// Exhausted reports whether key would be refused, without taking a token.
func (l *Limiter[K]) Exhausted(key K, now time.Time) bool {
	return l.Wait(key, now) > 0
}

// Wait is how long until key can take a token, including admission at capacity.
func (l *Limiter[K]) Wait(key K, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.wait(l.buckets[key], now)
}

func (l *Limiter[K]) wait(b *bucket[K], now time.Time) time.Duration {
	if b == nil {
		if len(l.buckets) < l.capacity {
			return 0
		}
		return max(0, l.byFull[0].fullAt.Sub(now))
	}
	if now.Before(b.at) {
		now = b.at
	}
	return max(0, b.fullAt.Add(-l.maxDebt).Sub(now))
}

// Keeping a single node per key bounds memory. The first bucket is always
// the cheapest safe replacement: checking admission takes O(1), spending
// a token O(log capacity), and no call scans the table.
type refillHeap[K comparable] []*bucket[K]

func (h refillHeap[K]) Len() int           { return len(h) }
func (h refillHeap[K]) Less(i, j int) bool { return h[i].fullAt.Before(h[j].fullAt) }
func (h refillHeap[K]) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *refillHeap[K]) Push(x any) {
	b := x.(*bucket[K])
	b.index = len(*h)
	*h = append(*h, b)
}

func (h *refillHeap[K]) Pop() any {
	last := len(*h) - 1
	b := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return b
}
