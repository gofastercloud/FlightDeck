package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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

// ValidateDocPath checks that relPath is safe and strictly matches the read-only
// browser whitelist:
//   - root *.md (no slash, ends in .md)
//   - docs/**/*.md
//   - security/**/*.{md,mmd,yaml,yml,json}
//   - architecture/**/*.{md,mmd,yaml,yml,json}
//   - .bsq/contracts/*.json, .flightdeck/contracts/*.json
//   - .bsq/verdicts/*.json, .flightdeck/verdicts/*.json
//
// It also enforces the P0.2 credential denylist and rejects traversal, leading
// slashes, backslashes, and null bytes.
func ValidateDocPath(relPath string) (string, error) {
	if relPath == "" {
		return "", fmt.Errorf("%w: empty path", ErrDocForbidden)
	}
	if strings.ContainsRune(relPath, '\x00') || strings.ContainsRune(relPath, '\\') {
		return "", fmt.Errorf("%w: illegal character in path", ErrDocForbidden)
	}
	if strings.HasPrefix(relPath, "/") {
		return "", fmt.Errorf("%w: leading slash not permitted", ErrDocForbidden)
	}
	for _, seg := range strings.Split(relPath, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: invalid path segment %q", ErrDocForbidden, seg)
		}
	}

	cleaned := path.Clean(relPath)
	if cleaned != relPath || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("%w: non-canonical path", ErrDocForbidden)
	}

	if isDeniedBrowseCredentialPath(cleaned) {
		return "", fmt.Errorf("%w: credential path denied", ErrDocForbidden)
	}

	if !matchesDocWhitelist(cleaned) {
		return "", fmt.Errorf("%w: path %q not in whitelist", ErrDocForbidden, cleaned)
	}
	return cleaned, nil
}

func hasAllowedStructuredDocExt(lower string) bool {
	return strings.HasSuffix(lower, ".md") ||
		strings.HasSuffix(lower, ".mmd") ||
		strings.HasSuffix(lower, ".yaml") ||
		strings.HasSuffix(lower, ".yml") ||
		strings.HasSuffix(lower, ".json")
}

func matchesDocWhitelist(p string) bool {
	lower := strings.ToLower(p)
	// 1. Root *.md (no slash).
	if !strings.Contains(p, "/") && strings.HasSuffix(lower, ".md") {
		return true
	}
	// 2. docs/**/*.md (at least one file under docs/).
	if strings.HasPrefix(p, "docs/") && strings.HasSuffix(lower, ".md") {
		return true
	}
	// 3. security/** and architecture/** with allowed doc/diagram extensions.
	if (strings.HasPrefix(p, "security/") || strings.HasPrefix(p, "architecture/")) && hasAllowedStructuredDocExt(lower) {
		return true
	}
	// 4. .bsq/contracts/*.json and .flightdeck/contracts/*.json (single level).
	for _, prefix := range []string{".bsq/contracts/", ".flightdeck/contracts/"} {
		if strings.HasPrefix(p, prefix) && strings.HasSuffix(lower, ".json") {
			rest := strings.TrimPrefix(p, prefix)
			if rest != "" && !strings.Contains(rest, "/") {
				return true
			}
		}
	}
	// 5. .bsq/verdicts/*.json and .flightdeck/verdicts/*.json (single level).
	for _, prefix := range []string{".bsq/verdicts/", ".flightdeck/verdicts/"} {
		if strings.HasPrefix(p, prefix) && strings.HasSuffix(lower, ".json") {
			rest := strings.TrimPrefix(p, prefix)
			if rest != "" && !strings.Contains(rest, "/") {
				return true
			}
		}
	}
	return false
}

// isDeniedBrowseCredentialPath enforces P0.2 credential denylist rules aligned
// with internal/bsq/policy.go.
func isDeniedBrowseCredentialPath(slashPath string) bool {
	lower := strings.ToLower(slashPath)
	base := path.Base(lower)

	if strings.HasPrefix(base, ".env") ||
		strings.HasSuffix(base, ".pem") ||
		strings.HasSuffix(base, ".key") ||
		strings.Contains(base, "secret") ||
		strings.Contains(base, "credential") {
		return true
	}

	for _, seg := range strings.Split(lower, "/") {
		if seg == ".ssh" || seg == ".aws" || seg == ".gnupg" {
			return true
		}
	}
	if lower == ".config/gh/hosts.yml" || lower == ".netrc" {
		return true
	}
	return false
}

