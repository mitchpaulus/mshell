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

\* Cancellation observed before the publication boundary prevents commit.
\* Cancellation after that boundary belongs to the batch controller.
Cancel ==
    /\ phase \in {"held", "captured"} /\ ~cancelled /\ cancelled' = TRUE
    /\ UNCHANGED <<same, exists, authorized, phase, command, files>>

CanPublish == ~cancelled /\ disk = "empty" /\ incoming = "chosen"

\* Independent restores. An occupied name leaves a recovery file.
RestoreSource ==
    \/ source = "empty" /\ source' = incoming /\ incoming' = "empty"
    \/ UNCHANGED <<source, incoming>>  \* occupied or I/O failure

RestoreDestination ==
    \/ disk = "empty" /\ disk' = saved /\ saved' = "empty"
    \/ UNCHANGED <<disk, saved>>

Rollback == phase' = "failed" /\ RestoreSource /\ RestoreDestination

Finish ==
    /\ phase \in {"decided", "held", "captured"}
    /\ \/ /\ phase = "captured" /\ CanPublish /\ phase' = "done"
          /\ disk' = incoming /\ saved' = "empty" /\ incoming' = "empty"
          /\ UNCHANGED source
       \/ Rollback
    /\ UNCHANGED <<input, command>>

Next == Cancel \/ Decide \/ Other \/ ChangeSource \/ Save \/ Capture \/ Finish
Spec == Init /\ [][Next]_vars

Authorized ==
    /\ (phase = "decided" /\ cancelled) => command = "Cancel"
    /\ phase = "done" => same /\ ~cancelled /\ (~exists \/ authorized)
Preserved == [][\A file \in {"other", "late", "refill", "substitute"} :
                    file \in {disk, saved, source, incoming} =>
                    file \in {disk', saved', source', incoming'}]_vars
KeepsOld == [][(saved = "old" /\ phase' = "failed") =>
                  "old" \in {disk', saved'}]_vars
KeepsIncoming == [][(incoming # "empty" /\ phase' = "failed") =>
                       incoming \in {source', incoming'}]_vars
Accounted == (disk = "chosen") <=> (phase = "done")
===========================================================================
