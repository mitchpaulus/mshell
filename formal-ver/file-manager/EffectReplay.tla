---------------------------- MODULE EffectReplay --------------------------
EXTENDS Integers, Sequences, Effects
\* One row per attempted filesystem action or environmental change.
\* Columns are action, success, source, destination, incoming, saved, cancelled.
VARIABLES run, pos, want
vars == <<run, pos, want>>
trace == Runs[run]
s == trace[pos]
replace == trace[1][4] = "old"
undo == IF replace THEN "RestoreDestination" ELSE "Rejected"
external == {"substitute", "refill", "late", "cancel"}
terminal == {"Installed", "Rejected"}

NextAction(a, ok) ==
    CASE a = "Start" -> IF replace THEN "Save" ELSE "Capture"
      [] a = "Save" -> IF ok THEN "CheckSaved" ELSE "Rejected"
      [] a = "CheckSaved" -> IF ok THEN "Capture" ELSE "RestoreDestination"
      [] a = "Capture" -> IF ok THEN "CheckIncoming" ELSE undo
      [] a = "CheckIncoming" -> IF ok THEN "Publish" ELSE "RestoreSource"
      [] a = "Publish" -> IF ok THEN (IF replace THEN "Cleanup" ELSE "Installed") ELSE "RestoreSource"
      [] a = "RestoreSource" -> undo
      [] a = "RestoreDestination" -> "Rejected"
      [] a = "Cleanup" -> "Installed"
      [] OTHER -> want

Names(x) == <<x[3], x[4], x[5], x[6]>>
Effect(x, y) ==
    LET a == y[1]
        ok == y[2]
        before == Names(x)
        after == Names(y)
        empty == "empty"
    IN /\ y[7] = (x[7] \/ a = "cancel")
       /\ CASE a = "Save" -> ok /\ x[4] = "old" /\ after = <<x[3], empty, empty, x[4]>>
            [] a = "Capture" -> ok /\ after = <<empty, x[4], x[3], x[6]>>
            [] a = "CheckSaved" -> after = before /\ ok = (~x[7] /\ x[6] = "old")
            [] a = "CheckIncoming" -> after = before /\ ok = (~x[7] /\ x[5] = "chosen")
            [] a = "Publish" ->
                 /\ ~x[7] /\ x[5] = "chosen" /\ ok = (x[4] = empty)
                 /\ after = IF ok THEN <<x[3], x[5], empty, x[6]>> ELSE before
            [] a = "RestoreSource" ->
                 /\ ok = (x[3] = empty)
                 /\ after = IF ok THEN <<x[5], x[4], empty, x[6]>> ELSE before
            [] a = "RestoreDestination" ->
                 /\ ok = (x[4] = empty)
                 /\ after = IF ok THEN <<x[3], x[6], x[5], empty>> ELSE before
            [] a = "Cleanup" -> ok /\ after = <<x[3], x[4], empty, empty>>
            [] a \in {"substitute", "refill"} -> after = <<a, x[4], x[5], x[6]>>
            [] a = "late" -> after = <<x[3], a, x[5], x[6]>>
            [] a = "cancel" -> after = before
            [] OTHER -> FALSE

Init ==
    /\ run \in DOMAIN Runs /\ pos = 1
    /\ want = NextAction("Start", TRUE)

Advance ==
    /\ pos < Len(trace) /\ pos' = pos + 1 /\ UNCHANGED run
    /\ LET y == trace[pos+1] IN want' = NextAction(y[1], y[2])

Spec == Init /\ [][Advance]_vars
Starts == pos = 1 =>
    /\ Len(Runs) = 11 /\ s = <<"Start", TRUE, "chosen", IF replace THEN "old" ELSE "empty", "empty", "empty", FALSE>>
Complete == (pos = Len(trace)) <=> (want \in terminal)
Refines == [][/\ pos < Len(trace)
              /\ LET y == trace[pos+1] IN
                   /\ (y[1] = want \/ y[1] \in external)
                   /\ Effect(s,y)]_vars
===========================================================================
