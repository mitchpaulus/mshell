------------------------ MODULE ListingMistakes -------------------------
\* Plausible wrong versions of the steps in Listing, used by check.sh.
EXTENDS Listing

\* Read first and then watch: a change in between is not reported.
WatchLate ==
    /\ stale /\ dir \notin reading /\ ~resting
    /\ stale' = FALSE /\ watched' = dir
    /\ reading' = reading \cup {dir}
    /\ \E wrong \in {{}, IF watched = dir THEN {} ELSE {"names"}} :
        read' = [read EXCEPT ![dir] = wrong]
    /\ UNCHANGED <<dir, events, sending, names, reported, resting, sizing,
                   shownDir, shown>>

\* Forget that a read is needed when one ends, with any report during it.
ClearLate(d) ==
    /\ d \in reading /\ reading' = reading \ {d}
    /\ read' = [read EXCEPT ![d] = {}]
    /\ IF d = dir
       THEN /\ shownDir' = d /\ shown' = read[d] /\ stale' = FALSE
            /\ sizing' = "none"
       ELSE UNCHANGED <<shownDir, shown, stale, sizing>>
    /\ UNCHANGED <<dir, watch, reported, resting>>

\* Show whatever read ends.
ShowAny(d) ==
    /\ d \in reading /\ reading' = reading \ {d}
    /\ read' = [read EXCEPT ![d] = {}]
    /\ shownDir' = d /\ shown' = read[d] /\ sizing' = "none"
    /\ UNCHANGED <<dir, watch, reported, stale, resting>>

\* Wait for a read of the last directory before reading this one.
OneRead ==
    /\ stale /\ reading = {} /\ ~resting
    /\ stale' = FALSE /\ watched' = dir
    /\ reading' = {dir} /\ read' = [read EXCEPT ![dir] = {}]
    /\ UNCHANGED <<dir, events, sending, names, reported, resting, sizing,
                   shownDir, shown>>

\* Report first, and only then say that names changed.
NamesLate ==
    \/ /\ events # {} /\ ~sending /\ sending' = TRUE /\ reported' = TRUE
       /\ UNCHANGED <<dir, watched, events, names, stale, resting, reading,
                      read, sizing, shownDir, shown>>
    \/ /\ sending /\ sending' = FALSE /\ events' = {}
       /\ names' = (names \/ "names" \in events)
       /\ UNCHANGED <<dir, watched, reported, stale, resting, reading, read,
                      sizing, shownDir, shown>>

\* After a write, read only the sizes, even while the directory is read.
SizesDuringRead ==
    /\ reported /\ reported' = FALSE /\ names' = FALSE
    /\ stale' = (stale \/ names \/ watched # dir)
    /\ sizing' = IF names THEN sizing ELSE "good"
    /\ UNCHANGED <<dir, watched, events, sending, resting, reading, read,
                   shownDir, shown>>

\* Ignore reports while resting.
DeafRest ==
    /\ reported /\ reported' = FALSE /\ names' = FALSE
    /\ stale' = (stale \/ ~resting)
    /\ UNCHANGED <<dir, watched, events, sending, resting, reading, read,
                   sizing, shownDir, shown>>
=========================================================================
