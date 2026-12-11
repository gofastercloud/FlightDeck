package acorn

import "sort"

// WebDesignerCheckReport summarises the consolidated deterministic web-designer
// check (combining web-agency HTML/a11y/CWV/Lighthouse checks and hostmaster
// static-site/blog frontmatter and link checks).
type WebDesignerCheckReport struct {
	Passed            bool               `json:"passed"`
	FilesChecked      int                `json:"files_checked"`
	Findings          []WebAgencyFinding `json:"findings,omitempty"`
	LighthouseSkipped bool               `json:"lighthouse_skipped,omitempty"`
	SkipReason        string             `json:"skip_reason,omitempty"`
	LighthouseScores  *LighthouseScores  `json:"lighthouse_scores,omitempty"`
}

// CheckWebDesigner runs both the web-agency static HTML/a11y/CWV/Lighthouse
// checks and the hostmaster content/posts/docs frontmatter and link checks,
// returning a unified, deterministically sorted report.
func CheckWebDesigner(workdir string, opts WebAgencyCheckOptions) (WebDesignerCheckReport, error) {
	webRep, err := CheckWebAgency(workdir, opts)
	if err != nil {
		return WebDesignerCheckReport{}, err
	}
	hostRep, err := CheckHostmaster(workdir)
	if err != nil {
		return WebDesignerCheckReport{}, err
	}

	findings := make([]WebAgencyFinding, 0, len(webRep.Findings)+len(hostRep.Findings))
	findings = append(findings, webRep.Findings...)
	for _, hf := range hostRep.Findings {
		findings = append(findings, WebAgencyFinding{
			Severity: hf.Severity,
			File:     hf.File,
			Line:     hf.Line,
			Rule:     hf.Rule,
			Message:  hf.Message,
		})
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		if findings[i].Severity != findings[j].Severity {
			return findings[i].Severity < findings[j].Severity
		}
		return findings[i].Rule < findings[j].Rule
	})

	return WebDesignerCheckReport{
		Passed:            webRep.Passed && hostRep.Passed,
		FilesChecked:      webRep.FilesChecked + hostRep.FilesChecked,
		Findings:          findings,
		LighthouseSkipped: webRep.LighthouseSkipped,
		SkipReason:        webRep.SkipReason,
		LighthouseScores:  webRep.LighthouseScores,
	}, nil
}
