# chiron-project — Incident Copilot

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

There is no authentication, and incidents are kept in memory (lost when the
pod restarts).

## Configuration

All environment variables are optional.

| Variable | Default | Used for |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | HTTP listen address |
| `PROMETHEUS_URL` | — | Prometheus collector (in cluster: `http://kube-prometheus-stack-prometheus.monitoring.svc:9090`) |
| `LOKI_URL` | — | Loki collector (in cluster: `http://loki.logging.svc:3100`) |
| `ANTHROPIC_API_KEY` | — | Claude summarizer. Without it the deterministic summarizer is used. Secret. |
| `LLM_MODEL` | — | Model id for the Claude summarizer |
| `REPORT_LANGUAGE` | — | Language of the LLM-generated reports |
| `SLACK_WEBHOOK_URL` | — | Slack notifier. Secret. |
| `PUBLIC_URL` | — | Base URL used in links to the Copilot UI |

Secrets are never logged nor returned by the API. With nothing set, the
Copilot runs with the deterministic summarizer and the log notifier.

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
- Reference implementations: `internal/store/memory`,
  `internal/summarizer/deterministic`, `internal/notifier/lognotifier`.
- `testdata/alertmanager`: example firing/resolved payloads.

## Running

```sh
make test             # go test ./...
make copilot-deploy   # build image, kind load, apply deploy/copilot (KIND_CLUSTER=copilot-demo)
```

`make copilot-deploy` also creates the optional Secret
`copilot/incident-copilot-secrets` from `ANTHROPIC_API_KEY` and
`SLACK_WEBHOOK_URL` when they are set in your environment.

Try it locally:

```sh
go run ./cmd/copilot
curl -XPOST --data-binary @testdata/alertmanager/firing.json localhost:8080/webhook/alertmanager
curl -XPOST --data-binary @testdata/alertmanager/resolved.json localhost:8080/webhook/alertmanager
curl localhost:8080/api/incidents
```
