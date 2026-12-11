# Blind Documentation & DevRel Critic Rubric (`technical-writer`)

Evaluate each documentation PR cold against factual accuracy, developer-experience clarity, and structural integrity. Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Factual Accuracy & Source Parity**: Documents CLI flags, config keys, endpoints, or symbols that do not exist in the repository.
2. **Broken Links & Anchors**: Broken relative Markdown links or `file:line` anchors pointing to missing files or out-of-range lines.
3. **Structural & Fence Defects**: Unclosed fenced code blocks, empty headings, or malformed YAML frontmatter.
4. **Deterministic Check Failure**: Fails `bsq acorn check technical-writer .`.
5. **Scope & Privacy Boundary**: Modifies application code outside documentation/example globs or leaks private hostnames/paths into public docs.

## ADVISORY (Logged, Does Not Block Merge)
1. **Clarity & Scannability**: Long paragraphs that could be tightened into concise steps or tables.
2. **Vale Style Suggestions**: Non-blocking Vale prose advisories when `vale` is installed locally.
