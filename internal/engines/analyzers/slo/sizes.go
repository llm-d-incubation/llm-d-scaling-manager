package slo

// SwitchSLOSizes makes the slo analyzer a sizer. On, the composite reads its
// result beside saturation's for a model whose policy lists it, and takes
// the larger need per variant, so it never asks fewer replicas than
// saturation: a decode variant's need at its TPOT target (its rate at the
// target as the per-replica capacity), and a prefill variant's least pod
// count the model prices under its TTFT target (sizePrefill, as
// SwitchTTFTSizesPrefill). It sizes only a variant another listed analyzer
// sizes that cycle (steadystate sloBesideOthers), so it raises a count and
// never stands in for one. A variant the analyzer cannot price stays
// no-data and saturation alone sizes it. Off, the analyzer only observes, as
// before. On from the constructor and in the planner.
const SwitchSLOSizes = "slo-sizes"

// Sizes reports whether the composite reads this analyzer's result as a
// sizer (SwitchSLOSizes).
func (a *Analyzer) Sizes() bool {
	return a.sloSizes
}

// sizesPrefill reports whether a priced prefill variant is sized on TTFT:
// SwitchTTFTSizesPrefill, or SwitchSLOSizes, which sizes both roles.
func (a *Analyzer) sizesPrefill() bool {
	return a.ttftSizesPrefill || a.sloSizes
}
