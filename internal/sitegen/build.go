package sitegen

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type docSource struct {
	SourceRel     string
	URLPath       string
	OutRel        string
	Section       string
	FallbackTitle string
}

var sectionOrder = []string{
	"Getting Started",
	"Guides",
	"Reference",
	"Architecture Decisions",
	"Security Decisions",
	"Functional Requirements",
	"Non-Functional Requirements",
	"Governance & Releases",
}

// Build generates the static site and dynamic /docs/ output into cfg.OutDir.
func Build(cfg Config) error {
	if strings.TrimSpace(cfg.RootDir) == "" {
		cfg.RootDir = "."
	}
	if strings.TrimSpace(cfg.SiteDir) == "" {
		cfg.SiteDir = filepath.Join(cfg.RootDir, "site")
	}
	if strings.TrimSpace(cfg.OutDir) == "" {
		cfg.OutDir = filepath.Join(cfg.RootDir, "_site")
	}

	if err := os.RemoveAll(cfg.OutDir); err != nil {
		return fmt.Errorf("clean out dir %s: %w", cfg.OutDir, err)
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return fmt.Errorf("create out dir %s: %w", cfg.OutDir, err)
	}

	if err := copyStaticSite(cfg.SiteDir, cfg.OutDir); err != nil {
		return err
	}

	sources, err := discoverDocSources(cfg.RootDir)
	if err != nil {
		return err
	}

	docSet := make(map[string]string, len(sources))
	for _, s := range sources {
		docSet[s.SourceRel] = s.URLPath
	}
	resolver := DefaultLinkResolver(docSet)

	pages := make([]DocPage, 0, len(sources)+1)
	for _, s := range sources {
		raw, err := os.ReadFile(filepath.Join(cfg.RootDir, filepath.FromSlash(s.SourceRel)))
		if err != nil {
			return fmt.Errorf("read %s: %w", s.SourceRel, err)
		}
		res := RenderMarkdown(string(raw), s.SourceRel, s.FallbackTitle, resolver)
		pages = append(pages, DocPage{
			SourceRel:   s.SourceRel,
			URLPath:     s.URLPath,
			OutRel:      s.OutRel,
			Section:     s.Section,
			Title:       res.Title,
			Description: res.Description,
			Frontmatter: res.Frontmatter,
			BodyHTML:    res.BodyHTML,
			Headings:    res.Headings,
			PlainText:   res.PlainText,
		})
	}

	cartridges, err := LoadAcornCartridges(cfg.RootDir)
	if err != nil {
		return err
	}
	pages = append(pages, BuildAcornsReferencePage(cartridges))

	nav, flatItems := buildNav(pages)
	itemByURL := make(map[string]int, len(flatItems))
	for idx, it := range flatItems {
		itemByURL[it.URLPath] = idx
	}

	// Write CSS, JS, and search-index.json
	docsDir := filepath.Join(cfg.OutDir, "docs")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		return fmt.Errorf("create docs dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "docs.css"), []byte(DocsCSS()), 0o644); err != nil {
		return fmt.Errorf("write docs.css: %w", err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "docs.js"), []byte(DocsJS()), 0o644); err != nil {
		return fmt.Errorf("write docs.js: %w", err)
	}

	searchIndex := make([]SearchEntry, 0, len(pages))
	for _, p := range pages {
		var prev, next *NavItem
		if idx, ok := itemByURL[p.URLPath]; ok {
			if idx > 0 {
				it := flatItems[idx-1]
				prev = &it
			}
			if idx+1 < len(flatItems) {
				it := flatItems[idx+1]
				next = &it
			}
		}

		htmlOut := RenderDocPageHTML(p, nav, prev, next)
		outPath := filepath.Join(cfg.OutDir, filepath.FromSlash(p.OutRel))
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(outPath), err)
		}
		if err := os.WriteFile(outPath, []byte(htmlOut), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", outPath, err)
		}

		headingTexts := make([]string, 0, len(p.Headings))
		for _, h := range p.Headings {
			headingTexts = append(headingTexts, h.Text)
		}
		excerpt := p.PlainText
		if len(excerpt) > 320 {
			excerpt = excerpt[:320]
		}
		searchIndex = append(searchIndex, SearchEntry{
			Title:    p.Title,
			Section:  p.Section,
			URL:      p.URLPath,
			Headings: headingTexts,
			Excerpt:  excerpt,
		})
	}

	sort.Slice(searchIndex, func(i, j int) bool {
		return searchIndex[i].URL < searchIndex[j].URL
	})
	idxJSON, err := json.MarshalIndent(searchIndex, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal search index: %w", err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "search-index.json"), idxJSON, 0o644); err != nil {
		return fmt.Errorf("write search-index.json: %w", err)
	}

	return nil
}

