package web

import (
	"context"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

// GovernanceRepo identifies a repository root for governance document discovery.
type GovernanceRepo struct {
	Name    string `json:"name"`
	RootDir string `json:"root_dir"`
}

// GovernanceProvider supplies repository roots for governance document discovery
// and bounded read-only document retrieval.
type GovernanceProvider interface {
	Repos(ctx context.Context, project string) ([]GovernanceRepo, error)
}

// DefaultGovernanceProvider resolves repository roots from StaticRepos, active
// local fleet sessions, or the current working directory.
type DefaultGovernanceProvider struct {
	Fleet       FleetProvider
	Workdir     string
	StaticRepos []GovernanceRepo
}

// Repos implements GovernanceProvider.
func (p DefaultGovernanceProvider) Repos(ctx context.Context, project string) ([]GovernanceRepo, error) {
	if len(p.StaticRepos) > 0 {
		out := make([]GovernanceRepo, 0, len(p.StaticRepos))
		seenRoots := make(map[string]bool, len(p.StaticRepos))
		for _, r := range p.StaticRepos {
			root := strings.TrimSpace(r.RootDir)
			if root == "" {
				continue
			}
			canon := canonicaliseGovernanceRoot(root)
			if seenRoots[canon] {
				continue
			}
			seenRoots[canon] = true
			name := strings.TrimSpace(r.Name)
			if name == "" {
				name = filepath.Base(canon)
			}
			out = append(out, GovernanceRepo{Name: name, RootDir: canon})
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].Name < out[j].Name
		})
		return out, nil
	}

	seenRoots := make(map[string]bool)
	var repos []GovernanceRepo

	if p.Fleet != nil {
		report := p.Fleet.Discover(ctx, project)
		for _, sess := range report.Sessions {
			host := strings.TrimSpace(sess.Host)
			if host != "" && !strings.EqualFold(host, "local") {
				continue
			}
			ws := strings.TrimSpace(sess.Workspace)
			if ws == "" {
				continue
			}
			canon := canonicaliseGovernanceRoot(ws)
			if seenRoots[canon] {
				continue
			}
			seenRoots[canon] = true
			name := ""
			if len(sess.Repos) > 0 {
				name = strings.TrimSpace(sess.Repos[0])
			}
			if name == "" {
				name = filepath.Base(canon)
			}
			repos = append(repos, GovernanceRepo{Name: name, RootDir: canon})
		}
	}

	wd := strings.TrimSpace(p.Workdir)
	if wd == "" {
		if cwd, err := os.Getwd(); err == nil {
			wd = cwd
		} else {
			wd = "."
		}
	}
	canonWD := canonicaliseGovernanceRoot(wd)
	if !seenRoots[canonWD] && (len(repos) == 0 || hasGovernanceDirs(canonWD)) {
		seenRoots[canonWD] = true
		repos = append(repos, GovernanceRepo{
			Name:    filepath.Base(canonWD),
			RootDir: canonWD,
		})
	}

	sort.Slice(repos, func(i, j int) bool {
		if repos[i].Name != repos[j].Name {
			return repos[i].Name < repos[j].Name
		}
		return repos[i].RootDir < repos[j].RootDir
	})
	return repos, nil
}

func hasGovernanceDirs(root string) bool {
	for _, entry := range governanceDirToType {
		p := filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(entry.prefix, "/")))
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func canonicaliseGovernanceRoot(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	if canon, err := filepath.EvalSymlinks(abs); err == nil {
		return canon
	}
	return abs
}

// GovernanceDocSummary describes a discovered governance document in the
// inventory response.
type GovernanceDocSummary struct {
	Repo       string                  `json:"repo"`
	Type       acorn.GovernanceDocType `json:"type"`
	ID         string                  `json:"id"`
	Title      string                  `json:"title"`
	Status     string                  `json:"status"`
	Date       string                  `json:"date,omitempty"`
	RelPath    string                  `json:"rel_path"`
	Owners     []string                `json:"owners,omitempty"`
	Tags       []string                `json:"tags,omitempty"`
	Links      []string                `json:"links,omitempty"`
	RiskLevel  string                  `json:"risk_level,omitempty"`
	Source     string                  `json:"source,omitempty"`
	Inferred   bool                    `json:"inferred,omitempty"`
	Confidence string                  `json:"confidence,omitempty"`
	Evidence   []string                `json:"evidence,omitempty"`
}

