package flightdeck

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// PRItem represents one GitHub pull request returned by `gh pr list --json`.
type PRItem struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	URL            string    `json:"url"`
	HeadRefName    string    `json:"headRefName"`
	ReviewDecision string    `json:"reviewDecision"`
	IsDraft        bool      `json:"isDraft"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// RepoPRs holds the fetched PRs (or error) for a single owner/repo.
type RepoPRs struct {
	Repo string
	PRs  []PRItem
	Err  string
}

// PRFetcher retrieves open PRs for a repo (injectable for tests).
type PRFetcher func(repo string) ([]PRItem, error)

// DefaultPRFetcher invokes `gh pr list` to fetch open pull requests.
func DefaultPRFetcher(repo string) ([]PRItem, error) {
	cmd := exec.Command("gh", "pr", "list", "-R", repo, "--state", "open",
		"--json", "number,title,url,headRefName,reviewDecision,isDraft,updatedAt")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s", msg)
	}
	var items []PRItem
	if len(strings.TrimSpace(string(out))) == 0 {
		return items, nil
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// DetectRepos resolves repos from args -> AGY_REPOS -> `gh repo view`.
func DetectRepos(args []string) []string {
	if len(args) > 0 {
		return args
	}
	if env := strings.TrimSpace(os.Getenv("AGY_REPOS")); env != "" {
		return strings.Fields(env)
	}
	if out, err := exec.Command("gh", "repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner").Output(); err == nil {
		if r := strings.TrimSpace(string(out)); r != "" {
			return []string{r}
		}
	}
	return nil
}

// RenderPRBoard formats the PR board with OSC 8 hyperlinks and total open PR count.
func RenderPRBoard(results []RepoPRs, now time.Time) string {
	total := 0
	for _, r := range results {
		if r.Err == "" {
			total += len(r.PRs)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\033[1;36mOPEN PULL REQUESTS (%d)\033[0m  \033[90m(Cmd+Click #ID • press r to refresh)\033[0m  •  %s\n",
		total, now.Format("15:04:05"))
	b.WriteString("\033[90m──────────────────────────────────────────────────────────────────────────\033[0m\n")

	if len(results) == 0 {
		b.WriteString("No repo configured. Pass owner/repo args or set AGY_REPOS.\n")
		return b.String()
	}

	for _, r := range results {
		fmt.Fprintf(&b, "\n\033[1m[%s]\033[0m\n", r.Repo)
		if r.Err != "" {
			fmt.Fprintf(&b, "  \033[31mError:\033[0m %s\n", r.Err)
			continue
		}
		if len(r.PRs) == 0 {
			b.WriteString("  No open pull requests.\n")
			continue
		}
		for _, pr := range r.PRs {
			idLink := osc8(pr.URL, fmt.Sprintf("#%d", pr.Number))
			status := pr.ReviewDecision
			if status == "" {
				if pr.IsDraft {
					status = "DRAFT"
				} else {
					status = "OPEN"
				}
			}
			fmt.Fprintf(&b, "  %-6s  %-42s  \033[36m%-18s\033[0m  %-10s  %s\n",
				idLink,
				trunc(pr.Title, 42),
				trunc(pr.HeadRefName, 18),
				trunc(status, 10),
				shortAgo(now, pr.UpdatedAt),
			)
		}
	}
	return b.String()
}

// RunPRBoard runs the live PR dashboard loop (or once if once=true).
// If repos is empty and detectRepos is non-nil, it re-probes on each refresh
// so greenfield repos appear automatically once a GitHub remote is configured.
func RunPRBoard(repos []string, detectRepos func() []string, interval time.Duration, once bool, out io.Writer, fetcher PRFetcher) {
	if fetcher == nil {
		fetcher = DefaultPRFetcher
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}

	if !once {
		_, _ = fmt.Fprint(out, "\033[?1049h\033[?25l")
		defer fmt.Fprint(out, "\033[?25h\033[?1049l")
	}

	renderOnce := func() {
		if len(repos) == 0 && detectRepos != nil {
			repos = detectRepos()
		}
		var results []RepoPRs
		for _, repo := range repos {
			prs, err := fetcher(repo)
			res := RepoPRs{Repo: repo, PRs: prs}
			if err != nil {
				res.Err = err.Error()
			}
			results = append(results, res)
		}
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		_, _ = fmt.Fprint(out, RenderPRBoard(results, time.Now()))
	}

	renderOnce()
	if once {
		return
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	keyCh := startKeyReader()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-sigCh:
			return
		case k := <-keyCh:
			if k == 'r' || k == 'R' {
				renderOnce()
				ticker.Reset(interval)
			}
		case <-ticker.C:
			renderOnce()
		}
	}
}

func osc8(url, text string) string {
	if url == "" {
		return text
	}
	return fmt.Sprintf("\033]8;;%s\033\\%s\033]8;;\033\\", url, text)
}

func trunc(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func shortAgo(now, then time.Time) string {
	if then.IsZero() {
		return "—"
	}
	d := now.Sub(then)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// startKeyReader reads single keypresses on stdin without blocking the main loop.
// If stdin is not a terminal (EOF), it simply exits quietly.
func startKeyReader() <-chan byte {
	ch := make(chan byte, 4)
	go func() {
		buf := make([]byte, 1)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil || n == 0 {
				return
			}
			select {
			case ch <- buf[0]:
			default:
			}
		}
	}()
	return ch
}
