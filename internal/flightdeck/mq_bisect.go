package flightdeck

import (
	"context"
	"fmt"
)

// BisectVerifyFunc verifies a candidate batch against baseOID and returns
// whether all checks passed, a concise failure summary if not, or an execution error.
type BisectVerifyFunc func(ctx context.Context, baseOID string, batch []MQItem) (passed bool, failureSummary string, err error)

// BisectLandFunc lands a verified batch onto baseOID and returns the refreshed baseOID.
type BisectLandFunc func(ctx context.Context, baseOID string, batch []MQItem) (newBaseOID string, err error)

// BisectEjectFunc ejects a single failing PR with the given reason.
type BisectEjectFunc func(ctx context.Context, item MQItem, reason string) error

// BisectRequeueFunc returns a clean subset of PRs to QUEUED for the next batch.
type BisectRequeueFunc func(ctx context.Context, items []MQItem) error

// BisectOptions configures BisectBatch with flaky-retry budget and injectable callbacks.
type BisectOptions struct {
	FlakyRetries int
	Verify       BisectVerifyFunc
	Land         BisectLandFunc
	Eject        BisectEjectFunc
	Requeue      BisectRequeueFunc
	OnBisect     func(ctx context.Context, batch []MQItem) error
}

// BisectResult summarises the outcome of BisectBatch.
type BisectResult struct {
	BaseOID     string
	Merged      []MQItem
	Ejected     []MQItem
	Requeued    []MQItem
	FlakyPasses int
	BisectCount int
}

// BisectBatch implements RFC-001 Section 3.4 flaky-guarded binary-bisect isolation.
//
// Behaviour:
//   - Retries failing verification up to opts.FlakyRetries times; a passing retry
//     records a flaky pass and lands the batch.
//   - Base case len(batch) == 1: failure proves the single PR is bad and ejects it.
//   - Recursive split (left = batch[:mid], right = batch[mid:]) verified independently:
//     1. left passes, right fails -> land left (advancing baseOID), recurse on right.
//     2. left fails, right passes -> recurse on left to eject culprit(s), requeue right.
//     3. both fail -> recurse on left, then recurse on right against latest baseOID.
//     4. both pass independently, yet combined failed (pairwise semantic conflict) ->
//     land left (advancing baseOID), re-verify right against newBaseOID, and
//     recurse on right if it now fails (or land right if it passes).
func BisectBatch(ctx context.Context, baseOID string, batch []MQItem, opts BisectOptions) (BisectResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res := BisectResult{BaseOID: baseOID}
	if len(batch) == 0 {
		return res, nil
	}
	if opts.Verify == nil || opts.Land == nil || opts.Eject == nil || opts.Requeue == nil {
		return res, fmt.Errorf("bisect: verify, land, eject, and requeue callbacks are required")
	}
	if opts.FlakyRetries < 0 {
		opts.FlakyRetries = 0
	}

	if err := bisectVerifyAndResolve(ctx, batch, opts, &res); err != nil {
		return res, err
	}
	return res, nil
}

func verifyWithFlakyGuard(ctx context.Context, baseOID string, batch []MQItem, opts BisectOptions) (passed bool, summary string, flakyPasses int, err error) {
	for attempt := 0; attempt <= opts.FlakyRetries; attempt++ {
		if ctx.Err() != nil {
			return false, "", 0, ctx.Err()
		}
		ok, sum, vErr := opts.Verify(ctx, baseOID, batch)
		if vErr != nil {
			return false, "", 0, vErr
		}
		if ok {
			if attempt > 0 {
				return true, "", 1, nil
			}
			return true, "", 0, nil
		}
		summary = sum
	}
	return false, summary, 0, nil
}

func bisectVerifyAndResolve(ctx context.Context, batch []MQItem, opts BisectOptions, res *BisectResult) error {
	passed, summary, flaky, err := verifyWithFlakyGuard(ctx, res.BaseOID, batch, opts)
	if err != nil {
		return err
	}
	res.FlakyPasses += flaky
	if passed {
		return bisectLand(ctx, batch, opts, res)
	}
	return bisectFailed(ctx, batch, summary, opts, res)
}

func bisectFailed(ctx context.Context, batch []MQItem, failureSummary string, opts BisectOptions, res *BisectResult) error {
	if len(batch) == 0 {
		return nil
	}
	if len(batch) == 1 {
		reason := SummariseTestFailure(failureSummary)
		if reason == "" {
			reason = "batch verification failed"
		}
		if err := opts.Eject(ctx, batch[0], reason); err != nil {
			return err
		}
		res.Ejected = append(res.Ejected, batch[0])
		return nil
	}

	res.BisectCount++
	if opts.OnBisect != nil {
		if err := opts.OnBisect(ctx, batch); err != nil {
			return err
		}
	}

	mid := len(batch) / 2
	left := batch[:mid]
	right := batch[mid:]
	splitBase := res.BaseOID

	leftPass, leftSummary, leftFlaky, err := verifyWithFlakyGuard(ctx, splitBase, left, opts)
	if err != nil {
		return err
	}
	res.FlakyPasses += leftFlaky

	rightPass, rightSummary, rightFlaky, err := verifyWithFlakyGuard(ctx, splitBase, right, opts)
	if err != nil {
		return err
	}
	res.FlakyPasses += rightFlaky

	switch {
	case leftPass && !rightPass:
		// Left is clean; land it to advance baseOID, then verify/bisect right against new base.
		if err := bisectLand(ctx, left, opts, res); err != nil {
			return err
		}
		if res.BaseOID != splitBase {
			return bisectVerifyAndResolve(ctx, right, opts, res)
		}
		return bisectFailed(ctx, right, rightSummary, opts, res)

	case !leftPass && rightPass:
		// Left contains culprit(s); isolate left and requeue right for the next batch.
		if err := bisectFailed(ctx, left, leftSummary, opts, res); err != nil {
			return err
		}
		if err := opts.Requeue(ctx, right); err != nil {
			return err
		}
		res.Requeued = append(res.Requeued, right...)
		return nil

	case !leftPass && !rightPass:
		// Both halves fail; isolate left first, then check right against latest baseOID.
		if err := bisectFailed(ctx, left, leftSummary, opts, res); err != nil {
			return err
		}
		if res.BaseOID != splitBase {
			return bisectVerifyAndResolve(ctx, right, opts, res)
		}
		return bisectFailed(ctx, right, rightSummary, opts, res)

	default:
		// Both halves pass independently, yet left + right failed: pairwise semantic conflict.
		// Land left first to advance baseOID, then re-verify right against newBaseOID.
		if err := bisectLand(ctx, left, opts, res); err != nil {
			return err
		}
		return bisectVerifyAndResolve(ctx, right, opts, res)
	}
}

func bisectLand(ctx context.Context, batch []MQItem, opts BisectOptions, res *BisectResult) error {
	newBase, err := opts.Land(ctx, res.BaseOID, batch)
	if err != nil {
		return err
	}
	if newBase != "" {
		res.BaseOID = newBase
	}
	res.Merged = append(res.Merged, batch...)
	return nil
}
