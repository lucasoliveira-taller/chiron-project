# Incident Copilot

Incident Copilot receives Alertmanager alerts, turns each alert group into an
incident, gathers evidence (Prometheus, Loki, Kubernetes), analyses it and
notifies. It runs inside the demo kind cluster.

```
Alertmanager ─POST /webhook/alertmanager─▶ lifecycle (one incident per groupKey)
   firing  → open/update ─┐                      resolved → close
                          ▼                                 ▼
        collectors in parallel (10 s each), window [start − 15 min, now | end]
                          ▼
        summarizer (triage | postmortem) ── fails? ─▶ deterministic fallback
                          ▼
        notifiers (log, …)   — every stage failure is recorded on the incident
```

## HTTP API

| Route | Description |
|---|---|
| `POST /webhook/alertmanager` | Alertmanager webhook payload v4. `202` with `{"incidentId": …}`; `400` on an invalid payload. The pipeline runs in the background. |
| `GET /healthz` | `200` `{"status":"ok"}` |
| `GET /api/incidents` | Incidents as JSON, most recently started first. |
| `GET /api/incidents/{id}` | One incident; `404` if unknown. |
| `GET /` | Web UI: incident list, refreshed every 10 s. |
| `GET /incidents/{id}` | Web UI: alerts, triage, timeline, evidence, postmortem, errors. |
| `GET /incidents/{id}/postmortem.md` | Postmortem as Markdown; `404` until the incident resolves. |

There is no authentication, and incidents are kept in memory (lost when the
pod restarts).

## Configuration

All environment variables are optional.

| Variable | Default | Used for |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | HTTP listen address |
| `PROMETHEUS_URL` | — | Prometheus collector (in cluster: `http://kube-prometheus-stack-prometheus.monitoring.svc:9090`) |
| `LOKI_URL` | — | Loki collector (in cluster: `http://loki.logging.svc:3100`) |
| `KUBECONFIG` | — | Kubernetes collector outside a cluster. In a pod the in-cluster ServiceAccount is used instead. |
| `LLM_PROVIDER` | — | `openai` or `anthropic`. Unset: OpenAI if `OPENAI_API_KEY` is set, else Claude if `ANTHROPIC_API_KEY` is set, else the deterministic summarizer. Set without its key (or to another value): deterministic summarizer and a warning in the log. |
| `OPENAI_API_KEY` | — | Key of the OpenAI summarizer. Secret. |
| `ANTHROPIC_API_KEY` | — | Key of the Claude summarizer. Secret. |
| `LLM_MODEL` | `gpt-5.4-mini` (OpenAI), `claude-sonnet-5-5` (Claude) | Model id for the chosen provider |
| `REPORT_LANGUAGE` | `English` | Language of the LLM-generated reports (any language name, e.g. `Portuguese`) |
| `SLACK_WEBHOOK_URL` | — | Slack notifier (incoming webhook, Block Kit); registered only when set. A failed post is retried once and recorded on the incident. Secret. |
| `PUBLIC_URL` | — | Base URL of the links in Slack messages (`PUBLIC_URL/incidents/{id}`); the manifest sets `http://localhost:8080` for `make copilot-ui` |

Secrets are never logged nor returned by the API. With nothing set, the
Copilot runs with the deterministic summarizer and the log notifier.

### LLM analysis

The LLM summarizer (`internal/summarizer/llm`) uses the official Go SDKs,
`github.com/openai/openai-go/v4` (Chat Completions with a strict JSON schema)
and `github.com/anthropics/anthropic-sdk-go` (Messages with a JSON schema output
format). The prompt, validation and truncation are shared; only the API call
differs. The OpenAI default, `gpt-5.4-mini`, is a current low-cost model with
structured outputs; `claude-sonnet-5-5` balances cost and quality on Claude.

- **Triage** (incident opens): what is happening, observed impact, probable
  cause with a confidence level (low/medium/high) and 3–5 next steps with
  kubectl, PromQL or LogQL commands.
- **Postmortem** (incident resolves): Markdown with Summary, Impact, Timeline,
  Probable root cause, Detection, Mitigation, Action items and Evidence
  consulted, with headings in `REPORT_LANGUAGE`.
