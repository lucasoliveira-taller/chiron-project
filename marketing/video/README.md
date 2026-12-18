# Incident Copilot video and cover

| File | What |
|---|---|
| `scene.html` | The whole animation: inline SVG character and scenery, CSS, and a deterministic `seek(t)` timeline. `?t=12.5` previews a moment; `?cover` lays out the cover. |
| `render.py` | Captures the real site replay, renders every frame, and encodes the MP4 and the cover. |
| `SCRIPT.md` | Scene-by-scene script with timings and captions. |
| `incident-copilot.mp4` | Output: H.264 High, yuv420p, 1920x1080, 30 fps, 30 s, faststart, silent. |
| `../images/incident-copilot-video-cover.png` | Output: cover, 1920x1080. |

## Render

Needs Python 3.10+ and Google Chrome or Microsoft Edge installed. No ffmpeg or
Node is needed: `imageio-ffmpeg` ships an ffmpeg binary with libx264.

```bash
cd marketing/video
python -m venv .venv
.venv/Scripts/pip install playwright imageio-ffmpeg   # Linux/macOS: .venv/bin/pip
.venv/Scripts/python render.py                        # demo + video + cover (~4 min)
```

`render.py demo|video|cover` runs one step. `demo` must run once before
`video` or `cover`: it serves the repo locally, opens `site/index.html` in
headless Chrome with a fixed clock, plays the "5xx spike on checkout" replay
(Trigger, then Resolve) and saves the frames to `build/demo/`. If neither Chrome
nor Edge is installed, run `.venv/Scripts/python -m playwright install chromium`.

Output is deterministic: the replay runs on Playwright's fake clock and every
video frame is a screenshot of `seek(t)`. No network access is needed after
installing the packages.

## Assets and licences

- The character, flames, alerts, panel and all scenery are original SVG/CSS
  drawn in `scene.html` for this project, under the repository's terms.
- The "Recorded demo" frames are captures of this repo's own site and recorded
  scenario (`site/scenarios/checkout-errors.json`).
- Fonts are system fonts (Segoe UI, Consolas, with generic fallbacks); none
  are embedded or bundled.
- No music, audio, stock images or third-party artwork.
- Tools: Playwright (Apache-2.0), imageio-ffmpeg (BSD-2-Clause), which
  bundles an ffmpeg build (GPL, used only as a local tool and not distributed
  with the video).
