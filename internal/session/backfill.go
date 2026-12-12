package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

// BackfillOptions configures declarative Acorn governance document backfilling.
type BackfillOptions struct {
	Acorn       string
	Workdir     string
	Project     string
	OrgPackDir  string
	HomeDir     string
	WorkerModel string
	CriticModel string
	Session     string
	DryRun      bool
	JSON        bool
	Getenv      func(string) string
	DispatchFn  func(session, workdir, instruction string) error
}

// BackfillPlan holds the resolved declarative backfill specification and rendered instruction.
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
	Instruction  string   `json:"instruction"`
	DispatchedTo string   `json:"dispatched_to,omitempty"`
}

// BuildBackfillPlan resolves the active Acorn cartridge and renders a Markdown backfill instruction.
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
	acornName := strings.TrimSpace(bsq.ResolveAcorn(strings.TrimSpace(opts.Acorn), absDir, getenv))
	if acornName == "" {
		return BackfillPlan{}, errors.New("bsq backfill requires an active acorn (--acorn <name> or BSQ_ACORN)")
	}
	loadOpts := acorn.LoadOptions{
		OrgPackDir: bsq.ResolveOrgPackDir(strings.TrimSpace(opts.OrgPackDir), absDir, getenv),
		HomeDir:    opts.HomeDir,
		Getenv:     getenv,
	}
	ac, err := acorn.Load(acornName, loadOpts)
	if err != nil {
		return BackfillPlan{}, err
	}
	if ac.Manifest.Backfill == nil {
		if summaries, listErr := acorn.List(loadOpts); listErr == nil {
			var supported []string
			for _, s := range summaries {
				if loaded, err := acorn.Load(s.Name, loadOpts); err == nil && loaded != nil && loaded.Manifest.Backfill != nil {
					supported = append(supported, s.Name)
				}
			}
			if len(supported) > 0 {
				sort.Strings(supported)
				return BackfillPlan{}, fmt.Errorf("acorn %q does not define a declarative backfill spec (supported acorns: %s)", ac.Manifest.Name, strings.Join(supported, ", "))
			}
		}
		return BackfillPlan{}, fmt.Errorf("acorn %q does not define a declarative backfill spec", ac.Manifest.Name)
	}

	spec := ac.Manifest.Backfill
	models := ResolveAcornRoleModels(AcornModelResolutionInput{
		ExplicitWorker: opts.WorkerModel, ExplicitCritic: opts.CriticModel,
		Workdir: absDir, Project: opts.Project, HomeDir: opts.HomeDir, Acorn: ac, Getenv: getenv,
	})
	plan := BackfillPlan{
		Acorn:       ac.Manifest.Name,
		Workdir:     absDir,
		Description: strings.TrimSpace(spec.Description),
		WorkerModel: models.Worker,
		CriticModel: models.Critic,
		Artifacts:   append([]string(nil), spec.Artifacts...),
		Inputs:      append([]string(nil), spec.Inputs...),
		Provenance:  append([]string(nil), spec.Provenance...),
		Guardrails:  append([]string(nil), spec.Guardrails...),
		Prompt:      strings.TrimSpace(spec.Prompt),
	}
	plan.Instruction = renderBackfillInstruction(plan)
	return plan, nil
}

// RunBackfill builds the backfill plan, optionally dispatches it to a live Rex session, and writes output.
func RunBackfill(opts BackfillOptions, stdout io.Writer) (BackfillPlan, error) {
	plan, err := BuildBackfillPlan(opts)
	if err != nil {
		return plan, err
	}
	if session := strings.TrimSpace(opts.Session); session != "" && !opts.DryRun {
		dispatch := opts.DispatchFn
		if dispatch == nil {
			dispatch = func(s, _, instr string) error {
				return (&fleet.RexFleetRunner{}).SendToBlock("local", s, "orchestrator", instr)
			}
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
		} else if _, err := fmt.Fprintln(stdout, strings.TrimSuffix(plan.Instruction, "\n")); err != nil {
			return plan, err
		}
	}
	return plan, nil
}

func renderBackfillInstruction(plan BackfillPlan) string {
	var b strings.Builder
	repoName := filepath.Base(plan.Workdir)
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = "repository"
	}
	fmt.Fprintf(&b, "# Acorn Backfill: %s\n\n**Target Repository:** `%s` (run in current working directory `.`)\n\n", plan.Acorn, repoName)
	if plan.Description != "" {
		fmt.Fprintf(&b, "## Overview\n%s\n\n", plan.Description)
	}
	var modelLines []string
	if plan.WorkerModel != "" {
		modelLines = append(modelLines, fmt.Sprintf("Target worker model for CTO builder delegation: `%s`", plan.WorkerModel))
	}
	if plan.CriticModel != "" {
		modelLines = append(modelLines, fmt.Sprintf("Target critic model for CTO review delegation: `%s`", plan.CriticModel))
	}
	for _, sec := range []struct {
		heading string
		items   []string
	}{
		{"Target Models", modelLines},
		{"Target Artefacts", plan.Artifacts},
		{"Inputs", plan.Inputs},
		{"Mandatory Provenance", plan.Provenance},
		{"Guardrails", plan.Guardrails},
	} {
		if len(sec.items) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n", sec.heading)
		for _, item := range sec.items {
			if t := strings.TrimSpace(item); t != "" {
				fmt.Fprintf(&b, "- %s\n", t)
			}
		}
		b.WriteByte('\n')
	}
	if plan.Prompt != "" {
		fmt.Fprintf(&b, "## Agent Instructions\n%s\n\n", plan.Prompt)
	}
	fmt.Fprintf(&b, "## Verification\nRun `bsq acorn check %s .` after generating drafts to verify frontmatter, provenance, and schema compliance.\n", plan.Acorn)
	return b.String()
}