- The model sees only the alerts and the evidence summaries (never
  `Evidence.Data`), delimited as JSON inside `<alerts>`/`<evidence>` tags and
  capped after JSON escaping: the `<evidence>` array at 24 KB (4 KB per
  summary, 1 KB per title) and the `<alerts>` array at 12 KB (20 alerts, 1 KB
  per label or annotation value). Items that do not fit are left out and
  counted in the prompt. Timeline events are kept only when their source and
  exact timestamp match an alert or an evidence item inside the incident
  window; other events are discarded.
- The answer must be one JSON object matching the schema, with nothing after
  it: every field present, of the right type, no extra fields, no `null` and
  no blank strings (except in timeline events, which are then discarded), and
  3–5 next steps (more are cut to 5). An invalid answer is
  retried once; a second invalid answer, an HTTP error or the 60 s timeout per
  call makes the Copilot use the deterministic summarizer (`"llm": false`) and
  records the error on the incident. Output is capped at 4096 tokens.
- Each call logs provider, model, input/output tokens and latency; never the
  key, the request headers, the prompt or the model's answer.

### Kubernetes collector

Registered when the Copilot runs in a cluster or `KUBECONFIG` loads; otherwise
it logs `kubernetes collector disabled` and the service starts without it. For
each `namespace` label of the alerts it reports:

- Warning events whose last occurrence is in the window (at most 20, newest first);
- the state of the pods named by the `pod` label, or whose `app` label equals
  the `service` label: restarts, waiting reason, current and previous
  termination (reason, exit code, time), for init and regular containers;
- Deployment rollouts: a ReplicaSet owned by a Deployment and created in the window.

Summaries use UTC times and are capped at 4 KB. A denied or failed API call is
recorded as a pipeline error and the other collectors are unaffected.

Limitation: a rollout is only seen when it creates a new ReplicaSet. A rollback
(or re-applying an earlier pod template) reuses an existing ReplicaSet and only
bumps its revision annotation; the API keeps no time for that change, so it is
not reported, and the current revision is not taken as proof of a change in
the window.

## Code layout

- `cmd/copilot`: the binary.
- `internal/core`: domain model and contracts (`Incident`, `Evidence`,
  `Collector`, `Summarizer`, `Notifier`, `Store`), the Alertmanager payload,
  and the `Service` (lifecycle and pipeline). Read `internal/core/domain.go`
  before implementing a contract.
- `internal/app`: configuration and the single assembly point (`app.New`)
  where collectors, the summarizer and notifiers are registered and extra
  HTTP routes are added to `App.Mux`.
- `internal/server`: HTTP handlers.
- `internal/ui`: server-rendered web UI, templates embedded in the binary.
- `internal/notifier/slack`: Slack incoming-webhook notifier.
- Collectors: `internal/collector/prometheus`, `internal/collector/loki`,
  `internal/collector/k8s`.
- Reference implementations: `internal/store/memory`,
  `internal/summarizer/deterministic`, `internal/notifier/lognotifier`.
- `internal/summarizer/llm`: the OpenAI/Claude summarizer.
- `testdata/alertmanager`: example firing/resolved payloads.

The module needs Go 1.26 or newer (required by `openai-go/v4`); the image
builds with `golang:1.27`.

## Running

```sh
make test             # go test ./...
make copilot-deploy   # build image, kind load, apply deploy/copilot (KIND_CLUSTER=copilot-demo)
make copilot-ui       # port-forward the UI to http://localhost:8080
```

`make copilot-deploy` also creates the optional Secret
`copilot/incident-copilot-secrets` from `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`
and `SLACK_WEBHOOK_URL` when they are set in your environment. The Secret is
replaced each time, so it holds only the variables set in that shell. To pick
the provider or model in the cluster, set `LLM_PROVIDER`/`LLM_MODEL` in
`deploy/copilot/copilot.yaml`; `LLM_MODEL` applies to the selected provider.

Try it locally:

```sh
go run ./cmd/copilot
curl -XPOST --data-binary @testdata/alertmanager/firing.json localhost:8080/webhook/alertmanager
curl -XPOST --data-binary @testdata/alertmanager/resolved.json localhost:8080/webhook/alertmanager
curl localhost:8080/api/incidents
```

