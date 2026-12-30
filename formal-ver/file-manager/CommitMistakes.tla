-------------------------- MODULE CommitMistakes --------------------------
EXTENDS Commit
BlindRename == command \in {"Replace", "Create"}
BlindReplace == disk = "empty" /\ (command = "Create" \/ phase = "held")
BlindRestore ==
    /\ phase' = "failed"
    /\ IF phase = "held" THEN disk' = saved /\ saved' = "empty"
       ELSE UNCHANGED <<disk, saved>>
IgnoreCancel ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(FALSE, same, exists, authorized)
    /\ UNCHANGED <<input, disk, saved>>
===========================================================================