// LocalDocBackend serves whitelisted documents from local filesystem workspaces.
type LocalDocBackend struct {
	Resolver SessionWorkspaceResolver
}

// ListDocs implements DocBackend.
func (b *LocalDocBackend) ListDocs(ctx context.Context, host, session string, maxBytes int64) ([]DocEntry, error) {
	if b.Resolver == nil {
		return nil, errors.New("workspace resolver not configured")
	}
	root, err := b.Resolver.ResolveWorkspace(ctx, host, session)
	if err != nil {
		return nil, err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve root: %v", ErrDocNotFound, err)
	}

	var entries []DocEntry

	// 1. Root *.md
	if dirEntries, err := os.ReadDir(resolvedRoot); err == nil {
		for _, de := range dirEntries {
			if de.IsDir() {
				continue
			}
			rel := de.Name()
			if _, vErr := ValidateDocPath(rel); vErr != nil {
				continue
			}
			if docEntry, ok := statSafeDoc(resolvedRoot, rel); ok {
				entries = append(entries, docEntry)
			}
		}
	}

	// 2 & 3. docs/**/*.md, security/**, architecture/**
	for _, dirName := range []string{"docs", "security", "architecture"} {
		subDir := filepath.Join(resolvedRoot, dirName)
		if resolvedDir, err := filepath.EvalSymlinks(subDir); err == nil && isWithinResolvedRoot(resolvedRoot, resolvedDir) {
			_ = filepath.WalkDir(resolvedDir, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() {
					return nil
				}
				relFromDir, err := filepath.Rel(resolvedDir, p)
				if err != nil {
					return nil
				}
				rel := path.Join(dirName, filepath.ToSlash(relFromDir))
				if _, vErr := ValidateDocPath(rel); vErr != nil {
					return nil
				}
				if docEntry, ok := statSafeDoc(resolvedRoot, rel); ok {
					entries = append(entries, docEntry)
				}
				return nil
			})
		}
	}

	// 3 & 4. .bsq/{contracts,verdicts}/*.json and .flightdeck/{contracts,verdicts}/*.json
	for _, sub := range []string{".bsq/contracts", ".bsq/verdicts", ".flightdeck/contracts", ".flightdeck/verdicts"} {
		subDir := filepath.Join(resolvedRoot, filepath.FromSlash(sub))
		resolvedSub, err := filepath.EvalSymlinks(subDir)
		if err != nil || !isWithinResolvedRoot(resolvedRoot, resolvedSub) {
			continue
		}
		dirEntries, err := os.ReadDir(resolvedSub)
		if err != nil {
			continue
		}
		for _, de := range dirEntries {
			if de.IsDir() {
				continue
			}
			rel := path.Join(sub, de.Name())
			if _, vErr := ValidateDocPath(rel); vErr != nil {
				continue
			}
			if docEntry, ok := statSafeDoc(resolvedRoot, rel); ok {
				entries = append(entries, docEntry)
			}
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

func statSafeDoc(resolvedRoot, rel string) (DocEntry, bool) {
	candidate := filepath.Join(resolvedRoot, filepath.FromSlash(rel))
	resolvedTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil || !isWithinResolvedRoot(resolvedRoot, resolvedTarget) {
		return DocEntry{}, false
	}
	info, err := os.Stat(resolvedTarget)
	if err != nil || info.IsDir() {
		return DocEntry{}, false
	}
	return DocEntry{
		Path:    rel,
		Size:    info.Size(),
		ModTime: info.ModTime().UTC(),
	}, true
}

// ReadDoc implements DocBackend with symlink escape protection and bounded reads.
func (b *LocalDocBackend) ReadDoc(ctx context.Context, host, session, relPath string, maxBytes int64) (DocContent, error) {
	cleaned, err := ValidateDocPath(relPath)
	if err != nil {
		return DocContent{}, err
	}
	if b.Resolver == nil {
		return DocContent{}, errors.New("workspace resolver not configured")
	}
	root, err := b.Resolver.ResolveWorkspace(ctx, host, session)
	if err != nil {
		return DocContent{}, err
	}
	return readLocalDocFile(root, cleaned, maxBytes)
}

func readLocalDocFile(root, cleaned string, maxBytes int64) (DocContent, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return DocContent{}, fmt.Errorf("%w: resolve workspace root: %v", ErrDocNotFound, err)
	}
	target := filepath.Join(resolvedRoot, filepath.FromSlash(cleaned))
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		if os.IsNotExist(err) {
			return DocContent{}, ErrDocNotFound
		}
		return DocContent{}, fmt.Errorf("%w: %v", ErrDocNotFound, err)
	}
	if !isWithinResolvedRoot(resolvedRoot, resolvedTarget) {
		return DocContent{}, fmt.Errorf("%w: symlink escapes workspace root", ErrDocForbidden)
	}

	f, err := os.Open(resolvedTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return DocContent{}, ErrDocNotFound
		}
		return DocContent{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return DocContent{}, err
	}
	if info.IsDir() {
		return DocContent{}, fmt.Errorf("%w: target is a directory", ErrDocForbidden)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return DocContent{}, fmt.Errorf("%w: %d bytes exceeds limit %d", ErrDocTooLarge, info.Size(), maxBytes)
	}

	content, err := readBoundedFile(f, maxBytes)
	if err != nil {
		return DocContent{}, err
	}
	return DocContent{
		Path:    cleaned,
		Content: content,
		Size:    int64(len(content)),
		ModTime: info.ModTime().UTC(),
	}, nil
}

