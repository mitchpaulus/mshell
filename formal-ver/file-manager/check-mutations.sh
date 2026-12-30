#!/bin/sh
# Mutate production code only through Go overlays. A build failure, missing
# test, timeout or unrelated test failure is not a successful detection.
set -eu
cd "$(dirname "$0")/../../mshell"
proof=${1:-}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go test -count=1 -run '^TestFm(CancelBeforeCapture|EscapeAfterMove|RetireCut)$'
mutate() {
    name=$1
    test=$2
    sed "$3" FileManagerProtocol.go > "$tmp/$name.go"
    if cmp -s FileManagerProtocol.go "$tmp/$name.go"; then
        echo "Mutation $name did not apply" >&2
        exit 1
    fi
    printf '{"Replace":{"FileManagerProtocol.go":"%s/%s.go"}}\n' "$tmp" "$name" > "$tmp/$name.json"
    if go test -overlay="$tmp/$name.json" -timeout=45s -count=1 -run "^$test$" > "$tmp/$name.log" 2>&1 ||
        ! grep -q "^--- FAIL: $test " "$tmp/$name.log" ||
        ! grep -q "$4" "$tmp/$name.log"; then
        cat "$tmp/$name.log"
        echo "Expected $test to catch $name" >&2
        exit 1
    fi
    echo "Confirmed $test detects $name"
    if [ "$name" = SkipRollback ] && [ "$proof" = --proof ]; then
        if GOFLAGS="-overlay=$tmp/$name.json" ../formal-ver/file-manager/check-proof.sh > "$tmp/proof.log" 2>&1 ||
            ! grep -q 'go_next CheckSaved true false' "$tmp/proof.log"; then
            cat "$tmp/proof.log"
            echo "Expected transition_refines to reject $name" >&2
            exit 1
        fi
        echo "Confirmed transition_refines rejects $name"
    fi
}
mutate SkipRollback TestFmCancelBeforeCapture \
    '/case fmCheckSaved:/,/case fmCapture:/s/return fmRestoreDestination/return fmRejected/' \
    'original not restored on cancellation'
mutate DropCompletion TestFmEscapeAfterMove \
    's/return installed, installed/return installed \&\& !cancelled, installed/' \
    'wrong cut list after Escape'
mutate RetireByPath TestFmRetireCut \
    's/return current == completed/return true/' \
    'retired a newer cut'
