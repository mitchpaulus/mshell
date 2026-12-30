----------------------------- MODULE Commit -------------------------------
EXTENDS DecisionTable
\* One installation. Another writer can replace the observed entry
\* before backup, or occupy the name before installation or rollback.
VARIABLES cancelled, same, exists, authorized, phase, disk, saved, command
input == <<cancelled, same, exists, authorized>>
vars == <<input, phase, disk, saved, command>>

Init ==
    /\ cancelled \in BOOLEAN /\ same \in BOOLEAN
    /\ exists \in BOOLEAN /\ authorized \in BOOLEAN
    /\ phase = "ready" /\ command = "none" /\ saved = "empty"
    /\ disk = IF exists THEN "old" ELSE "empty"

Decide ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(cancelled, same, exists, authorized)
    /\ UNCHANGED <<input, disk, saved>>

Other ==
    /\ \/ /\ phase = "decided" /\ disk \in {"empty", "old"} /\ disk' = "other"
       \/ /\ phase = "held" /\ disk = "empty" /\ disk' = "late"
    /\ UNCHANGED <<input, phase, command, saved>>

Save ==
    /\ phase = "decided" /\ command = "Replace" /\ disk # "empty"
    /\ saved' = disk /\ disk' = "empty" /\ phase' = "held"
    /\ UNCHANGED <<input, command>>

CanPublish ==
    /\ disk = "empty"
    /\ command = "Create" \/ (command = "Replace" /\ saved = "old")

\* Restore exclusively. When another writer wins, retain the backup.
Rollback ==
    /\ phase' = "failed"
    /\ IF disk = "empty" THEN disk' = saved /\ saved' = "empty"
       ELSE UNCHANGED <<disk, saved>>

Finish ==
    /\ phase \in {"decided", "held"}
    /\ \/ /\ CanPublish /\ phase' = "done" /\ disk' = "new" /\ saved' = "empty"
       \/ Rollback
    /\ UNCHANGED <<input, command>>

Next == Decide \/ Other \/ Save \/ Finish
Spec == Init /\ [][Next]_vars

Authorized == disk = "new" => same /\ ~cancelled /\ (~exists \/ authorized)
Preserved == [][\A file \in {"other", "late"} :
                    file \in {disk, saved} => file \in {disk', saved'}]_vars
Accounted == (disk = "new") <=> (phase = "done")
===========================================================================
