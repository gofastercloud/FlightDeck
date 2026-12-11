package sitegen

import (
	"fmt"
	"html"
	"path"
	"path/filepath"
	"strings"
)

func relHref(fromOutRel, target string) string {
	if target == "" || strings.HasPrefix(target, "#") ||
		strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		return target
	}
	frag := ""
	if idx := strings.IndexByte(target, '#'); idx >= 0 {
		frag = target[idx:]
		target = target[:idx]
	}
	if !strings.HasPrefix(target, "/") {
		return target + frag
	}
	cleanTarget := strings.TrimPrefix(target, "/")
	if cleanTarget == "" {
		cleanTarget = "index.html"
	} else if strings.HasSuffix(target, "/") {
		cleanTarget += "index.html"
	}
	fromDir := path.Dir(fromOutRel)
	rel, err := filepath.Rel(filepath.FromSlash(fromDir), filepath.FromSlash(cleanTarget))
	if err != nil {
		return target + frag
	}
	return filepath.ToSlash(rel) + frag
}

func rewriteBodyRootLinks(bodyHTML, fromOutRel string) string {
	for _, attr := range []string{`href="`, `src="`} {
		var out strings.Builder
		rest := bodyHTML
		for {
			idx := strings.Index(rest, attr)
			if idx == -1 {
				out.WriteString(rest)
				break
			}
			out.WriteString(rest[:idx+len(attr)])
			rest = rest[idx+len(attr):]
			end := strings.IndexByte(rest, '"')
			if end == -1 {
				out.WriteString(rest)
				break
			}
			target := rest[:end]
			if strings.HasPrefix(target, "/") {
				target = relHref(fromOutRel, target)
			}
			out.WriteString(target)
			rest = rest[end:]
		}
		bodyHTML = out.String()
	}
	return bodyHTML
}

