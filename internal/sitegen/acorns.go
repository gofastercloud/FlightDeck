package sitegen

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AcornCartridge models the fields of internal/acorn/cartridges/*/acorn.json
// needed for the generated documentation reference.
type AcornCartridge struct {
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Tier         int               `json:"tier"`
	Aliases      []string          `json:"aliases"`
	Description  string            `json:"description"`
	ArtifactMode string            `json:"artifact_mode"`
	Models       map[string]string `json:"models"`
	Verify       struct {
		Layer1Commands []struct {
			Name     string `json:"name"`
			Severity string `json:"severity"`
			Optional bool   `json:"optional"`
		} `json:"layer1_commands"`
	} `json:"verify"`
}

type tierMeta struct {
	Tier        int
	Title       string
	Description string
}

var acornTiers = []tierMeta{
	{
		Tier:        1,
		Title:       "Tier 1: Software Core",
		Description: "Foundational engineering, architecture, security, quality, visual review, and documentation cartridges used across every software repository.",
	},
	{
		Tier:        2,
		Title:       "Tier 2: Domain Engineering",
		Description: "Specialised engineering domain cartridges for data, embedded, and infrastructure-heavy teams (installable via user or org packs).",
	},
	{
		Tier:        3,
		Title:       "Tier 3: Publishing & Presentations",
		Description: "Long-form technical monographs, books, and executive visual decks built on the same Critic and grant primitives.",
	},
	{
		Tier:        4,
		Title:       "Tier 4: Community & Third-Party",
		Description: "Custom domain cartridges installed via bsq acorn install or layered via --org-pack in monotonic 3-tier precedence (org > user > built-in).",
	},
}

// LoadAcornCartridges reads every internal/acorn/cartridges/*/acorn.json from rootDir.
func LoadAcornCartridges(rootDir string) ([]AcornCartridge, error) {
	pattern := filepath.Join(rootDir, "internal", "acorn", "cartridges", "*", "acorn.json")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob acorn cartridges: %w", err)
	}
	cartridges := make([]AcornCartridge, 0, len(matches))
	for _, p := range matches {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		var c AcornCartridge
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		if c.Tier == 0 {
			c.Tier = 1
		}
		if c.ArtifactMode == "" {
			c.ArtifactMode = "code"
		}
		cartridges = append(cartridges, c)
	}
	sort.Slice(cartridges, func(i, j int) bool {
		if cartridges[i].Tier != cartridges[j].Tier {
			return cartridges[i].Tier < cartridges[j].Tier
		}
		return cartridges[i].Name < cartridges[j].Name
	})
	return cartridges, nil
}

// BuildAcornsReferencePage renders /docs/acorns/ dynamically from the discovered cartridges.
func BuildAcornsReferencePage(cartridges []AcornCartridge) DocPage {
	byTier := make(map[int][]AcornCartridge)
	for _, c := range cartridges {
		byTier[c.Tier] = append(byTier[c.Tier], c)
	}

	var b strings.Builder
	var plain strings.Builder
	var headings []Heading

	b.WriteString(`<h1 id="built-in-acorns-reference">Built-in Acorns Reference</h1>` + "\n")
	b.WriteString(`<p>BorderSquirrel discovers built-in domain cartridges from <code>internal/acorn/cartridges/*/acorn.json</code> at build time. Pass <code>--acorn &lt;name&gt;</code> (or set <code>BSQ_ACORN=&lt;name&gt;</code>) to activate a cartridge&#39;s personas, progressive-disclosure skills, mechanical grant defaults, model defaults, and Layer-1 verification checks. See <a href="/docs/acorns-authoring/">Authoring &amp; Publishing Third-Party Acorns</a> to build your own.</p>` + "\n")
	plain.WriteString("Built-in Acorns Reference. ")

	for _, tm := range acornTiers {
		slug := Slugify(tm.Title)
		headings = append(headings, Heading{Level: 2, ID: slug, Text: tm.Title})
		b.WriteString(fmt.Sprintf(`<h2 id="%s">%s <a class="heading-anchor" href="#%s" aria-label="Link to %s">#</a></h2>`+"\n",
			slug, html.EscapeString(tm.Title), slug, html.EscapeString(tm.Title)))
		b.WriteString("<p>" + html.EscapeString(tm.Description) + "</p>\n")
		plain.WriteString(tm.Title + " " + tm.Description + " ")

		list := byTier[tm.Tier]
		if len(list) == 0 {
			b.WriteString(`<p class="acorn-empty"><em>No built-in cartridges in this tier yet; add custom cartridges in <code>~/.config/bsq/acorns/</code> or <code>--org-pack</code>.</em></p>` + "\n")
			continue
		}

		b.WriteString(`<div class="acorn-grid">` + "\n")
		for _, c := range list {
			cardSlug := "acorn-" + Slugify(c.Name)
			headings = append(headings, Heading{Level: 3, ID: cardSlug, Text: c.Name})
			b.WriteString(`<article class="acorn-card">` + "\n")
			b.WriteString(fmt.Sprintf(`<div class="acorn-card-head"><h3 id="%s"><code>%s</code></h3><span class="acorn-badge">mode: %s</span></div>`+"\n",
				cardSlug, html.EscapeString(c.Name), html.EscapeString(c.ArtifactMode)))
			b.WriteString("<p>" + html.EscapeString(c.Description) + "</p>\n")

			b.WriteString(`<dl class="acorn-meta">` + "\n")
			if len(c.Aliases) > 0 {
				b.WriteString("<dt>Aliases</dt><dd>")
				for idx, a := range c.Aliases {
					if idx > 0 {
						b.WriteString(", ")
					}
					b.WriteString("<code>" + html.EscapeString(a) + "</code>")
				}
				b.WriteString("</dd>\n")
			}

			if len(c.Models) > 0 {
				keys := make([]string, 0, len(c.Models))
				for k := range c.Models {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				b.WriteString("<dt>Model defaults</dt><dd>")
				for idx, k := range keys {
					if idx > 0 {
						b.WriteString(" · ")
					}
					b.WriteString("<span>" + html.EscapeString(k) + ": <code>" + html.EscapeString(c.Models[k]) + "</code></span>")
				}
				b.WriteString("</dd>\n")
			}

			if len(c.Verify.Layer1Commands) > 0 {
				b.WriteString("<dt>Layer-1 checks</dt><dd>")
				for idx, cmd := range c.Verify.Layer1Commands {
					if idx > 0 {
						b.WriteString(" · ")
					}
					sev := cmd.Severity
					if sev == "" {
						sev = "blocking"
					}
					b.WriteString("<code>" + html.EscapeString(cmd.Name) + "</code> (" + html.EscapeString(sev) + ")")
				}
				b.WriteString("</dd>\n")
			}
			b.WriteString("</dl>\n")
			b.WriteString(`<p class="acorn-cmd"><code>bsq up --acorn ` + html.EscapeString(c.Name) + `</code></p>` + "\n")
			b.WriteString("</article>\n")

			plain.WriteString(c.Name + " " + c.Description + " " + strings.Join(c.Aliases, " ") + " ")
		}
		b.WriteString("</div>\n")
	}

	return DocPage{
		URLPath:     "/docs/acorns/",
		OutRel:      "docs/acorns/index.html",
		Section:     "Reference",
		Title:       "Built-in Acorns Reference",
		Description: fmt.Sprintf("Always-current reference for all %d built-in BorderSquirrel Acorn cartridges grouped by Tier 1-4.", len(cartridges)),
		BodyHTML:    b.String(),
		Headings:    headings,
		PlainText:   collapseSpaces(plain.String()),
	}
}
