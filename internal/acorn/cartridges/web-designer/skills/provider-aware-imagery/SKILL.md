---
name: provider-aware-imagery
description: Generate optimised bespoke web imagery when native image generation is available, or emit structured art-direction briefs and semantic placeholders otherwise.
---

# Provider-Aware Imagery

## 1. Detect Provider Capability
Check whether your active runtime provides native image generation (for example, `agy` / Gemini with native image generation enabled):
- **Native image generation available**: Generate bespoke, cohesive visual assets aligned with `design-system/**` and `styles/tokens.*`.
- **No native image generation available**: Never fabricate binary image files or invent external stock URLs. Emit structured art-direction briefs and clean semantic placeholders instead.

## 2. When Native Image Generation Is Available
- Generate cohesive assets that share lighting, palette, and framing defined in `design-system/**`.
- Optimise for web delivery:
  - Prefer `AVIF` / `WebP` (with `PNG` fallback where transparency or crisp line art requires it).
  - Export responsive widths (for example `480w`, `960w`, `1600w`) and wire `<picture>` or `srcset` + `sizes`.
  - Keep hero images under ~200 KB and supporting illustrations under ~100 KB where practical.
- Markup contract on every `<img>`:
  - Descriptive `alt` text conveying the image's meaning (or `alt=""` for purely decorative graphics).
  - Explicit `width` and `height` attributes to prevent Cumulative Layout Shift (CLS).
  - `fetchpriority="high"` and `decoding="async"` on the primary above-the-fold hero image; `loading="lazy"` on below-the-fold images.

## 3. When Native Image Generation Is Unavailable
- Create or update `assets/IMAGE-BRIEFS.md` with one entry per visual slot containing:
  - **Slot & Target Path**: e.g. `assets/hero-workshop.webp`
  - **Aspect Ratio & Target Sizes**: e.g. `16:9` (`1600x900`, `960x540`, `480x270`)
  - **Colour Palette & Tokens**: exact hex values from `styles/tokens.*`
  - **Art-Direction Brief**: subject, composition, lighting, mood, and what to avoid
  - **Intended `alt` Text**: exact accessible description
- In HTML/CSS, render clean semantic placeholders (lightweight inline `<svg>` or styled `<figure>` containers with explicit `width`/`height` or `aspect-ratio` matching the brief) so `bsq acorn check web-designer .` passes with zero broken `src` links and zero CLS.

## 4. Credential & Link Safety
- Never hotlink third-party stock URLs or scrape authenticated sites.
- Keep all `<img>` and `<source>` paths relative and verified inside the repository.
