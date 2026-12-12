package report

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
)

func resolveCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func resolveNow(fn func() time.Time) time.Time {
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func resolveDiscoverFleet(fn func(fleet.FleetOptions) fleet.FleetReport) func(fleet.FleetOptions) fleet.FleetReport {
	if fn != nil {
		return fn
	}
	return fleet.DiscoverFleet
}

func resolveWorkdirAndProject(workdir, explicitProject string, getenv func(string) string) (string, string, func(string) string, error) {
	wd := cmp.Or(strings.TrimSpace(workdir), ".")
	env := bsq.ResolveGetenv(getenv)
	proj, err := bsq.ResolveProject(explicitProject, wd, env)
	return wd, proj, env, err
}

func firstNonZeroTime(primary, fallback time.Time) time.Time {
	if !primary.IsZero() {
		return primary
	}
	return fallback
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func nonZeroTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func whenStr(cond bool, s string) string {
	if cond {
		return s
	}
	return ""
}

func writeMarkdownTable(b *strings.Builder, heading, header string, rows []string) {
	if heading != "" {
		fmt.Fprintf(b, "\n### %s\n\n", heading)
	}
	b.WriteString(header)
	b.WriteByte('\n')
	for _, r := range rows {
		b.WriteString(r)
		b.WriteByte('\n')
	}
}
