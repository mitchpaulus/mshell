-------------------------- MODULE WatcherMistakes -------------------------
EXTENDS Watcher

\* Read again before reporting if the last batch filled over half the buffer.
WaitForMore(large) ==
    /\ reading /\ queued # {}
    /\ batch' = batch \union queued /\ queued' = {} /\ reading' = large
    /\ UNCHANGED <<reported, due>>
===========================================================================
