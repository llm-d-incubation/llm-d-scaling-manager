package whatif

import (
	"fmt"
	"math"
)

// The share profile against the load (RankMixtureOptions.ShareLoadCurve,
// issue llm-d-incubation/llm-d-scaling-manager#482).
//
// v2 prices every rate at one share profile, the mean over the fit window's
// steps of each step's shares, busiest first. The router spreads a light
// load less evenly than a heavy one, so the busiest rank's share over the
// mean, r = n p_1, falls as the load per rank rises. One profile then prices
// a busy step as more lopsided than it is and a quiet one as less.
//
// With the switch, v2 learns r against the load per rank u (requests a
// second a rank) from the fit window's own steps:
//
//	r(u) = 1 + C u^-K,
//
// fitted by least squares of ln(r - 1) on ln u. The power form was chosen
// over Floor + Excess/u (prefill.FLoadCurve) on three day-long recordings of
// one P/D fleet, where, fitted on one day, it read the ratio of the other
// days better than one constant on every pair and the inverse form on half
// of them; the exponent differed by day (0.4 to 0.8), so it is fitted,
// never fixed. The curve is read only inside the
// loads the window saw: u is held to [ULo, UHi], the ShareCurveLoadQuantile
// and 1 - ShareCurveLoadQuantile quantiles of the rows' loads, so a load
// past the fit's busiest steps prices at r(UHi), the floor, and a lighter
// one than its quietest at r(ULo). It is never below 1.
//
// The profile priced at u is Shares with its spread about the mean scaled
// so its busiest share is r(u)/n (sharesOnCurve): the order and the sum
// stay, and no share falls below 0.

// MinShareCurveRows is the fewest fit steps the curve is fitted from.
const MinShareCurveRows = 24

// MinShareCurveSpan is the least ratio of UHi to ULo the curve is fitted
// over: a window at about one load does not say how the ratio moves with
// it.
const MinShareCurveSpan = 1.5

// ShareCurveLoadQuantile is the quantile of the rows' loads under which the
// curve is held (ULo), and one minus it the quantile above which (UHi).
const ShareCurveLoadQuantile = 0.05

// ShareLoadCurve is the busiest share over the mean against the load per
// rank, r(u) = 1 + C u^-K, held to u in [ULo, UHi]. Rows is the fit steps it
// read; Refused says why it is not priced, "" where it is. The zero value
// is not fitted.
type ShareLoadCurve struct {
	C, K     float64
	ULo, UHi float64
	Rows     int
	Refused  string
}

// Identified reports whether the curve is priced: fitted, with no refusal.
func (c ShareLoadCurve) Identified() bool {
	return c.Rows > 0 && c.Refused == ""
}

// At is r at u requests a second a rank, u held to [ULo, UHi]; at least 1.
func (c ShareLoadCurve) At(u float64) float64 {
	u = min(max(u, c.ULo), c.UHi)
	return math.Max(1, 1+c.C*math.Pow(u, -c.K))
}

// fitShareLoadCurve fits the curve on steps' share profiles at n ranks
// (shareRowsOf). Refused names the check that failed: fewer than
// MinShareCurveRows rows, loads spanning less than MinShareCurveSpan, or a
// ratio that does not fall with the load (K or C not above 0).
func fitShareLoadCurve(steps []MixtureStep, n int) ShareLoadCurve {
	rows := shareRowsOf(steps, n)
	c := ShareLoadCurve{Rows: len(rows)}
	if n < 2 {
		c.Refused = "one rank: no share to spread"
		return c
	}
	var lu, lr, loads []float64
	for _, r := range rows {
		u := r.Rate / float64(n)
		ratio := float64(n) * r.Shares[0]
		loads = append(loads, u)
		if ratio > 1 && u > 0 && Finite(u) && Finite(ratio) {
			lu, lr = append(lu, math.Log(u)), append(lr, math.Log(ratio-1))
		}
	}
	if len(lu) < MinShareCurveRows {
		c.Refused = fmt.Sprintf("%d fit steps read a busiest share above the mean, under the %d the curve needs", len(lu), MinShareCurveRows)
		return c
	}
	c.ULo, c.UHi = SampleQuantile(loads, ShareCurveLoadQuantile), SampleQuantile(loads, 1-ShareCurveLoadQuantile)
	if !(c.ULo > 0) || !(c.UHi >= MinShareCurveSpan*c.ULo) {
		c.Refused = fmt.Sprintf("the fit steps' loads span %.3g to %.3g requests a second a rank, under the %.3gx the curve needs",
			c.ULo, c.UHi, MinShareCurveSpan)
		return c
	}
	a, b, ok := olsLine(lu, lr)
	c.C, c.K = math.Exp(a), -b
	switch {
	case !ok || !Finite(c.C) || !Finite(c.K):
		c.Refused = "the fit did not solve"
	case !(c.K > 0) || !(c.C > 0):
		c.Refused = fmt.Sprintf("the busiest share does not fall with the load (exponent %.3g)", -c.K)
	}
	return c
}

// sharesOnCurve is Shares with its spread about the mean 1/n scaled by g =
// (r(u) - 1) / (n Shares[0] - 1), u = rate / n: its busiest share is r(u)/n.
// g is capped where the least share would fall below 0. Shares where the
// profile is even (no spread to scale).
func (m RankMixture) sharesOnCurve(rate float64) []float64 {
	n := len(m.Shares)
	if n < 2 {
		return m.Shares
	}
	mean := 1 / float64(n)
	top, least := m.Shares[0], m.Shares[n-1]
	if !(top > mean) {
		return m.Shares
	}
	g := (m.ShareCurve.At(rate/float64(n)) - 1) / (float64(n)*top - 1)
	if least < mean {
		g = min(g, mean/(mean-least))
	}
	out := make([]float64, n)
	for i, p := range m.Shares {
		out[i] = mean + (p-mean)*g
	}
	return out
}

// shareCurveAssumed is the curve in words, for Assumed; "" where it was
// not fitted.
func (m RankMixture) shareCurveAssumed() string {
	c := m.ShareCurve
	switch {
	case c.Rows == 0 && c.Refused == "":
		return ""
	case !c.Identified():
		return "; shares the fit window's mean at every load: the busiest share's curve against the load is not priced (" +
			c.Refused + ")"
	}
	return fmt.Sprintf("; shares read at the priced load: the busiest share over the mean 1 + %.3g u^-%.3g, u requests a second "+
		"a rank, held to %.3g to %.3g (%.3g to %.3g; %d fit steps)", c.C, c.K, c.ULo, c.UHi, c.At(c.UHi), c.At(c.ULo), c.Rows)
}
