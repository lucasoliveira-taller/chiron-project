"""Renders the Incident Copilot video and its cover.

    1. Captures the real replay of the landing page (site/, 5xx scenario) frame
       by frame, with the page clock under control, into build/demo/.
    2. Makes the soundtrack: the narration (OpenAI text-to-speech, cached in
       narration/ so a re-render needs no key), plus music and effects
       synthesised here, mixed and normalised to -16 LUFS.
    3. Renders scene.html frame by frame (seek(t)) and pipes the frames to
       ffmpeg with the soundtrack: H.264, yuv420p, 30 fps, AAC 48 kHz stereo,
       faststart -> incident-copilot.mp4.
    4. Renders the cover (scene.html?cover) -> ../images/incident-copilot-video-cover.png.

See README.md for setup. Run from anywhere: python marketing/video/render.py
"""
import functools
import http.server
import json
import os
import pathlib
import re
import subprocess
import sys
import threading
import urllib.error
import urllib.request
import wave

import imageio_ffmpeg
import numpy as np
from playwright.sync_api import sync_playwright

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parents[1]
BUILD = HERE / "build"
DEMO = BUILD / "demo"
OUT_MP4 = HERE / "incident-copilot.mp4"
OUT_COVER = ROOT / "marketing" / "images" / "incident-copilot-video-cover.png"

FPS = 30
DURATION = 42.0  # seconds; keep in sync with TOTAL in scene.html
STEP_FRAMES = 9  # video frames per replay step (the site waits 750 ms per step)
STEP_MS = 750
SR = 48000  # audio sample rate

# Narration: OpenAI text-to-speech, one line per scene. Each line starts at an offset
# from its scene start (S in scene.html; "a" is 0). The generated audio and the
# model, voice and text it came from are kept in narration/, so only a changed line
# needs the API (and OPENAI_API_KEY). Wording rules: SCRIPT.md.
NARRATION = HERE / "narration"
TTS_MODEL = "gpt-4o-mini-tts"
TTS_VOICE = "ash"
TTS_INSTRUCTIONS = "Product demo narrator. Calm, confident and warm, at an unhurried pace."
LINES = [
    ("a", 0.4, "Everything was fine. Until it wasn't."),
    ("b", 0.3, "One incident. A dozen tabs. Six alerts. Where do you even start?"),
    ("c", 0.4, "Incident Copilot pulls metrics, logs and pod events into one investigation."),
    ("d1", 0.4, "This is the real demo: AI-assisted triage, with a probable cause flagged as a hypothesis to check."),
    ("e", 0.25, "You make the call, and you run the fix."),  # starts when the SRE starts typing
    ("d2", 0.3, "When it's over, a postmortem draft for the team to review."),
    ("f", 0.5, "Incident Copilot. Less digging, more context. Built with Chiron."),
]
SCENES = ["a", "b", "c", "d1", "e", "d2", "f"]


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
    for _ in range(235 - state["n"]):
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
    for _ in range(225 - state["n"]):
        shot(rect("#feed > .step-triage:last-child .step-head"), flag)

    (DEMO / "meta.json").write_text(json.dumps(meta, indent=1))
    ctx.close()
    print("captured %d + %d demo frames" % (meta["d1"], meta["d2"]))


def line_wav(i):
    return NARRATION / ("line%d.wav" % (i + 1))


