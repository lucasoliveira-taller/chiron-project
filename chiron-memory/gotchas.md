# gotcha

A non-obvious pitfall or trap, learned the hard way.

## Distroless image needs a numeric USER for runAsNonRoot

What: The Copilot image sets `USER 65532:65532` instead of distroless's `nonroot` · Why: with `runAsNonRoot: true` the kubelet cannot verify a named user and the pod fails with CreateContainerConfigError · Where: Dockerfile, deploy/copilot/copilot.yaml · Learned: any image run with runAsNonRoot must declare a numeric uid
