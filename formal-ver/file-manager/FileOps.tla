----------------------------- MODULE FileOps ------------------------------
EXTENDS Integers, Sequences
\* A two-entry operation and a bounded FIFO of leave keys. Two is enough
\* to exercise repeated quits. The implementation accepts up to 1024.
Items == 2
Busy == {"waiting", "running"}
Keys == {"quit", "parent"}

VARIABLES op, left, later, message, open, sameDir
vars == <<op, left, later, message, open, sameDir>>

Init ==
    /\ op = "none" /\ left = Items /\ later = <<>> /\ message = "none"
    /\ open = TRUE /\ sameDir = TRUE

Start ==
    /\ open /\ op = "none" /\ op' = "waiting"
    /\ UNCHANGED <<left, later, message, open, sameDir>>

Listed ==
    /\ op = "waiting" /\ op' = "running"
    /\ UNCHANGED <<left, later, message, open, sameDir>>

\* A failed initial read takes the UI to a different directory.
Fallback ==
    /\ op = "waiting" /\ sameDir' = FALSE /\ op' = "failed"
    /\ message' = "undrawn" /\ later' = <<>> /\ UNCHANGED <<left, open>>

Work ==
    /\ op = "running" /\ left' = left - 1
    /\ op' = IF left' = 0 THEN "done" ELSE "running"
    /\ UNCHANGED <<later, message, open, sameDir>>

Fail ==
    /\ op = "running" /\ op' = "failed" /\ message' = "undrawn"
    /\ UNCHANGED <<left, later, open, sameDir>>

Escape ==
    /\ op \in Busy /\ op' = "stopped" /\ message' = "undrawn"
    /\ later' = <<>> /\ UNCHANGED <<left, open, sameDir>>

\* Successful write of a frame containing the error, not just submission.
\* A stalled terminal need never acknowledge it.
Draw ==
    /\ open /\ message = "undrawn" /\ later = <<>> /\ message' = "seen"
    /\ UNCHANGED <<op, left, later, open, sameDir>>

Act(key) == open' = (key # "quit" \/ message = "undrawn")

Leave(key) ==
    /\ open /\ Len(later) < 2 /\ message # "undrawn"
    /\ IF op \in Busy THEN later' = Append(later, key) /\ UNCHANGED open
       ELSE later = <<>> /\ Act(key) /\ UNCHANGED later
    /\ UNCHANGED <<op, left, message, sameDir>>

Follow ==
    /\ open /\ op \notin Busy /\ later # <<>> /\ later' = Tail(later)
    /\ Act(Head(later)) /\ UNCHANGED <<op, left, message, sameDir>>

Next ==
    \/ Start \/ Listed \/ Fallback \/ Work \/ Fail \/ Escape \/ Draw \/ Follow
    \/ \E key \in Keys : Leave(key)

Spec == Init /\ [][Next]_vars /\ WF_vars(Follow)

Kept == op # "lost" /\ (op = "done" <=> left = 0)
Told == ~open => op \in {"none", "done"} \/ message = "seen"
Intended == ~sameDir => op = "failed" /\ left = Items
KeyProgress ==
    WF_vars(Listed) /\ WF_vars(Work) => (later # <<>> ~> (later = <<>> \/ ~open))
===========================================================================
