package check

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Takishima/nix-ready/internal/cache"
)

const (
	firstPause   = time.Second
	longestPause = 30 * time.Second
	// A look that the time limit cuts off gives no report, so none starts later than this before it.
	leastTimeForALook = time.Second
)

// cutOffAfterFinding is the error of a look that found a path in a cache before its context
// ended: what the look before it reported no longer holds.
type cutOffAfterFinding struct{ error }

func (c cutOffAfterFinding) Unwrap() error { return c.error }

// damagedKeys is the error of a look at which a path first needed a key. No later look changes it.
type damagedKeys struct{ error }

// Progress is what a look found, when another look follows it after NextLook.
type Progress struct {
	Report
	NextLook time.Duration
}

// Wait looks until the paths are ready, a lookup fails with an error that will not pass, or no look
// fits before limit. It returns the last whole look, or an error if limit cut a look off after a find.
func Wait(ctx context.Context, request Request, limit time.Duration, progress func(Progress) error) (Report, error) {
	looker, err := newLooker(request)
	if err != nil {
		return Report{}, err
	}
	return repeat(ctx, looker.look, limit, progress)
}

func repeat(ctx context.Context, look func(context.Context) (Report, error), limit time.Duration, progress func(Progress) error) (Report, error) {
	withinLimit, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	deadline, _ := withinLimit.Deadline()

	var before *Report
	for pause := firstPause; ; pause = min(2*pause, longestPause) {
		started := time.Now()
		report, err := look(withinLimit)
		var (
			found cutOffAfterFinding
			keys  damagedKeys
		)
		switch {
		case errors.As(err, &keys):
			return Report{}, err
		case err != nil && ctx.Err() != nil:
			return Report{}, ctx.Err()
		case err != nil && before == nil:
			return Report{}, fmt.Errorf("the time limit of %s passed during the first look, before the caches had answered", limit)
		case errors.As(err, &found):
			return Report{}, fmt.Errorf("the time limit of %s passed during a look that had found a path, before the caches had answered about the others", limit)
		case err != nil:
			return *before, nil
		case nothingToWaitFor(report):
			return report, nil
		}
		before = &report
		untilLimit, took := time.Until(deadline), time.Since(started)
		if untilLimit <= max(leastTimeForALook, took) {
			return report, nil
		}
		// The last look gets twice the time of this one: a path that it finds has references to walk.
		nextLook := min(pause, max(0, untilLimit-max(leastTimeForALook, 2*took)))
		nextLookAt := time.Now().Add(nextLook)
		if err := progress(Progress{report, nextLook}); err != nil {
			return Report{}, err
		}
		// A reader that takes the progress line late does not move the next look, and gets none once
		// a look no longer fits. A wait that was stopped meanwhile gives the error of its context.
		switch {
		case ctx.Err() != nil:
			return Report{}, ctx.Err()
		case time.Until(deadline) <= max(leastTimeForALook, took):
			return report, nil
		}
		if err := sleep(ctx, time.Until(nextLookAt)); err != nil {
			return Report{}, err
		}
	}
}

func nothingToWaitFor(report Report) bool {
	ready := len(report.Missing)+len(report.Untrusted)+len(report.NoNARFile)+len(report.Unknown) == 0
	return ready || slices.ContainsFunc(report.Unknown, func(failure Failure) bool { return cache.WillNotPass(failure.Err) })
}

func sleep(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
