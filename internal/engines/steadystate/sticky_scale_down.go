package steadystate

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/scalingpolicy"

	"k8s.io/apimachinery/pkg/types"
)

// decidedMark is when a scale target was last decided for, for which
// incarnation of it (its UID at the time), and how many cycles since have
// passed without a decision. See Engine.lastDecided.
type decidedMark struct {
	at     time.Time
	uid    types.UID
	missed int
}

// pruneLastDecided drops marks too old to be trusted by the hold or the
// carry, so the map follows the fleet rather than growing with every scale
// target the controller has ever decided for.
func (e *Engine) pruneLastDecided(maxAge time.Duration, now time.Time) {
	for key, mark := range e.lastDecided {
		if now.Sub(mark.at) > maxAge {
			delete(e.lastDecided, key)
		}
	}
}

// SwitchPublishedBand is the engine switch for the hysteresis anchored at the
// count last published (scalingpolicy.HoldPublishedBand) in place of the
// one-sided sticky scale-down, and for a passive variant too: the count a
// passive model publishes is the suggestion an operator reads, and with the
// fleet never following it, the band anchored at the running count never
// holds it. Off from the constructor until a run with the fleet following
// it says what it does to a scale-up's timing; a replay or a test turns it
// on (SetSwitchesForReplay).
const SwitchPublishedBand = "engine-published-band"

// holdPublished is what the engine publishes of d against the count last
// published, p (decided at at, ok when there is one): the band
// (SwitchPublishedBand) for every variant, else the sticky scale-down
// (sticky) for a variant that is not passive. It reports whether it
// changed d.
func (e *Engine) holdPublished(d domain.VariantDecision, p int, at time.Time, ok, sticky, passive bool, now time.Time) (domain.VariantDecision, bool) {
	switch {
	case e.publishedBand:
		return scalingpolicy.HoldPublishedBand(d, p, at, ok, e.stickyAge(), now)
	case sticky && !passive:
		return scalingpolicy.HoldPublishedScaleDown(d, p, at, ok, e.stickyAge(), now)
	}
	return d, false
}

// stickyAgeCycles is how many optimize cycles the bound covers at least: a
// cycle's own length must fit under it several times over, or a deployment
// with a long GLOBAL_OPT_INTERVAL would find every published value already
// stale by the next cycle and the switch would silently do nothing.
const stickyAgeCycles = 4

// stickyAge is the age bound in force: scalingpolicy.DefaultMaxAge, or stickyAgeCycles
// optimize intervals when those are longer.
func (e *Engine) stickyAge() time.Duration {
	age := scalingpolicy.DefaultMaxAge
	if e.Config != nil {
		if byInterval := stickyAgeCycles * e.Config.OptimizationInterval(); byInterval > age {
			age = byInterval
		}
	}
	return age
}

// noteScaleTargetUID records which incarnation of a scale target this cycle
// read, so a published value decided for a different one is not trusted.
func (e *Engine) noteScaleTargetUID(key string, uid types.UID) {
	if e.scaleTargetUIDs == nil {
		e.scaleTargetUIDs = make(map[string]types.UID)
	}
	e.scaleTargetUIDs[key] = uid
}
