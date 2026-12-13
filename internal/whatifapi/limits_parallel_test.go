package whatifapi

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A plan prices the limits of one replica more of each role at once, not in
// turn (planner.priceLimits): on the live P/D recording the plus-one limits
// priced in turn were most of a 3.4-5.7 s plan, and the panel asks some
// sixty plans of a window. Here each plus-one PlainLimits waits up to 2 s
// for the other to start. The negative control is the loop in turn: the
// first waits out the 2 s alone, and no two are ever in flight together.
func TestPlanPricesThePlusOneLimitsAtOnce(t *testing.T) {
	r := &stubResolver{}
	var inFlight, most atomic.Int64
	both := make(chan struct{})
	var closed atomic.Bool
	r.onPlainLimits = func(int64) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		if n >= 2 && closed.CompareAndSwap(false, true) {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(2 * time.Second):
		}
	}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	start := time.Now()
	plan(t, h, PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}}})
	assert.GreaterOrEqual(t, most.Load(), int64(2), "the plus-one limits were priced in turn")
	assert.Less(t, time.Since(start), 2*time.Second, "a plus-one limit waited out the other")
}