// RenderDocPageHTML renders a complete HTML5 document for a DocPage.
func RenderDocPageHTML(page DocPage, nav []NavGroup, prev, next *NavItem) string {
	var b strings.Builder

	pageTitle := html.EscapeString(page.Title) + " | BorderSquirrel Docs"
	desc := html.EscapeString(page.Description)

	rel := func(target string) string {
		return html.EscapeString(relHref(page.OutRel, target))
	}

	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n")
	b.WriteString("  <meta charset=\"utf-8\">\n")
	b.WriteString("  <meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	b.WriteString("  <meta name=\"color-scheme\" content=\"light dark\">\n")
	b.WriteString("  <title>" + pageTitle + "</title>\n")
	b.WriteString("  <meta name=\"description\" content=\"" + desc + "\">\n")
	b.WriteString("  <link rel=\"icon\" type=\"image/svg+xml\" href=\"" + rel("/favicon.svg") + "\">\n")
	b.WriteString("  <link rel=\"preconnect\" href=\"https://fonts.googleapis.com\">\n")
	b.WriteString("  <link rel=\"preconnect\" href=\"https://fonts.gstatic.com\" crossorigin>\n")
	b.WriteString("  <link href=\"https://fonts.googleapis.com/css2?family=Inter:wght@400;500;600&family=JetBrains+Mono:wght@400;500;600;700&family=Space+Grotesk:wght@500;600;700&display=swap\" rel=\"stylesheet\">\n")
	b.WriteString("  <link rel=\"stylesheet\" href=\"" + rel("/docs/docs.css") + "\">\n")
	b.WriteString("  <script src=\"" + rel("/docs/docs.js") + "\" defer></script>\n")
	b.WriteString("</head>\n<body data-docs-root=\"" + rel("/docs/") + "\">\n")
	b.WriteString("  <a class=\"skip-link\" href=\"#main\">Skip to content</a>\n\n")

	// Top header
	b.WriteString("  <header class=\"docs-header\">\n")
	b.WriteString("    <div class=\"docs-header-inner\">\n")
	b.WriteString("      <div class=\"docs-brand-group\">\n")
	b.WriteString("        <button class=\"sidebar-toggle\" type=\"button\" id=\"sidebar-toggle\" aria-expanded=\"false\" aria-controls=\"docs-sidebar\" aria-label=\"Toggle documentation navigation\">\n")
	b.WriteString("          <svg width=\"18\" height=\"18\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" aria-hidden=\"true\"><line x1=\"4\" y1=\"7\" x2=\"20\" y2=\"7\"></line><line x1=\"4\" y1=\"12\" x2=\"20\" y2=\"12\"></line><line x1=\"4\" y1=\"17\" x2=\"20\" y2=\"17\"></line></svg>\n")
	b.WriteString("          <span>Docs</span>\n")
	b.WriteString("        </button>\n")
	b.WriteString("        <a class=\"site-logo\" href=\"" + rel("/") + "\">\n")
	b.WriteString("          <img class=\"logo-mark\" src=\"" + rel("/media/bordersquirrel-logo.jpg") + "\" width=\"28\" height=\"28\" alt=\"BorderSquirrel logo\">\n")
	b.WriteString("          <span>BorderSquirrel</span>\n")
	b.WriteString("        </a>\n")
	b.WriteString("      </div>\n")
	b.WriteString("      <nav class=\"docs-top-nav\" aria-label=\"Primary\">\n")
	b.WriteString("        <a href=\"" + rel("/") + "\">Home</a>\n")
	b.WriteString("        <a href=\"" + rel("/docs/") + "\"" + ariaCurrentIf(page.URLPath == "/docs/") + ">Overview</a>\n")
	b.WriteString("        <a href=\"" + rel("/docs/acorns/") + "\"" + ariaCurrentIf(page.URLPath == "/docs/acorns/") + ">Acorns</a>\n")
	b.WriteString("        <a href=\"" + rel("/docs/constitution/") + "\"" + ariaCurrentIf(page.URLPath == "/docs/constitution/") + ">Constitution</a>\n")
	b.WriteString("        <a href=\"" + rel("/docs/changelog/") + "\"" + ariaCurrentIf(page.URLPath == "/docs/changelog/") + ">Changelog</a>\n")
	b.WriteString("        <a href=\"" + rel("/cloud/") + "\">Cloud</a>\n")
	b.WriteString("        <a class=\"nav-github\" href=\"https://github.com/gofastercloud/bordersquirrel\" rel=\"noopener\">GitHub</a>\n")
	b.WriteString("      </nav>\n")
	b.WriteString("    </div>\n")
	b.WriteString("  </header>\n\n")

	// Main layout: Sidebar + Content + On-Page TOC
	b.WriteString("  <div class=\"docs-shell\">\n")
	b.WriteString("    <aside class=\"docs-sidebar\" id=\"docs-sidebar\" aria-label=\"Documentation navigation\">\n")
	b.WriteString("      <div class=\"docs-search-wrap\">\n")
	b.WriteString("        <label class=\"sr-only\" for=\"docs-search\">Search documentation</label>\n")
	b.WriteString("        <input id=\"docs-search\" class=\"docs-search-input\" type=\"search\" placeholder=\"Search docs… (/)\" autocomplete=\"off\">\n")
	b.WriteString("        <div id=\"docs-search-results\" class=\"docs-search-results\" hidden role=\"region\" aria-label=\"Search results\"></div>\n")
	b.WriteString("      </div>\n")
	b.WriteString("      <nav class=\"docs-nav-groups\" aria-label=\"Sections\">\n")
	for _, grp := range nav {
		b.WriteString("        <div class=\"docs-nav-group\">\n")
		b.WriteString("          <p class=\"docs-nav-title\">" + html.EscapeString(grp.Title) + "</p>\n")
		b.WriteString("          <ul>\n")
		for _, item := range grp.Items {
			active := ""
			if item.URLPath == page.URLPath {
				active = ` class="is-active" aria-current="page"`
			}
			badge := ""
			if item.Badge != "" {
				badge = `<span class="nav-badge">` + html.EscapeString(item.Badge) + `</span>`
			}
			b.WriteString(fmt.Sprintf("            <li><a href=\"%s\"%s>%s<span>%s</span></a></li>\n",
				rel(item.URLPath), active, badge, html.EscapeString(item.Title)))
		}
		b.WriteString("          </ul>\n")
		b.WriteString("        </div>\n")
	}
	b.WriteString("      </nav>\n")
	b.WriteString("    </aside>\n\n")

	b.WriteString("    <main id=\"main\" class=\"docs-main\">\n")
	b.WriteString("      <article class=\"docs-article\">\n")
	b.WriteString("        <div class=\"docs-breadcrumb\"><a href=\"" + rel("/docs/") + "\">Docs</a> / <span>" + html.EscapeString(page.Section) + "</span></div>\n")
	b.WriteString(renderFrontmatterMeta(page.Frontmatter))
	b.WriteString("        <div class=\"docs-prose\">\n")
	b.WriteString(rewriteBodyRootLinks(page.BodyHTML, page.OutRel))
	b.WriteString("        </div>\n")

	if prev != nil || next != nil {
		b.WriteString("        <nav class=\"docs-pager\" aria-label=\"Pagination\">\n")
		if prev != nil {
			b.WriteString(fmt.Sprintf("          <a class=\"pager-link pager-prev\" href=\"%s\"><span class=\"pager-label\">Previous</span><span class=\"pager-title\">%s</span></a>\n",
				rel(prev.URLPath), html.EscapeString(prev.Title)))
		} else {
			b.WriteString("          <span></span>\n")
		}
		if next != nil {
			b.WriteString(fmt.Sprintf("          <a class=\"pager-link pager-next\" href=\"%s\"><span class=\"pager-label\">Next</span><span class=\"pager-title\">%s</span></a>\n",
				rel(next.URLPath), html.EscapeString(next.Title)))
		}
		b.WriteString("        </nav>\n")
	}

	b.WriteString("      </article>\n")
	b.WriteString("    </main>\n\n")

	b.WriteString("    <aside class=\"docs-toc\" aria-label=\"On this page\">\n")
	if len(page.Headings) > 0 {
		b.WriteString("      <p class=\"toc-title\">On this page</p>\n")
		b.WriteString("      <ul class=\"toc-list\">\n")
		for _, h := range page.Headings {
			if h.Level > 3 {
				continue
			}
			cls := "toc-l2"
			if h.Level == 3 {
				cls = "toc-l3"
			}
			b.WriteString(fmt.Sprintf("        <li class=\"%s\"><a href=\"#%s\">%s</a></li>\n",
				cls, html.EscapeString(h.ID), html.EscapeString(h.Text)))
		}
		b.WriteString("      </ul>\n")
	}
	b.WriteString("    </aside>\n")
	b.WriteString("  </div>\n\n")

	b.WriteString("  <footer class=\"docs-footer\">\n")
	b.WriteString("    <div class=\"docs-footer-inner\">\n")
	b.WriteString("      <span>BorderSquirrel · MIT Licence · Built with pure Go stdlib</span>\n")
	b.WriteString("      <div class=\"docs-footer-links\">\n")
	b.WriteString("        <a href=\"" + rel("/") + "\">Home</a>\n")
	b.WriteString("        <a href=\"" + rel("/docs/") + "\">Docs</a>\n")
	b.WriteString("        <a href=\"" + rel("/docs/constitution/") + "\">Constitution</a>\n")
	b.WriteString("        <a href=\"" + rel("/cloud/") + "\">Cloud</a>\n")
	b.WriteString("        <a href=\"https://github.com/gofastercloud/bordersquirrel\" rel=\"noopener\">GitHub</a>\n")
	b.WriteString("      </div>\n")
	b.WriteString("    </div>\n")
	b.WriteString("  </footer>\n")
	b.WriteString("</body>\n</html>\n")

	return b.String()
}

