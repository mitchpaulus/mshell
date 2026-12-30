-------------------------- MODULE CommitMistakes --------------------------
EXTENDS Commit
BlindRename == command \in {"Replace", "Create"}
IgnoreCancel ==
    /\ phase = "ready" /\ phase' = "decided"
    /\ command' = Go(FALSE, same, exists, authorized)
    /\ UNCHANGED <<input, disk>>
===========================================================================
