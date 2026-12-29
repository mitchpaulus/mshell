---------------------------- MODULE PaneSync ----------------------------
\* File managers in several panes share the clipboard and the bookmarks.
\* Each connects over a socket to one background process, the hub. Only the
\* hub uses the file.

Panes == {"a", "b"}

\* This model checks hub lifetime with one additive edit per pane.
\* Replies.tla checks acknowledgements, save errors and graceful shutdown.
VARIABLES
    alive,  \* the panes still running
    hubs,   \* the hubs running, each named after the pane that started it
    conn,   \* the hub each pane is connected to, or "none"
    made,   \* the edits made by users
    held,   \* the contents each hub has in memory
    file,   \* the contents of the file
    view,   \* the contents each pane shows
    apart   \* the panes that gave up on hubs, said so, and work on their own

vars == <<alive, hubs, conn, made, held, file, view, apart>>

Init ==
    /\ alive = Panes /\ hubs = {} /\ conn = [p \in Panes |-> "none"]
    /\ made = {} /\ held = [p \in Panes |-> {}] /\ file = {}
    /\ view = [p \in Panes |-> {}] /\ apart = {}

\* Start a hub, which reads the file, and connect to it.
StartHub(p) ==
    /\ hubs' = hubs \union {p} /\ conn' = [conn EXCEPT ![p] = p]
    /\ held' = [held EXCEPT ![p] = file]

Connect(p) ==
    /\ \E h \in hubs : conn' = [conn EXCEPT ![p] = h]
    /\ UNCHANGED <<hubs, held>>

\* Connect to the hub, or start one if there is none. A lock held for just
\* this step makes it one step.
Join(p) ==
    /\ p \in alive \ apart /\ conn[p] = "none"
    /\ IF hubs = {} THEN StartHub(p) ELSE Connect(p)
    /\ UNCHANGED <<alive, made, file, view, apart>>

\* No hub can start, or hubs keep going away. The pane does not try again by
\* itself, since that would be polling.
GiveUp(p) ==
    /\ p \in alive \ apart /\ conn[p] = "none" /\ apart' = apart \union {p}
    /\ UNCHANGED <<alive, hubs, conn, made, held, file, view>>

\* The user cuts, copies or sets a bookmark. This waits for nothing.
Edit(p) ==
    /\ p \in alive \ made /\ made' = made \union {p} /\ apart' = apart \ {p}
    /\ UNCHANGED <<alive, hubs, conn, held, file, view>>

\* A pane that gave up tries again at the next edit, here the same one.
EditAgain(p) ==
    /\ p \in apart \intersect made /\ apart' = apart \ {p}
    /\ UNCHANGED <<alive, hubs, conn, made, held, file, view>>

\* The hub gets an edit from a pane and saves it. A pane sends an edit again
\* to the next hub if this one goes away without confirming it.
Apply(p) ==
    /\ p \in made /\ conn[p] \in hubs /\ p \notin held[conn[p]]
    /\ held' = [held EXCEPT ![conn[p]] = @ \union {p}]
    /\ file' = held'[conn[p]]
    /\ UNCHANGED <<alive, hubs, conn, made, view, apart>>

\* The hub sends a pane all it holds. Only the newest contents matter, so a
\* slow pane may miss some in between.
Tell(p) ==
    /\ conn[p] \in hubs /\ view' = [view EXCEPT ![p] = held[conn[p]]]
    /\ UNCHANGED <<alive, hubs, conn, made, held, file, apart>>

\* A pane disappears at any point. The hub does not notice, except
\* that it may choose to stop after the last one.
Stop(p) ==
    /\ p \in alive /\ alive' = alive \ {p} /\ apart' = apart \ {p}
    /\ conn' = [conn EXCEPT ![p] = "none"] /\ view' = [view EXCEPT ![p] = {}]
    /\ UNCHANGED <<hubs, made, held, file>>

\* A hub stops or crashes, at any point. The system closes its connections,
\* so its panes know at once.
StopHub(h) ==
    /\ h \in hubs /\ hubs' = hubs \ {h}
    /\ conn' = [p \in Panes |-> IF conn[p] = h THEN "none" ELSE conn[p]]
    /\ held' = [held EXCEPT ![h] = {}]
    /\ UNCHANGED <<alive, made, file, view, apart>>

Next == \E p \in Panes :
    Join(p) \/ GiveUp(p) \/ Edit(p) \/ EditAgain(p) \/ Apply(p) \/ Tell(p)
    \/ Stop(p) \/ StopHub(p)

Spec ==
    /\ Init /\ [][Next]_vars
    /\ \A p \in Panes : WF_vars(Join(p)) /\ WF_vars(Apply(p)) /\ WF_vars(Tell(p))

\* What a pane has shown is never lost.
Saved == \A p \in Panes : view[p] \subseteq file

\* From some point on, no hub stops. One that always crashes gets nowhere.
Steady == <>[][hubs \subseteq hubs']_hubs

\* Every edit is saved, unless its pane stops first or says that it gave up.
EditProgress ==
    Steady => \A p \in Panes :
        p \in made ~> (p \in file \/ p \notin alive \/ p \in apart)

\* An edit ends giving up.
EditRetries == [][\A p \in made' \ made : p \notin apart']_vars

\* Every running pane ends up showing what is saved, unless it gives up.
\* Together says that from some point on none does.
Together == <>[](apart = {})
Convergence ==
    Steady /\ Together =>
        \A p \in Panes : <>[](p \in alive => view[p] = file)
=========================================================================
