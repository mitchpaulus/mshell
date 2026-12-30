-------------------------- MODULE CommitMistakes --------------------------
EXTENDS Commit
BlindRename == ~cancelled /\ incoming = "chosen"
BlindReplace == (phase = "decided" /\ command = "Create") \/ phase = "held"
BlindSource == ~cancelled /\ disk = "empty"
BlindRestore ==
    /\ phase' = "failed" /\ RestoreSource
    /\ IF saved # "empty" THEN disk' = saved /\ saved' = "empty"
       ELSE UNCHANGED <<disk, saved>>
BlindSourceRestore ==
    IF phase = "captured" THEN source' = incoming /\ incoming' = "empty"
    ELSE UNCHANGED <<source, incoming>>
DropOld ==
    /\ phase' = "failed" /\ RestoreSource
    /\ IF phase = "captured" THEN UNCHANGED disk /\ saved' = "empty"
       ELSE RestoreDestination
DropIncoming ==
    /\ phase' = "failed" /\ RestoreDestination
    /\ UNCHANGED source /\ incoming' = "empty"
IgnoreLateCancel == disk = "empty" /\ incoming = "chosen"
IgnoreCancel ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(FALSE, same, exists, authorized)
    /\ UNCHANGED <<input, files>>
===========================================================================
