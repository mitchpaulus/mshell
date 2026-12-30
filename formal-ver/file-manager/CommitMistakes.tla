-------------------------- MODULE CommitMistakes --------------------------
EXTENDS Commit
BlindRename == incoming = "chosen"
BlindReplace == (phase = "decided" /\ command = "Create") \/ phase = "held"
BlindSource == disk = "empty"
BlindRestore ==
    /\ phase' = "failed" /\ RestoreSource
    /\ IF saved # "empty" THEN disk' = saved /\ saved' = "empty"
       ELSE UNCHANGED <<disk, saved>>
BlindSourceRestore ==
    IF phase = "captured" THEN source' = incoming /\ incoming' = "empty"
    ELSE UNCHANGED <<source, incoming>>
IgnoreCancel ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(FALSE, same, exists, authorized)
    /\ UNCHANGED <<input, files>>
===========================================================================
