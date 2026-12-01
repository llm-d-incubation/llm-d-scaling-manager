package crd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

// answers is a Detect that returns each answer in turn, then the last one.
type answers struct {
	present []bool
	errs    []error
	calls   int
}

func (a *answers) detect() (bool, error) {
	i := min(a.calls, len(a.present)-1)
	a.calls++
	return a.present[i], a.errs[i]
}

// TestKEDAProber_RestartsOnlyOnAProof: absent, then an error (Forbidden, a
// timeout), keep the controller passive; the first probe that finds the CRD
// served ends the manager with ErrKEDAInstalled. Negative control: a prober
// that restarted on an error, or never re-checked, fails here.
func TestKEDAProber_RestartsOnlyOnAProof(t *testing.T) {
	a := &answers{
		present: []bool{false, true, true, true},
		errs:    []error{nil, errors.New("forbidden"), errors.New("timeout"), nil},
	}
	p := &KEDAProber{Detect: a.detect, Interval: time.Millisecond, Log: logr.Discard()}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Start(ctx); !errors.Is(err, ErrKEDAInstalled) {
		t.Fatalf("Start = %v, want ErrKEDAInstalled", err)
	}
	if a.calls != 4 {
		t.Errorf("probed %d times, want 4: absent, two errors, then present", a.calls)
	}
}

// TestKEDAProber_StaysOnErrors: an error never restarts the controller, and
// ctx ending returns nil, which leaves the manager running its shutdown.
func TestKEDAProber_StaysOnErrors(t *testing.T) {
	a := &answers{present: []bool{true}, errs: []error{errors.New("forbidden")}}
	p := &KEDAProber{Detect: a.detect, Interval: time.Millisecond, Log: logr.Discard()}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := p.Start(ctx); err != nil {
		t.Fatalf("Start = %v on errors only, want nil when ctx ends", err)
	}
	if a.calls < 2 {
		t.Errorf("probed %d times in 50ms at 1ms, want it to keep probing", a.calls)
	}
}

// TestKEDAProber_RunsOnEveryReplica: every replica chose its path at start.
func TestKEDAProber_RunsOnEveryReplica(t *testing.T) {
	if (&KEDAProber{}).NeedLeaderElection() {
		t.Fatal("NeedLeaderElection = true, want false: a non-leader replica would stay on the passive path")
	}
}
