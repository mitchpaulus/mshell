---------------------------- MODULE Listing -----------------------------
\* One pane of a file manager shows a directory and watches it for changes.
\* Reading a directory can take long, or hang, so the UI loop does not wait.
\* When files were only written, just their sizes are read again.

Dirs == {"x", "y"}

\* A listing has the names in a directory and the sizes of the files. It is
\* described by the parts that differ from the disk, which only the checker
\* can tell. With nothing shown, both differ.
Parts == {"names", "sizes"}

VARIABLES
    dir,       \* the directory the pane is on
    watched,   \* the directory watched, or "none"
    events,    \* the parts changed that the watch has yet to see
    sending,   \* the watch has seen a change and has yet to report it
    names,     \* the watch saw names change, or could not tell
    reported,  \* a report waits for the UI loop
    stale,     \* the pane has to read its directory
    resting,   \* the next read waits because the last one was slow
    reading,   \* the directories being read
    read,      \* for each directory being read, the parts that are wrong
    sizing,    \* the sizes being read: "none", "good" or "bad"
    shownDir,  \* the directory of the listing shown
    shown      \* the parts of it that are wrong

watch == <<watched, events, sending, names>>
vars == <<dir, watch, reported, stale, resting, reading, read, sizing,
          shownDir, shown>>

Init ==
    /\ dir \in Dirs /\ watched = "none" /\ events = {} /\ sending = FALSE
    /\ names = FALSE /\ reported = FALSE /\ stale = TRUE /\ resting = FALSE
    /\ reading = {} /\ read = [d \in Dirs |-> {}] /\ sizing = "none"
    /\ shownDir = dir /\ shown = Parts

\* Any program changes names in a directory, or writes to its files.
Change(d, part) ==
    /\ events' = IF watched = d THEN events \cup {part} ELSE events
    /\ read' = [read EXCEPT ![d] = IF d \in reading THEN @ \cup {part} ELSE @]
    /\ shown' = IF shownDir = d THEN shown \cup {part} ELSE shown
    /\ sizing' = IF shownDir = d /\ part = "sizes" /\ sizing = "good"
                 THEN "bad" ELSE sizing
    /\ UNCHANGED <<dir, watched, sending, names, reported, stale, resting,
                   reading, shownDir>>

\* The watch says that names changed before it reports. Some systems do not
\* tell, or lose events: then names may have changed. Watcher.tla checks
\* the way from the system to here.
See ==
    /\ events # {} /\ events' = {} /\ sending' = TRUE
    /\ names' \in {TRUE, names \/ "names" \in events}
    /\ UNCHANGED <<dir, watched, reported, stale, resting, reading, read,
                   sizing, shownDir, shown>>

Report ==
    /\ sending /\ sending' = FALSE /\ reported' = TRUE
    /\ UNCHANGED <<dir, watched, events, names, stale, resting, reading,
                   read, sizing, shownDir, shown>>

\* The UI loop takes a report. During a read, it causes one more read,
\* because the sizes in that read can be from before the write.
Take ==
    /\ reported /\ reported' = FALSE
    /\ IF watched = dir /\ dir \notin reading
       THEN /\ names' = FALSE
            /\ stale' = (stale \/ names)
            /\ sizing' = IF names THEN sizing ELSE "good"
       ELSE stale' = TRUE /\ UNCHANGED <<names, sizing>>
    /\ UNCHANGED <<dir, watched, events, sending, resting, reading, read,
                   shownDir, shown>>

\* The user goes to another directory. Its listing says it is loading. A
\* report of the last watch can still wait.
Go(d) ==
    /\ d # dir /\ dir' = d /\ watched' = "none" /\ events' = {}
    /\ sending' = FALSE /\ names' = FALSE /\ stale' = TRUE
    /\ resting' = FALSE /\ sizing' = "none" /\ shownDir' = d /\ shown' = Parts
    /\ UNCHANGED <<reported, reading, read>>

\* Watch the directory unless it is already, then read it. Reports during
\* the read cause one more read, however many there are.
Read ==
    /\ stale /\ dir \notin reading /\ ~resting
    /\ stale' = FALSE /\ watched' = dir
    /\ reading' = reading \cup {dir} /\ read' = [read EXCEPT ![dir] = {}]
    /\ UNCHANGED <<dir, events, sending, names, reported, resting, sizing,
                   shownDir, shown>>

\* A read ends. PendingKeys.tla checks deferral until a sequence ends.
\* Here Done means the result is released, assuming pending keys finish.
\* The sizes come with the names, or are read after. A slow read is followed
\* by a rest. The user asking for a read ends it early, which is left out.
Done(d) ==
    /\ d \in reading /\ reading' = reading \ {d}
    /\ read' = [read EXCEPT ![d] = {}]
    /\ IF d = dir
       THEN /\ shownDir' = d /\ resting' \in BOOLEAN
            /\ \/ shown' = read[d] /\ sizing' = "none"
               \/ shown' = read[d] \cup {"sizes"} /\ sizing' = "good"
       ELSE UNCHANGED <<shownDir, shown, resting, sizing>>
    /\ UNCHANGED <<dir, watch, reported, stale>>

Rest ==
    /\ resting /\ resting' = FALSE
    /\ UNCHANGED <<dir, watch, reported, stale, reading, read, sizing,
                   shownDir, shown>>

\* The sizes arrive.
Size ==
    /\ sizing # "none" /\ sizing' = "none"
    /\ shown' = IF sizing = "good" THEN shown \ {"sizes"}
                ELSE shown \cup {"sizes"}
    /\ UNCHANGED <<dir, watch, reported, stale, resting, reading, read,
                   shownDir>>

Next ==
    \/ See \/ Report \/ Take \/ Read \/ Rest \/ Size
    \/ \E d \in Dirs : Go(d) \/ Done(d) \/ \E part \in Parts : Change(d, part)

Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(See) /\ WF_vars(Report) /\ WF_vars(Take)
    /\ WF_vars(Read) /\ WF_vars(Rest)

\* The listing shown is for the directory the pane is on.
Matches == shownDir = dir

\* From some point on, the user stays in d and nothing changes there.
Settled(d) ==
    <>[](dir = d) /\ <>[][~\E part \in Parts : Change(d, part)]_vars

\* The listing then becomes right, if reading d and its sizes ends. Reading
\* some other directory may hang. The bounds on calls that hang at the same
\* time (maxListingReads, maxSizeCalls) are left out.
Convergence ==
    \A d \in Dirs : WF_vars(Done(d)) /\ WF_vars(Size) /\ Settled(d) => <>[](shown = {})
=========================================================================
