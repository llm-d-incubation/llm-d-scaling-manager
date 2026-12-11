package whatifapi

import "github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"

// answerRefusedBucket is the day plan's always-answer rule, whatif's
// (whatif.AnswerRefused) on a bucket: db, a bucket the plan could not size
// for reason, is answered anyway, at its safe edge, flagged
// whatif.AnsweredRefusal and whatif.RefusedReason(reason), so that the
// plan never leaves a bucket without a fleet. Every refusal a bucket meets
// is answered here and nowhere else.
//
//   - A bucket whose need was found and is then doubted (a gap in the
//     window borders it, refuseGapAtPeak) keeps that need as a lower bound
//     (DayNeeded.AtLeast): the gap may hide minutes busier than the bucket
//     read.
//   - A bucket nothing bounds (no decode line nor knee, no aggregated term,
//     a fleet refused at more replicas than one) is answered at the largest
//     count searched, flagged FlagSLOUnmetAtMax and whatif.NothingKnown: its
//     band runs from one replica to the bound, and the need is at most the
//     bound only if the bound holds it. prefill is whether the bucket's
//     fleet has a prefill role to size.
//
// A bucket whose pricing ran past its share of the plan budget
// (budgetSpent) is not answered here: that is no model's gap, as an input
// error is not (whatif.Stands).
func (q *dayQuestion) answerRefusedBucket(db *DayBucket, reason string, prefill bool) {
	db.Flags = appendNew(db.Flags, string(whatif.AnsweredRefusal), string(whatif.RefusedReason(whatif.Reason(reason))))
	db.Status = BucketSized
	if db.Needed != nil {
		db.Needed.AtLeast = true
		return
	}
	n := &DayNeeded{Decode: q.bound.Decode, AtLeast: true}
	if prefill {
		p := q.bound.Prefill
		n.Prefill = &p
	}
	db.Needed, db.Limit, db.HadLimit, db.Unmet, db.UnmetRole = n, nil, nil, nil, ""
	db.Verdict = DayVerdictUnder
	db.Flags = appendNew(db.Flags, FlagSLOUnmetAtMax, string(whatif.NothingKnown))
}

// nothingBoundsEffect is the effect of a refusal that leaves nothing to bound
// a bucket's pods (answerRefusedBucket), in words.
const nothingBoundsEffect = "Nothing the models price bounds the pods: each such bucket is answered at the largest count searched, " +
	"flagged NothingKnown and SLOUnmetAtMax, its band from one replica to that count."
