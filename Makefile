.PHONY: cluster-up cluster-down chaos-errors chaos-latency chaos-oom chaos-reset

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
