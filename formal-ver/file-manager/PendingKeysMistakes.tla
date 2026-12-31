------------------------ MODULE PendingKeysMistakes -----------------------
EXTENDS PendingKeys
RestorePlaceholder == IF saved = 0 THEN 1 ELSE saved
UseOldName == current # "parent"

\* A second result takes the held listing before checking its own directory.
FlushOnLateRead ==
    /\ late /\ late' = FALSE
    /\ IF current = "held" THEN Show ELSE UNCHANGED <<entries, cursor, current>>
    /\ UNCHANGED <<saved, target, copied>>
===========================================================================
