"""Renders the Incident Copilot video and its cover.

    1. Captures the real replay of the landing page (site/, 5xx scenario) frame
       by frame, with the page clock under control, into build/demo/.
    2. Renders scene.html frame by frame (seek(t)) and pipes the frames to
       ffmpeg: H.264, yuv420p, 30 fps, faststart -> incident-copilot.mp4.
    3. Renders the cover (scene.html?cover) -> ../images/incident-copilot-video-cover.png.

See README.md for setup. Run from anywhere: python marketing/video/render.py
"""
import functools
import http.server
import json
import pathlib
import subprocess
import sys
import threading

import imageio_ffmpeg
from playwright.sync_api import sync_playwright

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parents[1]
BUILD = HERE / "build"
DEMO = BUILD / "demo"
OUT_MP4 = HERE / "incident-copilot.mp4"
OUT_COVER = ROOT / "marketing" / "images" / "incident-copilot-video-cover.png"

FPS = 30
DURATION = 30.0  # seconds; keep in sync with TOTAL in scene.html
STEP_FRAMES = 9  # video frames per replay step (the site waits 750 ms per step)
STEP_MS = 750


def serve():
    class Quiet(http.server.SimpleHTTPRequestHandler):
        def log_message(self, *args):
            pass

    handler = functools.partial(Quiet, directory=str(ROOT))
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server, "http://127.0.0.1:%d" % server.server_address[1]


def launch(p):
    for channel in ("chrome", "msedge"):
        try:
            return p.chromium.launch(channel=channel)
        except Exception as err:  # try the next installed browser
            print("browser %s unavailable: %s" % (channel, str(err).splitlines()[0]), file=sys.stderr)
    return p.chromium.launch()  # Playwright's own Chromium, if installed


# Cursor drawn on top of the real page, like a screen recording would show it.
CURSOR_JS = """() => {
  const c = document.createElement('div');
  c.id = 'rec-cursor';
  c.style.cssText = 'position:fixed;left:0;top:0;width:28px;height:28px;z-index:99;pointer-events:none;';
  c.innerHTML = '<span id="rec-ring" style="position:absolute;left:-18px;top:-18px;width:36px;height:36px;' +
    'border-radius:50%;border:3px solid #ffb02e;opacity:0"></span>' +
    '<svg width="22" height="30" viewBox="0 0 22 30" style="position:absolute;left:-2px;top:-2px">' +
    '<path d="M2 2 L2 24 L8 18 L12 28 L16 26 L12 17 L20 17 Z" fill="#fff" stroke="#111" stroke-width="2" stroke-linejoin="round"/></svg>';
  document.body.appendChild(c);
}"""


def ease(x):
    x = max(0.0, min(1.0, x))
    return x * x * (3 - 2 * x)


FLAG_JS = """() => {
  const root = document.querySelector('#feed > .step-triage:last-child');
  const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let n = w.nextNode(); n; n = w.nextNode()) {
    const i = n.data.indexOf('recovered without intervention');
    if (i < 0) continue;
    const s = n.data.lastIndexOf('The service', i);
    const r = document.createRange();
    r.setStart(n, s < 0 ? i : s);
    r.setEnd(n, Math.min(n.data.length, n.data.indexOf('intervention', i) + 'intervention.'.length));
    const b = r.getBoundingClientRect();
    return [b.left, b.top, b.width, b.height];
  }
  return null;
}"""


