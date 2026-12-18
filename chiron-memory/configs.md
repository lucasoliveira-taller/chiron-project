# config

Setup and configuration — env vars, flags, how to run the project.

## Rendering marketing video needs no ffmpeg or Node install

What: `marketing/video/render.py` renders the MP4 and cover from `scene.html` with Playwright driving the installed Chrome/Edge (`channel="chrome"`) and the ffmpeg binary bundled in the `imageio-ffmpeg` wheel, in a venv at `marketing/video/.venv` · Why: the dev machine has no ffmpeg, Node or ImageMagick, and downloading Playwright's own Chromium is unnecessary when a system browser exists · Where: marketing/video/README.md, render.py · Learned: for deterministic frames, drive the scene with a `seek(t)` function and the site replay with `page.clock`, never with real-time recording
