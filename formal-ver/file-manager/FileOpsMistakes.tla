-------------------------- MODULE FileOpsMistakes -------------------------
EXTENDS FileOps

\* Leave at once, and abandon the operation without a word.
LeaveNow(key) ==
    /\ open /\ later = "none" /\ message # "undrawn"
    /\ op' = IF op \in Busy THEN "lost" ELSE op
    /\ Act(key) /\ UNCHANGED <<left, later, message>>

\* Queue the key behind an operation that runs, but not behind one that was
\* typed ahead and waits for the listing.
LeaveWaiting(key) ==
    /\ open /\ later = "none" /\ message # "undrawn"
    /\ IF op = "running" THEN later' = key /\ UNCHANGED <<op, open>>
       ELSE /\ op' = IF op = "waiting" THEN "lost" ELSE op
            /\ Act(key) /\ UNCHANGED later
    /\ UNCHANGED <<left, message>>

\* A quit that was typed ahead closes the screen on an error.
QuitOnError(key) == open' = (key # "quit")
===========================================================================
