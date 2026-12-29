----------------------------- MODULE FileOps ------------------------------
EXTENDS Integers
\* Something the user asked for, such as a paste, a delete, a rename or a copy
\* to the system clipboard, and then a key to quit or to go to the parent.
\* The operation can wait for a listing or a disk that never answers.
Items == 2
Busy == {"waiting", "running"}

VARIABLES
    op,       \* "none", then "waiting" for the listing, "running", and at last
              \* "done", "failed", "stopped" by Escape, or "lost"
    left,     \* the entries it has not handled yet
    later,    \* the key queued behind it: "none", "quit" or "parent"
    message,  \* why it was not finished: "none", "undrawn" or "seen"
    open      \* the file manager runs

vars == <<op, left, later, message, open>>

Init ==
    /\ op = "none" /\ left = Items /\ later = "none" /\ message = "none"
    /\ open = TRUE

Start ==
    /\ open /\ op = "none" /\ op' = "waiting"
    /\ UNCHANGED <<left, later, message, open>>

Listed ==
    /\ op = "waiting" /\ op' = "running"
    /\ UNCHANGED <<left, later, message, open>>

Work ==
    /\ op = "running" /\ left' = left - 1
    /\ op' = IF left' = 0 THEN "done" ELSE "running"
    /\ UNCHANGED <<later, message, open>>

Fail ==
    /\ op = "running" /\ op' = "failed" /\ message' = "undrawn"
    /\ UNCHANGED <<left, later, open>>

\* Escape says that it stopped waiting, and drops the keys typed ahead.
Escape ==
    /\ op \in Busy /\ op' = "stopped" /\ message' = "undrawn"
    /\ later' = "none" /\ UNCHANGED <<left, open>>

\* The screen is drawn before more input is read.
Draw ==
    /\ open /\ message = "undrawn" /\ later = "none" /\ message' = "seen"
    /\ UNCHANGED <<op, left, later, open>>

\* A quit does nothing but keep a message that was not drawn yet.
Act(key) == open' = (key # "quit" \/ message = "undrawn")

\* A key typed while the operation is under way is queued.
Leave(key) ==
    /\ open /\ later = "none" /\ message # "undrawn"
    /\ IF op \in Busy THEN later' = key /\ UNCHANGED open
       ELSE Act(key) /\ UNCHANGED later
    /\ UNCHANGED <<op, left, message>>

Follow ==
    /\ open /\ op \notin Busy /\ later # "none" /\ later' = "none"
    /\ Act(later) /\ UNCHANGED <<op, left, message>>

Next ==
    \/ Start \/ Listed \/ Work \/ Fail \/ Escape \/ Draw \/ Follow
    \/ \E key \in {"quit", "parent"} : Leave(key)

Spec == Init /\ [][Next]_vars /\ WF_vars(Draw) /\ WF_vars(Follow)

\* Only Escape or an error ends an operation early.
Kept == op # "lost" /\ (op = "done" => left = 0)

\* When the file manager is gone, the operation is finished or the user saw
\* why not.
Told == ~open => op \in {"none", "done"} \/ message = "seen"

\* If the disk answers, the queued key gets its turn.
KeyProgress ==
    WF_vars(Listed) /\ WF_vars(Work) => (later # "none" ~> later = "none")
===========================================================================
