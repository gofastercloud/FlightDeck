package gate

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

const (
	// CriticStatusContext is the native GitHub Commit Status context posted by the blind Critic.
	CriticStatusContext = "bsq/critic"

	maxCommitStatusDescriptionLen = 140
)

// CriticStatusAPIRunner posts a GitHub commit status for a specific SHA.
type CriticStatusAPIRunner func(ctx context.Context, workdir, owner, repo, sha, state, statusContext, description, targetURL string) error

// CriticStatusPostOptions configures posting a native GitHub `bsq/critic` commit status.
type CriticStatusPostOptions struct {
	Workdir     string
	Owner       string
	Repo        string
	HeadSHA     string
	Verdict     CriticVerdict
	Description string
	TargetURL   string
	APIRunner   CriticStatusAPIRunner
}

// CriticStatusResult captures the outcome of posting a `bsq/critic` commit status.
type CriticStatusResult struct {
	Posted      bool   `json:"posted"`
	Skipped     bool   `json:"skipped,omitempty"`
	Owner       string `json:"owner,omitempty"`
	Repo        string `json:"repo,omitempty"`
	HeadSHA     string `json:"head_sha,omitempty"`
	State       string `json:"state,omitempty"`
	Context     string `json:"context"`
	Description string `json:"description,omitempty"`
	Warning     string `json:"warning,omitempty"`
}

// MapVerdictToCommitStatus maps a CriticVerdictStatus to GitHub commit status state ("success" or "failure").
func MapVerdictToCommitStatus(status CriticVerdictStatus) (string, bool) {
	switch status {
	case VerdictPass:
		return "success", true
	case VerdictFail:
		return "failure", true
	default:
		return "", false
	}
}

// FormatCriticStatusDescription builds a concise commit status description bounded to 140 characters.
func FormatCriticStatusDescription(v CriticVerdict) string {
	var desc string
	switch v.Verdict {
	case VerdictPass:
		if n := len(v.AdvisoryFindings); n > 0 {
			desc = fmt.Sprintf("bsq/critic PASS (task=%s attempt=%d advisories=%d)", v.TaskID, v.Attempt, n)
		} else {
			desc = fmt.Sprintf("bsq/critic PASS (task=%s attempt=%d)", v.TaskID, v.Attempt)
		}
	case VerdictFail:
		desc = fmt.Sprintf("bsq/critic FAIL (task=%s attempt=%d blocking=%d)", v.TaskID, v.Attempt, len(v.BlockingFindings))
	default:
		desc = fmt.Sprintf("bsq/critic %s (task=%s)", v.Verdict, v.TaskID)
	}
	return truncateCommitStatusDescription(desc)
}

func truncateCommitStatusDescription(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxCommitStatusDescriptionLen {
		return s
	}
	cut := maxCommitStatusDescriptionLen - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "..."
}

// PostCriticCommitStatus posts a native GitHub Commit Status (`context: "bsq/critic"`)
// bound to the exact PR head_sha. When offline or unconfigured (e.g. no origin remote
// in local tests), it returns a clean skipped result with a warning and nil error.
func PostCriticCommitStatus(ctx context.Context, opts CriticStatusPostOptions) (CriticStatusResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	headSHA := bsq.FirstNonEmpty(strings.TrimSpace(opts.HeadSHA), strings.TrimSpace(opts.Verdict.HeadSHA))
	res := CriticStatusResult{
		HeadSHA: headSHA,
		Context: CriticStatusContext,
	}
	if headSHA == "" {
		res.Skipped = true
		res.Warning = "bsq/critic status skipped: missing head_sha"
		return res, nil
	}
	state, ok := MapVerdictToCommitStatus(opts.Verdict.Verdict)
	if !ok {
		res.Skipped = true
		res.Warning = fmt.Sprintf("bsq/critic status skipped: non-terminal verdict %q", opts.Verdict.Verdict)
		return res, nil
	}
	res.State = state

	desc := truncateCommitStatusDescription(bsq.FirstNonEmpty(opts.Description, FormatCriticStatusDescription(opts.Verdict)))
	res.Description = desc

	owner, repo := strings.TrimSpace(opts.Owner), strings.TrimSpace(opts.Repo)
	if owner == "" || repo == "" {
		resolvedOwner, resolvedRepo, err := bsq.ResolveGitHubRepo(opts.Workdir)
		if err != nil {
			res.Skipped = true
			res.Warning = fmt.Sprintf("bsq/critic status skipped: %v", err)
			return res, nil
		}
		owner, repo = resolvedOwner, resolvedRepo
	}
	res.Owner, res.Repo = owner, repo

	runner := opts.APIRunner
	if runner == nil {
		runner = defaultCriticStatusAPIRunner
	}
	if err := runner(ctx, opts.Workdir, owner, repo, headSHA, state, CriticStatusContext, desc, strings.TrimSpace(opts.TargetURL)); err != nil {
		res.Warning = fmt.Sprintf("bsq/critic status post failed: %v", err)
		return res, err
	}
	res.Posted = true
	return res, nil
}

func defaultCriticStatusAPIRunner(ctx context.Context, workdir, owner, repo, sha, state, statusContext, description, targetURL string) error {
	endpoint := fmt.Sprintf("repos/%s/%s/statuses/%s", owner, repo, sha)
	args := []string{
		"api", endpoint,
		"-X", "POST",
		"-f", "state=" + state,
		"-f", "context=" + statusContext,
		"-f", "description=" + description,
	}
	if targetURL != "" {
		args = append(args, "-f", "target_url="+targetURL)
	}
	_, err := gh.RunGHOutput(ctx, gh.GHExecOptions{
		Workdir: workdir,
		Role:    "critic",
		Repos:   []string{owner + "/" + repo},
	}, args...)
	return err
}

// postCriticStatusBestEffort posts the bsq/critic status without failing the caller when offline or unconfigured.
func postCriticStatusBestEffort(ctx context.Context, opts CriticStatusPostOptions, custom func(context.Context, CriticStatusPostOptions) (CriticStatusResult, error)) CriticStatusResult {
	fn := PostCriticCommitStatus
	if custom != nil {
		fn = custom
	}
	res, err := fn(ctx, opts)
	if err != nil && res.Warning == "" {
		res.Warning = fmt.Sprintf("bsq/critic status post failed: %v", err)
	}
	return res
}
