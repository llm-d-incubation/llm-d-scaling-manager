package saturation

// SwitchKVResidentOwnContext is the replay switch for the context the
// capacity planner scales its resident KV reading by. The planner prices a
// decode request at the KV a running request was measured to hold
// (learnreplay.ResidentKV), and a shape it is asked about (a backtest step's
// own lengths, or --assume-input-tokens and --assume-output-tokens) at that
// reading times the asked context over the measured one, so the engine's own
// KV beyond the context is kept as a factor. The reading is taken on rows in
// the ITL band only (fleet.ResidentRead), while the measured context was the
// window's shape over every row, with long-window lengths. On a fleet whose
// shapes alternate the two describe different requests: on a P/D recording
// with MTP k 3 on the decode, the reading came from the long-prompt rows
// (3023 tokens, their own context to 1 %) and the context from every row
// (1020), so a factor of 2.97 that no engine holds was priced into every
// step, and the low-fill steps' fill read 0.35 where the rows read 0.02.
// On, the factor is read from the same rows the reading is
// (learnreplay.ResidentKV.Overhead), each at its short-window lengths where
// it read them (fleet.ResidentLengths), on a variant whose engine flags state
// num_speculative_tokens (issue llm-d-incubation/llm-d-scaling-manager#555):
// every other variant keeps the window's factor. The unscaled price is
// unchanged.
// The analyzer accepts the switch and does nothing with it: it prices each
// cycle's reading against that cycle's rows and never scales it to an asked
// shape. Planner-only: off from the constructor, on in the planner
// (learnreplay.PlannerSwitches).
const SwitchKVResidentOwnContext = "kv-resident-own-context"