def tts(key, text):
    body = {"model": TTS_MODEL, "voice": TTS_VOICE, "instructions": TTS_INSTRUCTIONS, "input": text,
            "response_format": "pcm"}  # raw 24 kHz, 16-bit, mono
    req = urllib.request.Request("https://api.openai.com/v1/audio/speech", data=json.dumps(body).encode(),
                                 headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            return r.read()
    except urllib.error.HTTPError as err:
        msg = re.sub(r"sk-\S+", "sk-***", err.read().decode(errors="replace"))  # error bodies can quote part of the key
        raise SystemExit("OpenAI text-to-speech failed (HTTP %d): %s" % (err.code, msg))
    except urllib.error.URLError as err:
        raise SystemExit("OpenAI text-to-speech unreachable: %s" % err.reason)


def ensure_narration():
    """Generates only the lines whose text, model or voice changed since narration.json."""
    manifest = NARRATION / "narration.json"
    voice = {"model": TTS_MODEL, "voice": TTS_VOICE, "instructions": TTS_INSTRUCTIONS}
    old = json.loads(manifest.read_text(encoding="utf-8")) if manifest.exists() else {}
    texts = old.get("lines", []) if all(old.get(k) == v for k, v in voice.items()) else []
    texts = (texts + [None] * len(LINES))[:len(LINES)]
    todo = [i for i, line in enumerate(LINES) if texts[i] != line[2] or not line_wav(i).exists()]
    if not todo:
        return
    key = os.environ.get("OPENAI_API_KEY")
    if not key:
        raise SystemExit("Narration line(s) %s changed and need OpenAI text-to-speech: set OPENAI_API_KEY in the "
                         "environment and run again. Nothing was rendered." % ", ".join(str(i + 1) for i in todo))
    NARRATION.mkdir(exist_ok=True)
    for i in todo:
        print("narration line %d: %s" % (i + 1, LINES[i][2]))
        with wave.open(str(line_wav(i)), "wb") as w:
            w.setnchannels(1)
            w.setsampwidth(2)
            w.setframerate(24000)
            w.writeframes(tts(key, LINES[i][2]))
        texts[i] = LINES[i][2]
        manifest.write_text(json.dumps(dict(voice, lines=texts), indent=1) + "\n", encoding="utf-8")


def ffmpeg_run(*args):
    return subprocess.run([imageio_ffmpeg.get_ffmpeg_exe(), "-hide_banner", "-nostats", *args],
                          capture_output=True, check=True)


def voice_line(i):
    raw = ffmpeg_run("-i", str(line_wav(i)), "-ar", str(SR), "-ac", "1", "-f", "f32le", "-").stdout
    v = np.frombuffer(raw, np.float32).astype(np.float64)
    on = np.flatnonzero(np.abs(v) > 0.01)  # trim the silence around the speech
    return v[on[0]:on[-1] + 1]


def make_soundtrack(S):
    """Narration over music and effects synthesised here (no samples). Returns the raw
    stereo float32 file and the measured loudness, and prints where each line falls."""
    S = dict(S, a=0.0)
    n = int(round(DURATION * SR))
    t = np.arange(n) / SR
    rng = np.random.default_rng(7)
    music, fx, voice = np.zeros((2, n)), np.zeros((2, n)), np.zeros(n)

    def add(buf, sig, at, gain=1.0, pan=0.0):
        i = int(at * SR)
        sig = sig[:max(0, n - i)]
        buf[0, i:i + len(sig)] += sig * gain * (1 - pan)
        buf[1, i:i + len(sig)] += sig * gain * (1 + pan)

    def env(length, attack, release):
        k = np.arange(int(length * SR)) / SR
        return np.minimum(np.minimum(1, k / attack), np.clip((length - k) / release, 0, 1))

    def sine(freq, length):
        return np.sin(2 * np.pi * freq * np.arange(int(length * SR)) / SR)

    def noise(length, lo, hi):  # band-limited noise
        m = int(length * SR)
        spec = np.fft.rfft(rng.standard_normal(m))
        f = np.fft.rfftfreq(m, 1 / SR)
        spec[(f < lo) | (f > hi)] = 0
        x = np.fft.irfft(spec, m)
        return x / np.abs(x).max()

    hz = lambda midi: 440 * 2 ** ((midi - 69) / 12)

    # Music: a soft pad. Calm, then tense (A minor) until the human fix, then relief (F, C).
    pads = [(0, 2.1, [48, 55, 60, 64]), (2.1, S["e"] + 1.6, [45, 52, 57, 60]),
            (S["e"] + 1.6, S["d2"] + 2.0, [41, 53, 57, 60]), (S["d2"] + 2.0, DURATION, [48, 55, 60, 64, 74])]
    for a, b, notes in pads:
        length = b - a + 0.6
        for j, m in enumerate(notes):
            tone = sine(hz(m), length) + 0.25 * sine(2 * hz(m) * 1.003, length)
            add(music, tone * env(length, 0.7, 0.9), a, 0.05, pan=(j % 2 - 0.5) * 0.6)
    # A low pulse while the incident is open.
    k = np.arange(int(0.25 * SR)) / SR
    beat = np.exp(-k / 0.06) * np.sin(2 * np.pi * 55 * k * (1 - k))
    for at in np.arange(S["b"], S["e"] + 1.6, 0.5):
        add(music, beat, at, 0.22)
    music *= np.clip((DURATION - t) / 1.5, 0, 1)  # fade out at the end

    # Fire: rumble and crackle that follow the flames in scene.html.
    fire = np.interp(t, [0, 2.1, 3.8, S["b"], 8.2, S["c"], S["c"] + 1.5, S["e"], S["e"] + 1.6, S["e"] + 2.4],
                     [0, 0, 0.35, 0.35, 1, 1, 0.75, 0.8, 0.8, 0])
    rumble = noise(DURATION, 60, 900)
    fx += np.vstack([rumble, np.roll(rumble, 4000)]) * fire * 0.12
    pops = np.flatnonzero(rng.random(n) < 14 / SR)
    pop = noise(0.012, 1500, 9000) * np.exp(-np.arange(int(0.012 * SR)) / SR / 0.002)
    for i in pops:
        if fire[i] > 0.05:
            add(fx, pop, i / SR, 0.25 * fire[i] * rng.random(), pan=rng.uniform(-0.8, 0.8))

    # Alarms: a two-tone beep as each alert slides in (scene.html ALERTS), on the right.
    for at in [2.1, 3.0, 4.6, 5.5, 6.4, 7.3]:
        for k, f in enumerate([988, 784]):
            beep = (sine(f, 0.11) + 0.3 * sine(3 * f, 0.11)) * env(0.11, 0.005, 0.03)
            add(fx, beep, at + k * 0.13, 0.16, pan=0.5)

    # Typing: frantic in B, steadier in C, then make chaos-reset and Enter in E.
    def key(at, gain):
        click = noise(0.02, 1200, 7000) * np.exp(-np.arange(int(0.02 * SR)) / SR / 0.004)
        add(fx, click, at, gain, pan=-0.2)
    for a, b, gap in [(S["b"] + 0.2, S["c"] - 0.2, 0.09), (S["c"] + 1.0, S["c"] + 3.4, 0.14)]:
        at = a
        while at < b:
            key(at, 0.18)
            at += gap * rng.uniform(0.6, 1.5)
    for k in range(16):  # len("make chaos-reset"), as typed in scene.html
        key(S["e"] + 0.25 + k * 1.2 / 16, 0.22)
    key(S["e"] + 1.6, 0.35)

    # Relief: a chime as the alerts turn RESOLVED; whooshes on the big transitions.
    for k, m in enumerate([72, 76, 79]):
        bell = (sine(hz(m), 1.6) + 0.2 * sine(2.76 * hz(m), 1.6)) * np.exp(-np.arange(int(1.6 * SR)) / SR / 0.5)
        add(fx, bell, S["e"] + 1.95 + k * 0.12, 0.1, pan=0.4)
    for at in [S["c"], S["d1"] - 0.35, S["d2"] - 0.3]:
        add(fx, noise(0.7, 300, 3000) * np.sin(np.pi * np.arange(int(0.7 * SR)) / (0.7 * SR)) ** 2, at - 0.2, 0.05)

    # Narration, and the music and effects ducked under it so the voice stays clear.
    duck = np.zeros(n)
    print("narration line | scene | start | end")
    for i, (scene, offset, _) in enumerate(LINES):
        v = voice_line(i)
        start = S[scene] + offset
        end = start + len(v) / SR
        nxt = SCENES.index(scene) + 1
        scene_end = S[SCENES[nxt]] if nxt < len(SCENES) else DURATION
        print("%d | %s %.2f-%.2f | %.2f | %.2f" % (i + 1, scene, S[scene], scene_end, start, end))
        if end > scene_end:
            raise SystemExit("narration line %d ends at %.2f s, after its scene (%.2f s)" % (i + 1, end, scene_end))
        voice[int(start * SR):int(start * SR) + len(v)] += v
        duck = np.maximum(duck, np.clip(np.minimum((t - start + 0.25) / 0.25, (end + 0.4 - t) / 0.4), 0, 1))
    voice *= 0.1 / np.sqrt(np.mean(voice[np.abs(voice) > 0.01] ** 2))  # speech at about -20 dBFS RMS
    mix = music * (1 - 0.7 * duck) + fx * (1 - 0.5 * duck) + voice

    raw = BUILD / "soundtrack.f32"
    raw.write_bytes(mix.T.astype("<f4").tobytes())
    log = ffmpeg_run("-f", "f32le", "-ar", str(SR), "-ac", "2", "-i", str(raw),
                     "-af", "loudnorm=print_format=json", "-f", "null", "-").stderr.decode()
    return raw, float(json.loads(log[log.rindex("{"):log.rindex("}") + 1])["input_i"])


def render_video(browser, base):
    ctx = browser.new_context(viewport={"width": 1920, "height": 1080}, device_scale_factor=1)
    page = ctx.new_page()
    page.goto(base + "/marketing/video/scene.html", wait_until="load")
    page.wait_for_function("() => window.ready === true")
    sound, loudness = make_soundtrack(page.evaluate("S"))
    ffmpeg = subprocess.Popen([
        imageio_ffmpeg.get_ffmpeg_exe(), "-y", "-loglevel", "error",
        "-f", "image2pipe", "-framerate", str(FPS), "-i", "-",
        "-f", "f32le", "-ar", str(SR), "-ac", "2", "-i", str(sound),
        "-c:v", "libx264", "-preset", "slow", "-crf", "20", "-profile:v", "high",
        "-pix_fmt", "yuv420p", "-r", str(FPS),
        # to -16 LUFS, with a limiter keeping the true peak under -1 dBTP
        "-af", "volume=%.2fdB,alimiter=limit=0.75:level=false" % (-16 - loudness),
        "-c:a", "aac", "-b:a", "192k", "-ar", str(SR), "-ac", "2",
        "-movflags", "+faststart", str(OUT_MP4),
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
    if "video" in only:
        ensure_narration()  # before anything else: never render a silent video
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
