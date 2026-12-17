# Build the copilot binary, then copy it into a minimal non-root image.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /copilot ./cmd/copilot

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /copilot /copilot
EXPOSE 8080
# Numeric uid: runAsNonRoot cannot verify a named user.
USER 65532:65532
ENTRYPOINT ["/copilot"]
