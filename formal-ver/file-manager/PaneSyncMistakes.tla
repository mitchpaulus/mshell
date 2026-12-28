------------------------ MODULE PaneSyncMistakes ------------------------
\* Plausible wrong versions of the steps in PaneSync, used by check.sh.
EXTENDS PaneSync

\* Look for a hub and start one without a lock: another may start in between.
NoGate(p) ==
    /\ p \in alive /\ conn[p] = "none"
    /\ StartHub(p) \/ Connect(p)
    /\ UNCHANGED <<alive, made, file, view>>

\* Tell panes about an edit that is not saved yet.
SaveLater(p) ==
    /\ p \in made /\ conn[p] \in hubs /\ p \notin held[conn[p]]
    /\ held' = [held EXCEPT ![conn[p]] = @ \union {p}]
    /\ UNCHANGED <<alive, hubs, conn, made, file, view>>

\* Do nothing when the connection to the hub closes.
MissHubLoss(h) ==
    /\ h \in hubs /\ hubs' = hubs \ {h}
    /\ UNCHANGED <<alive, conn, made, held, file, view>>

\* Forget the edits a hub had not confirmed when it went away.
NoResend(h) ==
    /\ h \in hubs /\ hubs' = hubs \ {h}
    /\ conn' = [p \in Panes |-> IF conn[p] = h THEN "none" ELSE conn[p]]
    /\ made' = {p \in made : p \in file \/ conn[p] # h}
    /\ UNCHANGED <<alive, held, file, view>>
=========================================================================