// GovernanceFacets lists the available filter values across all discovered docs.
type GovernanceFacets struct {
	Repos       []string `json:"repos"`
	Types       []string `json:"types"`
	Statuses    []string `json:"statuses"`
	HasInferred bool     `json:"has_inferred"`
}

// GovernanceInventory is returned by GET /api/governance and /api/v1/governance.
type GovernanceInventory struct {
	Project  string                 `json:"project,omitempty"`
	Repos    []string               `json:"repos"`
	Docs     []GovernanceDocSummary `json:"docs"`
	Facets   GovernanceFacets       `json:"facets"`
	Warnings []string               `json:"warnings,omitempty"`
}

// GovernanceDocDetail is returned by GET /api/governance/doc and /api/v1/governance/doc.
type GovernanceDocDetail struct {
	GovernanceDocSummary
	Threats    []string  `json:"threats,omitempty"`
	Controls   []string  `json:"controls,omitempty"`
	ReviewBy   string    `json:"review_by,omitempty"`
	Content    string    `json:"content"`
	Body       string    `json:"body"`
	Size       int64     `json:"size"`
	ModTime    time.Time `json:"mod_time"`
	ParseError string    `json:"parse_error,omitempty"`
}

func (s *Server) handleGovernanceList(w http.ResponseWriter, r *http.Request) {
	if s.governance == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "governance viewer not configured")
		return
	}

	q := r.URL.Query()
	project := strings.TrimSpace(q.Get("project"))
	if project == "" {
		project = s.cfg.Project
	}
	filterRepo := strings.TrimSpace(q.Get("repo"))
	filterType := strings.ToUpper(strings.TrimSpace(q.Get("type")))
	if filterType != "" {
		switch acorn.GovernanceDocType(filterType) {
		case acorn.GovDocFR, acorn.GovDocNFR, acorn.GovDocADR, acorn.GovDocSDR:
		default:
			writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid governance type %q", filterType))
			return
		}
	}
	filterStatus := strings.ToLower(strings.TrimSpace(q.Get("status")))

	var filterInferred *bool
	if rawInf := strings.TrimSpace(q.Get("inferred")); rawInf != "" {
		parsed, err := strconv.ParseBool(rawInf)
		if err != nil {
			writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid inferred filter %q", rawInf))
			return
		}
		filterInferred = &parsed
	}

	repos, err := s.governance.Repos(r.Context(), project)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, fmt.Sprintf("discover governance repos: %v", err))
		return
	}

	repoNames := make([]string, 0, len(repos))
	repoFacetSet := make(map[string]bool)
	typeFacetSet := make(map[string]bool)
	statusFacetSet := make(map[string]bool)
	hasInferred := false

	allDocs := make([]GovernanceDocSummary, 0)
	var warnings []string

	for _, repo := range repos {
		repoNames = append(repoNames, repo.Name)
		repoFacetSet[repo.Name] = true
		discovered, errs := acorn.DiscoverGovernanceDocs(repo.RootDir)
		for _, dErr := range errs {
			warnings = append(warnings, fmt.Sprintf("%s: %v", repo.Name, dErr))
		}
		for _, doc := range discovered {
			summary := governanceSummaryFromAcorn(repo.Name, doc)
			allDocs = append(allDocs, summary)
			if summary.Type != "" {
				typeFacetSet[string(summary.Type)] = true
			}
			if st := strings.ToLower(strings.TrimSpace(summary.Status)); st != "" {
				statusFacetSet[st] = true
			}
			if summary.Inferred {
				hasInferred = true
			}
		}
	}

	filtered := make([]GovernanceDocSummary, 0, len(allDocs))
	for _, doc := range allDocs {
		if filterRepo != "" && doc.Repo != filterRepo {
			continue
		}
		if filterType != "" && string(doc.Type) != filterType {
			continue
		}
		if filterStatus != "" && strings.ToLower(strings.TrimSpace(doc.Status)) != filterStatus {
			continue
		}
		if filterInferred != nil && doc.Inferred != *filterInferred {
			continue
		}
		filtered = append(filtered, doc)
	}

	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].Repo != filtered[j].Repo {
			return filtered[i].Repo < filtered[j].Repo
		}
		if filtered[i].Type != filtered[j].Type {
			return filtered[i].Type < filtered[j].Type
		}
		if filtered[i].ID != filtered[j].ID {
			return filtered[i].ID < filtered[j].ID
		}
		return filtered[i].RelPath < filtered[j].RelPath
	})

	resp := GovernanceInventory{
		Project: project,
		Repos:   repoNames,
		Docs:    filtered,
		Facets: GovernanceFacets{
			Repos:       sortedSetKeys(repoFacetSet),
			Types:       sortedSetKeys(typeFacetSet),
			Statuses:    sortedSetKeys(statusFacetSet),
			HasInferred: hasInferred,
		},
		Warnings: warnings,
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGovernanceDoc(w http.ResponseWriter, r *http.Request) {
	if s.governance == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "governance viewer not configured")
		return
	}

	q := r.URL.Query()
	repoName := strings.TrimSpace(q.Get("repo"))
	relPath := q.Get("path")
	if repoName == "" || strings.TrimSpace(relPath) == "" {
		writeErrorJSON(w, http.StatusBadRequest, "repo and path query parameters are required")
		return
	}

	project := strings.TrimSpace(q.Get("project"))
	if project == "" {
		project = s.cfg.Project
	}

	repos, err := s.governance.Repos(r.Context(), project)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, fmt.Sprintf("discover governance repos: %v", err))
		return
	}

	var targetRepo *GovernanceRepo
	for i := range repos {
		if repos[i].Name == repoName {
			targetRepo = &repos[i]
			break
		}
	}
	if targetRepo == nil {
		writeErrorJSON(w, http.StatusNotFound, fmt.Sprintf("unknown governance repo %q", repoName))
		return
	}

	detail, err := readGovernanceDocFromRoot(targetRepo.RootDir, targetRepo.Name, relPath, s.cfg.MaxDocBytes)
	if err != nil {
		writeDocError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, detail)
}

