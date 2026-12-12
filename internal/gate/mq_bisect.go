package gate

import (
	"context"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

// BisectVerifyFunc verifies a candidate batch against baseOID.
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
	BaseOID                   string
	Merged, Ejected, Requeued []MQItem
	FlakyPasses, BisectCount  int
}

// BisectBatch implements RFC-001 Section 3.4 flaky-guarded binary-bisect isolation.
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
	return res, bisectVerifyAndResolve(ctx, batch, opts, &res)
}

func verifyWithFlakyGuard(ctx context.Context, baseOID string, batch []MQItem, opts BisectOptions) (bool, string, int, error) {
	var summary string
	for attempt := 0; attempt <= opts.FlakyRetries; attempt++ {
		if ctx.Err() != nil {
			return false, "", 0, ctx.Err()
		}
		ok, sum, err := opts.Verify(ctx, baseOID, batch)
		if err != nil {
			return false, "", 0, err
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
		reason := bsq.FirstNonEmpty(SummariseTestFailure(failureSummary), "batch verification failed")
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
	left, right, splitBase := batch[:mid], batch[mid:], res.BaseOID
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

	if !leftPass && rightPass {
		if err := bisectFailed(ctx, left, leftSummary, opts, res); err != nil {
			return err
		}
		if err := opts.Requeue(ctx, right); err != nil {
			return err
		}
		res.Requeued = append(res.Requeued, right...)
		return nil
	}
	if leftPass {
		// Either right failed, or both passed independently (pairwise semantic conflict): land left first.
		if err := bisectLand(ctx, left, opts, res); err != nil {
			return err
		}
		if rightPass {
			return bisectVerifyAndResolve(ctx, right, opts, res)
		}
	} else {
		if err := bisectFailed(ctx, left, leftSummary, opts, res); err != nil {
			return err
		}
	}
	if res.BaseOID != splitBase {
		return bisectVerifyAndResolve(ctx, right, opts, res)
	}
	return bisectFailed(ctx, right, rightSummary, opts, res)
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
