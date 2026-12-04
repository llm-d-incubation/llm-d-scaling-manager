package saturation

// SwitchITLBandHeldTier is the replay switch that carries the ITL tier
// hysteresis into a TPOT's band (issue
// llm-d-incubation/llm-d-scaling-manager#565). The tracker holds a line's
// tier: inside the tier dwell a change of tier holds the key's last slope,
// and a window too short to fit holds it too (itl.Reading.SlopeHeld,
// TierHeld). The band did not: a held line has no readings of its own to
// resample (whatif.BootstrapLines), so a line banded at its full or pinned
// fit on one cycle had no band on the next, or only its class's calibrated
// width about the point, while the point itself held.
//
// On, a held line is banded at the tier it holds: the replay keeps, per
// variant, the readings and the fit of the last cycle its line was fitted at
// the full or the pinned tier, and a held line that is that line (the same A
// and B) is bootstrapped from them, priced at the question asked, and then
// calibrated as any band is (SwitchITLBandConformal). No point figure moves.
// Off, a held line's band is as before this switch.
//
// The analyzer accepts the switch and does nothing with it: the bands are
// the capacity planner's (learnreplay.StatesFrom reads the switch from its
// own options), and the controller prices no ITL band today. Off from the
// constructor; the planner's replay turns it on (learnreplay.PlannerSwitches).
const SwitchITLBandHeldTier = "itl-band-held-tier"