def capture_demo(browser, base):
    DEMO.mkdir(parents=True, exist_ok=True)
    for old in DEMO.glob("*.png"):
        old.unlink()
    ctx = browser.new_context(viewport={"width": 1040, "height": 560}, device_scale_factor=1.5)
    page = ctx.new_page()
    page.clock.install(time="2026-12-18T14:00:00Z")
    page.goto(base + "/site/index.html", wait_until="load")
    # Presentation only: hide the sticky bar and put the console at the top of the viewport.
    page.add_style_tag(content=".topbar{display:none!important} html{scroll-behavior:auto!important}")
    page.evaluate("() => window.scrollTo(0, document.querySelector('.console').getBoundingClientRect().top + scrollY - 8)")
    page.evaluate(CURSOR_JS)

    meta = {"d1": 0, "d2": 0, "focus": {}}
    state = {"seg": "d1", "n": 0}

    def shot(focus=None, flag=None):
        name = "%s_%03d.png" % (state["seg"], state["n"])
        page.screenshot(path=str(DEMO / name))
        if focus:
            meta["focus"][name] = focus
        if flag:
            meta.setdefault("flag", {})[name] = flag
        state["n"] += 1
        meta[state["seg"]] = state["n"]

    def center(sel):
        return page.evaluate("s => { const r = document.querySelector(s).getBoundingClientRect();"
                             " return [r.left + r.width / 2, r.top + r.height / 2]; }", sel)

    def cursor(x, y, ring=0.0):
        page.evaluate("([x, y, r]) => { const c = document.getElementById('rec-cursor'); c.style.transform ="
                      " 'translate(' + x + 'px,' + y + 'px)'; const g = document.getElementById('rec-ring');"
                      " g.style.opacity = r; g.style.transform = 'scale(' + (1.4 - 0.6 * r) + ')'; }", [x, y, ring])

    def move(frm, to, frames, click_at=None):
        for i in range(frames):
            k = ease(i / max(1, frames - 1))
            x, y = frm[0] + (to[0] - frm[0]) * k, frm[1] + (to[1] - frm[1]) * k
            ring = 0.0
            if click_at is not None and i >= click_at:
                ring = max(0.0, 1 - (i - click_at) / 8)
            cursor(x, y, ring)
            shot()
        cursor(to[0], to[1], 0.0)

    def step():
        for _ in range(STEP_FRAMES):
            page.clock.run_for(STEP_MS // STEP_FRAMES)
            shot()

    def scroll_feed(js_target, frames):
        start = page.evaluate("() => document.getElementById('feed').scrollTop")
        end = page.evaluate(js_target)
        for i in range(frames):
            y = start + (end - start) * ease(i / max(1, frames - 1))
            page.evaluate("y => { document.getElementById('feed').scrollTop = y; }", y)
            shot()

    def rect(sel):  # in screenshot pixels
        r = page.evaluate("s => { const r = document.querySelector(s).getBoundingClientRect();"
                          " return [r.left, r.top, r.width, r.height]; }", sel)
        return [round(v * 1.5) for v in r]

    # ---- D1: trigger, alert, evidence, triage (probable cause) ----
    trig = center("#trigger")
    move((trig[0] - 260, trig[1] + 300), trig, 16)
    page.click("#trigger", no_wait_after=True)
    page.wait_for_function("() => document.getElementById('status').textContent === 'firing'")
    move(trig, (trig[0] + 40, trig[1] + 340), 6, click_at=0)
    while page.evaluate("() => document.querySelector('.resolve-row').hidden"):
        step()
    triage = "() => { const f = document.getElementById('feed'); const t = f.querySelector('.step-triage');" \
             " return t.offsetTop - 12; }"
    scroll_feed(triage, 18)
    for _ in range(165 - state["n"]):
        shot(rect(".step-triage .kv dd:nth-of-type(2)"))

    # ---- D2: the human resolves; resolved; postmortem draft ----
    state.update(seg="d2", n=0)
    scroll_feed("() => document.getElementById('feed').scrollHeight", 10)
    res = center(".resolve-row .btn")
    move((trig[0] + 40, trig[1] + 340), res, 10)
    page.click(".resolve-row .btn", no_wait_after=True)
    move(res, (res[0] + 10, res[1] + 4), 6, click_at=0)
    while page.evaluate("() => document.querySelector('#feed > .step-triage:last-child').hidden"):
        step()
    step()
    post = "() => { const f = document.getElementById('feed'); const t = f.querySelectorAll('.step-triage');" \
           " return t[t.length - 1].offsetTop - 12; }"
    scroll_feed(post, 10)
    # The recorded draft says the service recovered on its own, but the demo shows a human
    # running make chaos-reset. The text stays as captured; the video flags it for review.
    flag = page.evaluate(FLAG_JS)
    flag = [round(v * 1.5) for v in flag] if flag else None
    for _ in range(150 - state["n"]):
        shot(rect("#feed > .step-triage:last-child .step-head"), flag)

    (DEMO / "meta.json").write_text(json.dumps(meta, indent=1))
    ctx.close()
    print("captured %d + %d demo frames" % (meta["d1"], meta["d2"]))


def render_video(browser, base):
    ctx = browser.new_context(viewport={"width": 1920, "height": 1080}, device_scale_factor=1)
    page = ctx.new_page()
    page.goto(base + "/marketing/video/scene.html", wait_until="load")
    page.wait_for_function("() => window.ready === true")
    ffmpeg = subprocess.Popen([
        imageio_ffmpeg.get_ffmpeg_exe(), "-y", "-loglevel", "error",
        "-f", "image2pipe", "-framerate", str(FPS), "-i", "-",
        "-c:v", "libx264", "-preset", "slow", "-crf", "20", "-profile:v", "high",
        "-pix_fmt", "yuv420p", "-r", str(FPS), "-movflags", "+faststart", str(OUT_MP4),
    ], stdin=subprocess.PIPE)
    frames = int(round(DURATION * FPS))
    for i in range(frames):
        page.evaluate("t => seek(t)", i / FPS)
        ffmpeg.stdin.write(page.screenshot(type="png"))
        if i % 90 == 0:
            print("frame %d/%d" % (i, frames))
    ffmpeg.stdin.close()
    if ffmpeg.wait() != 0:
        raise SystemExit("ffmpeg failed")
    ctx.close()
    print("wrote", OUT_MP4)


def render_cover(browser, base):
    ctx = browser.new_context(viewport={"width": 1920, "height": 1080}, device_scale_factor=1)
    page = ctx.new_page()
    page.goto(base + "/marketing/video/scene.html?cover", wait_until="load")
    page.wait_for_function("() => window.ready === true")
    page.screenshot(path=str(OUT_COVER))
    ctx.close()
    print("wrote", OUT_COVER)


def main():
    only = sys.argv[1:] or ["demo", "video", "cover"]
    server, base = serve()
    try:
        with sync_playwright() as p:
            browser = launch(p)
            if "demo" in only:
                capture_demo(browser, base)
            if "video" in only:
                render_video(browser, base)
            if "cover" in only:
                render_cover(browser, base)
            browser.close()
    finally:
        server.shutdown()


if __name__ == "__main__":
    main()