func ariaCurrentIf(cond bool) string {
	if cond {
		return ` aria-current="page"`
	}
	return ""
}

func renderFrontmatterMeta(fm Frontmatter) string {
	if fm.ID == "" && fm.Status == "" && fm.Date == "" && fm.RiskLevel == "" && len(fm.Tags) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`        <div class="doc-meta-bar" aria-label="Document metadata">` + "\n")
	if fm.ID != "" {
		b.WriteString(`          <span class="meta-pill meta-id">` + html.EscapeString(fm.ID) + `</span>` + "\n")
	}
	if fm.Status != "" {
		b.WriteString(`          <span class="meta-pill meta-status">` + html.EscapeString(fm.Status) + `</span>` + "\n")
	}
	if fm.RiskLevel != "" {
		b.WriteString(`          <span class="meta-pill meta-risk">risk: ` + html.EscapeString(fm.RiskLevel) + `</span>` + "\n")
	}
	if fm.Date != "" {
		b.WriteString(`          <span class="meta-pill">` + html.EscapeString(fm.Date) + `</span>` + "\n")
	}
	for _, t := range fm.Tags {
		b.WriteString(`          <span class="meta-tag">#` + html.EscapeString(t) + `</span>` + "\n")
	}
	b.WriteString("        </div>\n")
	return b.String()
}