func copyStaticSite(siteDir, outDir string) error {
	info, err := os.Stat(siteDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat site dir %s: %w", siteDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("site path %s is not a directory", siteDir)
	}

	return filepath.WalkDir(siteDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if name == ".DS_Store" || strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".swp") {
			return nil
		}
		rel, err := filepath.Rel(siteDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		dst := filepath.Join(outDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		return copyFile(p, dst)
	})
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func discoverDocSources(rootDir string) ([]docSource, error) {
	var sources []docSource

	topLevel := []docSource{
		{SourceRel: "README.md", URLPath: "/docs/", OutRel: "docs/index.html", Section: "Getting Started", FallbackTitle: "BorderSquirrel Overview"},
		{SourceRel: "CONSTITUTION.md", URLPath: "/docs/constitution/", OutRel: "docs/constitution/index.html", Section: "Governance & Releases", FallbackTitle: "The BorderSquirrel Constitution"},
		{SourceRel: "CHANGELOG.md", URLPath: "/docs/changelog/", OutRel: "docs/changelog/index.html", Section: "Governance & Releases", FallbackTitle: "Changelog"},
	}
	for _, s := range topLevel {
		if _, err := os.Stat(filepath.Join(rootDir, s.SourceRel)); err == nil {
			sources = append(sources, s)
		}
	}

	docsRoot := filepath.Join(rootDir, "docs")
	if _, err := os.Stat(docsRoot); err == nil {
		var mdPaths []string
		err := filepath.WalkDir(docsRoot, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.ToLower(filepath.Ext(d.Name())) == ".md" {
				rel, relErr := filepath.Rel(rootDir, p)
				if relErr != nil {
					return relErr
				}
				mdPaths = append(mdPaths, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk docs dir: %w", err)
		}
		sort.Strings(mdPaths)
		for _, rel := range mdPaths {
			noExt := strings.TrimSuffix(rel, filepath.Ext(rel))
			urlPath := "/" + noExt + "/"
			outRel := noExt + "/index.html"
			sources = append(sources, docSource{
				SourceRel:     rel,
				URLPath:       urlPath,
				OutRel:        outRel,
				Section:       classifyDocSection(rel),
				FallbackTitle: strings.TrimSuffix(filepath.Base(rel), ".md"),
			})
		}
	}
	return sources, nil
}

func classifyDocSection(rel string) string {
	switch {
	case strings.HasPrefix(rel, "docs/decisions/adr/"):
		return "Architecture Decisions"
	case strings.HasPrefix(rel, "docs/decisions/sdr/"):
		return "Security Decisions"
	case strings.HasPrefix(rel, "docs/requirements/functional/"):
		return "Functional Requirements"
	case strings.HasPrefix(rel, "docs/requirements/non-functional/"):
		return "Non-Functional Requirements"
	default:
		return "Guides"
	}
}

func buildNav(pages []DocPage) ([]NavGroup, []NavItem) {
	bySection := make(map[string][]DocPage)
	for _, p := range pages {
		bySection[p.Section] = append(bySection[p.Section], p)
	}

	var groups []NavGroup
	var flat []NavItem
	for _, sec := range sectionOrder {
		secPages := bySection[sec]
		if len(secPages) == 0 {
			continue
		}
		sort.Slice(secPages, func(i, j int) bool {
			return secPages[i].URLPath < secPages[j].URLPath
		})
		items := make([]NavItem, 0, len(secPages))
		for _, p := range secPages {
			label := p.Title
			if p.URLPath == "/docs/" {
				label = "Overview & Quickstart"
			}
			it := NavItem{
				Title:   label,
				URLPath: p.URLPath,
				Badge:   p.Frontmatter.ID,
			}
			items = append(items, it)
			flat = append(flat, it)
		}
		groups = append(groups, NavGroup{Title: sec, Items: items})
	}
	return groups, flat
}
