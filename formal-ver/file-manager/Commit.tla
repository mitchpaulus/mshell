----------------------------- MODULE Commit -------------------------------
EXTENDS DecisionTable
\* One installation. Both public names can change before capture, and a
\* competing writer can take either name while its entry is held privately.
VARIABLES cancelled, same, exists, authorized, phase, disk, saved, command,
          source, incoming
input == <<cancelled, same, exists, authorized>>
files == <<disk, saved, source, incoming>>
vars == <<input, phase, files, command>>

Init ==
    /\ cancelled \in BOOLEAN /\ same \in BOOLEAN
    /\ exists \in BOOLEAN /\ authorized \in BOOLEAN
    /\ phase = "ready" /\ command = "none" /\ saved = "empty"
    /\ disk = IF exists THEN "old" ELSE "empty"
    /\ source = "chosen" /\ incoming = "empty"

Decide ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(cancelled, same, exists, authorized)
    /\ UNCHANGED <<input, files>>

Other ==
    /\ \/ /\ phase = "decided" /\ disk \in {"empty", "old"} /\ disk' = "other"
       \/ /\ phase \in {"held", "captured"} /\ disk = "empty" /\ disk' = "late"
    /\ UNCHANGED <<input, phase, command, saved, source, incoming>>

ChangeSource ==
    /\ \/ /\ phase \in {"decided", "held"} /\ source = "chosen" /\ source' = "substitute"
       \/ /\ phase = "captured" /\ source = "empty" /\ source' = "refill"
    /\ UNCHANGED <<input, phase, command, disk, saved, incoming>>

Save ==
    /\ phase = "decided" /\ command = "Replace" /\ disk # "empty"
    /\ saved' = disk /\ disk' = "empty" /\ phase' = "held"
    /\ UNCHANGED <<input, command, source, incoming>>

CanCapture == (phase = "decided" /\ command = "Create") \/ (phase = "held" /\ saved = "old")

Capture ==
    /\ CanCapture /\ phase' = "captured"
    /\ incoming' = source /\ source' = "empty"
    /\ UNCHANGED <<input, command, disk, saved>>

CanPublish == disk = "empty" /\ incoming = "chosen"

\* Independent restores. An occupied name leaves a recovery file.
RestoreSource ==
    IF source = "empty" THEN source' = incoming /\ incoming' = "empty"
    ELSE UNCHANGED <<source, incoming>>

RestoreDestination ==
    IF disk = "empty" THEN disk' = saved /\ saved' = "empty"
    ELSE UNCHANGED <<disk, saved>>

Rollback == phase' = "failed" /\ RestoreSource /\ RestoreDestination

Finish ==
    /\ phase \in {"decided", "held", "captured"}
    /\ \/ /\ phase = "captured" /\ CanPublish /\ phase' = "done"
          /\ disk' = incoming /\ saved' = "empty" /\ incoming' = "empty"
          /\ UNCHANGED source
       \/ Rollback
    /\ UNCHANGED <<input, command>>

Next == Decide \/ Other \/ ChangeSource \/ Save \/ Capture \/ Finish
Spec == Init /\ [][Next]_vars

Authorized == phase = "done" => same /\ ~cancelled /\ (~exists \/ authorized)
Preserved == [][\A file \in {"other", "late", "refill", "substitute"} :
                    file \in {disk, saved, source, incoming} =>
                    file \in {disk', saved', source', incoming'}]_vars
Accounted == (disk = "chosen") <=> (phase = "done")
===========================================================================