// DocsCSS returns the stylesheet for /docs/ pages.
func DocsCSS() string {
	return `:root {
  color-scheme: light dark;
  --bg: light-dark(#f6f8fc, #060a13);
  --bg-alt: light-dark(#edf2f8, #0b1120);
  --surface: light-dark(#ffffff, #0f172a);
  --surface-elev: light-dark(#f8fafd, #141f36);
  --ink: light-dark(#0a1324, #f1f5f9);
  --muted: light-dark(#475569, #94a3b8);
  --border: light-dark(#d4deec, #1e2d45);
  --accent: light-dark(#0369a1, #38bdf8);
  --accent-ink: light-dark(#ffffff, #041320);
  --accent-soft: light-dark(#e0f2fe, #0d2740);
  --emerald: light-dark(#047857, #34d399);
  --emerald-soft: light-dark(#d1fae5, #06382b);
  --amber: light-dark(#b45309, #fbbf24);
  --amber-soft: light-dark(#fef3c7, #332207);
  --code-bg: light-dark(#0f172a, #050912);
  --code-ink: #e2e8f0;
  --font-display: "Space Grotesk", system-ui, -apple-system, sans-serif;
  --font-sans: "Inter", system-ui, -apple-system, sans-serif;
  --font-mono: "JetBrains Mono", ui-monospace, SFMono-Regular, monospace;
}

*, *::before, *::after { box-sizing: border-box; }
html { scroll-behavior: smooth; }
body {
  margin: 0;
  background: var(--bg);
  color: var(--ink);
  font-family: var(--font-sans);
  font-size: 1rem;
  line-height: 1.65;
  -webkit-font-smoothing: antialiased;
}
a { color: var(--accent); text-decoration: none; }
a:hover { text-decoration: underline; }
code {
  font-family: var(--font-mono);
  font-size: 0.875em;
  background: var(--bg-alt);
  padding: 0.15em 0.4em;
  border-radius: 5px;
  border: 1px solid var(--border);
  overflow-wrap: anywhere;
}

.sr-only {
  position: absolute; width: 1px; height: 1px;
  padding: 0; margin: -1px; overflow: hidden;
  clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0;
}

.skip-link {
  position: absolute; left: 1rem; top: -3rem; z-index: 100;
  padding: 0.55rem 0.9rem; border-radius: 8px;
  background: var(--accent); color: var(--accent-ink); font-weight: 600;
}
.skip-link:focus { top: 0.75rem; }

.docs-header {
  position: sticky; top: 0; z-index: 40;
  background: var(--surface);
  border-bottom: 1px solid var(--border);
}
.docs-header-inner {
  max-width: 88rem; margin: 0 auto; padding: 0.75rem 1.25rem;
  display: flex; align-items: center; justify-content: space-between; gap: 1rem;
}
.docs-brand-group { display: flex; align-items: center; gap: 0.75rem; }
.site-logo {
  display: inline-flex; align-items: center; gap: 0.55rem;
  color: var(--ink); font-family: var(--font-display); font-weight: 700; font-size: 1.05rem;
}
.site-logo:hover { text-decoration: none; }
.logo-mark { border-radius: 6px; object-fit: cover; }
.docs-top-nav { display: flex; align-items: center; gap: 1.15rem; flex-wrap: wrap; }
.docs-top-nav a { color: var(--muted); font-size: 0.9rem; font-weight: 500; }
.docs-top-nav a[aria-current="page"], .docs-top-nav a:hover { color: var(--ink); }
.docs-top-nav .nav-github {
  padding: 0.35rem 0.75rem; border-radius: 8px;
  border: 1px solid var(--border); background: var(--surface-elev); color: var(--ink);
}

.sidebar-toggle {
  display: none; align-items: center; gap: 0.4rem;
  padding: 0.4rem 0.65rem; border-radius: 8px;
  border: 1px solid var(--border); background: var(--surface-elev); color: var(--ink);
  font: inherit; font-size: 0.875rem; font-weight: 600; cursor: pointer;
}

.docs-shell {
  max-width: 88rem; margin: 0 auto;
  display: grid;
  grid-template-columns: 17.5rem minmax(0, 1fr) 14rem;
  gap: 2rem;
  padding: 1.75rem 1.25rem 4rem;
  align-items: start;
}

.docs-sidebar {
  position: sticky; top: 4.5rem;
  max-height: calc(100vh - 5.5rem);
  overflow-y: auto;
  padding-right: 0.5rem;
}

.docs-search-wrap { position: relative; margin-bottom: 1.25rem; }
.docs-search-input {
  width: 100%; padding: 0.55rem 0.75rem; border-radius: 8px;
  border: 1px solid var(--border); background: var(--surface); color: var(--ink);
  font: inherit; font-size: 0.875rem;
}
.docs-search-results {
  position: absolute; left: 0; right: 0; top: calc(100% + 0.35rem); z-index: 30;
  background: var(--surface); border: 1px solid var(--border); border-radius: 10px;
  box-shadow: 0 14px 30px rgba(0, 0, 0, 0.18);
  max-height: 22rem; overflow-y: auto; padding: 0.35rem;
}
.search-hit {
  display: block; padding: 0.5rem 0.65rem; border-radius: 7px; color: var(--ink);
}
.search-hit:hover { background: var(--accent-soft); text-decoration: none; }
.search-hit-title { display: block; font-weight: 600; font-size: 0.875rem; }
.search-hit-meta { display: block; font-size: 0.75rem; color: var(--muted); }

.docs-nav-group { margin-bottom: 1.25rem; }
.docs-nav-title {
  margin: 0 0 0.4rem; font-size: 0.75rem; font-weight: 700;
  text-transform: uppercase; letter-spacing: 0.06em; color: var(--muted);
}
.docs-nav-group ul { list-style: none; margin: 0; padding: 0; }
.docs-nav-group li { margin: 0.15rem 0; }
.docs-nav-group a {
  display: flex; align-items: center; gap: 0.4rem;
  padding: 0.32rem 0.55rem; border-radius: 7px;
  color: var(--muted); font-size: 0.86rem; line-height: 1.35;
}
.docs-nav-group a:hover { background: var(--bg-alt); color: var(--ink); text-decoration: none; }
.docs-nav-group a.is-active {
  background: var(--accent-soft); color: var(--accent); font-weight: 600;
}
.nav-badge {
  font-family: var(--font-mono); font-size: 0.7rem; font-weight: 600;
  padding: 0.1rem 0.35rem; border-radius: 4px;
  background: var(--bg-alt); border: 1px solid var(--border); color: var(--ink);
  flex-shrink: 0;
}

.docs-main { min-width: 0; }
.docs-article {
  min-width: 0;
  background: var(--surface); border: 1px solid var(--border); border-radius: 14px;
  padding: 2rem 2.25rem;
}
.docs-prose { min-width: 0; overflow-wrap: anywhere; }
.docs-breadcrumb { font-size: 0.82rem; color: var(--muted); margin-bottom: 0.75rem; }
.doc-meta-bar { display: flex; flex-wrap: wrap; gap: 0.45rem; margin-bottom: 1.25rem; }
.meta-pill {
  font-family: var(--font-mono); font-size: 0.75rem; font-weight: 600;
  padding: 0.2rem 0.55rem; border-radius: 999px;
  background: var(--bg-alt); border: 1px solid var(--border); color: var(--ink);
}
.meta-id { background: var(--accent-soft); color: var(--accent); border-color: transparent; }
.meta-status { background: var(--emerald-soft); color: var(--emerald); border-color: transparent; }
.meta-risk { background: var(--amber-soft); color: var(--amber); border-color: transparent; }
.meta-tag { font-size: 0.75rem; color: var(--muted); padding: 0.2rem 0.35rem; }

.docs-prose h1 {
  font-family: var(--font-display); font-size: clamp(1.65rem, 1.3rem + 1.2vw, 2.2rem);
  line-height: 1.2; margin: 0 0 1rem; letter-spacing: -0.02em;
}
.docs-prose h2 {
  font-family: var(--font-display); font-size: 1.38rem; line-height: 1.3;
  margin: 2rem 0 0.75rem; padding-top: 1rem; border-top: 1px solid var(--border);
}
.docs-prose h3 { font-family: var(--font-display); font-size: 1.12rem; margin: 1.5rem 0 0.5rem; }
.docs-prose img { max-width: 100%; height: auto; border-radius: 10px; border: 1px solid var(--border); }
.heading-anchor { color: var(--muted); opacity: 0; font-weight: 400; margin-left: 0.35rem; }
.docs-prose h2:hover .heading-anchor, .docs-prose h3:hover .heading-anchor, .heading-anchor:focus { opacity: 1; }

.code-block {
  margin: 1rem 0 1.25rem; border-radius: 10px; overflow: hidden;
  border: 1px solid var(--border); background: var(--code-bg);
}
.code-header {
  display: flex; justify-content: space-between; align-items: center;
  padding: 0.4rem 0.85rem; background: rgba(255, 255, 255, 0.04);
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
  font-family: var(--font-mono); font-size: 0.75rem; color: #94a3b8;
}
.code-copy {
  background: transparent; border: 1px solid rgba(255, 255, 255, 0.18); color: #e2e8f0;
  border-radius: 6px; padding: 0.15rem 0.5rem; font-size: 0.72rem; cursor: pointer;
}
.code-block pre {
  margin: 0; padding: 0.95rem 1rem; overflow-x: auto;
  color: var(--code-ink); font-family: var(--font-mono); font-size: 0.84rem; line-height: 1.55;
}
.code-block pre code { background: transparent; border: 0; padding: 0; color: inherit; overflow-wrap: normal; }

.table-wrap { max-width: 100%; overflow-x: auto; margin: 1rem 0 1.25rem; }
table { width: 100%; border-collapse: collapse; font-size: 0.9rem; }
th, td { padding: 0.55rem 0.75rem; border: 1px solid var(--border); text-align: left; }
th { background: var(--bg-alt); font-weight: 600; }

blockquote {
  margin: 1rem 0; padding: 0.65rem 1rem;
  border-left: 3px solid var(--accent); background: var(--bg-alt); border-radius: 0 8px 8px 0;
}
.callout {
  margin: 1rem 0; padding: 0.75rem 1rem; border-radius: 8px;
  border: 1px solid var(--border); background: var(--accent-soft);
}
.callout-title { margin: 0 0 0.25rem; font-weight: 700; font-size: 0.8rem; letter-spacing: 0.04em; }
.callout p:last-child { margin-bottom: 0; }

.acorn-grid {
  display: grid; grid-template-columns: repeat(auto-fit, minmax(18rem, 1fr));
  gap: 1rem; margin: 1rem 0 1.5rem;
}
.acorn-card {
  background: var(--surface-elev); border: 1px solid var(--border);
  border-radius: 12px; padding: 1rem 1.1rem;
}
.acorn-card-head { display: flex; justify-content: space-between; align-items: center; gap: 0.5rem; }
.acorn-card-head h3 { margin: 0; font-size: 1.05rem; }
.acorn-badge {
  font-family: var(--font-mono); font-size: 0.72rem;
  padding: 0.15rem 0.45rem; border-radius: 6px;
  background: var(--accent-soft); color: var(--accent);
}
.acorn-meta { margin: 0.75rem 0; font-size: 0.84rem; }
.acorn-meta dt { font-weight: 600; color: var(--muted); margin-top: 0.4rem; }
.acorn-meta dd { margin: 0.15rem 0 0; }
.acorn-cmd { margin: 0.75rem 0 0; }

.docs-pager {
  display: grid; grid-template-columns: 1fr 1fr; gap: 1rem;
  margin-top: 2.5rem; padding-top: 1.5rem; border-top: 1px solid var(--border);
}
.pager-link {
  display: flex; flex-direction: column; padding: 0.85rem 1rem;
  border: 1px solid var(--border); border-radius: 10px; background: var(--surface-elev);
}
.pager-next { text-align: right; }
.pager-label { font-size: 0.75rem; color: var(--muted); }
.pager-title { font-weight: 600; color: var(--ink); }

.docs-toc { position: sticky; top: 4.5rem; font-size: 0.82rem; }
.toc-title {
  margin: 0 0 0.5rem; font-size: 0.75rem; font-weight: 700;
  text-transform: uppercase; letter-spacing: 0.06em; color: var(--muted);
}
.toc-list { list-style: none; margin: 0; padding: 0; border-left: 1px solid var(--border); }
.toc-list li { margin: 0.25rem 0; }
.toc-list a { display: block; padding: 0.15rem 0 0.15rem 0.75rem; color: var(--muted); }
.toc-list a:hover { color: var(--ink); }
.toc-l3 a { padding-left: 1.35rem; font-size: 0.78rem; }

.docs-footer { border-top: 1px solid var(--border); background: var(--surface); }
.docs-footer-inner {
  max-width: 88rem; margin: 0 auto; padding: 1.25rem;
  display: flex; flex-wrap: wrap; justify-content: space-between; gap: 1rem;
  font-size: 0.85rem; color: var(--muted);
}
.docs-footer-links { display: flex; gap: 1rem; }

@media (max-width: 1080px) {
  .docs-shell { grid-template-columns: 16rem minmax(0, 1fr); }
  .docs-toc { display: none; }
}

@media (max-width: 820px) {
  .sidebar-toggle { display: inline-flex; }
  .docs-top-nav { display: none; }
  .docs-shell { grid-template-columns: minmax(0, 1fr); padding: 1rem 0.9rem 3rem; }
  .docs-sidebar {
    display: none; position: static; max-height: none;
    background: var(--surface); border: 1px solid var(--border);
    border-radius: 12px; padding: 1rem; margin-bottom: 1rem;
  }
  .docs-sidebar.is-open { display: block; }
  .docs-article { padding: 1.25rem 1rem; }
  .docs-pager { grid-template-columns: 1fr; }
}
`
}