func governanceSummaryFromAcorn(repo string, doc acorn.GovernanceDoc) GovernanceDocSummary {
	inferred := doc.Inferred || strings.EqualFold(strings.TrimSpace(doc.Source), "backfill")
	return GovernanceDocSummary{
		Repo:       repo,
		Type:       doc.Type,
		ID:         doc.ID,
		Title:      doc.Title,
		Status:     doc.Status,
		Date:       doc.Date,
		RelPath:    doc.RelPath,
		Owners:     doc.Owners,
		Tags:       doc.Tags,
		Links:      doc.Links,
		RiskLevel:  doc.RiskLevel,
		Source:     doc.Source,
		Inferred:   inferred,
		Confidence: doc.Confidence,
		Evidence:   doc.Evidence,
	}
}

var governanceDirToType = []struct {
	prefix  string
	docType acorn.GovernanceDocType
}{
	{prefix: "docs/requirements/functional/", docType: acorn.GovDocFR},
	{prefix: "docs/requirements/non-functional/", docType: acorn.GovDocNFR},
	{prefix: "docs/decisions/adr/", docType: acorn.GovDocADR},
	{prefix: "docs/decisions/sdr/", docType: acorn.GovDocSDR},
}

func validateGovernanceDocRelPath(relPath string) (string, acorn.GovernanceDocType, error) {
	if relPath == "" {
		return "", "", fmt.Errorf("%w: empty path", ErrDocForbidden)
	}
	if strings.ContainsRune(relPath, '\x00') || strings.ContainsRune(relPath, '\\') {
		return "", "", fmt.Errorf("%w: illegal character in path", ErrDocForbidden)
	}
	if strings.HasPrefix(relPath, "/") {
		return "", "", fmt.Errorf("%w: absolute path not permitted", ErrDocForbidden)
	}
	for _, seg := range strings.Split(relPath, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", fmt.Errorf("%w: invalid path segment %q", ErrDocForbidden, seg)
		}
	}

	cleaned := path.Clean(relPath)
	if cleaned != relPath || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", "", fmt.Errorf("%w: non-canonical path", ErrDocForbidden)
	}

	var matchedType acorn.GovernanceDocType
	for _, entry := range governanceDirToType {
		if strings.HasPrefix(cleaned, entry.prefix) {
			matchedType = entry.docType
			break
		}
	}
	if matchedType == "" {
		return "", "", fmt.Errorf("%w: path %q is not in a canonical governance directory", ErrDocForbidden, cleaned)
	}

	baseLower := strings.ToLower(path.Base(cleaned))
	if !strings.HasSuffix(baseLower, ".md") {
		return "", "", fmt.Errorf("%w: governance document must be markdown", ErrDocForbidden)
	}
	if baseLower == "readme.md" || baseLower == "index.md" || baseLower == "template.md" {
		return "", "", fmt.Errorf("%w: non-governance template/index file", ErrDocForbidden)
	}

	return cleaned, matchedType, nil
}

