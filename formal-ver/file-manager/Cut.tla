----------------------------- MODULE Cut ----------------------------------
\* One cut and a possible newer cut at the same path. The user authorizes
\* an object, not its reusable numeric identifier. A cancellation after the
\* final check can race either outcome of the filesystem call.
VARIABLES phase, replaced, held, escaped, committed, clip
vars == <<phase, replaced, held, escaped, committed, clip>>

Pin == TRUE
Matches == ~replaced \/ ~held
Retire == committed /\ clip = "first"

Init ==
    /\ phase = "prompt" /\ held = Pin /\ replaced = FALSE /\ escaped = FALSE
    /\ committed = FALSE /\ clip = "first"
Swap ==
    /\ phase = "prompt" /\ ~replaced /\ replaced' = TRUE
    /\ UNCHANGED <<phase, held, escaped, committed, clip>>
Recut ==
    /\ clip = "first" /\ clip' = "new"
    /\ UNCHANGED <<phase, held, escaped, replaced, committed>>
Escape ==
    /\ phase \in {"prompt", "call", "result"} /\ ~escaped /\ escaped' = TRUE
    /\ UNCHANGED <<phase, held, replaced, committed, clip>>
Confirm ==
    /\ phase = "prompt" /\ phase' = IF Matches /\ ~escaped THEN "call" ELSE "result"
    /\ UNCHANGED <<held, replaced, escaped, committed, clip>>
Finish ==
    /\ phase = "call" /\ phase' = "result" /\ committed' \in BOOLEAN
    /\ UNCHANGED <<held, replaced, escaped, clip>>
Account ==
    /\ phase = "result" /\ phase' = "done" /\ held' = FALSE
    /\ clip' = IF Retire THEN "empty" ELSE clip
    /\ UNCHANGED <<replaced, escaped, committed>>
Next == Swap \/ Recut \/ Escape \/ Confirm \/ Finish \/ Account
Spec == Init /\ [][Next]_vars /\ WF_vars(Confirm) /\ WF_vars(Finish) /\ WF_vars(Account)
Target == committed => ~replaced
Settled == phase = "done" => (clip # "first" <=> committed \/ clip = "new")
NewerSurvives == [][clip = "new" => clip' = "new"]_vars
Progress == <>(phase = "done")
===========================================================================
