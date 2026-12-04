package whatifapi

import (
	"context"
	"sync"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// sharedMemo lets several searches of one group, each at its own rate, price
// into the group's caches at once (LimitCurve.Warm): every cache read and
// write holds mu, and a fleet another search is pricing is waited for, not
// priced twice. A fleet's limits do not depend on the rate a search asks,
// and a search's path depends only on those limits, so the caches end as
// one search after another would leave them.
type sharedMemo struct {
	mu       sync.Mutex
	inflight map[memoKey]chan struct{}
}

// memoKey names one cache entry: a fleet of the sizer's caches (plain or
// not), or decode's own limit at a count.
type memoKey struct {
	n      FleetCounts
	plain  bool
	decode bool
}

// newSharedMemo is an empty memo.
func newSharedMemo() *sharedMemo {
	return &sharedMemo{inflight: map[memoKey]chan struct{}{}}
}

// do returns the cached value get finds, or prices it with price, once,
// storing it with put; a key another caller is pricing is waited for.
// get and put run under mu; price does not.
func do[V any](ctx context.Context, m *sharedMemo, key memoKey, get func() (V, bool), put func(V),
	price func() (V, error)) (V, error) {
	for {
		m.mu.Lock()
		if v, ok := get(); ok {
			m.mu.Unlock()
			return v, nil
		}
		if ch, busy := m.inflight[key]; busy {
			m.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				var zero V
				return zero, ctx.Err()
			}
		}
		ch := make(chan struct{})
		m.inflight[key] = ch
		m.mu.Unlock()
		v, err := price()
		m.mu.Lock()
		if err == nil {
			put(v)
		}
		delete(m.inflight, key)
		close(ch)
		m.mu.Unlock()
		return v, err
	}
}

// readEval is cache[n] under m's lock where m is set.
func (m *sharedMemo) readEval(cache map[FleetCounts]sizeEval, n FleetCounts) sizeEval {
	if m == nil {
		return cache[n]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return cache[n]
}

// readLimit is limits[d] under m's lock where m is set.
func (m *sharedMemo) readLimit(limits map[int]whatif.Result, d int) whatif.Result {
	if m == nil {
		return limits[d]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return limits[d]
}
