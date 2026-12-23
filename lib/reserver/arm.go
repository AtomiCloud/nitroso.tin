package reserver

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/AtomiCloud/nitroso-tin/system/config"
)

// The two engines of the A/B test. Both send the same first burst.
const (
	armOld = "old" // each reserver works alone
	armNew = "new" // stop after a win, give a spare seat back at once, skip no seat change
)

// newArm returns which engine a seat change at a given moment gets in this pod.
//
//	stopAfterWin false                -> old
//	stopAfterWin true                 -> new
//	... and experiment.newPods        -> new in these pods, old in the others
//	... and experiment.blockMinutes   -> every pod changes engine by the clock. Blocks come
//	                                     in pairs, one of each engine, in a random but fixed order
func newArm(cfg config.ReserverConfig) (func(time.Time) string, error) {
	fixed := func(arm string) func(time.Time) string { return func(time.Time) string { return arm } }
	e := cfg.Experiment
	switch {
	case e.BlockMinutes < 0:
		return nil, fmt.Errorf("reserver.experiment.blockMinutes is %d", e.BlockMinutes)
	case len(e.NewPods) > 0 && e.BlockMinutes > 0:
		return nil, errors.New("reserver.experiment: set newPods or blockMinutes, not both")
	case !cfg.StopAfterWin:
		return fixed(armOld), nil
	case len(e.NewPods) > 0:
		if slices.Contains(e.NewPods, cfg.Group) {
			return fixed(armNew), nil
		}
		return fixed(armOld), nil
	case e.BlockMinutes > 0:
		return func(now time.Time) string {
			block := now.Unix() / int64(e.BlockMinutes*60)
			h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", e.Seed, block/2)))
			if newFirst := h[0]&1 == 1; newFirst == (block%2 == 0) {
				return armNew
			}
			return armOld
		}, nil
	default:
		return fixed(armNew), nil
	}
}
