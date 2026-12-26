-------------------------- MODULE FileManager --------------------------
EXTENDS Naturals

CONSTANT Fault
Sizes == {"tiny", "short", "tall"}
VARIABLES phase, raw, reader, key, question,
          actual, hint, layout, screen, dirty,
          job, result, preview
Active == phase = "active"
Closing == phase \in {"suspend", "stop"}
terminal == <<phase, raw, reader, key, question>>
display == <<actual, hint, layout, screen, dirty>>
work == <<job, result, preview>>
vars == <<terminal, display, work>>

Init ==
    /\ phase = "active" /\ raw = TRUE /\ reader = FALSE /\ key = "none" /\ question = FALSE
    /\ actual \in Sizes /\ layout = actual /\ screen = "unknown"
    /\ hint = FALSE /\ dirty = TRUE
    /\ job = "idle" /\ result = "empty" /\ preview = "empty"

\* A resize can damage the frame even if the next sample sees the old size.
Resize ==
    /\ actual' \in Sizes \ {actual}
    /\ screen' = "unknown"
    /\ hint' \in {hint, TRUE}
    /\ UNCHANGED <<terminal, layout, dirty, work>>

Notify ==
    /\ ~hint /\ hint' = TRUE
    /\ UNCHANGED <<terminal, actual, layout, screen, dirty, work>>

\* A failed query consumes the hint but keeps the last valid layout.
FailedQuery ==
    /\ Active /\ hint /\ hint' = FALSE
    /\ UNCHANGED <<terminal, actual, layout, screen, dirty, work>>

\* Abstract generation identity by equality to the current generation.
\* Once stale, an old request stays stale even after a round trip.
Invalidate ==
    /\ job' = IF job = "busy" THEN "old" ELSE job
    /\ result' = IF result = "fresh" THEN "stale" ELSE result
    /\ preview' = "empty"

Sample ==
    /\ Active /\ (hint \/ Fault # "signalsOnly")
    /\ layout' = actual /\ hint' = FALSE
    /\ dirty' = (dirty \/ hint \/ layout # actual)
    /\ IF layout # actual THEN Invalidate ELSE UNCHANGED work
    /\ UNCHANGED <<terminal, actual, screen>>

Repair ==
    /\ Active /\ Fault # "noRepair" /\ ~dirty /\ dirty' = TRUE
    /\ UNCHANGED <<terminal, actual, hint, layout, screen, work>>

Paint ==
    /\ Active /\ dirty /\ screen' = layout /\ dirty' = FALSE
    /\ UNCHANGED <<terminal, actual, hint, layout, work>>

\* One outstanding read may overlap dispatch of the preceding key.
Arm ==
    /\ Active /\ ~reader /\ reader' = TRUE
    /\ UNCHANGED <<phase, raw, key, question, display, work>>

Receive ==
    /\ Active /\ reader /\ key = "none" /\ reader' = FALSE
    /\ key' \in (IF question THEN {"answer"} ELSE {"ask","move","run","quit"})
    /\ UNCHANGED <<phase, raw, question, display, work>>

Dispatch ==
    /\ Active /\ key # "none"
    /\ (Fault # "priority" \/ ~hint)
    /\ phase' = CASE key = "run" -> "suspend"
                   [] key = "quit" -> "stop"
                   [] OTHER -> phase
    /\ question' = (key = "ask") /\ key' = "none"
    /\ dirty' = TRUE
    /\ IF key \in {"move","run","quit"} THEN Invalidate ELSE UNCHANGED work
    /\ UNCHANGED <<raw, reader, actual, hint, layout, screen>>

CancelRead ==
    /\ Closing /\ reader /\ reader' = FALSE
    /\ UNCHANGED <<phase, raw, key, question, display, work>>

Release ==
    /\ Closing /\ (~reader \/ Fault = "earlyRelease")
    /\ phase' = IF phase = "suspend" THEN "external" ELSE "joining"
    /\ raw' = FALSE /\ screen' = "unknown"
    /\ UNCHANGED <<reader, key, question, actual, hint, layout, dirty, work>>

Resume ==
    /\ phase = "external" /\ phase' = "active" /\ raw' = TRUE /\ dirty' = TRUE /\ hint' = TRUE
    /\ UNCHANGED <<reader, key, question, actual, layout, screen, work>>

\* A single worker can finish another request while a result is queued.
Start ==
    /\ Active /\ job = "idle" /\ preview = "empty" /\ layout # "tiny"
    /\ result # "fresh" /\ job' = "busy"
    /\ UNCHANGED <<terminal, display, result, preview>>

Publish ==
    /\ job \in {"busy","old"} /\ result = "empty"
    /\ result' = IF job = "busy" THEN "fresh" ELSE "stale"
    /\ job' = "idle"
    /\ UNCHANGED <<terminal, display, preview>>

Consume ==
    /\ Active /\ result # "empty" /\ result' = "empty"
    /\ preview' = IF result = "fresh" \/ Fault = "acceptOld" THEN result ELSE preview
    /\ dirty' = TRUE
    /\ UNCHANGED <<terminal, actual, hint, layout, screen, job>>

StopWorker ==
    /\ phase = "joining" /\ job # "stopped"
    /\ (Fault # "blockingSend" \/ job = "idle")
    /\ job' = "stopped" /\ result' = "empty"
    /\ UNCHANGED <<terminal, display, preview>>

Finish ==
    /\ phase = "joining" /\ job = "stopped" /\ phase' = "done"
    /\ UNCHANGED <<raw, reader, key, question, display, work>>

Next ==
    \/ Resize \/ Notify \/ FailedQuery \/ Sample \/ Repair \/ Paint
    \/ Arm \/ Receive \/ Dispatch \/ CancelRead \/ Release \/ Resume
    \/ Start \/ Publish \/ Consume \/ StopWorker \/ Finish

Spec ==
    /\ Init /\ [][Next]_vars
    /\ WF_vars(Sample) /\ WF_vars(Repair) /\ WF_vars(Paint)
    /\ WF_vars(Arm)
    /\ WF_vars(Dispatch) /\ WF_vars(CancelRead) /\ WF_vars(Release)
    /\ WF_vars(Publish) /\ WF_vars(Consume) /\ WF_vars(Start)
    /\ WF_vars(StopWorker) /\ WF_vars(Finish)

Ownership ==
    /\ (raw = (Active \/ Closing))
    /\ (reader => raw)
    /\ (phase = "done" => job = "stopped")

Fresh == preview # "stale"
Modal == [][(question /\ key # "answer") => question']_vars
ReaderReady == (Active /\ ~reader) ~> (reader \/ ~Active)
PreviewProgress ==
    (<>[](Active /\ layout # "tiny" /\ key # "move") /\ \E s \in Sizes : <>[](actual = s))
    => <>[](preview = "fresh")
InputProgress == (key # "none") ~> (key = "none")
Shutdown == (key = "quit") ~> (phase = "done")
Handoff == (key = "run") ~> (phase = "external")
Convergence ==
    \A s \in Sizes : (<>[](Active /\ actual = s)) => (<>[](layout = s /\ screen = s))
=========================================================================
