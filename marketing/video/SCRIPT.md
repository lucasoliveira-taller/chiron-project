# Script: "From on-call chaos to context"

29 s, 1920x1080, 30 fps. Silent: every beat is carried by on-screen text.
Times match `S` and `CAPTIONS` in `scene.html`.

| Time | Picture | Caption |
|---|---|---|
| 0–4 s | The SRE at their desk, coffee steaming, green graph. The graph turns red, the first alerts slide in, small flames appear. | "Everything was fine." → "Until it wasn’t." |
| 4–9 s | Twelve windows pile up (dashboards, `kubectl`, Loki, deploy history, runbook). The alert column grows to six. Flames at full height. | "One incident. A dozen tabs. Where do you start?" |
| 9–14 s | The windows fold into one panel: Metrics, Logs and Pod events lanes built from the real 5xx scenario, ending in a cause marked **hypothesis**. | "Metrics. Logs. Pod events. One investigation." |
| 14–19.5 s | **Recorded demo**: real capture of the site replay (`site/`, scenario "5xx spike on checkout"). Trigger, evidence, triage. The probable cause is highlighted with "Probable cause: a hypothesis to check". | "AI-assisted triage." |
| 19.5–21.5 s | **Human step**: the SRE types `make chaos-reset` in the on-call terminal. Only then do the flames go out and the alerts turn RESOLVED. | "You make the call." |
| 21.5–25 s | **Recorded demo**: Resolve in the replay, the postmortem draft appears, labelled "A draft for the team to review". | "A postmortem draft when it’s over." |
| 25–29 s | Closing: calm SRE, green screen. Incident Copilot, "— less digging, more context.", `lucasoliveira-taller.github.io/incident-copilot/`, "Built with Chiron". | — |

The recorded demo is on screen for about 9 s and the closing for 4 s.

Wording rules: causes are always "probable" or "hypothesis", and the postmortem
is always a "draft". The fix is a human action; the product never fixes,
rolls back or guarantees anything.
