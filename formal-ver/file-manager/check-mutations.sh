#!/bin/sh
# Mutate production code only through Go overlays. A build failure, missing
# test, timeout or unrelated test failure is not a successful detection.
set -eu
cd "$(dirname "$0")/../../mshell"
proof=${1:-}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go test -count=1 -run '^TestFm(CommitGraph|EscapeAfterMove|RetireCut)$'

# mutate NAME TEST FILE SED MESSAGE: with FILE changed by SED, TEST fails with
# MESSAGE.
mutate() {
    name=$1
    test=$2
    sed "$4" "$3" > "$tmp/$name.go"
    if cmp -s "$3" "$tmp/$name.go"; then
        echo "Mutation $name did not apply" >&2
        return 1
    fi
    printf '{"Replace":{"%s":"%s/%s.go"}}\n' "$3" "$tmp" "$name" > "$tmp/$name.json"
    if go test -overlay="$tmp/$name.json" -timeout=60s -count=1 -run "^$test$" > "$tmp/$name.log" 2>&1 ||
        ! grep -q "^--- FAIL: $test " "$tmp/$name.log" ||
        ! grep -q "$5" "$tmp/$name.log"; then
        cat "$tmp/$name.log"
        echo "Expected $test to catch $name" >&2
        return 1
    fi
    echo "Confirmed $test detects $name"
    if [ "$name" = DropCompletion ] && [ "$proof" = --proof ]; then
        if GOFLAGS="-overlay=$tmp/$name.json" ../formal-ver/file-manager/check-proof.sh > "$tmp/proof.log" 2>&1 ||
            ! grep -q 'go_batch' "$tmp/proof.log"; then
            cat "$tmp/proof.log"
            echo "Expected batch_step to reject $name" >&2
            return 1
        fi
        echo "Confirmed batch_step rejects $name"
    fi
}

status=0
pids=
finish() {
    for pid in $pids; do wait "$pid" || status=1; done
    pids=
}
lost='destroyed a file of another program'
moved='moved a file of another program without a word'
mutate DeleteInPlace TestFmCommitGraph FileManagerCommit.go \
    's/if p\.staged {/if true {/' "$lost" & pids="$pids $!"
mutate BlindRetire TestFmCommitGraph FileManagerCommit.go \
    's/if p\.look("retired", p\.from, spare, want) {/if p.look("retired", p.from, spare, want); true {/' "$lost" & pids="$pids $!"
mutate IgnoreWrites TestFmCommitGraph FileManagerCommit.go \
    's/(want != p\.old || .*/true/' "$lost" & pids="$pids $!"
finish
mutate ReplaceOnMove TestFmCommitGraph FileManagerCommit_unix.go \
    's/unix\.Linkat(\(.*\), 0)/unix.Renameat(\1)/' "$lost" & pids="$pids $!"
mutate SilentMismatch TestFmCommitGraph FileManagerCommit.go \
    '/"dstF"/,/}/s/return p\.strange()/return p.finish()/' "$moved" & pids="$pids $!"
mutate DropCompletion TestFmEscapeAfterMove FileManagerProtocol.go \
    's/return installed, installed/return installed \&\& !cancelled, installed/' \
    'wrong cut list after Escape' & pids="$pids $!"
mutate RetireByPath TestFmRetireCut FileManagerProtocol.go \
    's/return current == completed/return true/' \
    'retired a newer cut' & pids="$pids $!"
finish
exit "$status"
