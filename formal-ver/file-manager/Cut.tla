----------------------------- MODULE Cut ----------------------------------
\* Pasting a cut of two entries over an existing one, up to the point where the
\* user hears of the first, any number of times. The user cut one entry, and
\* authorizes to overwrite one. Neither a path nor a reusable numeric identifier
\* stands for them: another program can put another entry at either name.
\* Meanwhile the path can be cut again, and Escape can come at any time: also
\* when the filesystem call is under way, or has finished and the UI does not
\* know that yet.
\*
\* A paste starts with what the cut says about the entry at its path, and ends
\* with that. Nothing else goes from one to the next, so checking the Go code
\* for one paste from each start (CutReplay) covers any sequence of them.
EXTENDS Outcomes
VARIABLES phase,     \* look, prompt, ready (a worker looks), call, result, settled, done
          source,    \* the entry at the path that was cut: mine (the one that this
                     \* paste is to move), other, or left (what a move left there)
                     \* or gone
          named,     \* which one the cut on the clipboard was made of, or unknown
          start,     \* how this paste started, see Match
          pinned,    \* the entry at the source that this paste holds open
          replaced,  \* another program put another entry at the destination
          held,      \* we keep the identity in use
          moved,     \* the entry that this paste moved, or no
          clip,
          rest,      \* the second entry: waiting, moved or left
          told,      \* nothing or failure
          when       \* what happened in which phase, and how the calls ended:
                     \* what they say of the entry, and the message
names == <<source, named, start, pinned>>
vars == <<phase, names, replaced, held, moved, clip, rest, told, when>>

Pin == TRUE
Matches == ~replaced \/ ~held
\* Whether the entry at the path is the one that the cut was made of.
Match(entry, cut) == IF cut = "unknown" THEN "unknown" ELSE IF entry = cut THEN "same" ELSE "other"
\* Only that one may move.
Mine == source = "mine" /\ start # "unknown"
Escaped == when.escape # "no"
\* Only an entry that is known to have stayed stays on the clipboard. Otherwise
\* the next paste could not say more than that it is gone.
Retire == when.call \in {"moved", "unsure"} /\ clip = "first"
\* A failure can also come after the entry moved, as when what is left at the
\* source cannot be taken away.
More == when.end \in Fine /\ ~Escaped
Tell == IF More /\ when.end = "ok" THEN "nothing" ELSE "failure"
\* Escape ends the wait at once, unless a call may have changed something.
Leaves == phase \in {"prompt", "ready"}

Quiet == [sub |-> "no", recut |-> "no", first |-> "no", escape |-> "no", call |-> "no", end |-> "no"]
Init ==
    /\ phase = "look" /\ held = Pin /\ replaced = FALSE /\ moved = "no" /\ pinned = "none"
    /\ start \in {"same", "other", "unknown"}
    /\ source = IF start = "other" THEN "other" ELSE "mine"
    /\ named = IF start = "unknown" THEN "unknown" ELSE "mine"
    /\ clip = "first" /\ rest = "waiting" /\ told = "nothing" /\ when = Quiet
\* The user presses the key again. The cut that is on the clipboard now is the
\* one that this paste is about, and its entry the one that it may move.
Again ==
    /\ phase = "done" /\ clip # "empty" /\ phase' = "look"
    /\ start' = Match(source, named)
    /\ source' = IF start' = "other" THEN "other" ELSE "mine"
    /\ named' = IF start' = "unknown" THEN "unknown" ELSE "mine"
    /\ pinned' = "none" /\ moved' = "no" /\ held' = Pin /\ clip' = "first" /\ rest' = "waiting"
    /\ told' = "nothing" /\ when' = Quiet /\ replaced' = FALSE
\* Another program does something between two pastes.
Between ==
    /\ phase = "done" /\ clip # "empty" /\ source' \in {"mine", "other"} \ {source}
    /\ UNCHANGED <<phase, named, start, pinned, replaced, held, moved, clip, rest, told, when>>

Open == phase \in {"prompt", "ready", "call", "result"}
Swap ==
    /\ phase = "prompt" /\ ~replaced /\ replaced' = TRUE
    /\ UNCHANGED <<phase, names, held, moved, clip, rest, told, when>>
