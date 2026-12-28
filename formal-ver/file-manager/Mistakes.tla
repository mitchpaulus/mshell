---------------------------- MODULE Mistakes ----------------------------
\* Plausible wrong versions of the steps in FileManager. check.sh puts each
\* in place of the right one and requires TLC to find the problem.
EXTENDS FileManager

\* Draw only when the size is seen to change.
RedrawOnChange ==
    /\ active /\ resized
    /\ IF layout # actual THEN Draw
       ELSE resized' = FALSE /\ UNCHANGED <<layout, intact, preview>>
    /\ UNCHANGED <<active, reading, key, actual, job>>

\* Tell the reader to read again before handling the key.
ReadAhead ==
    /\ active /\ key # "none" /\ key' = "none"
    /\ active' = (key = "stay") /\ reading' = TRUE
    /\ UNCHANGED <<actual, resized, layout, intact, job, preview>>

\* Wait for the preview worker before leaving.
JoinWorker ==
    /\ active /\ key # "none" /\ key' = "none"
    /\ key = "leave" => job = "none"
    /\ active' = (key = "stay") /\ reading' = active'
    /\ UNCHANGED <<actual, resized, layout, intact, job, preview>>

\* Keep the preview when the size changes.
KeepPreview ==
    /\ resized' = FALSE /\ layout' = actual /\ intact' = TRUE
    /\ UNCHANGED preview

\* Take a result without checking what it was made for.
AcceptOld ==
    /\ active /\ job # "none" /\ job' = "none" /\ preview' = job
    /\ UNCHANGED <<active, reading, key, actual, resized, layout, intact>>
=========================================================================
