# AI AGENT INSTRUCTIONS - primebrick-dal-pg (Go)

## Documentation is the contract — code is the proof

- Docs (`AGENTS.md`, `docs/ai/`) are the source of truth for HOW work happens
  here. Source code is never documentation.
- Doc and code disagree? Report the discrepancy — propose the fix, never
  silently correct.

## Commit cadence — every change turn commits

A turn that modifies files ENDS with a commit, immediately pushed.

- Before every commit: the chain green (`scripts/chain.sh` in the dev container).
- A green compile alone is NEVER "verified" — run the chain and look at the output.

## Repository overview

`primebrick-v3-dal-go` is the PostgreSQL data-access layer of the Go lane —
the port of `@primebrick/dal`: the entity meta model, the persistence-meta
derivation machine (byte-exact contract validation — the refusal plane IS
contract), and the native entity authoring form (struct tags + embedding +
explicit boot registry, D-GO11 ratified). The derivation machine is ex-novo
(decision GO-W05-D1: no same-shaped convertible counterpart exists in the
reference — it mirrors the proven green rs/py runtime-machine shape with
comparative verification, never a blind copy).

**Governing plan** (workspace):
`primebrick-workspace/ai-plans/arch-polyglot-go-microservices.md` — read it
before any governed work. Conformance claims fill surface-per-surface from
real harness executions only — the first (`ext-json`) is measured through
the central fabric-spec harness.

**Hard invariants:**

- **The ratified dependency graph (D-GO2)** — the admitted requires are
  `github.com/michaelsogos/primebrick-v3-core-go/v3` (the value model the
  derivation machine emits) and `github.com/michaelsogos/primebrick-decimal-go/v3`
  (transitively). Nothing else, direct or transitive — arch-lint enforces it
  physically against `go list -m all`. The zero-dep verdict: the entire
  derivation plane is go stdlib (crypto/sha256, time zone validation).
- **The chain is the gate** — fmt → vet → staticcheck → build → test -race →
  gosec → govulncheck → go-licenses → cyclonedx-gomod → arch-lint, first
  failure stops. Compile MUST precede gosec: gosec scans non-compilable
  trees without failing on its own (measured).
- **snake_case wire/persistent properties** — the wire format is written by
  hand; `encoding/json` never enters the non-test tree (arch-lint, D-GO6).
- **Module path physics** — the path carries `/v3` because Go semantic
  import versioning requires the major in the path for vN≥2, and the first
  release is train-aligned 3.0.0. Go publication equally REQUIRES
  v-prefixed semver git tags (`v3.0.0`) — physical law of the ecosystem,
  differing from the npm-ecosystem no-prefix convention of the sibling TS
  repos; the governed tooling accommodation is ledgered in the lane plan.

**The derivation contract (byte-level, the frozen corpus is the law):**

- the input is the language-neutral wire-shaped entity declaration; the
  output is the full persistence meta, key-sorted serialized, bigint tagged
  — or a fail-closed validation refusal whose text is byte-exact contract
  (41 of the 66 golden cases are refusals, all TypeError class);
- error typing mirrors the TS class distinction: TypeError texts never
  collapse into a generic error — the wire compares from the class prefix;
- authoring is native: struct tags parsed once at boot via reflection into
  the explicit registry — malformed vocabulary fails fast at registration,
  never silently at query time.

**Documentation language:** English.

## Commands

The canonical execution is the pinned dev container — the host toolchain
never counts:

| action | command |
|---|---|
| image build (once) | `MSYS_NO_PATHCONV=1 docker build -t primebrick-v3-core-go:dev --target dev -f Dockerfile .` |
| chain (all rings) | `bash scripts/chain-container.sh` |
| gitflow audit | `bun ../primebrick-v3-sdk/tools/gitflow.ts audit` |

`chain-container.sh` is self-locating: it mounts `D:/git/primebrick` at `/ws`
and works identically from the machine checkout and any lane clone. The
shared linux-native volumes `primebrick-go-modcache`/`primebrick-go-buildcache`
carry the caches — concurrency-safe in Go (measured), zero artifacts in the
checkout. No database oracle exists in this repo: the codec is pure wire
logic (unlike decimal-go, nothing here needs a live PostgreSQL).

## GitFlow

This repository follows GitFlow — canonical text in
`primebrick-v3-sdk/docs/gitflow.md`. Bases are merge-only; work lands on
`feature/*` branches; closing only via `gitflow finish`.

## Module versioning — FIXED versions only (MANDATORY)

The require pins are exact (`vX.Y.Z`, never ranges); `go.sum` is committed:
transitive pins are contract.