func readBoundedFile(r io.Reader, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 512 * 1024
	}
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
	if err != nil {
		return false
	}
	if rel == "." || rel == "" {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// RemoteCopier abstracts `rex cp` and remote listing for RemoteDocBackend.
type RemoteCopier interface {
	CopyFrom(ctx context.Context, host, remotePath, localPath string) error
	RunRemote(ctx context.Context, host, session, command string) ([]byte, error)
}

// RexRemoteAdapter adapts *bsq.RexRemoteClient to RemoteCopier.
type RexRemoteAdapter struct {
	Client *bsq.RexRemoteClient
}

// CopyFrom delegates to RexRemoteClient.CopyFrom.
func (a RexRemoteAdapter) CopyFrom(ctx context.Context, host, remotePath, localPath string) error {
	return a.Client.CopyFrom(ctx, host, remotePath, localPath)
}

// RunRemote executes a POSIX command on host via RexRemoteClient.Run.
func (a RexRemoteAdapter) RunRemote(ctx context.Context, host, session, command string) ([]byte, error) {
	res, err := a.Client.Run(ctx, host, bsq.RemoteRunRequest{
		Session: session,
		Command: command,
	})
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

// ListDocs lists whitelisted docs on local or remote hosts.
func (b *RemoteDocBackend) ListDocs(ctx context.Context, host, session string, maxBytes int64) ([]DocEntry, error) {
	if host == "" || host == "local" {
		if b.Local == nil {
			return nil, errors.New("local doc backend not configured")
		}
		return b.Local.ListDocs(ctx, host, session, maxBytes)
	}
	if b.Resolver == nil || b.Remote == nil {
		return nil, errors.New("remote doc backend not configured")
	}
	root, err := b.Resolver.ResolveWorkspace(ctx, host, session)
	if err != nil {
		return nil, err
	}
	// List candidate files safely using find in the workspace root.
	cmd := fmt.Sprintf("cd %s && find . -maxdepth 4 -type f \\( -name '*.md' -o -path './security/*.mmd' -o -path './security/*/*.mmd' -o -path './security/*.yaml' -o -path './security/*/*.yaml' -o -path './security/*.yml' -o -path './security/*/*.yml' -o -path './security/*.json' -o -path './security/*/*.json' -o -path './architecture/*.mmd' -o -path './architecture/*/*.mmd' -o -path './architecture/*.yaml' -o -path './architecture/*/*.yaml' -o -path './architecture/*.yml' -o -path './architecture/*/*.yml' -o -path './architecture/*.json' -o -path './architecture/*/*.json' -o -path './.bsq/contracts/*.json' -o -path './.bsq/verdicts/*.json' -o -path './.flightdeck/contracts/*.json' -o -path './.flightdeck/verdicts/*.json' \\) 2>/dev/null", shellQuote(root))
	out, err := b.Remote.RunRemote(ctx, host, session, cmd)
	if err != nil {
		return nil, err
	}
	var entries []DocEntry
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "./"))
		if line == "" {
			continue
		}
		if _, err := ValidateDocPath(line); err != nil {
			continue
		}
		entries = append(entries, DocEntry{Path: line})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

// ReadDoc reads a whitelisted doc from local or remote host. For remote hosts,
// it copies into a temporary file via `rex cp` with `defer os.Remove` and
// enforces the bounded size limit.
func (b *RemoteDocBackend) ReadDoc(ctx context.Context, host, session, relPath string, maxBytes int64) (DocContent, error) {
	cleaned, err := ValidateDocPath(relPath)
	if err != nil {
		return DocContent{}, err
	}
	if host == "" || host == "local" {
		if b.Local == nil {
			return DocContent{}, errors.New("local doc backend not configured")
		}
		return b.Local.ReadDoc(ctx, host, session, cleaned, maxBytes)
	}
	if b.Resolver == nil || b.Remote == nil {
		return DocContent{}, errors.New("remote doc backend not configured")
	}
	root, err := b.Resolver.ResolveWorkspace(ctx, host, session)
	if err != nil {
		return DocContent{}, err
	}
	remotePath := path.Join(strings.TrimRight(root, "/"), cleaned)

	tmpFile, err := os.CreateTemp("", "fd-web-doc-*")
	if err != nil {
		return DocContent{}, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if err := b.Remote.CopyFrom(ctx, host, remotePath, tmpPath); err != nil {
		return DocContent{}, err
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		return DocContent{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return DocContent{}, err
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return DocContent{}, fmt.Errorf("%w: %d bytes exceeds limit %d", ErrDocTooLarge, info.Size(), maxBytes)
	}
	content, err := readBoundedFile(f, maxBytes)
	if err != nil {
		return DocContent{}, err
	}
	return DocContent{
		Path:    cleaned,
		Content: content,
		Size:    int64(len(content)),
		ModTime: info.ModTime().UTC(),
	}, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// handleListDocs serves GET /api/v1/sessions/{host}/{session}/docs.
func (s *Server) handleListDocs(w http.ResponseWriter, r *http.Request) {
	host := strings.TrimSpace(r.PathValue("host"))
	session := strings.TrimSpace(r.PathValue("session"))
	if host == "" || session == "" {
		writeErrorJSON(w, http.StatusBadRequest, "host and session are required")
		return
	}
	if s.docs == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "document browser not configured")
		return
	}
	docs, err := s.docs.ListDocs(r.Context(), host, session, s.cfg.MaxDocBytes)
	if err != nil {
		writeDocError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host":    host,
		"session": session,
		"docs":    docs,
	})
}

// handleReadDoc serves GET /api/v1/sessions/{host}/{session}/docs/{path...}.
func (s *Server) handleReadDoc(w http.ResponseWriter, r *http.Request) {
	host := strings.TrimSpace(r.PathValue("host"))
	session := strings.TrimSpace(r.PathValue("session"))
	docPath := r.PathValue("path")
	if host == "" || session == "" {
		writeErrorJSON(w, http.StatusBadRequest, "host and session are required")
		return
	}
	if s.docs == nil {
		writeErrorJSON(w, http.StatusNotImplemented, "document browser not configured")
		return
	}
	doc, err := s.docs.ReadDoc(r.Context(), host, session, docPath, s.cfg.MaxDocBytes)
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
	switch {
	case errors.Is(err, ErrDocForbidden):
		writeErrorJSON(w, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrDocTooLarge):
		writeErrorJSON(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, ErrDocNotFound):
		writeErrorJSON(w, http.StatusNotFound, err.Error())
	default:
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
	}
}