\* Which of the two came first says what a new cut is made of.
First(event) == IF when.first = "no" THEN event ELSE when.first
\* Another program puts another entry at the source. During the calls, that is
\* what Commit is about.
Substitute ==
    /\ phase \in {"prompt", "ready"} /\ when.sub = "no" /\ source = "mine"
    /\ source' = "other" /\ when' = [when EXCEPT !.sub = phase, !.first = First("sub")]
    /\ UNCHANGED <<phase, named, start, pinned, replaced, held, moved, clip, rest, told>>
Recut ==
    /\ Open /\ clip = "first" /\ clip' = "new" /\ when' = [when EXCEPT !.recut = phase, !.first = First("recut")]
    /\ named' = IF source = "gone" THEN "old" ELSE source \* the old entry, on its way to the trash
    /\ UNCHANGED <<phase, source, start, pinned, held, replaced, moved, rest, told>>
Escape ==
    /\ Open /\ ~Escaped /\ when' = [when EXCEPT !.escape = phase]
    /\ phase' = IF Leaves THEN "settled" ELSE phase
    /\ UNCHANGED <<names, held, replaced, moved, clip, rest, told>>
Look ==
    /\ phase = "look" /\ pinned' = source /\ phase' = IF Mine THEN "prompt" ELSE "settled"
    /\ UNCHANGED <<source, named, start, held, replaced, moved, clip, rest, told, when>>
Confirm ==
    /\ phase = "prompt" /\ phase' = "ready"
    /\ UNCHANGED <<names, held, replaced, moved, clip, rest, told, when>>
Start ==
    /\ phase = "ready" /\ phase' = IF Matches /\ source = pinned THEN "call" ELSE "settled"
    /\ UNCHANGED <<names, held, replaced, moved, clip, rest, told, when>>
Finish ==
    /\ phase = "call" /\ phase' = "result" /\ moved' \in {"no", source}
    \* Honest and Exact in Commit are what makes this so.
    /\ \E f \in Fates :
        /\ f[1] \in {"unsure", IF moved' # "no" THEN "moved" ELSE "stayed"}
        /\ when' = [when EXCEPT !.call = f[1], !.end = f[2]]
        \* Only a report says that something is still at the source.
        /\ source' = IF moved' = "no" THEN source ELSE IF f[2] = "report" THEN "left" ELSE "gone"
    /\ UNCHANGED <<named, start, pinned, held, replaced, clip, rest, told>>
Account ==
    /\ phase \in {"result", "settled"} /\ phase' = "done" /\ held' = FALSE
    /\ clip' = IF Retire THEN "empty" ELSE clip
    /\ rest' = IF More THEN "moved" ELSE "left"
    /\ told' = Tell
    /\ UNCHANGED <<names, replaced, moved, when>>
Steps == Look \/ Confirm \/ Start \/ Finish \/ Account
Once == Swap \/ Substitute \/ Recut \/ Escape \/ Steps
Next == Once \/ Between \/ Again
Spec == Init /\ [][Next]_vars /\ WF_vars(Steps)

Target == moved # "no" => ~replaced
\* No paste ever moves another entry than the one that was cut.
Same == moved \in {"no", "mine"} /\ (moved # "no" => start = "same")
Settled == phase = "done" =>
    /\ clip = "first" => moved = "no" /\ when.call # "unsure"
    /\ clip = "empty" => moved # "no" \/ when.call = "unsure"
NewerSurvives == [][clip = "new" /\ phase # "done" => clip' = "new"]_vars
\* After an Escape or a failure nothing else moves, and the user is told.
Stops == phase = "done" /\ (Escaped \/ when.end \notin Fine) => rest = "left" /\ told = "failure"
\* Without a word everything was done.
Silent == phase = "done" /\ told = "nothing" => moved = "mine" /\ rest = "moved" /\ when.end = "ok"
\* An Escape before the call changes nothing.
InTime == when.escape \in {"prompt", "ready"} => moved = "no"
Progress == [](phase = "look" => <>(phase = "done"))
===========================================================================
