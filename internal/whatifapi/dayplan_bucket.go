package whatifapi

import (
	"context"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// DayPlanFit is a day plan's sizing held on one fit, to size one bucket of
// samples at a time: the controller sizing on the planner's fit
// (slo.SwitchSizesOnPlannerFit) sizes its trailing samples with it each
// cycle, through the code DayPlan sizes each of its buckets with. Not safe
// for concurrent use.
type DayPlanFit struct {
	e   *inputsEntry
	req DayPlanRequest
}

// NewDayPlanFit is the day plan of req held on res, as DayPlan would read
// them: the aggregated models of a fleet with no prefill role, and the
// experimental models where req asks them, fitted once, on res's own
// series.
func NewDayPlanFit(res *Resolved, req DayPlanRequest) *DayPlanFit {
	doc := res.Inputs
	e := &inputsEntry{id: contentID("inputs", res.Content), doc: doc, pricer: res.Pricer, series: res.Series, latency: res.Latency}
	if doc.Fleet.Prefill == nil {
		e.mixture, e.engine = res.Mixture, res.Engine
		e.agg = &aggOnce{}
	}
	if req.ExperimentalModels && doc.Fleet.Prefill != nil {
		o := res.TTFTModel
		if o.Model == "" {
			o = TTFTModelOptions{Model: string(whatif.QueueRankMixture), Stratified: whatif.DefaultRankMixtureStratified}
		}
		withModels(e, res, o)
		e.mixture, e.decode, e.engine = res.Mixture, res.Decode, res.Engine
	}
	req.InputsID = e.id
	return &DayPlanFit{e: e, req: req}
}

// Bucket is samples sized as one bucket of the day plan, the bucket DayPlan
// would size were they its cycles: its rate statistic, shape, fleet needed
// and limit, on the fit. samples are the cycles' own, oldest first, and
// need not fall in one aligned bucket: the bucket starts at the last one's
// aligned start.
func (f *DayPlanFit) Bucket(ctx context.Context, samples []SeriesSample) (*DayBucket, error) {
	if len(samples) == 0 {
		return nil, InputErrorf("no cycles to size a bucket from")
	}
	e := *f.e
	e.series, e.latency = slices.Clone(samples), nil
	q, err := dayQuestionOf(&e, f.req)
	if err != nil {
		return nil, err
	}
	q.oneBucket = true
	out, err := q.plan(ctx)
	if err != nil {
		return nil, err
	}
	if len(out.Buckets) != 1 {
		return nil, InputErrorf("sized %d buckets of one", len(out.Buckets))
	}
	return &out.Buckets[0], nil
}
