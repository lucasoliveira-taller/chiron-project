# gotcha

A non-obvious pitfall or trap, learned the hard way.

## OSS Loki Helm chart moved to grafana-community

What: the open-source Loki chart is published as grafana-community/loki (repo https://grafana-community.github.io/helm-charts, versions 2x.y); grafana/loki now targets Grafana Enterprise Logs. In it, single-binary mode is `deploymentMode: Monolithic`, `singleBinary.replicas` defaults to 0 and read/write/backend default to 3, which the chart refuses next to a monolith · Why: copying an old grafana/loki SingleBinary values file gives a chart that will not install or a Loki without a pod · Where: deploy/logging/loki-values.yaml, scripts/cluster-up.sh · Learned: read the pinned chart's values.yaml and templates/validate.yaml before writing values, not blog examples

## kube-prometheus-stack Grafana password rotates on every upgrade

What: without `grafana.adminPassword`, the Grafana subchart (kube-prometheus-stack 96.x) generates a new admin password on every `helm upgrade`, changing the secret checksum and restarting Grafana · Why: re-running `make cluster-up` would log everyone out of Grafana mid-demo and invalidate the printed password · Where: deploy/monitoring/kube-prometheus-stack-values.yaml (fixed to copilot-demo for the local cluster)

## Distroless image needs a numeric USER for runAsNonRoot

What: The Copilot image sets `USER 65532:65532` instead of distroless's `nonroot` · Why: with `runAsNonRoot: true` the kubelet cannot verify a named user and the pod fails with CreateContainerConfigError · Where: Dockerfile, deploy/copilot/copilot.yaml · Learned: any image run with runAsNonRoot must declare a numeric uid

## generatorURL g0.expr includes the alert threshold

What: the Prometheus collector replays the alert's `g0.expr` exactly as is (only the ends trimmed), and rule expressions end in a comparison (`> 0.1`, `... > 0 or ... > 0`), so query_range returns only the points where the condition held; "start"/"started rising" are then the first point over the threshold, and an empty result can mean the condition never held · Why: stripping the threshold needs a real PromQL parser (a regex/scanner rewrite was rejected in review for silently changing composite expressions), and collapsing whitespace altered label values/regexes · Where: internal/collector/prometheus/prometheus.go, deploy/monitoring/alerts.yaml · Learned: to show the baseline, query the metric without the comparison (e.g. a dedicated annotation or a parser-based rewrite agreed first); never normalise whitespace inside a PromQL expression

## Slack text: escape only mrkdwn, and apply limits after escaping

What: in Slack payloads, untrusted text goes through `escapeClip` (escape `& < >`, then cut to the limit counted on the escaped result, between runes) only in `mrkdwn` fields/sections and the fallback `text`; the `plain_text` header is truncated but never escaped · Why: an unescaped `<!channel>` in an alert label or LLM output pings the whole channel, `plain_text` would show `&lt;` literally, and truncating before escaping lets `&` grow 5× past Slack's 3000/2000/150-character limits · Where: internal/notifier/slack/slack.go · Learned: count Block Kit limits on the final string, never on the raw input

## Decoding LLM JSON into Go structs is not validation

What: model output is checked by walking the decoded `any` against the same schema sent to the API (`validate` in internal/summarizer/llm) before the struct decode · Why: encoding/json accepts `null` for strings/slices, `[null]` elements and case-insensitive keys, so a struct-only decode let invalid answers through · Where: internal/summarizer/llm/llm.go · Learned: validate types, nulls and blanks on the generic value; and count prompt budgets on the serialized JSON, since escaping grows `<`, `>`, `&` and control characters to 6 bytes

## openai-go refuses plain-HTTP base URLs when an API key is set

What: OpenAI fakes use `httptest.NewTLSServer` with `option.WithHTTPClient(srv.Client())` · Why: the SDK errors "authenticated requests require HTTPS" against an `http://` httptest server · Where: internal/summarizer/llm/llm_test.go · Learned: fake the OpenAI API over TLS; openai-go/v4 also requires go 1.26 in go.mod

## Newer Kubernetes events leave LastTimestamp and Count empty

What: Events written via `events.k8s.io/v1` (newer kubelets/controllers) keep the last occurrence in `Series.LastObservedTime` and the repetitions in `Series.Count`; `EventTime` is the first occurrence · Why: filtering a window on `EventTime` drops an event that started earlier and is still repeating, and reports "seen 1 times" · Where: internal/collector/k8s (`eventTime`) · Learned: read `LastTimestamp`, then `Series.LastObservedTime`, then `EventTime`

## A clean auto-merge of internal/app can still not compile

What: after merging main, run `go vet ./... && go test ./...` even when git reports no conflict in `internal/app/app.go` · Why: parallel work orders all edit the single assembly point; git once merged it "cleanly" into a duplicated `ui` import and a `newSummarizer(cfg)` call whose signature had become `(cfg, log)`, so main itself did not build · Where: internal/app/app.go, internal/app/app_test.go (each component needs an app-level test, e.g. UI routes in TestHTTPErrors) · Learned: a merge is resolved when the build and tests pass, not when the markers are gone
