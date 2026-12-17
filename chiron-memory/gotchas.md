# gotcha

A non-obvious pitfall or trap, learned the hard way.

## Distroless image needs a numeric USER for runAsNonRoot

What: The Copilot image sets `USER 65532:65532` instead of distroless's `nonroot` · Why: with `runAsNonRoot: true` the kubelet cannot verify a named user and the pod fails with CreateContainerConfigError · Where: Dockerfile, deploy/copilot/copilot.yaml · Learned: any image run with runAsNonRoot must declare a numeric uid

## Decoding LLM JSON into Go structs is not validation

What: model output is checked by walking the decoded `any` against the same schema sent to the API (`validate` in internal/summarizer/llm) before the struct decode · Why: encoding/json accepts `null` for strings/slices, `[null]` elements and case-insensitive keys, so a struct-only decode let invalid answers through · Where: internal/summarizer/llm/llm.go · Learned: validate types, nulls and blanks on the generic value; and count prompt budgets on the serialized JSON, since escaping grows `<`, `>`, `&` and control characters to 6 bytes

## openai-go refuses plain-HTTP base URLs when an API key is set

What: OpenAI fakes use `httptest.NewTLSServer` with `option.WithHTTPClient(srv.Client())` · Why: the SDK errors "authenticated requests require HTTPS" against an `http://` httptest server · Where: internal/summarizer/llm/llm_test.go · Learned: fake the OpenAI API over TLS; openai-go/v4 also requires go 1.26 in go.mod
