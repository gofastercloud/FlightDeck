package sitegen

// Config configures the static site and documentation generator.
type Config struct {
	RootDir string
	SiteDir string
	OutDir  string
}

// Frontmatter holds parsed YAML frontmatter metadata from a Markdown document.
type Frontmatter struct {
	ID         string
	Title      string
	Status     string
	Date       string
	Owners     []string
	Tags       []string
	Links      []string
	RiskLevel  string
	Confidence string
	Source     string
}

// Heading represents an extracted HTML heading for on-page TOC and search indexing.
type Heading struct {
	Level int
	ID    string
	Text  string
}

// DocPage represents a single rendered documentation page.
type DocPage struct {
	SourceRel   string // Repo-relative path (e.g. "docs/acorns-authoring.md", or "" for synthetic pages)
	URLPath     string // Site-root URL path (e.g. "/docs/acorns-authoring/")
	OutRel      string // Output-relative path (e.g. "docs/acorns-authoring/index.html")
	Section     string // Sidebar section name
	Title       string
	Description string
	Frontmatter Frontmatter
	BodyHTML    string
	Headings    []Heading
	PlainText   string
	Order       int
}

// NavGroup groups sidebar navigation items under a heading.
type NavGroup struct {
	Title string
	Items []NavItem
}

// NavItem represents a single link in the docs sidebar.
type NavItem struct {
	Title   string
	URLPath string
	Badge   string
}

// SearchEntry is written to /docs/search-index.json for instant client-side search.
type SearchEntry struct {
	Title    string   `json:"title"`
	Section  string   `json:"section"`
	URL      string   `json:"url"`
	Headings []string `json:"headings"`
	Excerpt  string   `json:"excerpt"`
}
