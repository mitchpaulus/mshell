---------------------------- MODULE Listing -----------------------------
\* One pane of a file manager shows a directory and watches it for changes.
\* Reading a directory can take long, or hang, so the UI loop does not wait.

Dirs == {"x", "y"}

\* A listing is "good" if it matches the disk, "bad" if the directory changed
\* since reading it began, or "none". Only the checker can tell good from bad.
VARIABLES
    dir,       \* the directory the pane is on
    watched,   \* the directory watched, or "none"
    reported,  \* the pane has to read its directory
    read,      \* for each directory, the listing being read
    shownDir,  \* the directory of the listing shown
    shown      \* the listing shown

vars == <<dir, watched, reported, read, shownDir, shown>>

Init ==
    /\ dir \in Dirs /\ watched = "none" /\ reported = TRUE
    /\ read = [d \in Dirs |-> "none"] /\ shownDir = dir /\ shown = "none"

Spoil(listing) == IF listing = "good" THEN "bad" ELSE listing

\* Any program changes a directory. Watcher.tla checks delivery separately.
Change(d) ==
    /\ reported' = (reported \/ watched = d)
    /\ read' = [read EXCEPT ![d] = Spoil(@)]
    /\ shown' = IF shownDir = d THEN Spoil(shown) ELSE shown
    /\ UNCHANGED <<dir, watched, shownDir>>

\* The user goes to another directory. Its listing says it is loading.
Go(d) ==
    /\ d # dir /\ dir' = d /\ watched' = "none" /\ reported' = TRUE
    /\ shownDir' = d /\ shown' = "none"
    /\ UNCHANGED read

\* Clear the report, watch the directory unless it is already, then read it.
\* Reports during the read cause one more read, however many there are.
Read ==
    /\ reported /\ read[dir] = "none"
    /\ reported' = FALSE /\ watched' = dir
    /\ read' = [read EXCEPT ![dir] = "good"]
    /\ UNCHANGED <<dir, shownDir, shown>>

\* A read ends. PendingKeys.tla checks deferral until a sequence ends.
\* Here Done means the result is released, assuming pending keys finish.
Done(d) ==
    /\ read[d] # "none" /\ read' = [read EXCEPT ![d] = "none"]
    /\ IF d = dir THEN shownDir' = d /\ shown' = read[d]
       ELSE UNCHANGED <<shownDir, shown>>
    /\ UNCHANGED <<dir, watched, reported>>

Next == Read \/ \E d \in Dirs : Change(d) \/ Go(d) \/ Done(d)

Spec == Init /\ [][Next]_vars /\ WF_vars(Read)

\* The listing shown is for the directory the pane is on.
Matches == shownDir = dir

\* From some point on, the user stays in d and nothing changes there.
Settled(d) == <>[](dir = d) /\ <>[][~Change(d)]_vars

\* The listing then becomes right, if reading d ends. Reading some other
\* directory may hang.
Convergence ==
    \A d \in Dirs : WF_vars(Done(d)) /\ Settled(d) => <>[](shown = "good")
=========================================================================
