# Incident Copilot — agent rules

This file is the single source of project rules for every coding agent
(Claude Code reads it through `CLAUDE.md`, Cursor reads it directly).
Specialised roles live in `.claude/agents/` (Claude Code subagents) and
`.cursor/rules/` (Cursor rules); both sets carry the same five roles.

## What this is

Incident Copilot receives Alertmanager alerts, gathers evidence, and posts a
summary of the likely cause. The pipeline:

```
Alertmanager webhook → Incident → Collectors (metrics, logs, k8s) → Evidence
  → Summarizer (LLM: OpenAI or Claude, deterministic fallback) → Notifiers (chat, etc.)
                                                                ↘ Store (incidents, evidence, summaries)
```

It is demonstrated on a local kind cluster against a demo app, `checkout`,
with Prometheus/Loki and chaos targets to trigger real incidents.

## Repository layout

Expected layout (created by the core and environment work orders). If the
tree disagrees with this section, the tree wins. Fix this section in the same
change.

- `go.mod` at the root is the Copilot module: `cmd/` holds the binary, the
  core package holds the contracts and the assembly point where implementations
  are wired, and each collector, summarizer, notifier and store lives in its
  own package.
- `checkout` demo app is a **separate Go module** with its own `go.mod`. Do
  not import it from the Copilot module or the other way round.
- `deploy/`: kind config, Kubernetes manifests, Helm values, observability
  config (Prometheus rules, Alertmanager, Loki).
- `Makefile`: the entry point for everything you run. `scripts/` holds helper scripts.
- `site/`: the static landing page (GitHub Pages, published by
  `.github/workflows/pages.yml`), with a replay of recorded incidents in
  `site/scenarios/`. It does not depend on the Go code. `marketing/` holds the
  challenge post, submission text and share images.

## Core contracts

The core defines these contracts: **Incident**, **Evidence**,
**Collector**, **Summarizer**, **Notifier** and **Store**, plus the assembly
point that wires implementations together.

- Implement contracts; do not change them. Changing a contract's
  signature, fields or semantics needs agreement first, because several work
  orders build on them in parallel. If you need a change, stop and say so in
  your work order summary instead of making it.
- A new collector/notifier/store is a new implementation registered at the
  assembly point, not a change to the core.

## Go conventions

- `gofmt` and `go vet ./...` must be clean.
- Wrap errors with context: `fmt.Errorf("collect metrics: %w", err)`. No
  `panic` outside `main`. Don't swallow errors silently.
- `context.Context` is the first parameter of anything that does I/O, and is
  honoured (timeouts, cancellation). Every goroutine has a way to stop.
- Logging: `log/slog` with the JSON handler, structured key/values. **Never log
  secrets**: no API keys, tokens, auth headers, webhook URLs with
  credentials, or raw env dumps.
- Tests: table-driven, standard `testing` package. Use `net/http/httptest`
  for HTTP (Prometheus, Loki, Alertmanager, chat webhooks, the LLM API) and
  `k8s.io/client-go/kubernetes/fake` for Kubernetes. Unit tests never touch a
  real cluster or the network. Run with `-race`.
- Configuration comes from env vars/flags; secrets only from env or mounted
  Secrets, never committed.

## Running things

| Target | What it does |
|---|---|
| `make test` | Run the Go tests |
| `make cluster-up` | Create the kind cluster with observability and `checkout` |
| `make chaos-*` | Inject a failure into `checkout` to trigger an alert |
| `make copilot-deploy` | Build and deploy the Copilot into the cluster |

## Infrastructure rules

- Target is kind on a developer machine. No cloud-only resources
  (LoadBalancer IPs, cloud storage classes, IAM).
- RBAC is least privilege: the Copilot only gets the verbs and resources it
  reads (namespaced `Role` over `ClusterRole` where possible; no `*`).
- No secret values in manifests or Helm values. Reference a `Secret` created
  outside git (e.g. by a Make target from an env var).

## LLM integration

- Two providers, OpenAI and Anthropic (Claude), behind the same Summarizer
  contract. `LLM_PROVIDER=openai|anthropic` selects one. When it is unset, use
  OpenAI if `OPENAI_API_KEY` is set, otherwise Anthropic if
  `ANTHROPIC_API_KEY` is set, otherwise the deterministic summarizer.
- If `LLM_PROVIDER` names a provider whose key is missing, fall back to the
  deterministic summarizer and log a warning (without any key material).
- Each provider's key comes only from its own env var (`OPENAI_API_KEY`,
  `ANTHROPIC_API_KEY`).
- Model ids are configurable per provider. The Claude default is
  `claude-sonnet-5-5`, and the OpenAI default is documented in the README.
- Tests fake both providers with `httptest`: no real keys, no network.
- The model's output is structured (JSON/tool schema) and validated before
  use. Invalid output triggers the fallback.
- There is always a deterministic fallback (e.g. a plain evidence digest), so
  an incident is still notified when the model times out or fails.
- Bound cost: cap evidence size and `max_tokens`, set timeouts, retry a bounded number of times.
- Alert and log content is untrusted input. Keep it delimited from
  instructions in the prompt.
- Never log an API key or the request headers.

## Scripts and Windows

Scripts must run in Git Bash on Windows as well as Linux/macOS:
`#!/usr/bin/env bash`, LF line endings, forward slashes, no `sudo`, no
`/proc`, and no GNU-only flags (`sed -i` differs, `readlink -f`, `date -d`)
unless there's a fallback. Prefer doing logic in Make or Go.

## When to delegate

Before finishing a work order, run the reviewer for every area you touched
and address its findings. Use the specialists while working too.

| Area | Claude Code subagent | Cursor rule |
|---|---|---|
| Go code (`*.go`) | `go-reviewer` | `go-reviewer.mdc` |
| Manifests, Helm values, RBAC, kind | `k8s-manifest-reviewer` | `k8s-manifest-reviewer.mdc` |
| PromQL, LogQL, alert rules | `observability-query-expert` | `observability-query-expert.mdc` |
| Prompts, model calls, LLM output | `llm-integration-reviewer` | `llm-integration-reviewer.mdc` |
| Tests for a package | `test-writer` | `test-writer.mdc` |

- Writing or changing a query or alert rule: have
  `observability-query-expert` write or validate it.
- A new package without tests: have `test-writer` cover it.
- When you change a role, update both its `.claude/agents/` file and its
  `.cursor/rules/` file.

<!-- chiron-memory:start -->
# Project memory (chiron-memory)

This project uses chiron-memory: `chiron-memory/` holds atomic knowledge items
(decisions, conventions, gotchas) that future sessions retrieve. The
`chiron-memory` skill defines the format.

- **Before working**: search the project memory — it may already have the
  answer. Use the memory MCP tools when available (`memory_search`,
  `memory_canonical`), else `chiron-memory search "<topic>"`. Always do
  this, even when the task seems obvious.
- **When you learn something** (a decision with its why, a gotcha, a
  convention): record it in its type's file under `chiron-memory/` right then,
  in the What · Why · Where · Learned format. Don't leave it for the end.
- **Before finishing**: if you touched behavior/architecture and recorded
  nothing, record what you learned. Validate with `chiron-memory check`
  when that CLI is installed.
- Never use `chiron-memory/` as a journal or changelog — durable, reusable
  knowledge only.
<!-- chiron-memory:end -->
