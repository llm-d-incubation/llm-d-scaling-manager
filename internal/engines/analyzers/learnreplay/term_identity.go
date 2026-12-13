package learnreplay

import (
	"slices"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// termArgs is the configuration a decode variant's term readings are taken
// under (prefill.DecodeTermWindow.Under, prefill.TransferWindow.Under): its
// own engine arguments and those of every prefill variant of the model,
// sorted by variant. The rest of the router hop, the KV transfer and the
// decode engine's TTFT are read off the prefill pods' timings as much as the
// decode pods', so a prefill engine started with other arguments (another KV
// connector, another chunk size) starts the window over, as a decode one
// does. A prefill variant whose arguments are not known this cycle is read
// at its last known ones, so going unknown changes nothing; "" where none is
// ever known.
func (t *ttftSamples) termArgs(roles map[string]string, args func(variant string) string, decode string) string {
	for v, role := range roles {
		if domain.CanonicalRole(role) != domain.RolePrefill {
			continue
		}
		if a := args(v); a != "" {
			if t.prefillArgs == nil {
				t.prefillArgs = map[string]string{}
			}
			t.prefillArgs[v] = a
		}
	}
	own := args(decode)
	if len(t.prefillArgs) == 0 {
		return own
	}
	pre := make([]string, 0, len(t.prefillArgs))
	for v, a := range t.prefillArgs {
		pre = append(pre, v+"="+a)
	}
	slices.Sort(pre)
	return own + "\x00prefill:" + strings.Join(pre, "\x00")
}
