KIND_CLUSTER ?= copilot-demo
COPILOT_IMAGE ?= incident-copilot:dev

.PHONY: test copilot-image copilot-secret copilot-deploy

test:
	go test ./...

copilot-image:
	docker build -t $(COPILOT_IMAGE) .

# Creates/updates the optional Secret from ANTHROPIC_API_KEY and
# SLACK_WEBHOOK_URL in your environment; does nothing when neither is set.
copilot-secret:
	@kubectl get namespace copilot >/dev/null 2>&1 || kubectl create namespace copilot
	@set --; \
	if [ -n "$$ANTHROPIC_API_KEY" ]; then set -- "$$@" "--from-literal=ANTHROPIC_API_KEY=$$ANTHROPIC_API_KEY"; fi; \
	if [ -n "$$SLACK_WEBHOOK_URL" ]; then set -- "$$@" "--from-literal=SLACK_WEBHOOK_URL=$$SLACK_WEBHOOK_URL"; fi; \
	if [ $$# -gt 0 ]; then \
		kubectl -n copilot create secret generic incident-copilot-secrets "$$@" --dry-run=client -o yaml | kubectl apply -f - >/dev/null && echo "secret incident-copilot-secrets updated"; \
	else echo "no ANTHROPIC_API_KEY/SLACK_WEBHOOK_URL set: skipping secret"; fi

copilot-deploy: copilot-image copilot-secret
	kind load docker-image $(COPILOT_IMAGE) --name $(KIND_CLUSTER)
	kubectl apply -f deploy/copilot/copilot.yaml
	kubectl -n copilot rollout restart deployment/incident-copilot
	kubectl -n copilot rollout status deployment/incident-copilot --timeout=120s
