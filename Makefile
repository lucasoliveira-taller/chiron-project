KIND_CLUSTER ?= copilot-demo
COPILOT_IMAGE ?= incident-copilot:dev

.PHONY: test copilot-image copilot-secret copilot-deploy copilot-ui
.PHONY: cluster-up cluster-down chaos-errors chaos-latency chaos-oom chaos-reset

test:
	go test ./...

copilot-image:
	docker build -t $(COPILOT_IMAGE) .

# Creates/updates the optional Secret from OPENAI_API_KEY, ANTHROPIC_API_KEY
# and SLACK_WEBHOOK_URL in your environment; does nothing when none is set.
copilot-secret:
	@kubectl get namespace copilot >/dev/null 2>&1 || kubectl create namespace copilot
	@set --; \
	if [ -n "$$OPENAI_API_KEY" ]; then set -- "$$@" "--from-literal=OPENAI_API_KEY=$$OPENAI_API_KEY"; fi; \
	if [ -n "$$ANTHROPIC_API_KEY" ]; then set -- "$$@" "--from-literal=ANTHROPIC_API_KEY=$$ANTHROPIC_API_KEY"; fi; \
	if [ -n "$$SLACK_WEBHOOK_URL" ]; then set -- "$$@" "--from-literal=SLACK_WEBHOOK_URL=$$SLACK_WEBHOOK_URL"; fi; \
	if [ $$# -gt 0 ]; then \
		kubectl -n copilot create secret generic incident-copilot-secrets "$$@" --dry-run=client -o yaml | kubectl apply -f - >/dev/null && echo "secret incident-copilot-secrets updated"; \
	else echo "no OPENAI_API_KEY/ANTHROPIC_API_KEY/SLACK_WEBHOOK_URL set: skipping secret"; fi

copilot-deploy: copilot-image copilot-secret
	kind load docker-image $(COPILOT_IMAGE) --name $(KIND_CLUSTER)
	kubectl apply -f deploy/copilot/copilot.yaml
	kubectl -n copilot rollout restart deployment/incident-copilot
	kubectl -n copilot rollout status deployment/incident-copilot --timeout=120s

# Opens the UI on http://localhost:8080 (Ctrl+C to stop).
copilot-ui:
	kubectl --context kind-$(KIND_CLUSTER) -n copilot port-forward service/incident-copilot 8080:8080

cluster-up:
	bash scripts/cluster-up.sh

cluster-down:
	bash scripts/cluster-down.sh

chaos-errors:
	bash scripts/chaos.sh errors

chaos-latency:
	bash scripts/chaos.sh latency

chaos-oom:
	bash scripts/chaos.sh oom

chaos-reset:
	bash scripts/chaos.sh reset
