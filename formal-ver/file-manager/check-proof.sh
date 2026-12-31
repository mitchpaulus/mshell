#!/bin/sh
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp Commit.v "$tmp/"
(cd ../../mshell && FM_MODEL_DIR="$tmp" go test -count=1 -run '^TestFmCommitTable$')
cd "$tmp"
if command -v coqc >/dev/null; then
    coqc Commit.v
else
    "${ROCQBIN:-$HOME/.opam/rocq-mshell/bin}/rocq" compile Commit.v
fi
