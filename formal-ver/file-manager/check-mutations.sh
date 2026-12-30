#!/bin/sh
# Mutate production code only through Go overlays. A build failure, missing
# test, timeout or unrelated test failure is not a successful detection.
set -eu
cd "$(dirname "$0")/../../mshell"
proof=${1:-}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go test -count=1 -run '^TestFm(CommitGraph|CutGraph|Kill)$'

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
    if go test -overlay="$tmp/$name.json" -vet=off -timeout=60s -count=1 -run "^$test$" > "$tmp/$name.log" 2>&1 ||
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
lost='destroyed a file that nobody gave up'
moved='moved a file of another program without a word'
gone='is gone, left'
mutate UnlinkOld TestFmCommitGraph FileManagerCommit.go \
    '/^func (p \*fmPublication) toTrash/,/^}/s/return p\.trash(ctx, path, p\.dst, p\.old)/_ = ctx; return os.Remove(path)/' "$lost" & pids="$pids $!"
mutate DropUnseen TestFmCommitGraph FileManagerCommit.go \
    's/if !p\.look("still", p\.dir, p\.dst, p\.chosen) {/if false {/' "$lost" & pids="$pids $!"
mutate KeepCopyName TestFmKill FileManagerCommit.go \
    's/if err == nil && d\.replace != nil {/if false {/' "$gone" & pids="$pids $!"
finish
mutate DeleteInPlace TestFmCommitGraph FileManagerCommit.go \
    's/^\tif p\.staged {$/\tif true {/' "$lost" & pids="$pids $!"
mutate BlindRetire TestFmCommitGraph FileManagerCommit.go \
    's/^\tcase same:$/\tcase true:/' "$lost" & pids="$pids $!"
mutate BlindRestore TestFmCommitGraph FileManagerCommit.go \
    's/here, err := fmLookAt(dir, from); err != nil || !os\.SameFile(here, there)/_, err := fmLookAt(dir, from); err != nil || there == nil/' "$lost" & pids="$pids $!"
finish
mutate IgnoreWrites TestFmCommitGraph FileManagerCommit.go \
    's/(want != p\.old || .*/true/' "$moved" & pids="$pids $!"
mutate ReplaceOnMove TestFmCommitGraph FileManagerCommit_unix.go \
    's/unix\.Linkat(\(.*\), 0)/unix.Renameat(\1)/' "$lost" & pids="$pids $!"
mutate SilentMismatch TestFmCommitGraph FileManagerCommit.go \
    '/"dstF"/,/}/s/return p\.strange()/return p.finish()/' "$moved" & pids="$pids $!"
finish
mutate DropCompletion TestFmCutGraph FileManagerProtocol.go \
    's/return installed, installed/return installed \&\& !cancelled, installed/' \
    'wrong cut list' & pids="$pids $!"
mutate RetireByPath TestFmCutGraph FileManagerProtocol.go \
    's/return current == completed/return true/' \
    'retired a newer cut' & pids="$pids $!"
finish
exit "$status"
