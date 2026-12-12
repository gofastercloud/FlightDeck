package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
)

// Typed browse errors mapped to HTTP status codes.
var (
	ErrDocForbidden = errors.New("document path forbidden")
	ErrDocNotFound  = errors.New("document not found")
	ErrDocTooLarge  = errors.New("document exceeds size limit")
)

// DocEntry describes a whitelisted document in a session workspace.
type DocEntry struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

// DocContent holds a readable document's metadata and text content.
type DocContent struct {
	Path    string    `json:"path"`
	Content string    `json:"content"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

// DocBackend lists and reads whitelisted workspace documents for a given
// (host, session) pair.
type DocBackend interface {
	ListDocs(ctx context.Context, host, session string, maxBytes int64) ([]DocEntry, error)
	ReadDoc(ctx context.Context, host, session, relPath string, maxBytes int64) (DocContent, error)
}

// SessionWorkspaceResolver resolves the workspace directory for a (host, session).
type SessionWorkspaceResolver interface {
	ResolveWorkspace(ctx context.Context, host, session string) (string, error)
}

func cleanRelativePath(relPath string) (string, error) {
	if relPath == "" || strings.ContainsAny(relPath, "\x00\\") || strings.HasPrefix(relPath, "/") {
		return "", fmt.Errorf("%w: invalid path %q", ErrDocForbidden, relPath)
	}
	cleaned := path.Clean(relPath)
	if cleaned != relPath || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("%w: non-canonical path %q", ErrDocForbidden, relPath)
	}
	return cleaned, nil
}

// ValidateDocPath checks that relPath is safe and strictly matches the read-only
// browser whitelist while enforcing the P0.2 credential denylist.
func ValidateDocPath(relPath string) (string, error) {
	cleaned, err := cleanRelativePath(relPath)
	if err != nil {
		return "", err
	}
	if isDeniedBrowseCredentialPath(cleaned) {
		return "", fmt.Errorf("%w: credential path denied", ErrDocForbidden)
	}
	if !matchesDocWhitelist(cleaned) {
		return "", fmt.Errorf("%w: path %q not in whitelist", ErrDocForbidden, cleaned)
	}
	return cleaned, nil
}

func matchesDocWhitelist(p string) bool {
	lower := strings.ToLower(p)
	ext := path.Ext(lower)
	if !strings.Contains(p, "/") {
		return ext == ".md"
	}
	if strings.HasPrefix(p, "docs/") {
		return ext == ".md"
	}
	if strings.HasPrefix(p, "security/") || strings.HasPrefix(p, "architecture/") {
		return slices.Contains([]string{".md", ".mmd", ".yaml", ".yml", ".json"}, ext)
	}
	for _, prefix := range []string{".bsq/contracts/", ".bsq/verdicts/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok && ext == ".json" && rest != "" && !strings.Contains(rest, "/") {
			return true
		}
	}
	return false
}

func isDeniedBrowseCredentialPath(slashPath string) bool {
	lower := strings.ToLower(slashPath)
	base := path.Base(lower)
	if strings.HasPrefix(base, ".env") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
		strings.Contains(base, "secret") || strings.Contains(base, "credential") {
		return true
	}
	for _, seg := range strings.Split(lower, "/") {
		if seg == ".ssh" || seg == ".aws" || seg == ".gnupg" {
			return true
		}
	}
	return lower == ".config/gh/hosts.yml" || lower == ".netrc"
}

// LocalDocBackend serves whitelisted documents from local filesystem workspaces.
type LocalDocBackend struct {
	Resolver SessionWorkspaceResolver
}

func (b *LocalDocBackend) resolveRoot(ctx context.Context, host, session string) (string, error) {
	if b.Resolver == nil {
		return "", errors.New("workspace resolver not configured")
	}
	return b.Resolver.ResolveWorkspace(ctx, host, session)
}

// ListDocs implements DocBackend.
func (b *LocalDocBackend) ListDocs(ctx context.Context, host, session string, _ int64) ([]DocEntry, error) {
	root, err := b.resolveRoot(ctx, host, session)
	if err != nil {
		return nil, err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve root: %v", ErrDocNotFound, err)
	}

	var entries []DocEntry
	addIfValid := func(rel string) {
		if _, vErr := ValidateDocPath(rel); vErr != nil {
			return
		}
		if docEntry, ok := statSafeDoc(resolvedRoot, rel); ok {
			entries = append(entries, docEntry)
		}
	}

	readDirFiles(resolvedRoot, addIfValid)
	for _, dirName := range []string{"docs", "security", "architecture"} {
		if resolvedDir, ok := evalSubdirWithinRoot(resolvedRoot, dirName); ok {
			_ = filepath.WalkDir(resolvedDir, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr == nil && !d.IsDir() {
					if relFromDir, err := filepath.Rel(resolvedDir, p); err == nil {
						addIfValid(path.Join(dirName, filepath.ToSlash(relFromDir)))
					}
				}
				return nil
			})
		}
	}
	for _, sub := range []string{".bsq/contracts", ".bsq/verdicts"} {
		if resolvedSub, ok := evalSubdirWithinRoot(resolvedRoot, sub); ok {
			readDirFiles(resolvedSub, func(name string) { addIfValid(path.Join(sub, name)) })
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func evalSubdirWithinRoot(resolvedRoot, sub string) (string, bool) {
	resolvedSub, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, filepath.FromSlash(sub)))
	if err != nil || !isWithinResolvedRoot(resolvedRoot, resolvedSub) {
		return "", false
	}
	return resolvedSub, true
}

func readDirFiles(dir string, fn func(name string)) {
	if dirEntries, err := os.ReadDir(dir); err == nil {
		for _, de := range dirEntries {
			if !de.IsDir() {
				fn(de.Name())
			}
		}
	}
}

func statSafeDoc(resolvedRoot, rel string) (DocEntry, bool) {
	resolvedTarget, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, filepath.FromSlash(rel)))
	if err != nil || !isWithinResolvedRoot(resolvedRoot, resolvedTarget) {
		return DocEntry{}, false
	}
	info, err := os.Stat(resolvedTarget)
	if err != nil || info.IsDir() {
		return DocEntry{}, false
	}
	return DocEntry{Path: rel, Size: info.Size(), ModTime: info.ModTime().UTC()}, true
}

// ReadDoc implements DocBackend with symlink escape protection and bounded reads.
func (b *LocalDocBackend) ReadDoc(ctx context.Context, host, session, relPath string, maxBytes int64) (DocContent, error) {
	cleaned, err := ValidateDocPath(relPath)
	if err != nil {
		return DocContent{}, err
	}
	root, err := b.resolveRoot(ctx, host, session)
	if err != nil {
		return DocContent{}, err
	}
	_, content, info, err := readContainedFile(root, cleaned, maxBytes)
	if err != nil {
		return DocContent{}, err
	}
	return DocContent{Path: cleaned, Content: content, Size: int64(len(content)), ModTime: info.ModTime().UTC()}, nil
}

func readContainedFile(root, cleaned string, maxBytes int64) (string, string, os.FileInfo, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: resolve workspace root: %v", ErrDocNotFound, err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: resolve workspace root: %v", ErrDocNotFound, err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, filepath.FromSlash(cleaned)))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", nil, ErrDocNotFound
		}
		return "", "", nil, fmt.Errorf("%w: %v", ErrDocNotFound, err)
	}
	if !isWithinResolvedRoot(resolvedRoot, resolvedTarget) {
		return "", "", nil, fmt.Errorf("%w: symlink escapes root", ErrDocForbidden)
	}

	f, err := os.Open(resolvedTarget)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", nil, ErrDocNotFound
		}
		return "", "", nil, err
	}
	defer f.Close()

	content, info, err := readBoundedOSFile(f, maxBytes)
	if err != nil {
		return "", "", nil, err
	}
	return resolvedTarget, content, info, nil
}

func readBoundedOSFile(f *os.File, maxBytes int64) (string, os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("%w: target is a directory", ErrDocForbidden)
	}
	maxBytes = orDefault(maxBytes, DefaultMaxDocBytes)
	if info.Size() > maxBytes {
		return "", nil, fmt.Errorf("%w: %d bytes exceeds limit %d", ErrDocTooLarge, info.Size(), maxBytes)
	}
	content, err := readBoundedFile(f, maxBytes)
	return content, info, err
}

func readBoundedFile(r io.Reader, maxBytes int64) (string, error) {
	maxBytes = orDefault(maxBytes, DefaultMaxDocBytes)
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("%w: content exceeds limit %d bytes", ErrDocTooLarge, maxBytes)
	}
	return string(data), nil
}

func isWithinResolvedRoot(resolvedRoot, resolvedTarget string) bool {
	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil || rel == "." || rel == "" {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// RemoteCopier abstracts `rex cp` and remote listing for RemoteDocBackend.
type RemoteCopier interface {
	CopyFrom(ctx context.Context, host, remotePath, localPath string) error
	RunRemote(ctx context.Context, host, session, command string) ([]byte, error)
}

// RexRemoteAdapter adapts *fleet.RexRemoteClient to RemoteCopier.
type RexRemoteAdapter struct {
	Client *fleet.RexRemoteClient
}

// CopyFrom delegates to RexRemoteClient.CopyFrom.
func (a RexRemoteAdapter) CopyFrom(ctx context.Context, host, remotePath, localPath string) error {
	return a.Client.CopyFrom(ctx, host, remotePath, localPath)
}

// RunRemote executes a POSIX command on host via RexRemoteClient.Run.
func (a RexRemoteAdapter) RunRemote(ctx context.Context, host, session, command string) ([]byte, error) {
	res, err := a.Client.Run(ctx, host, fleet.RemoteRunRequest{Session: session, Command: command})
	if err != nil {
		return nil, err
	}
	return res.Stdout, nil
}

// RemoteDocBackend serves whitelisted documents from remote Rex hosts via `rex cp`.
type RemoteDocBackend struct {
	Local    *LocalDocBackend
	Resolver SessionWorkspaceResolver
	Remote   RemoteCopier
}

func (b *RemoteDocBackend) localOrRemoteRoot(ctx context.Context, host, session string) (bool, string, error) {
	if host == "" || host == "local" {
		if b.Local == nil {
			return true, "", errors.New("local doc backend not configured")
		}
		return true, "", nil
	}
	if b.Resolver == nil || b.Remote == nil {
		return false, "", errors.New("remote doc backend not configured")
	}
	root, err := b.Resolver.ResolveWorkspace(ctx, host, session)
	return false, root, err
}

// ListDocs lists whitelisted docs on local or remote hosts.
func (b *RemoteDocBackend) ListDocs(ctx context.Context, host, session string, maxBytes int64) ([]DocEntry, error) {
	useLocal, root, err := b.localOrRemoteRoot(ctx, host, session)
	if err != nil {
		return nil, err
	}
	if useLocal {
		return b.Local.ListDocs(ctx, host, session, maxBytes)
	}
	cmd := fmt.Sprintf("cd %s && find . -maxdepth 4 -type f \\( -name '*.md' -o -path './security/*.mmd' -o -path './security/*/*.mmd' -o -path './security/*.yaml' -o -path './security/*/*.yaml' -o -path './security/*.yml' -o -path './security/*/*.yml' -o -path './security/*.json' -o -path './security/*/*.json' -o -path './architecture/*.mmd' -o -path './architecture/*/*.mmd' -o -path './architecture/*.yaml' -o -path './architecture/*/*.yaml' -o -path './architecture/*.yml' -o -path './architecture/*/*.yml' -o -path './architecture/*.json' -o -path './architecture/*/*.json' -o -path './.bsq/contracts/*.json' -o -path './.bsq/verdicts/*.json' \\) 2>/dev/null", shellQuote(root))
	out, err := b.Remote.RunRemote(ctx, host, session, cmd)
	if err != nil {
		return nil, err
	}
	var entries []DocEntry
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "./"))
		if line != "" {
			if _, err := ValidateDocPath(line); err == nil {
				entries = append(entries, DocEntry{Path: line})
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

// ReadDoc reads a whitelisted doc from local or remote host.
func (b *RemoteDocBackend) ReadDoc(ctx context.Context, host, session, relPath string, maxBytes int64) (DocContent, error) {
	cleaned, err := ValidateDocPath(relPath)
	if err != nil {
		return DocContent{}, err
	}
	useLocal, root, err := b.localOrRemoteRoot(ctx, host, session)
	if err != nil {
		return DocContent{}, err
	}
	if useLocal {
		return b.Local.ReadDoc(ctx, host, session, cleaned, maxBytes)
	}
	tmpFile, err := os.CreateTemp("", "bsq-web-doc-*")
	if err != nil {
		return DocContent{}, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if err := b.Remote.CopyFrom(ctx, host, path.Join(strings.TrimRight(root, "/"), cleaned), tmpPath); err != nil {
		return DocContent{}, err
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		return DocContent{}, err
	}
	defer f.Close()

	content, info, err := readBoundedOSFile(f, maxBytes)
	if err != nil {
		return DocContent{}, err
	}
	return DocContent{Path: cleaned, Content: content, Size: int64(len(content)), ModTime: info.ModTime().UTC()}, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (s *Server) handleListDocs(w http.ResponseWriter, r *http.Request) {
	host, session, ok := requireHostSessionSvc(w, r, s.docs == nil, "document browser not configured")
	if !ok {
		return
	}
	docs, err := s.docs.ListDocs(r.Context(), host, session, s.cfg.MaxDocBytes)
	if err != nil {
		writeDocError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"host": host, "session": session, "docs": docs})
}

func (s *Server) handleReadDoc(w http.ResponseWriter, r *http.Request) {
	host, session, ok := requireHostSessionSvc(w, r, s.docs == nil, "document browser not configured")
	if !ok {
		return
	}
	doc, err := s.docs.ReadDoc(r.Context(), host, session, r.PathValue("path"), s.cfg.MaxDocBytes)
	if err != nil {
		writeDocError(w, err)
		return
	}
	if r.URL.Query().Get("raw") == "1" || r.URL.Query().Get("format") == "raw" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(doc.Content))
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func writeDocError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrDocForbidden):
		status = http.StatusForbidden
	case errors.Is(err, ErrDocTooLarge):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrDocNotFound):
		status = http.StatusNotFound
	}
	writeErrorJSON(w, status, err.Error())
}

// GovernanceRepo identifies a repository root for governance document discovery.
type GovernanceRepo struct {
	Name    string `json:"name"`
	RootDir string `json:"root_dir"`
}

// GovernanceProvider supplies repository roots for governance document discovery.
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
	seenRoots := make(map[string]bool)
	var repos []GovernanceRepo
	addRepo := func(name, root string) {
		canon := canonicaliseGovernanceRoot(root)
		if seenRoots[canon] {
			return
		}
		seenRoots[canon] = true
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(canon)
		}
		repos = append(repos, GovernanceRepo{Name: strings.TrimSpace(name), RootDir: canon})
	}

	if len(p.StaticRepos) > 0 {
		for _, r := range p.StaticRepos {
			if root := strings.TrimSpace(r.RootDir); root != "" {
				addRepo(r.Name, root)
			}
		}
		sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
		return repos, nil
	}

	if p.Fleet != nil {
		for _, sess := range p.Fleet.Discover(ctx, project).Sessions {
			host := strings.TrimSpace(sess.Host)
			if (host == "" || strings.EqualFold(host, "local")) && strings.TrimSpace(sess.Workspace) != "" {
				var name string
				if len(sess.Repos) > 0 {
					name = sess.Repos[0]
				}
				addRepo(name, sess.Workspace)
			}
		}
	}

	wd := firstNonEmpty(strings.TrimSpace(p.Workdir), func() string {
		if cwd, err := os.Getwd(); err == nil {
			return cwd
		}
		return "."
	}())
	canonWD := canonicaliseGovernanceRoot(wd)
	if !seenRoots[canonWD] && (len(repos) == 0 || hasGovernanceDirs(canonWD)) {
		addRepo(filepath.Base(canonWD), canonWD)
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
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(entry.prefix, "/")))); err == nil && info.IsDir() {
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

// GovernanceDocSummary describes a discovered governance document in the inventory response.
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

// GovernanceInventory is returned by GET /api/v1/governance.
type GovernanceInventory struct {
	Project  string                 `json:"project,omitempty"`
	Repos    []string               `json:"repos"`
	Docs     []GovernanceDocSummary `json:"docs"`
	Facets   GovernanceFacets       `json:"facets"`
	Warnings []string               `json:"warnings,omitempty"`
}

// GovernanceDocDetail is returned by GET /api/v1/governance/doc.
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

func (s *Server) resolveGovernanceRepos(w http.ResponseWriter, r *http.Request) (string, []GovernanceRepo, bool) {
	if s.governance == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "governance viewer not configured")
		return "", nil, false
	}
	project := s.queryProject(r)
	repos, err := s.governance.Repos(r.Context(), project)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, fmt.Sprintf("discover governance repos: %v", err))
		return "", nil, false
	}
	return project, repos, true
}

func (s *Server) handleGovernanceList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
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
	project, repos, ok := s.resolveGovernanceRepos(w, r)
	if !ok {
		return
	}

	var repoNames []string
	repoSet, typeSet, statusSet := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	var hasInferred bool
	var filtered []GovernanceDocSummary
	var warnings []string

	for _, repo := range repos {
		repoNames = append(repoNames, repo.Name)
		repoSet[repo.Name] = true
		discovered, errs := acorn.DiscoverGovernanceDocs(repo.RootDir)
		for _, dErr := range errs {
			warnings = append(warnings, fmt.Sprintf("%s: %v", repo.Name, dErr))
		}
		for _, doc := range discovered {
			summary := governanceSummaryFromAcorn(repo.Name, doc)
			if summary.Type != "" {
				typeSet[string(summary.Type)] = true
			}
			if st := strings.ToLower(strings.TrimSpace(summary.Status)); st != "" {
				statusSet[st] = true
			}
			if summary.Inferred {
				hasInferred = true
			}
			if (filterRepo == "" || summary.Repo == filterRepo) &&
				(filterType == "" || string(summary.Type) == filterType) &&
				(filterStatus == "" || strings.ToLower(strings.TrimSpace(summary.Status)) == filterStatus) &&
				(filterInferred == nil || summary.Inferred == *filterInferred) {
				filtered = append(filtered, summary)
			}
		}
	}
	if filtered == nil {
		filtered = []GovernanceDocSummary{}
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

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, GovernanceInventory{
		Project: project, Repos: repoNames, Docs: filtered,
		Facets:   GovernanceFacets{Repos: slices.Sorted(maps.Keys(repoSet)), Types: slices.Sorted(maps.Keys(typeSet)), Statuses: slices.Sorted(maps.Keys(statusSet)), HasInferred: hasInferred},
		Warnings: warnings,
	})
}

func (s *Server) handleGovernanceDoc(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repoName := strings.TrimSpace(q.Get("repo"))
	relPath := q.Get("path")
	if repoName == "" || strings.TrimSpace(relPath) == "" {
		writeErrorJSON(w, http.StatusBadRequest, "repo and path query parameters are required")
		return
	}
	_, repos, ok := s.resolveGovernanceRepos(w, r)
	if !ok {
		return
	}
	for _, repo := range repos {
		if repo.Name == repoName {
			detail, err := readGovernanceDocFromRoot(repo.RootDir, repo.Name, relPath, s.cfg.MaxDocBytes)
			if err != nil {
				writeDocError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, detail)
			return
		}
	}
	writeErrorJSON(w, http.StatusNotFound, fmt.Sprintf("unknown governance repo %q", repoName))
}

func governanceSummaryFromAcorn(repo string, doc acorn.GovernanceDoc) GovernanceDocSummary {
	return GovernanceDocSummary{
		Repo: repo, Type: doc.Type, ID: doc.ID, Title: doc.Title, Status: doc.Status, Date: doc.Date,
		RelPath: doc.RelPath, Owners: doc.Owners, Tags: doc.Tags, Links: doc.Links, RiskLevel: doc.RiskLevel,
		Source: doc.Source, Inferred: doc.Inferred || strings.EqualFold(strings.TrimSpace(doc.Source), "backfill"),
		Confidence: doc.Confidence, Evidence: doc.Evidence,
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
	cleaned, err := cleanRelativePath(relPath)
	if err != nil {
		return "", "", err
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
	resolvedTarget, rawStr, info, err := readContainedFile(rootDir, cleaned, maxBytes)
	if err != nil {
		return GovernanceDocDetail{}, err
	}
	raw := []byte(rawStr)
	parsed, parseErr := acorn.ParseGovernanceDoc(resolvedTarget, cleaned, docType, raw)
	if parseErr != nil {
		return GovernanceDocDetail{
			GovernanceDocSummary: GovernanceDocSummary{Repo: repoName, Type: docType, Title: path.Base(cleaned), RelPath: cleaned},
			Content:              rawStr, Body: rawStr, Size: int64(len(raw)), ModTime: info.ModTime().UTC(), ParseError: parseErr.Error(),
		}, nil
	}
	return GovernanceDocDetail{
		GovernanceDocSummary: governanceSummaryFromAcorn(repoName, parsed),
		Threats:              parsed.Threats, Controls: parsed.Controls, ReviewBy: parsed.ReviewBy,
		Content: rawStr, Body: parsed.Body, Size: int64(len(raw)), ModTime: info.ModTime().UTC(),
	}, nil
}
