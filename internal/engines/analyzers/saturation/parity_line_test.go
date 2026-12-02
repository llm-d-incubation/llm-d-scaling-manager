package saturation

import (
	"testing"
	"time"

	"github.com/go-logr/zapr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The line against the token rate a replica reports is one rule,
// itl.LineRule, for the controller's per-replica check (noteLineMismatch) and
// the planner's window of rows (whatif.CheckLine), with each side's
// difference kept as an option (issue
// llm-d-incubation/llm-d-scaling-manager#169): the controller prices every
// sequence the fill implies and reads the error without its sign; the
// planner caps the sequences at the replica's batch cap, as its prices do,
// and keeps the sign. Each case reads one replica both ways.
func TestParity_TheLineCheckIsOneRule(t *testing.T) {
	require.Equal(t, itl.LineRule{}, lineMismatchRule, "the controller's rule is the zero rule")

	const k = 0.5
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	capacityTokens := whatif.CapacityTokens(tracedParams, 1, tracedKv)
	replicaCap := tracedParams.MaxNumSeqs
	// logged is noteLineMismatch's line for one decode replica, and its error.
	logged := func(observed, kvReq float64) (bool, float64) {
		core, logs := observer.New(zapcore.Level(-logging.DEFAULT))
		rm := domain.ReplicaMetrics{PodName: "d0", VariantName: "decode-v", Ready: true,
			KvUsageInstant: k, GenerationTokenRate: observed, TotalKvCapacityTokens: tracedKv}
		NewSaturationAnalyzer(capacity.NewStore()).noteLineMismatch(runPModel, tracedParams, rm, domain.RoleDecode,
			kvReq, "", zapr.NewLogger(zap.New(core)))
		entries := logs.FilterMessage("itl-gps-mismatch").All()
		if len(entries) == 0 {
			return false, 0
		}
		e, _ := entries[0].ContextMap()["errPct"].(float64)
		return true, e
	}
	// checked is the planner's line check over five rows of the same reading.
	checked := func(observed, kvReq float64) whatif.LineCheck {
		d := whatif.Decode{Line: runPModel, CapacityTokens: capacityTokens, KVPerRequest: kvReq, ReplicaCap: replicaCap}
		rows := make([]whatif.LineRow, 5)
		for i := range rows {
			rows[i] = whatif.LineRow{Cycle: i + 1, At: at, K: k, KVPerRequest: kvReq, TokenRate: observed}
		}
		return whatif.CheckLine(d, rows, at)
	}

	// A long request (KVreq 4000) holds about 145 sequences at k 0.5, under
	// the cap of 256: the two rules price one rate.
	const long = 4000.0
	priced := itl.TokenRate(runPModel, k, capacityTokens, long)
	require.Equal(t, priced, whatif.PlannerLineRule(replicaCap).TokenRate(runPModel, k, capacityTokens, long),
		"under the cap, the planner's rule prices the controller's rate")
	for name, c := range map[string]struct {
		observed float64
		past     bool
	}{
		"on the line":          {observed: priced},
		"10% short":            {observed: priced / 1.1},
		"20% short":            {observed: priced / 1.2, past: true},
		"half":                 {observed: priced / 2, past: true},
		"20% over":             {observed: priced * 1.2, past: true},
		"no rate, no evidence": {observed: 0},
	} {
		t.Run(name, func(t *testing.T) {
			want, ok := lineMismatchRule.ErrorPct(runPModel, k, capacityTokens, long, c.observed)
			signed, signedOK := whatif.PlannerLineRule(replicaCap).ErrorPct(runPModel, k, capacityTokens, long, c.observed)
			require.Equal(t, ok, signedOK)

			gotLogged, gotErr := logged(c.observed, long)
			assert.Equal(t, c.past, gotLogged, "the controller logs a reading past the line")
			if gotLogged {
				assert.Equal(t, want, gotErr, "the controller logs the shared rule's error")
			}

			lc := checked(c.observed, long)
			if !ok {
				assert.Zero(t, lc.Compared, "a reading with no rate is compared by neither side")
				return
			}
			assert.Equal(t, signed, lc.SignedErrorPct, "the planner's figure is the shared rule's, signed")
			assert.InDelta(t, want, lc.MedianErrorPct, 1e-9, "one error, up to the order of rounding")
			assert.Equal(t, c.past, lc.Past == 5, "the planner counts the rows past the line by the same rule")
			if c.observed > priced {
				assert.Negative(t, lc.SignedErrorPct, "a replica faster than its line reads below 0")
			}
		})
	}

	// A short request (KVreq 200) would put about 2900 sequences in the
	// cache at k 0.5, but the engine runs 256. A replica at its cap reports
	// the capped rate: the controller's uncapped rule reads it as far off the
	// line, the planner's capped one as on it.
	const short = 200.0
	atCap := float64(replicaCap) / runPModel.ITLAt(k)
	gotLogged, gotErr := logged(atCap, short)
	assert.True(t, gotLogged, "the controller prices every sequence the fill implies")
	assert.Greater(t, gotErr, 1000.0)
	lc := checked(atCap, short)
	assert.Equal(t, 5, lc.Compared)
	assert.Zero(t, lc.Past, "the planner prices the sequences the engine runs")
	assert.InDelta(t, 0, lc.SignedErrorPct, 1e-9)
}
