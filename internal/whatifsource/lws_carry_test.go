package whatifsource

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// carrySteps is the steps a carry test captures: three, 15 s apart.
const carrySteps = 3

// t1 is the middle step, where a scrape is missed or a Pod reads 0.
var t1 = t0.Add(15 * time.Second)

// carryFleet captures a fleet of 5 prefill and 10 decode groups, 4 Pods of
// 8 GPUs each, every Pod an engine, over carrySteps steps; dec edits the
// decode role.
func carryFleet(t *testing.T, edit func(dec *lwsRole)) decoded {
	t.Helper()
	srv := promtest.New()
	t.Cleanup(srv.Close)
	dec := decodeRole(everyPod)
	dec.groups = 10
	pre := prefillRole(everyPod)
	pre.groups = 5
	if edit != nil {
		edit(&dec)
	}
	dec.add(t, srv)
	pre.add(t, srv)
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0.Add((carrySteps - 1) * 15 * time.Second),
		Step: 15 * time.Second, KubeStateMetrics: true}
	d, _ := capture(t, opts)
	require.Len(t, d.cycles, carrySteps)
	return d
}

// counted is a cycle's replicas of a variant: current and pending as the
// states give them, serving as the collector's Ready rows count them, and
// rows all its rows.
type counted struct{ current, pending, serving, rows int }

func countsOf(states []domain.VariantReplicaState, rows []domain.ReplicaMetrics, variant string) counted {
	var c counted
	for _, s := range states {
		if s.VariantName == variant {
			c.current, c.pending = s.CurrentReplicas, s.PendingReplicas
		}
	}
	for _, r := range rows {
		if r.VariantName != variant {
			continue
		}
		c.rows++
		if r.Ready {
			c.serving++
		}
	}
	return c
}

// A fleet of a constant 5 prefill and 10 decode groups reads 5 and 10
// serving at every step, where one scrape missed a worker's series at the
// middle step: its Ready sample (i), or its labels, which put it in its
// group (ii). A missed sample is the last one within a scrape, not a 0 and
// not a Pod out of its group. Before, (i) read the worker not Ready, so the
// whole group: 9 decode serving and 1 pending at that step. (ii), and a
// Pod missed whole, read right before too; they hold it.
func TestCapture_AMissedScrapeKeepsTheServingCount(t *testing.T) {
	const worker = "m-abc-decode-3-2"
	for name, field := range map[string]func(KSM) string{
		"Ready missed":                   func(k KSM) string { return k.PodReady },
		"labels missed":                  func(k KSM) string { return k.PodLabels },
		"every series of the Pod missed": func(KSM) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			k := KSMQueries(testNS)
			d := carryFleet(t, func(dec *lwsRole) {
				dec.missed = func(query, pod string, at time.Time) bool {
					q := field(k)
					return pod == worker && at.Equal(t1) && (q == "" || query == q)
				}
			})
			for i, c := range d.cycles {
				assert.Equal(t, counted{current: 10, serving: 10, rows: 10}, countsOf(c.Input.VariantStates, c.Input.ReplicaMetrics, "m-decode"), "step %d: decode", i)
				assert.Equal(t, counted{current: 5, serving: 5, rows: 5}, countsOf(c.Input.VariantStates, c.Input.ReplicaMetrics, "m-prefill"), "step %d: prefill", i)
			}
		})
	}
}

// A worker whose Ready reads 0 at a step is not Ready there, carried or
// not: its group is pending and not serving at that step alone.
func TestCapture_AReadyThatReadsZeroStillDropsTheGroup(t *testing.T) {
	const worker = "m-abc-decode-3-2"
	d := carryFleet(t, func(dec *lwsRole) {
		dec.zeroAt = func(pod string, at time.Time) bool { return pod == worker && at.Equal(t1) }
	})
	for i, c := range d.cycles {
		want := counted{current: 10, serving: 10, rows: 10}
		if i == 1 {
			want = counted{current: 10, pending: 1, serving: 9, rows: 10}
		}
		assert.Equal(t, want, countsOf(c.Input.VariantStates, c.Input.ReplicaMetrics, "m-decode"), "step %d", i)
	}
}

// A Ready sample that stays absent for longer than a scrape is carried for
// a minute, no more: past it the worker is not Ready, and its group
// pending.
func TestCapture_AReadyAbsentForLongerThanAScrapeIsNotCarried(t *testing.T) {
	const worker = "m-abc-decode-1-2"
	srv := promtest.New()
	t.Cleanup(srv.Close)
	dec := decodeRole(everyPod)
	k := KSMQueries(testNS)
	dec.missed = func(query, pod string, at time.Time) bool {
		return query == k.PodReady && pod == worker && !at.Before(t1)
	}
	dec.add(t, srv)
	prefillRole(everyPod).add(t, srv)
	steps := int(ksmCarry/(15*time.Second)) + 2
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0.Add(time.Duration(steps-1) * 15 * time.Second),
		Step: 15 * time.Second, KubeStateMetrics: true}
	d, _ := capture(t, opts)
	require.Len(t, d.cycles, steps)
	for i := 1; i < steps-1; i++ {
		c := countsOf(d.cycles[i].Input.VariantStates, d.cycles[i].Input.ReplicaMetrics, "m-decode")
		assert.Equal(t, counted{current: 2, serving: 2, rows: 2}, c, "step %d: within a minute, carried", i)
	}
	last := countsOf(d.cycles[steps-1].Input.VariantStates, d.cycles[steps-1].Input.ReplicaMetrics, "m-decode")
	assert.Equal(t, counted{current: 2, pending: 1, serving: 1, rows: 2}, last, "past a minute, not Ready")
}
