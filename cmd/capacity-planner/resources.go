package main

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The decode inputs' per-resource rows (docs/proposals/shared-knee.md,
// step 6; saturation's resource rows): for each engine and request-path
// pod resource the recording read, the use, the onset, the full capacity,
// the headroom left to the onset and what they rest on, at the replica
// count the question prices and the load the recording carried. A panel tab
// on the serving components' state reads these; the knee they set is in the
// answer's own knee and bound_by. Absent where the recording holds no
// container series, so no answer without them changes.

// wireResource is one resource row. A figure with no reading is absent
// (nil), never zero.
type wireResource struct {
	Component   string        `json:"component"`
	Resource    string        `json:"resource"`
	Unit        string        `json:"unit"`
	Use         *float64      `json:"use,omitempty"`
	Onset       *wireLimit    `json:"onset,omitempty"`
	Full        *wireLimit    `json:"full,omitempty"`
	Utilization *float64      `json:"utilization,omitempty"`
	Headroom    *float64      `json:"headroom,omitempty"`
	Knee        *wireLimit    `json:"knee,omitempty"`
	FleetKnee   *float64      `json:"fleetKnee,omitempty"`
	Basis       string        `json:"basis"`
	Flags       []whatif.Flag `json:"flags,omitempty"`
}

// wireLimit is a limit's value and how it was found (whatif.LimitSource):
// a lower bound reads "at least".
type wireLimit struct {
	Value  float64 `json:"value"`
	Source string  `json:"source"`
}

// finitePtr is &x where x is finite, nil otherwise.
func finitePtr(x float64) *float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return nil
	}
	return &x
}

// limitOf is l on the wire, nil where it was not seen.
func limitOf(l whatif.Limit) *wireLimit {
	if math.IsNaN(l.Value) || math.IsInf(l.Value, 0) {
		return nil
	}
	return &wireLimit{Value: l.Value, Source: string(l.Source)}
}

// resourcesOf is the decode variant's resource rows at a count of replicas
// and the fleet rate the recording carried (each engine row's last rate
// times the recorded replicas), nil without rows.
func resourcesOf(models []whatif.ResourceModel, recorded, replicas int) []wireResource {
	if len(models) == 0 {
		return nil
	}
	fleet := math.NaN()
	for _, m := range models {
		if m.Component == domain.ComponentEngine {
			fleet = m.NowRate * float64(max(recorded, 1))
			break
		}
	}
	if math.IsNaN(fleet) {
		for _, m := range models {
			fleet = m.NowRate * float64(max(m.Pods, 1))
			break
		}
	}
	rows := whatif.RowsAt(models, fleet, replicas)
	out := make([]wireResource, len(rows))
	for i, r := range rows {
		w := wireResource{Component: r.Component, Resource: string(r.Resource), Unit: r.Unit, Use: finitePtr(r.Use),
			Onset: limitOf(r.Onset), Full: limitOf(r.Full), Utilization: finitePtr(r.Utilization),
			Headroom: finitePtr(r.Headroom), Knee: limitOf(r.Knee), Basis: r.Basis, Flags: r.Flags}
		if k := limitOf(r.Knee); k != nil {
			pods := replicas
			if r.Component != domain.ComponentEngine {
				pods = models[i].Pods
			}
			w.FleetKnee = finitePtr(k.Value * float64(max(pods, 1)))
		}
		out[i] = w
	}
	return out
}
