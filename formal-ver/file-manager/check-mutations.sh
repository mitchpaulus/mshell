#!/bin/sh
# Mutate production code only through Go overlays. A build failure, missing
# test, timeout or unrelated test failure is not a successful detection.
set -eu
cd "$(dirname "$0")/../../mshell"
proof=${1:-}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go test -count=1 -run '^TestFm(CommitGraph|CutGraph|Faults|Kill)$'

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
claim='wrong about what became of the entry'
mutate UnlinkOld TestFmCommitGraph FileManagerCommit.go \
    '/^func (p \*fmPublication) toTrash/,/^}/s/old, err = p\.trash(ctx, path, p\.dst, p\.old)/_ = ctx; old, err = fmMoved, os.Remove(path)/' "$lost" & pids="$pids $!"
mutate DropUnseen TestFmCommitGraph FileManagerCommit.go \
    's/if err := p\.arrived("still"); err != nil {/if err := error(nil); err != nil {/' "$lost" & pids="$pids $!"
mutate KeepCopyName TestFmKill FileManagerCommit.go \
    's/if err == nil && d\.replace != nil {/if false {/' "$gone" & pids="$pids $!"
finish
mutate DeleteInPlace TestFmCommitGraph FileManagerCommit.go \
    's/^\tif p\.staged {$/\tif true {/' "$lost" & pids="$pids $!"
mutate BlindRetire TestFmCommitGraph FileManagerCommit.go \
    '/^func (p \*fmPublication) retire/,/^}/s/^\tcase !/\tcase false \&\& !/' "$lost" & pids="$pids $!"
mutate BlindRestore TestFmCommitGraph FileManagerCommit.go \
    's/here, err := fmLookAt(dir, from); err != nil || !os\.SameFile(here, there)/_, err := fmLookAt(dir, from); err != nil || there == nil/' "$lost" & pids="$pids $!"
finish
mutate IgnoreWrites TestFmCommitGraph FileManagerCommit.go \
    's/(want != p\.old || .*/true/' "$moved" & pids="$pids $!"
mutate ReplaceOnMove TestFmCommitGraph FileManagerCommit_unix.go \
    's/unix\.Linkat(\(.*\), 0)/unix.Renameat(\1)/' "$lost" & pids="$pids $!"
mutate SilentMismatch TestFmCommitGraph FileManagerCommit.go \
    '/"dstF"/,/}/s/return p\.strange(err)/return p.finish()/' "$moved" & pids="$pids $!"
finish
mutate DropCompletion TestFmCutGraph FileManagerProtocol.go \
    's/return outcome != fmStayed,/return outcome != fmStayed \&\& !cancelled,/' \
    'wrong cut list' & pids="$pids $!"
mutate RetireByPath TestFmCutGraph FileManagerProtocol.go \
    's/return current == completed/return true/' \
    'retired a newer cut' & pids="$pids $!"
mutate BlindLook TestFmCommitGraph FileManagerCommit.go \
    '/^func (p \*fmPublication) arrived/,/^}/s/fmUnsure/fmStayed/' "$claim" & pids="$pids $!"
finish
mutate TrustError TestFmCommitGraph FileManagerCommit.go \
    's/^\tinfo, seen := p\.see(step+"Dst".*/\tif p.outcome = fmStayed; true {\n\t\treturn err\n\t}\n&/' "$claim" & pids="$pids $!"
mutate KeepUnsure TestFmFaults FileManagerProtocol.go \
    's/return outcome != fmStayed,/return outcome == fmMoved,/' 'the next paste moves' & pids="$pids $!"
mutate DropMetadata TestFmFaults Trash_linux.go \
    's/outcome == fmStayed {/outcome != fmMoved {/' 'cannot be restored from the trash' & pids="$pids $!"
finish
exit "$status"
