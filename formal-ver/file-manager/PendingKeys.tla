--------------------------- MODULE PendingKeys ----------------------------
\* A read of the current directory and one of a previous directory can end
\* between the keys of yy. The resolver saves a row at the first y and uses
\* that row at the second. Only the checker remembers the intended target.
VARIABLES entries, cursor, saved, target, copied, current, late

vars == <<entries, cursor, saved, target, copied, current, late>>
Before == <<"a", "b", "c">>
After == <<"b", "c">>

Init ==
    /\ entries = Before /\ cursor \in {1, 2}
    /\ saved = 0 /\ target = "none" /\ copied = "none"
    /\ current = "reading" /\ late = TRUE

First ==
    /\ saved = 0 /\ copied = "none"
    /\ saved' = cursor /\ target' = entries[cursor]
    /\ UNCHANGED <<entries, cursor, copied, current, late>>

Second ==
    /\ saved # 0
    /\ copied' = entries[saved] /\ saved' = 0
    /\ UNCHANGED <<entries, cursor, target, current, late>>

\* The listing preserves the selected name when possible.
Show ==
    /\ entries' = After /\ current' = "shown"
    /\ cursor' = IF entries[cursor] = "c" THEN 2 ELSE 1

Arrive ==
    /\ current = "reading"
    /\ IF saved = 0 THEN Show
       ELSE current' = "held" /\ UNCHANGED <<entries, cursor>>
    /\ UNCHANGED <<saved, target, copied, late>>

Retire ==
    /\ late /\ late' = FALSE
    /\ UNCHANGED <<entries, cursor, saved, target, copied, current>>

Release ==
    /\ current = "held" /\ saved = 0 /\ Show
    /\ UNCHANGED <<saved, target, copied, late>>

Next == First \/ Second \/ Arrive \/ Retire \/ Release
Spec == Init /\ [][Next]_vars /\ WF_vars(Release)

SameTarget == copied = "none" \/ copied = target
ReleaseAfterKeys == (current = "held" /\ saved = 0) ~> (current = "shown")
===========================================================================
