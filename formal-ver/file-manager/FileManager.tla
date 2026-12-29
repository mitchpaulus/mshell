-------------------------- MODULE FileManager --------------------------
\* The event loop of the file manager: a UI loop, a goroutine that waits until
\* the terminal has input, and a preview worker. Only the UI loop reads and
\* draws.

Sizes == {"short", "tall"}

VARIABLES
    active,   \* the file manager has the terminal
    asked,    \* the waiting goroutine was asked to report input
    ready,    \* its report waits for the UI loop. It can be out of date
    typed,    \* the input in the terminal: "none", "stay" or "leave"
    key,      \* what was read and not handled yet, likewise
    stuck,    \* the UI loop is blocked in a read of the terminal
    actual,   \* the size of the terminal
    resized,  \* the system reported a resize that is not handled yet
    layout,   \* the size the UI last drew for
    intact,   \* that frame is undamaged on the screen (the UI cannot see this)
    job,      \* the size the worker is making a preview for, or "none"
    preview   \* the size the preview held was made for, or "none"

input == <<asked, ready, typed, key, stuck>>
screen == <<actual, resized, layout, intact, job, preview>>
vars == <<active, input, screen>>

\* The model starts after the first frame.
Init ==
    /\ active = TRUE /\ asked = FALSE /\ ready = FALSE /\ typed = "none"
    /\ key = "none" /\ stuck = FALSE
    /\ actual \in Sizes /\ resized = FALSE /\ layout = actual /\ intact = TRUE
    /\ job = "none" /\ preview = "none"

\* A resize damages the frame, even if a second one restores the size before
\* the UI looks. The system reports it: SIGWINCH, or a Windows input record.
Resize ==
    /\ actual' \in Sizes \ {actual} /\ resized' = TRUE /\ intact' = FALSE
    /\ UNCHANGED <<active, input, layout, job, preview>>

\* Clear the report, then query the size, drop a preview made for another size, and draw everything.
Draw ==
    /\ resized' = FALSE /\ layout' = actual /\ intact' = TRUE
    /\ preview' = IF preview = actual THEN preview ELSE "none"

\* After every report, even if the size turns out to be the same.
Redraw ==
    /\ active /\ resized /\ Draw
    /\ UNCHANGED <<active, input, actual, job>>

Type ==
    /\ typed = "none" /\ typed' \in {"stay", "leave"}
    /\ UNCHANGED <<active, asked, ready, key, stuck, screen>>

\* The UI loop asks also while a command is under way, which can then give the
\* terminal to a child with the question still open.
Ask ==
    /\ active /\ ~asked /\ ~ready /\ asked' = TRUE
    /\ UNCHANGED <<active, ready, typed, key, stuck, screen>>

\* The goroutine reports input and leaves it in the terminal.
Notice ==
    /\ asked /\ typed # "none" /\ asked' = FALSE /\ ready' = TRUE
    /\ UNCHANGED <<active, typed, key, stuck, screen>>

\* A child reads what is typed while it has the terminal.
ChildRead ==
    /\ ~active /\ typed # "none" /\ typed' = "none"
    /\ UNCHANGED <<active, asked, ready, key, stuck, screen>>

\* The UI loop takes the report. It looks again whether there is input, since
\* a child may have read what was reported.
Receive ==
    /\ active /\ ready /\ key = "none" /\ ready' = FALSE
    /\ key' = typed /\ typed' = "none"
    /\ UNCHANGED <<active, asked, stuck, screen>>

\* Leaving gives the terminal to a child or, on quit, back to the shell.
Dispatch ==
    /\ active /\ key # "none" /\ key' = "none"
    /\ active' = (key = "stay")
    /\ UNCHANGED <<asked, ready, typed, stuck, screen>>

\* The child ended. Quitting is leaving without this step.
Resume ==
    /\ ~active /\ active' = TRUE /\ Draw
    /\ UNCHANGED <<input, actual, job>>

Request ==
    /\ active /\ job = "none" /\ preview = "none" /\ job' = layout
    /\ UNCHANGED <<active, input, actual, resized, layout, intact, preview>>

\* The UI loop takes the worker's result, and keeps it if it still fits.
Deliver ==
    /\ active /\ job # "none" /\ job' = "none"
    /\ preview' = IF job = layout THEN job ELSE preview
    /\ UNCHANGED <<active, input, actual, resized, layout, intact>>

Next ==
    \/ Resize \/ Redraw \/ Type \/ Ask \/ Notice \/ ChildRead \/ Receive
    \/ Dispatch \/ Resume \/ Request \/ Deliver

\* Only the steps of the UI loop and the waiting goroutine are sure to
\* happen. A child may run forever, a key may never come, and a preview may
\* hang.
Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Redraw) /\ WF_vars(Dispatch) /\ WF_vars(Request)
    /\ WF_vars(Ask) /\ WF_vars(Notice) /\ WF_vars(Receive)

\* The file manager never holds input that was typed for a child.
Ownership == active \/ key = "none"

\* The UI loop never blocks in a read.
Unblocked == ~stuck

\* A preview held is one made for the size drawn.
Fresh == preview \in {"none", layout}

\* Every key is handled, whatever the worker and the terminal do.
InputProgress ==
    /\ key # "none" ~> key = "none"
    /\ typed # "none" ~> (typed = "none" \/ ~active)

Settled(s) == <>[](active /\ actual = s)

\* Once resizing stops, the screen is right and stays right.
Convergence == \A s \in Sizes : Settled(s) => <>[](layout = s /\ intact)

\* The preview follows, if previews finish.
PreviewProgress ==
    WF_vars(Deliver) => \A s \in Sizes : Settled(s) => <>[](preview = s)
=========================================================================
