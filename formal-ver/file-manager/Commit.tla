----------------------------- MODULE Commit -------------------------------
EXTENDS DecisionTable
\* One installation. The environment may create the name between the
\* decision and the OS call. Permission is specific to the observed entry.
VARIABLES cancelled, same, exists, authorized, phase, disk, command
input == <<cancelled, same, exists, authorized>>
vars == <<input, phase, disk, command>>

Init ==
    /\ cancelled \in BOOLEAN /\ same \in BOOLEAN
    /\ exists \in BOOLEAN /\ authorized \in BOOLEAN
    /\ phase = "ready" /\ command = "none"
    /\ disk = IF exists THEN "old" ELSE "empty"

Decide ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(cancelled, same, exists, authorized)
    /\ UNCHANGED <<input, disk>>

Other ==
    /\ phase = "decided" /\ disk = "empty" /\ disk' = "other"
    /\ UNCHANGED <<input, phase, command>>

CanPublish == command = "Replace" \/ (command = "Create" /\ disk = "empty")

Finish ==
    /\ phase = "decided"
    /\ \/ /\ CanPublish /\ phase' = "done" /\ disk' = "new"
       \/ /\ phase' = "failed" /\ UNCHANGED disk
    /\ UNCHANGED <<input, command>>

Next == Decide \/ Other \/ Finish
Spec == Init /\ [][Next]_vars

Authorized == disk = "new" => same /\ ~cancelled /\ (~exists \/ authorized)
Preserved == [][disk = "other" => disk' = "other"]_vars
Accounted == (disk = "new") <=> (phase = "done")
===========================================================================
