------------------------ MODULE PendingKeysMistakes -----------------------
EXTENDS PendingKeys

\* A second result takes the held listing before checking its own directory.
FlushOnLateRead ==
    /\ late /\ late' = FALSE
    /\ IF current = "held" THEN Show ELSE UNCHANGED <<entries, cursor, current>>
    /\ UNCHANGED <<saved, target, copied>>
===========================================================================