func readGovernanceDocFromRoot(rootDir, repoName, relPath string, maxBytes int64) (GovernanceDocDetail, error) {
	cleaned, docType, err := validateGovernanceDocRelPath(relPath)
	if err != nil {
		return GovernanceDocDetail{}, err
	}

	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return GovernanceDocDetail{}, fmt.Errorf("%w: resolve repo root: %v", ErrDocNotFound, err)
	}
	canonRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return GovernanceDocDetail{}, fmt.Errorf("%w: canonicalise repo root: %v", ErrDocNotFound, err)
	}

	target := filepath.Join(canonRoot, filepath.FromSlash(cleaned))
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GovernanceDocDetail{}, ErrDocNotFound
		}
		return GovernanceDocDetail{}, fmt.Errorf("%w: %v", ErrDocNotFound, err)
	}
	if !isWithinResolvedRoot(canonRoot, resolvedTarget) {
		return GovernanceDocDetail{}, fmt.Errorf("%w: symlink escapes repo root", ErrDocForbidden)
	}

	info, err := os.Stat(resolvedTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GovernanceDocDetail{}, ErrDocNotFound
		}
		return GovernanceDocDetail{}, err
	}
	if info.IsDir() {
		return GovernanceDocDetail{}, fmt.Errorf("%w: target is a directory", ErrDocForbidden)
	}

	if maxBytes <= 0 {
		maxBytes = DefaultMaxDocBytes
	}
	if info.Size() > maxBytes {
		return GovernanceDocDetail{}, fmt.Errorf("%w: %d bytes > limit %d", ErrDocTooLarge, info.Size(), maxBytes)
	}

	f, err := os.Open(resolvedTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GovernanceDocDetail{}, ErrDocNotFound
		}
		return GovernanceDocDetail{}, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return GovernanceDocDetail{}, err
	}
	if int64(len(raw)) > maxBytes {
		return GovernanceDocDetail{}, fmt.Errorf("%w: exceeds limit %d", ErrDocTooLarge, maxBytes)
	}

	parsed, parseErr := acorn.ParseGovernanceDoc(resolvedTarget, cleaned, docType, raw)
	if parseErr != nil {
		return GovernanceDocDetail{
			GovernanceDocSummary: GovernanceDocSummary{
				Repo:    repoName,
				Type:    docType,
				Title:   path.Base(cleaned),
				RelPath: cleaned,
			},
			Content:    string(raw),
			Body:       string(raw),
			Size:       int64(len(raw)),
			ModTime:    info.ModTime().UTC(),
			ParseError: parseErr.Error(),
		}, nil
	}

	return GovernanceDocDetail{
		GovernanceDocSummary: governanceSummaryFromAcorn(repoName, parsed),
		Threats:              parsed.Threats,
		Controls:             parsed.Controls,
		ReviewBy:             parsed.ReviewBy,
		Content:              string(raw),
		Body:                 parsed.Body,
		Size:                 int64(len(raw)),
		ModTime:              info.ModTime().UTC(),
	}, nil
}

func sortedSetKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Compile-time check that fleet.FleetReport is referenced cleanly.
var _ fleet.FleetReport
