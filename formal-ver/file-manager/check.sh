#!/bin/sh
set -eu
cd "$(dirname "$0")"
jar=${TLA2TOOLS:-"$HOME/.local/share/tlaplus/tla2tools.jar"}
case "$jar" in
    /*) ;;
    *) echo "Set TLA2TOOLS to an absolute path" >&2; exit 1 ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp ./*.tla ./*.cfg "$tmp/"
(cd ../../mshell && FM_MODEL_DIR="$tmp" go test -count=1 -run '^TestFm(CommitTable|CommitState|CommitGraph|CutGraph|RecoveryGraph|CutInPlace|Faults|Kill|EntryKinds|RenameCase|FileOpsTraces|EscapeBeforeMutation|ReusedID|RetireCut|NoTrash|TrashReplaced|CdParent|LeftoverReceipt|PendingParent|RenameThenCut|FailedCdStopsPaste)$')
cd "$tmp"

# tlc CONFIG MODULE: writes CONFIG.log. TLC unpacks its own modules into the
# temporary directory, so runs at the same time need one each.
tlc() {
    mkdir "$1.tmp"
    heap=500m
    if [ "$2" = CommitGraph ]; then heap=1500m; fi # it has every state in a table
    java -Djava.io.tmpdir="$PWD/$1.tmp" -XX:+UseSerialGC -Xmx$heap -jar "$jar" -workers 1 -metadir "$1.states" \
        -config "$1.cfg" "$2" > "$1.log" 2>&1
}

# model NAME [MODULE]: every property in NAME.cfg holds.
model() {
    if ! tlc "$1" "${2:-$1}"; then
        cat "$1.log"
        echo "Expected $1 to pass" >&2
        return 1
    fi
    echo "Passed $1: $(grep 'distinct states found, 0 states left' "$1.log" | tail -n 1)"
}

# mistake MODULE STEP WRONG KIND PROPERTY [OTHERS [FAILS]]: with WRONG from
# MODULE in place of STEP, PROPERTY fails. OTHERS and FAILS are for Commit.
mistake() {
    spec=Spec
    others=
    case "$1" in
        ReplayMistakes) spec=ReplaySpec ;;
        CommitMistakes) others="CONSTANTS Others = ${6:-TRUE} Fails = ${7:-TRUE}" ;;
    esac
    printf 'SPECIFICATION %s\nCHECK_DEADLOCK FALSE\n%s\nCONSTANT %s <- %s\n%s %s\n' "$spec" "$others" "$2" "$3" "$4" "$5" > "$3.cfg"
    if tlc "$3" "$1" ||
        ! grep -Eq "Invariant $5 is violated|Temporal properties were violated|Temporal property $5 was violated|Action property $5 is violated" "$3.log"; then
        cat "$3.log"
        echo "Expected $3 to violate $5" >&2
        return 1
    fi
    echo "Confirmed $3 violates $5"
}

# The checks of one model run at the same time.
status=0
pids=
finish() {
    for pid in $pids; do wait "$pid" || status=1; done
    pids=
}

model FileManager & pids="$pids $!"
mistake Mistakes Redraw RedrawOnChange PROPERTY Convergence & pids="$pids $!"
mistake Mistakes Notice ReadAhead INVARIANT Ownership & pids="$pids $!"
mistake Mistakes Receive TrustReport INVARIANT Unblocked & pids="$pids $!"
mistake Mistakes Dispatch JoinWorker PROPERTY InputProgress & pids="$pids $!"
mistake Mistakes Draw KeepPreview INVARIANT Fresh & pids="$pids $!"
mistake Mistakes Deliver AcceptOld INVARIANT Fresh & pids="$pids $!"
finish

model Responsiveness & pids="$pids $!"
mistake ResponsivenessMistakes Dispatch WaitForOutput PROPERTY InputProgress & pids="$pids $!"
mistake ResponsivenessMistakes Dispatch WaitForJob PROPERTY InputProgress & pids="$pids $!"
finish

model Commit & pids="$pids $!"
model CommitAlone Commit & pids="$pids $!"
model CommitFails Commit & pids="$pids $!"
model GoIsAllowed CommitGraph & pids="$pids $!"
model GoDoesAll CommitGraph & pids="$pids $!"
mistake CommitMistakes MoveLink CheckThenRename INVARIANT NoLoss & pids="$pids $!"
mistake CommitMistakes Retire DeleteInPlace INVARIANT NoLoss & pids="$pids $!"
mistake CommitMistakes TrashSpare UnlinkOld INVARIANT NoLoss & pids="$pids $!"
mistake CommitMistakes LookSpare DropUnseen INVARIANT NoLoss & pids="$pids $!"
mistake CommitMistakes LookSpare BlindRetire INVARIANT Quiet & pids="$pids $!"
mistake CommitMistakes PutS SilentSpare INVARIANT Quiet & pids="$pids $!"
mistake CommitMistakes Settle UndoSwap INVARIANT NoLoss TRUE FALSE & pids="$pids $!"
mistake CommitMistakes Linked ForgetLink INVARIANT NoLoss TRUE FALSE & pids="$pids $!"
mistake CommitMistakes Move HideSource INVARIANT Named FALSE FALSE & pids="$pids $!"
mistake CommitMistakes Twice SeenIsMoved INVARIANT Honest TRUE FALSE & pids="$pids $!"
mistake CommitMistakes Ours AnyLink INVARIANT Honest TRUE FALSE & pids="$pids $!"
mistake CommitMistakes Unseen BlindLook INVARIANT Honest FALSE & pids="$pids $!"
mistake CommitMistakes Unanswered TrustError INVARIANT Honest FALSE & pids="$pids $!"
finish

model CutGoIsAllowed CutReplay & pids="$pids $!"
model CutGoDoesAll CutReplay & pids="$pids $!"
model Cut & pids="$pids $!"
mistake CutMistakes Pin LatePin INVARIANT Target & pids="$pids $!"
mistake CutMistakes Mine AnyEntry INVARIANT Same & pids="$pids $!"
mistake CutMistakes Mine AnyUnknown INVARIANT Same & pids="$pids $!"
mistake CutMistakes Retire LoseResult INVARIANT Settled & pids="$pids $!"
mistake CutMistakes Retire KeepUnsure INVARIANT Settled & pids="$pids $!"
mistake CutMistakes Retire ByPath PROPERTY NewerSurvives & pids="$pids $!"
mistake CutMistakes More IgnoreEscape INVARIANT Stops & pids="$pids $!"
mistake CutMistakes More IgnoreFailure INVARIANT Stops & pids="$pids $!"
mistake CutMistakes Tell Hush INVARIANT Stops & pids="$pids $!"
finish

model RecoveryGoIsAllowed RecoveryReplay & pids="$pids $!"
model RecoveryGoDoesAll RecoveryReplay & pids="$pids $!"
model Recovery & pids="$pids $!"
mistake RecoveryMistakes Place TrustPath PROPERTY Right & pids="$pids $!"
mistake RecoveryMistakes Checked TrustInfo PROPERTY Right & pids="$pids $!"
finish

model Replay & pids="$pids $!"
mistake ReplayMistakes Traces SkipWork PROPERTY Refines & pids="$pids $!"
finish

model FileOps & pids="$pids $!"
mistake FileOpsMistakes Fallback Retarget INVARIANT Intended & pids="$pids $!"
mistake FileOpsMistakes Leave LeaveNow INVARIANT Kept & pids="$pids $!"
mistake FileOpsMistakes Leave LeaveWaiting INVARIANT Kept & pids="$pids $!"
mistake FileOpsMistakes Act QuitOnError INVARIANT Told & pids="$pids $!"
finish

model PaneSync & pids="$pids $!"
mistake PaneSyncMistakes Join NoGate INVARIANT Saved & pids="$pids $!"
mistake PaneSyncMistakes Apply SaveLater INVARIANT Saved & pids="$pids $!"
mistake PaneSyncMistakes StopHub MissHubLoss PROPERTY EditProgress & pids="$pids $!"
mistake PaneSyncMistakes StopHub NoResend PROPERTY EditProgress & pids="$pids $!"
mistake PaneSyncMistakes Edit StayApart PROPERTY EditRetries & pids="$pids $!"
finish

model Listing & pids="$pids $!"
mistake ListingMistakes Read WatchLate PROPERTY Convergence & pids="$pids $!"
mistake ListingMistakes Done ClearLate PROPERTY Convergence & pids="$pids $!"
mistake ListingMistakes Done ShowAny INVARIANT Matches & pids="$pids $!"
mistake ListingMistakes Read OneRead PROPERTY Convergence & pids="$pids $!"
mistake ListingMistakes See NamesLate PROPERTY Convergence & pids="$pids $!"
mistake ListingMistakes Take SizesDuringRead PROPERTY Convergence & pids="$pids $!"
mistake ListingMistakes Take DeafRest PROPERTY Convergence & pids="$pids $!"
finish

model PendingKeys & pids="$pids $!"
mistake PendingKeysMistakes Retire FlushOnLateRead INVARIANT SameTarget & pids="$pids $!"
mistake PendingKeysMistakes Resolved RestorePlaceholder INVARIANT SameTarget & pids="$pids $!"
mistake PendingKeysMistakes Ready UseOldName INVARIANT SameTarget & pids="$pids $!"
model Watcher & pids="$pids $!"
mistake WatcherMistakes Take WaitForMore PROPERTY Delivery & pids="$pids $!"
finish

model Replies & pids="$pids $!"
mistake RepliesMistakes Publish SplitAnswer INVARIANT Coherent & pids="$pids $!"
mistake RepliesMistakes Publish DropProblem INVARIANT Coherent & pids="$pids $!"
mistake RepliesMistakes Close IgnoreRejection INVARIANT CleanExit & pids="$pids $!"
mistake RepliesMistakes Receive ForgetFailure INVARIANT CleanExit & pids="$pids $!"
finish
exit "$status"
