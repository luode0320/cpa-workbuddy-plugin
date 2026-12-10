package main

import (
	"testing"
	"time"
)

// jitter must stay inside ±pct of the base: the point is to break lockstep, not
// to move the average cadence.
func TestJitterStaysInsideWindow(t *testing.T) {
	base := time.Hour
	pct := 20
	var sum time.Duration
	const n = 500
	for i := 0; i < n; i++ {
		got := jitter(base, pct)
		if got < base*8/10 || got > base*12/10 {
			t.Fatalf("jitter(%v, %d) = %v outside [%v, %v]", base, pct, got, base*8/10, base*12/10)
		}
		sum += got
	}
	mean := sum / n
	if mean < base*9/10 || mean > base*11/10 {
		t.Fatalf("mean jitter = %v, want within 10%% of %v", mean, base)
	}
}

func TestJitterDegenerateInputs(t *testing.T) {
	if got := jitter(time.Hour, 0); got != time.Hour {
		t.Fatalf("pct=0 must return the base, got %v", got)
	}
	if got := jitter(time.Hour, -5); got != time.Hour {
		t.Fatalf("negative pct must return the base, got %v", got)
	}
	if got := jitter(0, 20); got != 0 {
		t.Fatalf("zero base must stay zero, got %v", got)
	}
	// A pct above 100 is clamped, not extrapolated into a negative sleep.
	for i := 0; i < 100; i++ {
		if got := jitter(time.Hour, 500); got < 0 || got > 2*time.Hour {
			t.Fatalf("unclamped pct produced %v", got)
		}
	}
}

// backoffStep must grow monotonically and never exceed the ceiling.
func TestBackoffStepGrowsAndClamps(t *testing.T) {
	base := 30 * time.Second
	ceiling := 30 * time.Minute
	var prev time.Duration
	for failures := 1; failures <= 12; failures++ {
		step := backoffStep(base, ceiling, failures)
		if step < prev {
			t.Fatalf("step at %d failures = %v, previous %v", failures, step, prev)
		}
		if step > ceiling {
			t.Fatalf("step at %d failures = %v exceeds ceiling %v", failures, step, ceiling)
		}
		prev = step
	}
	if got := backoffStep(base, ceiling, 1); got != base {
		t.Fatalf("first failure = %v, want %v", got, base)
	}
	if got := backoffStep(base, ceiling, 3); got != 2*time.Minute {
		t.Fatalf("third consecutive failure = %v, want 2m", got)
	}
	if got := backoffStep(base, ceiling, 0); got != base {
		t.Fatalf("zero failures = %v, want the base step", got)
	}
}
