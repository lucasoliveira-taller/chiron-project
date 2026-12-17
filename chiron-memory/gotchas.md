# gotcha

A non-obvious pitfall or trap, learned the hard way.

## Distroless image needs a numeric USER for runAsNonRoot

What: The Copilot image sets `USER 65532:65532` instead of distroless's `nonroot` · Why: with `runAsNonRoot: true` the kubelet cannot verify a named user and the pod fails with CreateContainerConfigError · Where: Dockerfile, deploy/copilot/copilot.yaml · Learned: any image run with runAsNonRoot must declare a numeric uid

## Newer Kubernetes events leave LastTimestamp and Count empty

What: Events written via `events.k8s.io/v1` (newer kubelets/controllers) keep the last occurrence in `Series.LastObservedTime` and the repetitions in `Series.Count`; `EventTime` is the first occurrence · Why: filtering a window on `EventTime` drops an event that started earlier and is still repeating, and reports "seen 1 times" · Where: internal/collector/k8s (`eventTime`) · Learned: read `LastTimestamp`, then `Series.LastObservedTime`, then `EventTime`
