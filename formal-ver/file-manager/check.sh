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
(cd ../../mshell && FM_MODEL_DIR="$tmp" go test -count=1 -run '^TestFm(CommitTable|FileOpsTraces|ProtocolEffects|CutSwap|EscapeBeforeMutation|ReusedID|RetireCut|EscapeAfterMove|CdParent|RecoveryReceipt|CancelBeforeCapture|ExclusiveInstall|ExclusiveReplace|SourceChange|CaptureRecovery|PendingParent|RenameThenCut|FailedCdStopsPaste)$')
cd "$tmp"

# tlc CONFIG MODULE: writes CONFIG.log.
tlc() {
    java -XX:+UseSerialGC -Xmx500m -jar "$jar" -workers 1 -metadir "$1.states" \
        -config "$1.cfg" "$2" > "$1.log" 2>&1
}

# model NAME: every property in NAME.cfg holds.
model() {
    if ! tlc "$1" "$1"; then
        cat "$1.log"
        echo "Expected $1 to pass" >&2
        return 1
    fi
    echo "Passed $1: $(grep 'distinct states found, 0 states left' "$1.log" | tail -n 1)"
}

# mistake MODULE STEP WRONG KIND PROPERTY: with WRONG from MODULE in place of
# STEP, PROPERTY fails.
mistake() {
    spec=Spec
    if [ "$1" = ReplayMistakes ]; then spec=ReplaySpec; fi
    printf 'SPECIFICATION %s\nCHECK_DEADLOCK FALSE\nCONSTANT %s <- %s\n%s %s\n' "$spec" "$2" "$3" "$4" "$5" > "$3.cfg"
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
mistake CommitMistakes Rollback DropOld PROPERTY KeepsOld & pids="$pids $!"
mistake CommitMistakes Rollback DropIncoming PROPERTY KeepsIncoming & pids="$pids $!"
mistake CommitMistakes CanPublish IgnoreLateCancel INVARIANT Authorized & pids="$pids $!"
mistake CommitMistakes CanPublish BlindRename PROPERTY Preserved & pids="$pids $!"
mistake CommitMistakes CanCapture BlindReplace PROPERTY Preserved & pids="$pids $!"
mistake CommitMistakes CanPublish BlindSource INVARIANT Accounted & pids="$pids $!"
mistake CommitMistakes RestoreSource BlindSourceRestore PROPERTY Preserved & pids="$pids $!"
mistake CommitMistakes Rollback BlindRestore PROPERTY Preserved & pids="$pids $!"
mistake CommitMistakes Decide IgnoreCancel INVARIANT Authorized & pids="$pids $!"
finish

model EffectReplay & pids="$pids $!"
model CutReplay & pids="$pids $!"
model Cut & pids="$pids $!"
mistake CutMistakes Pin LatePin INVARIANT Target & pids="$pids $!"
mistake CutMistakes Retire LoseResult INVARIANT Settled & pids="$pids $!"
mistake CutMistakes Retire ByPath PROPERTY NewerSurvives & pids="$pids $!"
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
