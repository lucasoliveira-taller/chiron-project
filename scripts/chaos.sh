#!/usr/bin/env bash
# Injects or clears a failure in the checkout app: chaos.sh errors|latency|oom|reset
# The request is sent from inside the loadgen pod, so no port-forward is needed.
set -euo pipefail
export MSYS_NO_PATHCONV=1 # Git Bash: do not rewrite /paths in arguments into Windows paths

case "${1:-}" in
  errors)  path="/chaos/errors?rate=0.5&duration=10m" ;;
  latency) path="/chaos/latency?ms=1500&duration=10m" ;;
  oom)     path="/chaos/oom" ;;
  reset)   path="/chaos/reset" ;;
  *) echo "uso: $0 errors|latency|oom|reset" >&2; exit 2 ;;
esac

kubectl --context kind-copilot-demo -n demo exec deploy/loadgen -- \
  curl -sS --fail-with-body -X POST "http://checkout:8080$path"
