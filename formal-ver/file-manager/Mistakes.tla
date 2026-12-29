---------------------------- MODULE Mistakes ----------------------------
\* Plausible wrong versions of the steps in FileManager. check.sh puts each
\* in place of the right one and requires TLC to find the problem.
EXTENDS FileManager

\* Draw only when the size is seen to change.
RedrawOnChange ==
    /\ active /\ resized
    /\ IF layout # actual THEN Draw
       ELSE resized' = FALSE /\ UNCHANGED <<layout, intact, preview>>
    /\ UNCHANGED <<active, input, actual, job>>

\* The goroutine reads the input itself instead of reporting it.
ReadAhead ==
    /\ asked /\ typed # "none" /\ key = "none" /\ asked' = FALSE
    /\ key' = typed /\ typed' = "none"
    /\ UNCHANGED <<active, ready, stuck, screen>>

\* Read after a report without looking again.
TrustReport ==
    /\ active /\ ready /\ key = "none" /\ ready' = FALSE
    /\ key' = typed /\ typed' = "none" /\ stuck' = (typed = "none")
    /\ UNCHANGED <<active, asked, screen>>

\* Wait for the preview worker before leaving.
JoinWorker ==
    /\ active /\ key # "none" /\ key' = "none"
    /\ key = "leave" => job = "none"
    /\ active' = (key = "stay")
    /\ UNCHANGED <<asked, ready, typed, stuck, screen>>

\* Keep the preview when the size changes.
KeepPreview ==
    /\ resized' = FALSE /\ layout' = actual /\ intact' = TRUE
    /\ UNCHANGED preview

\* Take a result without checking what it was made for.
AcceptOld ==
    /\ active /\ job # "none" /\ job' = "none" /\ preview' = job
    /\ UNCHANGED <<active, input, actual, resized, layout, intact>>
=========================================================================
