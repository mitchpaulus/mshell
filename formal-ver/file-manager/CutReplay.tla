----------------------------- MODULE CutReplay ----------------------------
EXTENDS Cut, SwapCut, EscapeCut, NewCut
VARIABLE sample
all == <<sample, vars>>
Begin ==
    /\ sample \in {SwapCutSample, EscapeCutSample, NewCutSample}
    /\ phase = "result" /\ held = TRUE
    /\ replaced = sample[1] /\ escaped = sample[2]
    /\ committed = sample[3] /\ clip = sample[4]

Observe ==
    /\ phase = "result" /\ phase' = "done" /\ held' = FALSE
    /\ clip' = sample[5]
    /\ UNCHANGED <<replaced, escaped, committed, sample>>

ReplaySpec == Begin /\ [][Observe]_all
Refines == [][Account]_vars
===========================================================================
