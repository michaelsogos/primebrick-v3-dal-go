#!/usr/bin/env bash
# chain-container.sh — the governed container invocation of scripts/chain.sh.
#
# Cache doctrine (go-lane TIC, measured): GOMODCACHE/GOCACHE live in the
# shared linux-native volumes — concurrency-safe in Go (two parallel builds
# measured rc=0×2; unlike rust per-instance targets, no per-instance volume
# is needed). Zero artifacts in the checkout: the NTFS wall (write 90x,
# read-back 447x — RS-W62) never gets paid because Go writes nothing here.
#
# No database oracle in this repo: the ext-json codec is pure wire logic —
# unlike decimal-go there is nothing here that needs a live PostgreSQL.
#
# Host-side glue, Windows machine doctrine: resolves its own repo location,
# works identically for the machine checkout and any lane clone.
# Byte-equivalent across the go lane library repos — self-locating, never
# edited per repo.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
REPO_NAME="$(basename "$REPO_ROOT")"

# git-bash: pwd -W emits the Windows form (D:/git/primebrick/...) — the form
# docker.exe understands as a mount source. Linux hosts: plain pwd.
if WIN_ROOT="$(cd "$REPO_ROOT" && pwd -W 2>/dev/null)"; then :; else WIN_ROOT="$REPO_ROOT"; fi
WIN_ROOT="${WIN_ROOT%/.}"

case "$WIN_ROOT" in
  D:/git/primebrick/*)
    REL="${WIN_ROOT#D:/git/primebrick/}"
    ;;
  *)
    echo "chain-container: repo fuori da D:/git/primebrick ($WIN_ROOT) — la macchina canonica monta quel solo albero; rifiuto invece di indovinare il mount" >&2
    exit 2
    ;;
esac

IMAGE="${REPO_NAME}:dev"

MSYS_NO_PATHCONV=1 docker run --rm \
  --name "spec-go-chain-${REPO_NAME}-$$" \
  --label com.docker.compose.project=prime-bricks-specs \
  -v "D:/git/primebrick:/ws" \
  -v primebrick-go-modcache:/go-modcache \
  -v primebrick-go-buildcache:/go-buildcache \
  -e GOMODCACHE=/go-modcache \
  -e GOCACHE=/go-buildcache \
  -w "/ws/${REL}" \
  "$IMAGE" bash scripts/chain.sh "$@"
