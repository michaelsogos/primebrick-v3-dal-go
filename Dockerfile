# syntax=docker/dockerfile:1
# primebrick-v3-dal-go — ONE multi-stage Dockerfile (dev-container doctrine):
# `runtime` is the production toolchain baseline exactly — the digest-pinned
# golang 1.27.5 bookworm (tags are mutable, the digest is not). `dev` is the
# purely additive enforcement layer activated at docker level (--target dev),
# never in project files.
#
# Byte-equivalent in shape to the core-go Dockerfile — same pins, same tools.
# No psql here: the derivation machine is pure logic, there is no database
# oracle in this repo's measurement chain.

# -- runtime -- production baseline toolchain (digest-pinned) ----------------
FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS runtime
WORKDIR /src

# -- dev -- additive layer: enforcement tooling, pinned exact ----------------
# golang:*-bookworm already ships git + gcc — cgo stays enabled because the
# race detector requires it (measured in the go-lane TIC: rc=2 with
# CGO_ENABLED=0). Tool versions resolved from proxy.golang.org on 2026-12-30;
# every pin exact, never floating.
FROM runtime AS dev
RUN go install honnef.co/go/tools/cmd/staticcheck@v0.8.2 \
 && go install github.com/securego/gosec/v2/cmd/gosec@v2.31.0 \
 && go install golang.org/x/vuln/cmd/govulncheck@v1.11.0 \
 && go install github.com/google/go-licenses/v2@v2.0.1 \
 && go install github.com/CycloneDX/cyclonedx-gomod/cmd/cyclonedx-gomod@v1.12.0
# fail-closed supply chain (D-GO3): the build never mutates go.mod/go.sum.
ENV GOFLAGS=-mod=readonly
