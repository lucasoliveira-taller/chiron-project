# Script: "From on-call chaos to context"

30 s, 1920x1080, 30 fps. Silent: every beat is carried by on-screen text.
Times match `S` and `CAPTIONS` in `scene.html`.

| Time | Picture | Caption |
|---|---|---|
| 0–4 s | The SRE at their desk, coffee steaming, green graph. The graph turns red, the first alerts slide in, small flames appear. | "Everything was fine." → "Until it wasn’t." |
| 4–9 s | Twelve windows pile up (dashboards, `kubectl`, Loki, deploy history, runbook). The alert column grows to six. Flames at full height. | "One incident. A dozen tabs. Where do you start?" |
| 9–14 s | The windows fold into one panel: Metrics, Logs and Pod events lanes built from the real 5xx scenario, ending in a cause marked **hypothesis**. | "Metrics. Logs. Pod events. One investigation." |
| 14–19.5 s | **Recorded demo**: real capture of the site replay (`site/`, scenario "5xx spike on checkout"). Trigger, evidence, triage. The probable cause is highlighted with "Probable cause: a hypothesis to check". | "AI-assisted triage." |
| 19.5–21.5 s | **Human step**: the SRE types `make chaos-reset` in the on-call terminal. Only then do the flames go out and the alerts turn RESOLVED. | "You make the call." |
| 21.5–26.5 s | **Recorded demo**: Resolve in the replay, the postmortem draft appears, labelled "A draft for the team to review". The captured sentence "The service recovered without intervention." is boxed in red, linked to a note outside the browser frame: "EDITOR’S NOTE — Review draft: recovery followed a human action." (38 px, steady 23.6–26.3 s) The captured text itself is unchanged. | "A postmortem draft when it’s over." |
| 26.5–30 s | Closing: calm SRE, green screen. Incident Copilot, "— less digging, more context.", `lucasoliveira-taller.github.io/incident-copilot/`, "Built with Chiron". | — |

The recorded demo is on screen for about 10 s and the closing for about 3.5 s (fully shown from 26.95 s).

Wording rules: causes are always "probable" or "hypothesis", and the postmortem
is always a "draft". The fix is a human action; the product never fixes,
rolls back or guarantees anything.
