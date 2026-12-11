package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

// BackfillOptions configures declarative Acorn governance document backfilling.
type BackfillOptions struct {
	Acorn       string                                           // optional explicit --acorn <name>; falls back to ResolveAcorn (BSQ_ACORN / .bsq.env)
	Workdir     string                                           // target repo directory (defaults to ".")
	Project     string                                           // optional project name for project env fallback
	OrgPackDir  string                                           // optional --org-pack / BSQ_ORG_PACK_DIR
	HomeDir     string                                           // optional test override
	WorkerModel string                                           // optional explicit --worker-model override
	CriticModel string                                           // optional explicit --critic-model override
	Session     string                                           // optional live Rex session to dispatch instruction into
	DryRun      bool                                             // print rendered declarative instruction without dispatching
	JSON        bool                                             // emit structured JSON payload
	Getenv      func(string) string                              // optional test override
	DispatchFn  func(session, workdir, instruction string) error // optional test override for live session handoff
}

// BackfillPlan holds the resolved declarative backfill specification and the
// complete agent-ready Markdown instruction rendered from an Acorn cartridge.
type BackfillPlan struct {
	Acorn        string   `json:"acorn"`
	Workdir      string   `json:"workdir"`
	Description  string   `json:"description,omitempty"`
	WorkerModel  string   `json:"worker_model,omitempty"`
	CriticModel  string   `json:"critic_model,omitempty"`
	Artifacts    []string `json:"artifacts,omitempty"`
	Inputs       []string `json:"inputs,omitempty"`
	Provenance   []string `json:"provenance,omitempty"`
	Guardrails   []string `json:"guardrails,omitempty"`
	Prompt       string   `json:"prompt"`
	Instruction  string   `json:"instruction"` // complete rendered Markdown instruction for the agent
	DispatchedTo string   `json:"dispatched_to,omitempty"`
}

// BuildBackfillPlan resolves the active Acorn cartridge and renders a generic,
// agent-interpreted Markdown backfill instruction from Manifest.Backfill.
func BuildBackfillPlan(opts BackfillOptions) (BackfillPlan, error) {
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}
	absDir, err := filepath.Abs(workdir)
	if err != nil {
		return BackfillPlan{}, fmt.Errorf("resolve workdir: %w", err)
	}

	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	acornName := strings.TrimSpace(ResolveAcorn(strings.TrimSpace(opts.Acorn), absDir, getenv))
	if acornName == "" {
		return BackfillPlan{}, errors.New("bsq backfill requires an active acorn (--acorn <name> or BSQ_ACORN)")
	}

	orgPackDir := ResolveOrgPackDir(strings.TrimSpace(opts.OrgPackDir), absDir, getenv)
	loadOpts := acorn.LoadOptions{
		OrgPackDir: orgPackDir,
		HomeDir:    opts.HomeDir,
		Getenv:     getenv,
	}

	ac, err := acorn.Load(acornName, loadOpts)
	if err != nil {
		return BackfillPlan{}, err
	}
	if ac.Manifest.Backfill == nil {
		supported := listBackfillSupportedAcorns(loadOpts)
		if len(supported) > 0 {
			return BackfillPlan{}, fmt.Errorf(
				"acorn %q does not define a declarative backfill spec (supported acorns: %s)",
				ac.Manifest.Name,
				strings.Join(supported, ", "),
			)
		}
		return BackfillPlan{}, fmt.Errorf("acorn %q does not define a declarative backfill spec", ac.Manifest.Name)
	}

	spec := ac.Manifest.Backfill
	resolvedModels := ResolveAcornRoleModels(AcornModelResolutionInput{
		ExplicitWorker: opts.WorkerModel,
		ExplicitCritic: opts.CriticModel,
		Workdir:        absDir,
		Project:        opts.Project,
		HomeDir:        opts.HomeDir,
		Acorn:          ac,
		Getenv:         getenv,
	})
	plan := BackfillPlan{
		Acorn:       ac.Manifest.Name,
		Workdir:     absDir,
		Description: strings.TrimSpace(spec.Description),
		WorkerModel: resolvedModels.Worker,
		CriticModel: resolvedModels.Critic,
		Artifacts:   append([]string(nil), spec.Artifacts...),
		Inputs:      append([]string(nil), spec.Inputs...),
		Provenance:  append([]string(nil), spec.Provenance...),
		Guardrails:  append([]string(nil), spec.Guardrails...),
		Prompt:      strings.TrimSpace(spec.Prompt),
	}
	plan.Instruction = renderBackfillInstruction(plan)
	return plan, nil
}

