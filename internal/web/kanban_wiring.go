package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

var errKanbanGHUnconfigured = errors.New("github auth not configured")

// DefaultGitHubKanbanSource queries GitHub REST APIs via internal/gh's shared
// GHClient and GHCache (TTL + ETag + rate-limit backoff).
type DefaultGitHubKanbanSource struct {
	mu            sync.Mutex
	baseURL       string
	cache         *gh.GHCache
	clients       map[string]*gh.GHClient
	getenv        func(string) string
	tokenProvider gh.TokenProvider
}

// NewDefaultGitHubKanbanSource constructs a GitHubKanbanSource backed by the
// shared local GHCache.
func NewDefaultGitHubKanbanSource() *DefaultGitHubKanbanSource {
	return &DefaultGitHubKanbanSource{
		cache:   gh.NewGHCache(gh.GHCacheOptions{TTL: gh.DefaultGHCacheTTL}),
		clients: make(map[string]*gh.GHClient),
		getenv:  os.Getenv,
	}
}

func (s *DefaultGitHubKanbanSource) clientForRepo(owner, repo string) (*gh.GHClient, error) {
	fullRepo := strings.TrimSpace(owner) + "/" + strings.TrimSpace(repo)
	key := strings.ToLower(fullRepo)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients == nil {
		s.clients = make(map[string]*gh.GHClient)
	}
	if c, ok := s.clients[key]; ok {
		return c, nil
	}

	getenv := s.getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	var tokens gh.TokenProvider
	if s.tokenProvider != nil {
		tokens = s.tokenProvider
	} else if appSrc, ok, err := gh.SharedGHAppTokenSource(getenv); err == nil && ok && appSrc != nil {
		tokens = appSrc.For("cos", fullRepo)
	} else if tok := cmp.Or(strings.TrimSpace(getenv("GH_TOKEN")), strings.TrimSpace(getenv("GITHUB_TOKEN"))); tok != "" {
		tokens = gh.StaticTokenProvider{Bearer: tok}
	} else {
		return nil, errKanbanGHUnconfigured
	}

	c := gh.NewGHClient(s.baseURL, tokens, &http.Client{Timeout: 8 * time.Second})
	if s.cache != nil {
		c.Cache = s.cache
	}
	s.clients[key] = c
	return c, nil
}

// ListOpenIssues returns open GitHub issues for owner/repo using GHCache.
func (s *DefaultGitHubKanbanSource) ListOpenIssues(ctx context.Context, owner, repo string) ([]gh.IssueItem, error) {
	c, err := s.clientForRepo(owner, repo)
	if err != nil {
		return nil, err
	}
	return c.ListIssues(ctx, owner, repo, gh.GHIssueListOpts{
		State: "open",
		Limit: 50,
	})
}

// ListOpenPRs returns open pull requests for owner/repo using GHCache.
func (s *DefaultGitHubKanbanSource) ListOpenPRs(ctx context.Context, owner, repo string) ([]gh.PRItem, error) {
	c, err := s.clientForRepo(owner, repo)
	if err != nil {
		return nil, err
	}
	return c.ListPullRequests(ctx, owner, repo, "open", 50)
}

// ListRecentMergedPRs returns recently merged pull requests on main since the given time.
func (s *DefaultGitHubKanbanSource) ListRecentMergedPRs(ctx context.Context, owner, repo string, since *time.Time) ([]gh.PRItem, error) {
	c, err := s.clientForRepo(owner, repo)
	if err != nil {
		return nil, err
	}
	prs, err := c.ListPullRequests(ctx, owner, repo, "closed", 30)
	if err != nil {
		return nil, err
	}
	out := make([]gh.PRItem, 0, len(prs))
	for _, pr := range prs {
		if pr.MergedAt.IsZero() {
			continue
		}
		if since != nil && !since.IsZero() && !pr.MergedAt.After(*since) {
			continue
		}
		out = append(out, pr)
		if len(out) >= 15 {
			break
		}
	}
	return out, nil
}

// ListReleases returns recent GitHub releases for owner/repo using GHCache.
func (s *DefaultGitHubKanbanSource) ListReleases(ctx context.Context, owner, repo string, limit int) ([]KanbanRelease, error) {
	c, err := s.clientForRepo(owner, repo)
	if err != nil {
		return nil, err
	}
	if err := gh.ValidateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	path := fmt.Sprintf("/repos/%s/%s/releases?per_page=%d", url.PathEscape(owner), url.PathEscape(repo), limit)
	var releases []KanbanRelease
	if err := c.DoJSON(ctx, http.MethodGet, path, nil, &releases); err != nil {
		return nil, err
	}
	return releases, nil
}
