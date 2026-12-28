------------------------ MODULE ListingMistakes -------------------------
\* Plausible wrong versions of the steps in Listing, used by check.sh.
EXTENDS Listing

\* Read first and then watch: a change in between is not reported.
WatchLate ==
    /\ reported /\ read[dir] = "none"
    /\ reported' = FALSE /\ watched' = dir
    /\ \E listing \in {"good", IF watched = dir THEN "good" ELSE "bad"} :
        read' = [read EXCEPT ![dir] = listing]
    /\ UNCHANGED <<dir, shownDir, shown>>

\* Clear the report when the read ends, with any that came during it.
ClearLate(d) ==
    /\ read[d] # "none" /\ read' = [read EXCEPT ![d] = "none"]
    /\ IF d = dir THEN shownDir' = d /\ shown' = read[d] /\ reported' = FALSE
       ELSE UNCHANGED <<shownDir, shown, reported>>
    /\ UNCHANGED <<dir, watched>>

\* Show whatever read ends.
ShowAny(d) ==
    /\ read[d] # "none" /\ read' = [read EXCEPT ![d] = "none"]
    /\ shownDir' = d /\ shown' = read[d]
    /\ UNCHANGED <<dir, watched, reported>>

\* Wait for a read of the last directory before reading this one.
OneRead ==
    /\ reported /\ \A d \in Dirs : read[d] = "none"
    /\ reported' = FALSE /\ watched' = dir
    /\ read' = [read EXCEPT ![dir] = "good"]
    /\ UNCHANGED <<dir, shownDir, shown>>
=========================================================================