// RunBackfill builds the declarative backfill plan, optionally dispatches it
// into a live Rex session when Session is set and DryRun is false, and writes
// either JSON or the rendered Markdown instruction to stdout.
func RunBackfill(opts BackfillOptions, stdout io.Writer) (BackfillPlan, error) {
	plan, err := BuildBackfillPlan(opts)
	if err != nil {
		return plan, err
	}

	session := strings.TrimSpace(opts.Session)
	if session != "" && !opts.DryRun {
		dispatch := opts.DispatchFn
		if dispatch == nil {
			dispatch = defaultBackfillDispatch
		}
		if err := dispatch(session, plan.Workdir, plan.Instruction); err != nil {
			return plan, fmt.Errorf("dispatch backfill instruction to session %q: %w", session, err)
		}
		plan.DispatchedTo = session
	}

	if stdout != nil {
		if opts.JSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(plan); err != nil {
				return plan, fmt.Errorf("encode backfill plan json: %w", err)
			}
		} else {
			if _, err := fmt.Fprint(stdout, plan.Instruction); err != nil {
				return plan, err
			}
			if !strings.HasSuffix(plan.Instruction, "\n") {
				if _, err := fmt.Fprintln(stdout); err != nil {
					return plan, err
				}
			}
		}
	}

	return plan, nil
}

func defaultBackfillDispatch(session, _ string, instruction string) error {
	return (&rexFleetRunner{}).SendToBlock("local", session, "orchestrator", instruction)
}

func listBackfillSupportedAcorns(loadOpts acorn.LoadOptions) []string {
	summaries, err := acorn.List(loadOpts)
	if err != nil {
		return nil
	}
	var supported []string
	for _, s := range summaries {
		loaded, loadErr := acorn.Load(s.Name, loadOpts)
		if loadErr == nil && loaded != nil && loaded.Manifest.Backfill != nil {
			supported = append(supported, s.Name)
		}
	}
	sort.Strings(supported)
	return supported
}

func renderBackfillInstruction(plan BackfillPlan) string {
	var b strings.Builder

	repoName := filepath.Base(plan.Workdir)
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = "repository"
	}

	fmt.Fprintf(&b, "# Acorn Backfill: %s\n\n", plan.Acorn)
	fmt.Fprintf(&b, "**Target Repository:** `%s` (run in current working directory `.`)\n\n", repoName)

	if plan.Description != "" {
		fmt.Fprintf(&b, "## Overview\n%s\n\n", plan.Description)
	}

	if plan.WorkerModel != "" || plan.CriticModel != "" {
		b.WriteString("## Target Models\n")
		if plan.WorkerModel != "" {
			fmt.Fprintf(&b, "- Target worker model for CTO builder delegation: `%s`\n", plan.WorkerModel)
		}
		if plan.CriticModel != "" {
			fmt.Fprintf(&b, "- Target critic model for CTO review delegation: `%s`\n", plan.CriticModel)
		}
		b.WriteByte('\n')
	}

	writeBulletSection(&b, "Target Artefacts", plan.Artifacts)
	writeBulletSection(&b, "Inputs", plan.Inputs)
	writeBulletSection(&b, "Mandatory Provenance", plan.Provenance)
	writeBulletSection(&b, "Guardrails", plan.Guardrails)

	if plan.Prompt != "" {
		fmt.Fprintf(&b, "## Agent Instructions\n%s\n\n", plan.Prompt)
	}

	fmt.Fprintf(&b, "## Verification\nRun `bsq acorn check %s .` after generating drafts to verify frontmatter, provenance, and schema compliance.\n", plan.Acorn)
	return b.String()
}

func writeBulletSection(b *strings.Builder, heading string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "## %s\n", heading)
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		fmt.Fprintf(b, "- %s\n", trimmed)
	}
	b.WriteByte('\n')
}
