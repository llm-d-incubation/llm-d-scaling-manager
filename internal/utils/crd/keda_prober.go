package crd

import (
	"context"
	"errors"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/wait"
)

// DefaultKEDAProbeInterval is how often KEDAProber asks discovery again.
const DefaultKEDAProbeInterval = time.Minute

// ErrKEDAInstalled ends the manager when KEDA is served after a start that
// found it absent: the container restarts and takes the KEDA path.
var ErrKEDAInstalled = errors.New("the KEDA ScaledObject CRD is served now; restarting to take the KEDA path")

// KEDAProber asks discovery again, every Interval, whether the KEDA
// ScaledObject CRD is served, on a controller that found it absent at start
// (passive without KEDA). When it is, Start returns ErrKEDAInstalled, which
// ends the manager, and the restarted controller takes the KEDA path.
//
// The switch is a restart, not a live one, because what the KEDA path needs
// is decided once at start: whether the scaler serves mutual TLS, and
// whether the controller writes KEDA's copy of the client certificate. A
// live switch would leave the scaler on plaintext while KEDA dials it with
// the certificate. The controller restarts the same way for a changed
// setting it reads only at start, or a changed set of readable namespaces.
//
// Only a proof restarts it: an error (Forbidden, a timeout) changes
// nothing, as an error at start keeps the path that start chose. So a
// CRD still being established when the controller started, which reads as
// a 404, is taken up on the first probe after it is served.
type KEDAProber struct {
	// Detect reads discovery once (DetectKEDA).
	Detect func() (present bool, err error)
	// Interval between probes; DefaultKEDAProbeInterval when zero.
	Interval time.Duration
	Log      logr.Logger

	// lastErr is the last error logged, so a standing one is logged once.
	lastErr string
}

// NeedLeaderElection is false: every replica chose its path at start, so
// every replica must restart to take the KEDA path.
func (*KEDAProber) NeedLeaderElection() bool { return false }

// Start probes until ctx ends (nil) or KEDA is served (ErrKEDAInstalled).
func (p *KEDAProber) Start(ctx context.Context) error {
	interval := p.Interval
	if interval <= 0 {
		interval = DefaultKEDAProbeInterval
	}
	// Not immediate: start has just asked.
	err := wait.PollUntilContextCancel(ctx, interval, false, func(context.Context) (bool, error) {
		return p.probe(), nil
	})
	if err == nil {
		return ErrKEDAInstalled
	}
	return nil
}

// probe reads discovery once and reports whether KEDA is served now.
func (p *KEDAProber) probe() bool {
	present, err := p.Detect()
	switch {
	case err != nil:
		if err.Error() != p.lastErr {
			p.lastErr = err.Error()
			p.Log.Error(err, "Cannot tell whether KEDA is installed now; staying passive without KEDA until a probe can tell")
		}
		return false
	case present:
		p.Log.Info("KEDA is installed now: the KEDA ScaledObject CRD is served. Restarting the controller to take the KEDA path; " +
			"a model set active is scaled once its workload has a ScaledObject with this scaler's trigger")
		return true
	}
	if p.lastErr != "" {
		p.lastErr = ""
		p.Log.Info("Discovery answers again: KEDA is still not installed, every model stays passive")
	}
	return false
}
