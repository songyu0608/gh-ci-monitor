FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd/gh-ci-monitor/main.go ./cmd/gh-ci-monitor/
COPY internal/ ./internal/

USER 65532:65532
ENV HOME=/tmp GOPATH=/tmp/go GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0
RUN --network=none go run ./cmd/gh-ci-monitor export -out /tmp/site \
    && test -s /tmp/site/index.html \
    && grep -q '"demo":true' /tmp/site/api/snapshot.json \
    && grep -q '"static":true' /tmp/site/api/snapshot.json

# 로컬로 꺼낼 정적 파일만 남긴다.
FROM scratch AS site
COPY --from=build /tmp/site/ /
USER 65532:65532
