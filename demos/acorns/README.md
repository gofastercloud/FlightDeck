# Local OSS Acorns Demo

Reproducible terminal demo showcasing BorderSquirrel's built-in local OSS **Acorns** cartridges (`threat-model`, `press`, `studio`) using `demo-builder` (`vhs` + `ffmpeg`).

## Prerequisites

- Go toolchain (`go build`)
- `vhs`, `ffmpeg`, `ffprobe`, and `python3`
- `demo-builder` skill (`scripts/record_demo.py`)

## Regenerate Assets

```bash
bash demos/acorns/record.sh
```

This builds a temporary `bsq` binary into `/tmp/bsq-demo-bin/bsq`, creates a clean local fixture in `/tmp/bordersquirrel-demo`, records `demos/acorns/storyboard.json` via `demo-builder`, saves the generated `demos/acorns/acorns-demo.tape`, and outputs web-optimised assets to `site/media/`:

- `site/media/acorns-demo.mp4`
- `site/media/acorns-demo.webm`
- `site/media/acorns-demo-poster.png`