// DocsJS returns the client-side search, copy button, and mobile nav script for /docs/.
func DocsJS() string {
	return `(() => {
  const sidebar = document.getElementById("docs-sidebar");
  const toggle = document.getElementById("sidebar-toggle");
  if (sidebar && toggle) {
    toggle.addEventListener("click", () => {
      const open = sidebar.classList.toggle("is-open");
      toggle.setAttribute("aria-expanded", String(open));
    });
  }

  for (const btn of document.querySelectorAll(".code-copy")) {
    btn.addEventListener("click", async () => {
      const code = btn.closest(".code-block")?.querySelector("pre code");
      if (!code) return;
      try {
        await navigator.clipboard.writeText(code.textContent || "");
        const prev = btn.textContent;
        btn.textContent = "Copied";
        setTimeout(() => { btn.textContent = prev || "Copy"; }, 1400);
      } catch {
        // clipboard unavailable
      }
    });
  }

  const input = document.getElementById("docs-search");
  const resultsBox = document.getElementById("docs-search-results");
  if (!input || !resultsBox) return;

  const docsRoot = document.body.dataset.docsRoot || "/docs/";
  let indexPromise = null;
  function loadIndex() {
    if (!indexPromise) {
      const idxUrl = docsRoot.replace(/index\.html$/, "") + "search-index.json";
      indexPromise = fetch(idxUrl).then((r) => r.ok ? r.json() : []).catch(() => []);
    }
    return indexPromise;
  }

  document.addEventListener("keydown", (e) => {
    if (e.key === "/" && document.activeElement !== input && !/INPUT|TEXTAREA/.test(document.activeElement?.tagName || "")) {
      e.preventDefault();
      input.focus();
    } else if (e.key === "Escape" && document.activeElement === input) {
      resultsBox.hidden = true;
      input.blur();
    }
  });

  input.addEventListener("input", async () => {
    const q = input.value.trim().toLowerCase();
    if (!q) {
      resultsBox.hidden = true;
      resultsBox.innerHTML = "";
      return;
    }
    const entries = await loadIndex();
    const terms = q.split(/\s+/).filter(Boolean);
    const scored = [];
    for (const item of entries) {
      const title = (item.title || "").toLowerCase();
      const headings = (item.headings || []).join(" ").toLowerCase();
      const excerpt = (item.excerpt || "").toLowerCase();
      let score = 0;
      let matched = true;
      for (const t of terms) {
        if (title.includes(t)) score += 10;
        else if (headings.includes(t)) score += 5;
        else if (excerpt.includes(t)) score += 1;
        else { matched = false; break; }
      }
      if (matched) scored.push({ item, score });
    }
    scored.sort((a, b) => b.score - a.score);
    const top = scored.slice(0, 8);
    if (top.length === 0) {
      resultsBox.innerHTML = '<div class="search-hit"><span class="search-hit-meta">No matching documentation pages.</span></div>';
    } else {
      resultsBox.innerHTML = top.map(({ item }) => {
        const a = document.createElement("a");
        a.className = "search-hit";
        a.href = item.url;
        const t = document.createElement("span");
        t.className = "search-hit-title";
        t.textContent = item.title;
        const m = document.createElement("span");
        m.className = "search-hit-meta";
        m.textContent = item.section || "";
        a.appendChild(t);
        a.appendChild(m);
        return a.outerHTML;
      }).join("");
    }
    resultsBox.hidden = false;
  });

  document.addEventListener("click", (e) => {
    if (!e.target.closest(".docs-search-wrap")) {
      resultsBox.hidden = true;
    }
  });
})();
`
}
