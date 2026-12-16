#!/usr/bin/env bash
# Deletes the kind cluster copilot-demo.
set -euo pipefail

if ! command -v kind >/dev/null 2>&1; then
  echo "Ferramenta ausente: kind" >&2
  exit 1
fi
kind delete cluster --name copilot-demo