## Website

Landing page with an interactive replay of recorded incidents: https://lucasoliveira-taller.github.io/incident-copilot/

The site is static, lives in `site/` and is published by the `.github/workflows/pages.yml` workflow on every push to `main` that changes `site/**`. One-time setup: **Settings → Pages → Source: GitHub Actions**. To view it locally, serve the repository root (for example `python -m http.server`) and open `/site/`. The share kit (post, submission text and images) is in `marketing/`; `bash marketing/render-images.sh` regenerates the PNGs from their SVG/HTML sources.

## Demo environment (kind)

A local kind cluster, `copilot-demo`, with full observability and an app that fails on demand, to generate real incidents for Incident Copilot.

| Namespace    | What runs |
|--------------|------------|
| `monitoring` | kube-prometheus-stack: Prometheus, Alertmanager, Grafana, kube-state-metrics, node-exporter |
| `logging`    | Loki in monolithic mode (single binary) and Grafana Alloy collecting the logs of every pod |
| `demo`       | `checkout` (Go app, module in `demo/checkout`) and `loadgen` (light continuous traffic) |

### Prerequisites

- **Docker** running (Docker Desktop on Windows/macOS), with about 4 GB of free memory for the cluster.
- **kind**, **kubectl**, **helm** (3.8+) and **make** on the `PATH`.
- On Windows, run everything in **Git Bash**. To install the tools:
  `winget install Kubernetes.kind Kubernetes.kubectl Helm.Helm ezwinports.make`
- On macOS: `brew install kind kubectl helm` (`make` comes with the Command Line Tools).

If `docker`, `kind`, `kubectl` or `helm` is missing, `make cluster-up` stops right at the start and says which one.

### Usage

```bash
make cluster-up     # creates the cluster and installs everything (idempotent: safe to run again)
make cluster-down   # deletes the cluster
```

The first run takes a few minutes (image downloads). At the end, the script prints the `port-forward` commands for Grafana (`:3000`), Prometheus (`:9090`) and Alertmanager (`:9093`). The Grafana login is `admin` / `copilot-demo`.

### Failures on demand

| Command              | What it does to `checkout`                       | Expected alert (in ~1–3 min) |
|----------------------|--------------------------------------------------|-------------------------------|
| `make chaos-errors`  | 50% of requests return 5xx for 10 min             | `CheckoutHighErrorRate` (critical) |
| `make chaos-latency` | +1500 ms on every request for 10 min              | `CheckoutHighLatencyP95` (warning) |
| `make chaos-oom`     | leaks memory until the pod is OOMKilled (64Mi limit) | `PodRestarting` (critical) |
| `make chaos-reset`   | turns off errors and latency                      | the alerts above go to resolved |

`PodRestarting` resolves on its own about 5 minutes after the last restart. Rules in `deploy/monitoring/alerts.yaml`.

Alertmanager groups by `alertname` and `namespace` (`group_wait` 10s) and sends every alert, with `send_resolved: true`, to the Copilot webhook. While the Copilot is not installed, deliveries fail and show up in the Alertmanager logs; Alertmanager keeps working.

### Logs

`checkout` writes JSON to stdout (`level`, `msg`, `code`, `duration_ms`). Alloy ships the logs to Loki with the labels `namespace`, `pod`, `container` and `app`. In Grafana Explore (datasource **Loki**):

```logql
{namespace="demo", app="checkout"} | json | level="ERROR"
```

### In-cluster addresses (contract with the Copilot)

| Service | URL inside the cluster |
|---------|-----------------------|
| Prometheus | `http://kube-prometheus-stack-prometheus.monitoring.svc:9090` |
| Loki | `http://loki.logging.svc:3100` |
| Copilot webhook (Alertmanager receiver) | `http://incident-copilot.copilot.svc:8080/webhook/alertmanager` |

To test from inside the cluster:

```bash
kubectl --context kind-copilot-demo run curl --rm -it --restart=Never --image=curlimages/curl:8.11.1 -- \
  curl -s http://kube-prometheus-stack-prometheus.monitoring.svc:9090/-/ready http://loki.logging.svc:3100/ready
```
