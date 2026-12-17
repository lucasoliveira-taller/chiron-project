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
| `LLM_PROVIDER` | — | `openai` or `anthropic`. Unset: OpenAI if `OPENAI_API_KEY` is set, else Claude if `ANTHROPIC_API_KEY` is set, else the deterministic summarizer. A provider without its key falls back to the deterministic summarizer. |
| `OPENAI_API_KEY` | — | OpenAI summarizer. Secret. |
| `ANTHROPIC_API_KEY` | — | Claude summarizer. Secret. |
| `LLM_MODEL` | — | Model id of the chosen provider (defaults: OpenAI `gpt-5.4-mini`, Claude `claude-sonnet-5-5`) |
| `REPORT_LANGUAGE` | — | Language of the LLM-generated reports |
| `SLACK_WEBHOOK_URL` | — | Slack notifier (incoming webhook, Block Kit); registered only when set. A failed post is retried once and recorded on the incident. Secret. |
| `PUBLIC_URL` | — | Base URL of the links in Slack messages (`PUBLIC_URL/incidents/{id}`); the manifest sets `http://localhost:8080` for `make copilot-ui` |

Secrets are never logged nor returned by the API. With nothing set, the
Copilot runs with the deterministic summarizer and the log notifier.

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
- Collectors: `internal/collector/prometheus`, `internal/collector/loki`, `internal/collector/k8s`.
- Reference implementations: `internal/store/memory`,
  `internal/summarizer/deterministic`, `internal/notifier/lognotifier`.
- `testdata/alertmanager`: example firing/resolved payloads.

## Running

```sh
make test             # go test ./...
make copilot-deploy   # build image, kind load, apply deploy/copilot (KIND_CLUSTER=copilot-demo)
make copilot-ui       # port-forward the UI to http://localhost:8080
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

## Website

Landing page com um replay interativo de incidentes gravados: https://lucasoliveira-taller.github.io/chiron-project/

O site é estático, fica em `site/` e é publicado pelo workflow `.github/workflows/pages.yml` a cada push na `main` que mude `site/**`. Para ligar uma única vez: **Settings → Pages → Source: GitHub Actions**. Para ver localmente, sirva a raiz do repositório (por exemplo `python -m http.server`) e abra `/site/`. O kit de divulgação (post, texto da submissão e imagens) está em `marketing/`; `bash marketing/render-images.sh` regenera os PNG a partir das fontes SVG/HTML.

## Ambiente de demo (kind)

Um cluster kind local, `copilot-demo`, com observabilidade completa e um app que falha sob demanda, para gerar incidentes reais para o Incident Copilot.

| Namespace    | O que roda |
|--------------|------------|
| `monitoring` | kube-prometheus-stack: Prometheus, Alertmanager, Grafana, kube-state-metrics, node-exporter |
| `logging`    | Loki em modo monolítico (single binary) e Grafana Alloy coletando os logs de todos os pods |
| `demo`       | `checkout` (app Go, módulo em `demo/checkout`) e `loadgen` (tráfego contínuo leve) |

### Pré-requisitos

- **Docker** rodando (Docker Desktop no Windows/macOS), com uns 4 GB de memória livres para o cluster.
- **kind**, **kubectl**, **helm** (3.8+) e **make** no `PATH`.
- No Windows, rode tudo no **Git Bash**. Para instalar as ferramentas:
  `winget install Kubernetes.kind Kubernetes.kubectl Helm.Helm ezwinports.make`
- No macOS: `brew install kind kubectl helm` (o `make` vem com as Command Line Tools).

Se faltar `docker`, `kind`, `kubectl` ou `helm`, o `make cluster-up` para logo no início e diz qual.

### Uso

```bash
make cluster-up     # cria o cluster e instala tudo (idempotente: pode rodar de novo)
make cluster-down   # apaga o cluster
```

A primeira subida leva alguns minutos (download de imagens). No fim, o script imprime os comandos de `port-forward` para Grafana (`:3000`), Prometheus (`:9090`) e Alertmanager (`:9093`), O login do Grafana é `admin` / `copilot-demo`.

### Falhas sob demanda

| Comando              | O que faz no `checkout`                          | Alerta esperado (em ~1–3 min) |
|----------------------|--------------------------------------------------|-------------------------------|
| `make chaos-errors`  | 50% das requisições respondem 5xx por 10 min      | `CheckoutHighErrorRate` (critical) |
| `make chaos-latency` | +1500 ms em cada requisição por 10 min            | `CheckoutHighLatencyP95` (warning) |
| `make chaos-oom`     | vaza memória até o pod ser OOMKilled (limite 64Mi) | `PodRestarting` (critical) |
| `make chaos-reset`   | desliga erros e latência                          | os alertas acima vão para resolved |

`PodRestarting` resolve sozinho cerca de 5 minutos depois do último restart. Regras em `deploy/monitoring/alerts.yaml`.

O Alertmanager agrupa por `alertname` e `namespace` (`group_wait` 10s) e envia todos os alertas, com `send_resolved: true`, ao webhook do Copilot. Enquanto o Copilot não está instalado, as entregas falham e aparecem nos logs do Alertmanager, que segue funcionando.

### Logs

O `checkout` escreve JSON no stdout (`level`, `msg`, `code`, `duration_ms`). O Alloy envia os logs ao Loki com os labels `namespace`, `pod`, `container` e `app`. No Grafana Explore (datasource **Loki**):

```logql
{namespace="demo", app="checkout"} | json | level="ERROR"
```

### Endereços internos (contrato com o Copilot)

| Serviço | URL dentro do cluster |
|---------|-----------------------|
| Prometheus | `http://kube-prometheus-stack-prometheus.monitoring.svc:9090` |
| Loki | `http://loki.logging.svc:3100` |
| Webhook do Copilot (destino do Alertmanager) | `http://incident-copilot.copilot.svc:8080/webhook/alertmanager` |

Para testar de dentro do cluster:

```bash
kubectl --context kind-copilot-demo run curl --rm -it --restart=Never --image=curlimages/curl:8.11.1 -- \
  curl -s http://kube-prometheus-stack-prometheus.monitoring.svc:9090/-/ready http://loki.logging.svc:3100/ready
```
