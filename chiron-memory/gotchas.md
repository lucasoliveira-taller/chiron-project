# gotcha

A non-obvious pitfall or trap, learned the hard way.

## OSS Loki Helm chart moved to grafana-community

What: the open-source Loki chart is published as grafana-community/loki (repo https://grafana-community.github.io/helm-charts, versions 2x.y); grafana/loki now targets Grafana Enterprise Logs. In it, single-binary mode is `deploymentMode: Monolithic`, `singleBinary.replicas` defaults to 0 and read/write/backend default to 3, which the chart refuses next to a monolith · Why: copying an old grafana/loki SingleBinary values file gives a chart that will not install or a Loki without a pod · Where: deploy/logging/loki-values.yaml, scripts/cluster-up.sh · Learned: read the pinned chart's values.yaml and templates/validate.yaml before writing values, not blog examples

## kube-prometheus-stack Grafana password rotates on every upgrade

What: without `grafana.adminPassword`, the Grafana subchart (kube-prometheus-stack 96.x) generates a new admin password on every `helm upgrade`, changing the secret checksum and restarting Grafana · Why: re-running `make cluster-up` would log everyone out of Grafana mid-demo and invalidate the printed password · Where: deploy/monitoring/kube-prometheus-stack-values.yaml (fixed to copilot-demo for the local cluster)
## Distroless image needs a numeric USER for runAsNonRoot

What: The Copilot image sets `USER 65532:65532` instead of distroless's `nonroot` · Why: with `runAsNonRoot: true` the kubelet cannot verify a named user and the pod fails with CreateContainerConfigError · Where: Dockerfile, deploy/copilot/copilot.yaml · Learned: any image run with runAsNonRoot must declare a numeric uid

## Slack text: escape only mrkdwn, and apply limits after escaping

What: in Slack payloads, untrusted text goes through `escapeClip` (escape `& < >`, then cut to the limit counted on the escaped result, between runes) only in `mrkdwn` fields/sections and the fallback `text`; the `plain_text` header is truncated but never escaped · Why: an unescaped `<!channel>` in an alert label or LLM output pings the whole channel, `plain_text` would show `&lt;` literally, and truncating before escaping lets `&` grow 5× past Slack's 3000/2000/150-character limits · Where: internal/notifier/slack/slack.go · Learned: count Block Kit limits on the final string, never on the raw input
