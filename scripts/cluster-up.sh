#!/usr/bin/env bash
# Creates the kind cluster copilot-demo and installs the demo environment:
# kube-prometheus-stack, Loki, Alloy and the checkout app with its load generator.
# Safe to run again: every step is create-if-missing or upgrade --install / apply.
set -euo pipefail
export MSYS_NO_PATHCONV=1 # Git Bash: do not rewrite /paths in arguments into Windows paths
cd "$(dirname "$0")/.."

CLUSTER=copilot-demo
CTX="kind-$CLUSTER"
KPS_VERSION=96.2.2   # prometheus-community/kube-prometheus-stack
LOKI_VERSION=22.1.1  # grafana-community/loki (the OSS Loki chart moved off grafana/helm-charts)
ALLOY_VERSION=1.17.0 # grafana/alloy

for tool in docker kind kubectl helm; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "Ferramenta ausente: $tool. Instale-a (veja Pré-requisitos no README) e rode de novo." >&2
    exit 1
  fi
done
if ! docker info >/dev/null 2>&1; then
  echo "O Docker não está respondendo. Inicie o Docker Desktop (ou o daemon) e rode de novo." >&2
  exit 1
fi

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "==> Cluster $CLUSTER já existe"
else
  echo "==> Criando o cluster kind $CLUSTER"
  kind create cluster --name "$CLUSTER" --wait 120s
fi

echo "==> Repositórios Helm"
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts --force-update >/dev/null
helm repo add grafana https://grafana.github.io/helm-charts --force-update >/dev/null
helm repo add grafana-community https://grafana-community.github.io/helm-charts --force-update >/dev/null
helm repo update prometheus-community grafana grafana-community >/dev/null

echo "==> kube-prometheus-stack $KPS_VERSION (namespace monitoring)"
helm upgrade --install kube-prometheus-stack prometheus-community/kube-prometheus-stack \
  --kube-context "$CTX" --namespace monitoring --create-namespace \
  --version "$KPS_VERSION" -f deploy/monitoring/kube-prometheus-stack-values.yaml \
  --wait --timeout 10m

echo "==> Loki $LOKI_VERSION (namespace logging)"
helm upgrade --install loki grafana-community/loki \
  --kube-context "$CTX" --namespace logging --create-namespace \
  --version "$LOKI_VERSION" -f deploy/logging/loki-values.yaml \
  --wait --timeout 10m

echo "==> Alloy $ALLOY_VERSION (namespace logging)"
helm upgrade --install alloy grafana/alloy \
  --kube-context "$CTX" --namespace logging \
  --version "$ALLOY_VERSION" -f deploy/logging/alloy-values.yaml \
  --wait --timeout 5m

echo "==> Imagem do checkout"
docker build -t checkout:dev demo/checkout
kind load docker-image checkout:dev --name "$CLUSTER"

echo "==> App checkout, gerador de carga e regras de alerta"
kubectl --context "$CTX" apply -f deploy/demo/namespace.yaml
kubectl --context "$CTX" apply -f deploy/demo/
kubectl --context "$CTX" apply -f deploy/monitoring/alerts.yaml
kubectl --context "$CTX" -n demo rollout status deployment/checkout --timeout 3m
kubectl --context "$CTX" -n demo rollout status deployment/loadgen --timeout 3m

echo "==> Esperando os pods ficarem Ready"
for ns in monitoring logging demo; do
  # Completed Job pods (admission webhook setup) never become Ready: skip them.
  kubectl --context "$CTX" -n "$ns" wait pod --all --for=condition=Ready \
    --field-selector=status.phase!=Succeeded --timeout 5m
done

cat <<EOF

Ambiente pronto (contexto kubectl: $CTX).
  Grafana:      kubectl --context $CTX -n monitoring port-forward svc/kube-prometheus-stack-grafana 3000:80
                usuário admin, senha copilot-demo
  Prometheus:   kubectl --context $CTX -n monitoring port-forward svc/kube-prometheus-stack-prometheus 9090
  Alertmanager: kubectl --context $CTX -n monitoring port-forward svc/kube-prometheus-stack-alertmanager 9093
  Falhas:       make chaos-errors | chaos-latency | chaos-oom | chaos-reset
EOF
