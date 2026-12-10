package main

import (
	"math/rand/v2"
	"time"
)

// jitter spreads a base duration by ±pct percent.
//
// Every periodic call this plugin makes to LobsterAI is a credentialed request,
// so a fleet that wakes in lockstep produces one recognizable burst per
// interval. Spreading each account inside a window turns that burst into
// background noise. pct <= 0 or base <= 0 means "no spread": returning the base
// unchanged keeps callers honest instead of silently freezing the schedule.
func jitter(base time.Duration, pct int) time.Duration {
	if base <= 0 || pct <= 0 {
		return base
	}
	if pct > 100 {
		pct = 100
	}
	spread := time.Duration(float64(base) * float64(pct) / 100.0)
	if spread <= 0 {
		return base
	}
	// rand.Int64N panics on a non-positive argument, which spread>0 rules out.
	delta := time.Duration(rand.Int64N(int64(2*spread+1))) - spread
	return base + delta
}

// backoffStep returns base doubled once per consecutive failure, clamped to
// [base, ceiling]. Failures below 1 are treated as the first step.
//
// Per-account failure back-off is what keeps a rejected or rate-limited account
// from being asked again on the very next tick: the upstream answer will not
// change in thirty seconds, and the request itself is the risk.
func backoffStep(base, ceiling time.Duration, failures int) time.Duration {
	if base <= 0 {
		base = 30 * time.Second
	}
	if failures <= 1 {
		if ceiling > 0 && base > ceiling {
			return ceiling
		}
		return base
	}
	step := base
	for i := 1; i < failures; i++ {
		if ceiling > 0 && step >= ceiling {
			return ceiling
		}
		step *= 2
		if step <= 0 {
			// Overflow guard: never return a negative or zero sleep.
			return ceiling
		}
	}
	if ceiling > 0 && step > ceiling {
		return ceiling
	}
	return step
}
