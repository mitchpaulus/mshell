-------------------------- MODULE FileManager --------------------------
\* The event loop of the file manager: a UI loop, a goroutine that reads the
\* terminal, and a preview worker. Only the UI loop draws.

Sizes == {"short", "tall"}

VARIABLES
    active,   \* the file manager has the terminal
    reading,  \* the reader is blocked in a read of the terminal
    key,      \* what was read and not handled yet: "none", "stay" or "leave"
    actual,   \* the size of the terminal
    resized,  \* the system reported a resize that is not handled yet
    layout,   \* the size the UI last drew for
    intact,   \* that frame is undamaged on the screen (the UI cannot see this)
    job,      \* the size the worker is making a preview for, or "none"
    preview   \* the size the preview held was made for, or "none"

vars == <<active, reading, key, actual, resized, layout, intact, job, preview>>

\* The model starts after the first frame.
Init ==
    /\ active = TRUE /\ reading = TRUE /\ key = "none"
    /\ actual \in Sizes /\ resized = FALSE /\ layout = actual /\ intact = TRUE
    /\ job = "none" /\ preview = "none"

\* A resize damages the frame, even if a second one restores the size before
\* the UI looks. The system reports it: SIGWINCH, or a Windows input record.
Resize ==
    /\ actual' \in Sizes \ {actual} /\ resized' = TRUE /\ intact' = FALSE
    /\ UNCHANGED <<active, reading, key, layout, job, preview>>

\* Clear the report, then query the size, drop a preview made for another size, and draw everything.
Draw ==
    /\ resized' = FALSE /\ layout' = actual /\ intact' = TRUE
    /\ preview' = IF preview = actual THEN preview ELSE "none"

\* After every report, even if the size turns out to be the same.
Redraw ==
    /\ active /\ resized /\ Draw
    /\ UNCHANGED <<active, reading, key, actual, job>>

\* The reader hands over what it read and waits to be told to read again.
Receive ==
    /\ reading /\ reading' = FALSE /\ key' \in {"stay", "leave"}
    /\ UNCHANGED <<active, actual, resized, layout, intact, job, preview>>

\* Leaving gives the terminal to a child or, on quit, back to the shell.
\* The reader reads again only if the file manager stays.
Dispatch ==
    /\ active /\ key # "none" /\ key' = "none"
    /\ active' = (key = "stay") /\ reading' = active'
    /\ UNCHANGED <<actual, resized, layout, intact, job, preview>>

\* The child ended. Quitting is leaving without this step.
Resume ==
    /\ ~active /\ active' = TRUE /\ reading' = TRUE /\ Draw
    /\ UNCHANGED <<key, actual, job>>

Request ==
    /\ active /\ job = "none" /\ preview = "none" /\ job' = layout
    /\ UNCHANGED <<active, reading, key, actual, resized, layout, intact, preview>>

\* The UI loop takes the worker's result, and keeps it if it still fits.
Deliver ==
    /\ active /\ job # "none" /\ job' = "none"
    /\ preview' = IF job = layout THEN job ELSE preview
    /\ UNCHANGED <<active, reading, key, actual, resized, layout, intact>>

Next == Resize \/ Redraw \/ Receive \/ Dispatch \/ Resume \/ Request \/ Deliver

\* Only the UI loop's own steps are sure to happen. A child may run forever,
\* a key may never come, and a preview may hang.
Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Redraw) /\ WF_vars(Dispatch) /\ WF_vars(Request)

\* No read is outstanding while something else has the terminal, and the
\* reader is never left waiting with nothing to handle.
Ownership == reading = (active /\ key = "none")

\* A preview held is one made for the size drawn.
Fresh == preview \in {"none", layout}

\* Every key is handled, whatever the worker and the terminal do.
InputProgress == key # "none" ~> key = "none"

Settled(s) == <>[](active /\ actual = s)

\* Once resizing stops, the screen is right and stays right.
Convergence == \A s \in Sizes : Settled(s) => <>[](layout = s /\ intact)

\* The preview follows, if previews finish.
PreviewProgress ==
    WF_vars(Deliver) => \A s \in Sizes : Settled(s) => <>[](preview = s)
=========================================================================
