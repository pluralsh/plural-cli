FROM ubuntu:22.10 AS user

# Create a nonroot user for final image
RUN useradd -u 10001 nonroot

FROM golang:1.27.3-alpine3.24 AS builder

WORKDIR /workspace

# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN go mod download

# Copy the go source
COPY cmd/ cmd/
COPY pkg/ pkg/
COPY tui/ tui/

# Build
ARG APP_VSN
ARG APP_COMMIT
ARG APP_DATE
ARG TARGETARCH

RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} \
    go build -ldflags "-s -w \
    -X \"github.com/pluralsh/plural-cli/pkg/common.Version=${APP_VSN}\" \
    -X \"github.com/pluralsh/plural-cli/pkg/common.Commit=${APP_COMMIT}\" \
    -X \"github.com/pluralsh/plural-cli/pkg/common.Date=${APP_DATE}\"" \
    -o plural ./cmd/plural

FROM dhi.io/alpine-base:3.23-dev AS final

WORKDIR /

# The golang base image put /go/bin on PATH; keep that so `plural` still resolves
ENV PATH=/go/bin:$PATH

RUN apk add --no-cache git build-base

# Copy nonroot user and switch to it
COPY --from=user /etc/passwd /etc/passwd
USER nonroot

COPY --chown=nonroot --from=builder /workspace/plural /go/bin/
RUN chmod a+x /go/bin/plural

ENTRYPOINT ["/go/bin/plural"]
