package whatifapi

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// dayWork is one bucket of a day plan that reached pricing: what the plan
// read of it, and what pricing it made of it.
type dayWork struct {
	// at is the bucket's index in the plan's buckets.
	at int
	// db is the bucket, as read, then as priced.
	db     DayBucket
	k      Knobs
	models *experimentalModels
	rate   float64

	// g is the bucket's group; refused, what pricing it refused, in the
	// order it was refused; partial, its share of the budget ran out;
	// aggOK, its aggregated group was made; err, the error that stops the
	// plan.
	g       *dayGroup
	refused []DayRefusal
	partial bool
	aggOK   bool
	err     error
}

// priceDayWorks prices each lane's buckets in order, and the lanes side by
// side, at most GOMAXPROCS at once. It returns each lane's group: the one
// its first bucket made, nil where none was (an aggregated lane, whose
// every bucket is its own group, or a group refused by an error).
//
// A lane is one group's buckets (one shape), so a group's sizer, with its
// caches and the rate it is set to, is only ever used by one goroutine, in
// bucket order: each group prices exactly the fleets it priced when the
// plan sized one bucket after another, and the plan's answer is the same.
// The pricer and the models are shared between lanes as they are between a
// server's requests. Measured on a recorded hour of a P/D fleet (13
// buckets of 5 minutes, each its own shape): the buckets took 73 s of a 113
// s plan one after another.
func (q *dayQuestion) priceDayWorks(ctx context.Context, lanes [][]*dayWork) []*dayGroup {
	made := make([]*dayGroup, len(lanes))
	slots := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))
	// The buckets priced at once, which their shares of the budget are
	// split by (budgetShare).
	atOnce := min(cap(slots), len(lanes))
	// The buckets not yet started, in every lane: only buckets that reach
	// pricing, so a window's idle buckets take no share.
	var unstarted atomic.Int64
	for _, lane := range lanes {
		unstarted.Add(int64(len(lane)))
	}
	var wg sync.WaitGroup
	for i, lane := range lanes {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			made[i] = q.priceLane(ctx, lane, atOnce, &unstarted)
		}()
	}
	wg.Wait()
	return made
}

// priceLane prices lane's buckets in order, stopping at the first error
// (the plan stops there too), and returns the group they share; nil for an
// aggregated lane. atOnce is the lanes priced side by side; unstarted, the
// buckets of every lane not yet started. A bucket's share is of the parts
// left when it starts: it, the buckets not yet started, and the hours'
// confirmation (budgetShare).
func (q *dayQuestion) priceLane(ctx context.Context, lane []*dayWork, atOnce int, unstarted *atomic.Int64) *dayGroup {
	var g *dayGroup
	for _, w := range lane {
		left := int(unstarted.Add(-1)) + 2
		share, done := budgetShare(ctx, left, atOnce)
		var err error
		if q.agg != nil {
			if w.g, err = q.aggGroup(w.db.Start.Add(-time.Nanosecond), w.db.Start.Add(q.step-time.Nanosecond), w.k, w.db.Actual.Decode, w.rate, &w.refused); err == nil {
				w.aggOK = true
			}
		} else {
			if g == nil {
				g, err = q.group(share, w.k, w.models, &w.refused)
			}
			w.g = g
		}
		if err == nil {
			err = q.sizeBucket(share, w.g, &w.db, w.rate, &w.refused)
		}
		done()
		if shareSpent(err, share, ctx) {
			budgetSpent(&w.db, &w.refused)
			w.partial, err = true, nil
		}
		if err != nil {
			w.err = err
			return g
		}
	}
	if q.agg != nil {
		return nil
	}
	return g
}
