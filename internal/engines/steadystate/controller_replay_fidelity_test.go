package steadystate

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
)

// The controller replay's fidelity: on a recording whose variant states
// carry what the controller published (domain.VariantReplicaState.
// Controller, from llmsm_replicas_suggested and _provided), the replayed X
// and Y are compared with the recorded ones cycle by cycle, past the
// warm-up, and the match rate is logged. Recordings read: every golden, and
// each file LLMSM_CONTROLLER_FIDELITY_RECORDINGS lists (os.PathListSeparator
// between them). LLMSM_CONTROLLER_FIDELITY_MIN, a fraction, fails a rate
// below it; unset, the rate is only logged.
//
// No recording made so far carries the controller's X and Y, so the test
// skips, and says so, until one does.

const fidelityGoldens = "../analyzers/learnreplay/testdata/goldens"

// fidelityRecordings is every recording the fidelity test reads.
func fidelityRecordings(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(fidelityGoldens, "*", learnreplay.RecordingName))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("premise: no golden recording under %s", fidelityGoldens)
	}
	if extra := os.Getenv("LLMSM_CONTROLLER_FIDELITY_RECORDINGS"); extra != "" {
		paths = append(paths, filepath.SplitList(extra)...)
	}
	return paths
}

// readRecording is the recording at path, gunzipped where it is gzip.
func readRecording(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return b
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return out
}

// recordedXY is the cycle's recorded X and Y by role, false where some
// variant carried no X or no Y: a partial reading is no reading.
func recordedXY(states []domain.VariantReplicaState) (map[string][2]int, bool) {
	out := map[string][2]int{}
	for _, vs := range states {
		c := vs.Controller
		if c == nil || !c.SuggestedSet || !c.ProvidedSet {
			return nil, false
		}
		role := domain.RoleDecode
		if normalizeRole(vs.Role) == domain.RolePrefill {
			role = domain.RolePrefill
		}
		xy := out[role]
		out[role] = [2]int{xy[0] + c.Suggested, xy[1] + c.Provided}
	}
	return out, len(out) > 0
}

// fidelityRun replays one recording's model and counts the cycles past the
// warm-up whose recorded X and Y the replay matches, of those that carry
// both.
func fidelityRun(t *testing.T, rec []byte, switches map[string]map[string]bool) (matched, compared int, err error) {
	t.Helper()
	in, err := learnreplay.OpenControllerInputs(learnreplay.BytesSource(rec), learnreplay.StateQuery{})
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = in.Close() }()
	r, err := NewControllerReplay(ControllerReplayOptions{Switches: switches,
		Interval: in.Start().Saturation.BorrowTickGap / 3})
	if err != nil {
		return 0, 0, err
	}
	for {
		c, ok, err := in.Next()
		if err != nil || !ok {
			return matched, compared, err
		}
		for _, s := range c.Restored {
			r.Restore(s.At, s.State)
		}
		for _, d := range c.Filed {
			r.FileScaleTarget(c.At, d)
		}
		got, err := r.Step(context.Background(), c.At, c.Input)
		if err != nil {
			return matched, compared, err
		}
		want, read := recordedXY(c.Input.VariantStates)
		if !read || got.WarmUp {
			continue
		}
		compared++
		same := true
		for role, xy := range want {
			g := got.Roles[role]
			same = same && g.Suggested == xy[0] && g.Provided == xy[1]
		}
		if same {
			matched++
		}
	}
}

func TestControllerReplay_FidelityAgainstRecordedXY(t *testing.T) {
	floor := 0.0
	if s := os.Getenv("LLMSM_CONTROLLER_FIDELITY_MIN"); s != "" {
		var err error
		if floor, err = strconv.ParseFloat(s, 64); err != nil {
			t.Fatalf("LLMSM_CONTROLLER_FIDELITY_MIN %q: %v", s, err)
		}
	}
	read, carrying := 0, 0
	for _, path := range fidelityRecordings(t) {
		rec := readRecording(t, path)
		start := time.Now()
		matched, compared, err := fidelityRun(t, rec, nil)
		var qe *learnreplay.QueryError
		if errors.As(err, &qe) {
			t.Logf("%s: not read: %v", path, err)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		read++
		if compared == 0 {
			continue
		}
		carrying++
		rate := float64(matched) / float64(compared)
		t.Logf("%s: the replay matches the recorded X and Y on %d of %d cycles (%.1f%%), in %s",
			path, matched, compared, 100*rate, time.Since(start).Round(time.Millisecond))
		if rate < floor {
			t.Errorf("%s: match rate %.3f below LLMSM_CONTROLLER_FIDELITY_MIN %.3f", path, rate, floor)
		}
	}
	if read == 0 {
		t.Fatal("premise: no recording replayed")
	}
	if carrying == 0 {
		t.Skipf("none of the %d recordings replayed carries the controller's recorded X and Y "+
			"(llmsm_replicas_suggested and _provided on the variant states); the fidelity is measured once one does: "+
			"record one with a controller that publishes them, and list it in LLMSM_CONTROLLER_FIDELITY_RECORDINGS", read)
	}
}
