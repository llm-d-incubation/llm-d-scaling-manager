package steadystate

import (
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
)

// A transfer the planner withholds is named in the log, with its reason,
// when the reasons change, and not again while they hold (run 10: 13 minutes
// of "rebalancing" with a replica to move and no line saying which rule held
// it).
func TestUtilizationShareReportsWithheldReasons(t *testing.T) {
	var lines []string
	logger := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
	st := &utilizationShareState{}
	const key = "|NVIDIA-H200"

	st.reportWithheld(logger, key, map[string]int{})
	if len(lines) != 0 {
		t.Fatalf("nothing withheld was logged: %q", lines)
	}

	st.reportWithheld(logger, key, map[string]int{allocation.ShareWithheldReversalHold: 1})
	if len(lines) != 1 || !strings.Contains(lines[0], "transfers withheld") ||
		!strings.Contains(lines[0], `"reasons"=["reversal-hold"]`) || !strings.Contains(lines[0], `"counts"={"reversal-hold"=1}`) {
		t.Fatalf("a reversal hold logged %q, want one line naming it", lines)
	}

	lines = nil
	st.reportWithheld(logger, key, map[string]int{allocation.ShareWithheldReversalHold: 2})
	if len(lines) != 0 {
		t.Fatalf("an unchanged reason was logged again: %q", lines)
	}

	lines = nil
	st.reportWithheld(logger, key, map[string]int{allocation.ShareWithheldReversalHold: 1, allocation.ShareWithheldDonorPeak: 1})
	if len(lines) != 1 || !strings.Contains(lines[0], `"reasons"=["donor-peak" "reversal-hold"]`) {
		t.Fatalf("a reason added logged %q, want one line with both", lines)
	}

	lines = nil
	st.reportWithheld(logger, key, map[string]int{allocation.ShareWithheldDonorPeak: 0})
	if len(lines) != 1 || !strings.Contains(lines[0], "no transfer withheld") {
		t.Fatalf("the reasons clearing logged %q, want one line", lines)
	}
	if len(st.withheld) != 0 {
		t.Fatalf("a group with nothing withheld kept state %v", st.withheld)
	}

	lines = nil
	st.reportWithheld(logger, key, nil)
	if len(lines) != 0 {
		t.Fatalf("nothing withheld, twice, was logged: %q", lines)
	}
}
