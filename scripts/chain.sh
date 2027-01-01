#!/usr/bin/env bash
# chain — the maintainer-facing enforced sequence
# (arch-polyglot-go-microservices.md §6.1):
#   fmt → vet → staticcheck → build → test -race → gosec → govulncheck
#   → go-licenses → cyclonedx-gomod → arch-lint
# First failure stops. Canonical execution is inside the pinned dev
# container — see AGENTS.md, never on the host.
set -euo pipefail

REPO_NAME="$(basename "$PWD")"
echo "== chain: ${REPO_NAME}"

echo "-- step 1/10 gofmt"
UNFORMATTED="$(gofmt -l .)"
if [ -n "$UNFORMATTED" ]; then
  echo "chain RED [gofmt]: files not canonically formatted:" >&2
  echo "$UNFORMATTED" >&2
  exit 1
fi

echo "-- step 2/10 go vet"
go vet ./...

echo "-- step 3/10 staticcheck"
staticcheck ./...

# compile gate — MUST precede gosec: gosec scans non-compilable trees without
# failing on its own (measured in the go-lane TIC), so build carries the gate.
echo "-- step 4/10 go build"
go build ./...

echo "-- step 5/10 go test -race"
go test -race ./...

echo "-- step 6/10 gosec"
gosec -quiet ./...

echo "-- step 7/10 govulncheck"
govulncheck ./...

echo "-- step 8/10 go-licenses (allow-list: permissive families)"
go-licenses check ./... --allowed_licenses=MIT,Apache-2.0,BSD-2-Clause,BSD-3-Clause,ISC

echo "-- step 9/10 cyclonedx-gomod (SBOM generability)"
SBOM_DIR="${GOCACHE:-/tmp}/chain-artifacts"
mkdir -p "$SBOM_DIR"
cyclonedx-gomod mod -json -output "$SBOM_DIR/sbom.json" .
grep -q '"bomFormat"' "$SBOM_DIR/sbom.json" || {
  echo "chain RED [cyclonedx]: SBOM generated but not a CycloneDX document" >&2
  exit 1
}

echo "-- step 10/10 arch-lint — the ratified dependency graph + wire path never encoding/json"
# D-GO2 graph: the admitted requires are primebrick-core-go + primebrick-decimal-go (the exact
# decimal arithmetic leaf — the ext-json value model the derivation machine emits). Every other
# module in the graph is a violation, direct or transitive. `go list -m all`
# includes the main module itself — the admitted graph is exactly three lines.
#
# GO-W08 extension (batch admission register, arch-polyglot-go-microservices.md §8.3 —
# user-ratified): github.com/jackc/pgx/v5 v5.9.2 exact-pin for the live write/read shell,
# WITH its module-graph closure. The closure carries runtime edges (pgpassfile/pgservicefile/
# puddle/x-text/x-sync) and test-only edges the go module graph records but no build links
# (testify/spew/difflib/objx/pretty/check/yaml/x-mod/x-tools) — gosec/govulncheck/
# go-licenses re-verify the whole closure every chain run above, so the admission is the
# names, never a blanket pass.
ADMITTED_CLOSURE='^github.com/jackc/pgx/v5 |^github.com/jackc/pgpassfile |^github.com/jackc/pgservicefile |^github.com/jackc/puddle/v2 |^golang.org/x/text |^golang.org/x/sync |^golang.org/x/crypto |^github.com/stretchr/testify |^github.com/stretchr/objx |^github.com/davecgh/go-spew |^github.com/pmezard/go-difflib |^github.com/kr/pretty |^github.com/kr/text |^github.com/rogpeppe/go-internal |^gopkg.in/check.v1 |^gopkg.in/yaml.v3 |^golang.org/x/mod |^golang.org/x/tools '
MODULES="$(go list -m all)"
OFFENDERS="$(printf '%s\n' "$MODULES" | grep -v '^github.com/michaelsogos/primebrick-v3-dal-go/v3$' | grep -v '^github.com/michaelsogos/primebrick-v3-core-go/v3 ' | grep -v '^github.com/michaelsogos/primebrick-decimal-go/v3 ' | grep -vE "$ADMITTED_CLOSURE" || true)"
if [ -n "$OFFENDERS" ]; then
  echo "arch-lint RED: foreign modules in the dependency graph — core-go admits" >&2
  echo "core-go + decimal-go + the ratified pgx closure (D-GO2 + GO-W08 admission). Offenders:" >&2
  echo "$OFFENDERS" >&2
  exit 1
fi
WIRE_OFFENDERS="$(grep -l '"encoding/json"' $(find . -name '*.go' -not -name '*_test.go' -not -path './.git/*' -type f) 2>/dev/null || true)"
if [ -n "$WIRE_OFFENDERS" ]; then
  echo "arch-lint RED: encoding/json on a non-test path — the wire is ext-json" >&2
  echo "native, hand-written (D-GO6). Offenders:" >&2
  echo "$WIRE_OFFENDERS" >&2
  exit 1
fi

echo "== chain GREEN: ${REPO_NAME}"
