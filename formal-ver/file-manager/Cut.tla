----------------------------- MODULE Cut ----------------------------------
\* Pasting a cut of two entries over an existing one, up to the point where the
\* user hears of the first. The user authorizes an object, not its reusable
\* numeric identifier. Meanwhile the path can be cut again, and Escape can come
\* at any time: also when the filesystem call is under way, or has finished and
\* the UI does not know that yet.
EXTENDS Outcomes
VARIABLES phase,     \* prompt, ready (a worker looks), call, result, settled, done
          replaced,  \* another program put another entry at the destination
          held,      \* we keep the identity in use
          committed, clip,
          rest,      \* the second entry: waiting, moved or left
          told,      \* nothing or failure
          when       \* what happened in which phase, and how the calls ended:
                     \* what they say of the entry, and the message
vars == <<phase, replaced, held, committed, clip, rest, told, when>>

Pin == TRUE
Matches == ~replaced \/ ~held
Escaped == when.escape # "no"
\* Only an entry that is known to have stayed stays on the clipboard. Otherwise
\* the next paste could move whatever has its name by then.
Retire == when.call \in {"moved", "unsure"} /\ clip = "first"
\* A failure can also come after the entry moved, as when what is left at the
\* source cannot be taken away.
More == when.end \in Fine /\ ~Escaped
Tell == IF More /\ when.end = "ok" THEN "nothing" ELSE "failure"
\* Escape ends the wait at once, unless a call may have changed something.
Leaves == phase \in {"prompt", "ready"}

Init ==
    /\ phase = "prompt" /\ held = Pin /\ replaced = FALSE /\ committed = FALSE
    /\ clip = "first" /\ rest = "waiting" /\ told = "nothing"
    /\ when = [recut |-> "no", escape |-> "no", call |-> "no", end |-> "no"]
Open == phase \in {"prompt", "ready", "call", "result"}
Swap ==
    /\ phase = "prompt" /\ ~replaced /\ replaced' = TRUE
    /\ UNCHANGED <<phase, held, committed, clip, rest, told, when>>
Recut ==
    /\ Open /\ clip = "first" /\ clip' = "new" /\ when' = [when EXCEPT !.recut = phase]
    /\ UNCHANGED <<phase, held, replaced, committed, rest, told>>
Escape ==
    /\ Open /\ ~Escaped /\ when' = [when EXCEPT !.escape = phase]
    /\ phase' = IF Leaves THEN "settled" ELSE phase
    /\ UNCHANGED <<held, replaced, committed, clip, rest, told>>
Confirm ==
    /\ phase = "prompt" /\ phase' = "ready"
    /\ UNCHANGED <<held, replaced, committed, clip, rest, told, when>>
Start ==
    /\ phase = "ready" /\ phase' = IF Matches THEN "call" ELSE "settled"
    /\ UNCHANGED <<held, replaced, committed, clip, rest, told, when>>
Finish ==
    /\ phase = "call" /\ phase' = "result" /\ committed' \in BOOLEAN
    \* Honest and Exact in Commit are what makes this so.
    /\ \E f \in Fates :
        /\ f[1] \in {"unsure", IF committed' THEN "moved" ELSE "stayed"}
        /\ when' = [when EXCEPT !.call = f[1], !.end = f[2]]
    /\ UNCHANGED <<held, replaced, clip, rest, told>>
Account ==
    /\ phase \in {"result", "settled"} /\ phase' = "done" /\ held' = FALSE
    /\ clip' = IF Retire THEN "empty" ELSE clip
    /\ rest' = IF More THEN "moved" ELSE "left"
    /\ told' = Tell
    /\ UNCHANGED <<replaced, committed, when>>
Steps == Confirm \/ Start \/ Finish \/ Account
Next == Swap \/ Recut \/ Escape \/ Steps
Spec == Init /\ [][Next]_vars /\ WF_vars(Steps)

Target == committed => ~replaced
Settled == phase = "done" =>
    /\ clip = "first" => ~committed /\ when.call # "unsure"
    /\ clip = "empty" => committed \/ when.call = "unsure"
NewerSurvives == [][clip = "new" => clip' = "new"]_vars
\* After an Escape or a failure nothing else moves, and the user is told.
Stops == phase = "done" /\ (Escaped \/ when.end \notin Fine) => rest = "left" /\ told = "failure"
\* Without a word everything was done.
Silent == phase = "done" /\ told = "nothing" => committed /\ rest = "moved" /\ when.end = "ok"
\* An Escape before the call changes nothing.
InTime == when.escape \in {"prompt", "ready"} => ~committed
Progress == <>(phase = "done")
===========================================================================
