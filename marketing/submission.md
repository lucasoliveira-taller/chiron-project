# Incident Copilot: Chiron Challenge submission

**Try it:** https://lucasoliveira-taller.github.io/incident-copilot/ (recorded replay, runs in the browser)
**Repository:** https://github.com/lucasoliveira-taller/incident-copilot

## Problem

When an alert fires, the on-call engineer gets a one-line message ("High 5xx rate on checkout") and has to work out the rest alone: open Prometheus for the graph, Loki for the errors and `kubectl` for restarts and rollouts, then stitch a timeline together by hand. After the incident, someone rebuilds the same timeline again to write the postmortem.

## Solution

Incident Copilot receives the Alertmanager alert, gathers the evidence itself and posts a triage with the summary, the probable cause and a timeline. When the incident resolves, it writes a postmortem draft in Markdown. The result shows up in a web UI and in Slack.

## How it works

1. **Alertmanager** sends its webhook to the Copilot (Go), which opens one incident per alert group.
2. **Collectors run in parallel** and gather evidence:
   - Prometheus: the alert's series over the incident window
   - Loki: error logs
   - Kubernetes: events, pod status, OOMKilled containers, recent rollouts
3. **An LLM**, OpenAI or Claude depending on `LLM_PROVIDER`, writes the triage when the incident opens and the postmortem draft when it resolves. Without an API key, a deterministic summarizer takes over, so an incident is always reported.
4. **Delivery:** the incident, its evidence and both analyses appear in the web UI and in Slack.

The demo runs on a local kind cluster against a small `checkout` app with failures you can inject: a 5xx spike, extra latency, or a memory leak that gets the pod OOMKilled.

## How Chiron was used

- The project was planned in Chiron as a milestone of work orders: the kind environment, the core, three collectors, LLM analysis, UI and Slack, the demo, the agent subagents, and the landing page.
- Coding agents (Claude Code) executed the work orders in parallel, each on its own branch, using subagents defined in the repository itself (`.claude/agents` and `.cursor/rules`).
- Chiron's architect reviewed each delivery against the work order's acceptance criteria.

## Tech stack

- Go (Copilot and the `checkout` demo app)
- Alertmanager, Prometheus (kube-prometheus-stack), Loki, Grafana Alloy
- Kubernetes on kind
- OpenAI or Anthropic Claude for the analyses, with a deterministic fallback
- Slack and a web UI for delivery
- Landing page: static HTML, CSS and JavaScript on GitHub Pages

## How to run

The landing page needs nothing: open https://lucasoliveira-taller.github.io/incident-copilot/ and press **Trigger an incident**. It replays scenarios recorded from the local demo.

To run the real thing you need Docker, kind, kubectl, helm and make (Git Bash on Windows):

```bash
make cluster-up      # kind + kube-prometheus-stack + Loki + Alloy + checkout
make chaos-errors    # ~50% of checkout requests return 5xx
make chaos-latency   # +1500 ms per request
make chaos-oom       # checkout leaks memory until it is OOMKilled
make chaos-reset     # back to normal; the alerts resolve
```

## Links

- Landing page and replay: https://lucasoliveira-taller.github.io/incident-copilot/
- Repository: https://github.com/lucasoliveira-taller/incident-copilot
- Vote: https://challenge.taller.ai/projects
