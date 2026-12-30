--------------------------- MODULE PendingKeys ----------------------------
\* A refresh during yy, the first read after h, or a cut after a rename.
\* Only the checker remembers the intended target.
VARIABLES entries, cursor, saved, target, copied, current, late

vars == <<entries, cursor, saved, target, copied, current, late>>
Before == <<"a", "b", "c">>
After == <<"b", "c">>
Waiting == {"parent", "older", "rename"}

Init ==
    /\ \/ /\ current = "reading" /\ entries = Before /\ cursor \in {1, 2}
       \/ /\ current = "parent" /\ entries = <<>> /\ cursor = 1
       \/ /\ current \in {"older", "rename"} /\ entries = <<"a", "aa">> /\ cursor = 1
    /\ saved = 0 /\ target = "none" /\ copied = "none" /\ late = TRUE

\* A placeholder row cannot be saved. After a rename the cut waits for
\* a read started after the rename, even if an older read finishes first.
First ==
    /\ target = "none"
    /\ saved' = IF current \in Waiting THEN 0 ELSE cursor
    /\ target' = CASE current = "parent" -> "z"
                   [] current \in {"older", "rename"} -> "ab"
                   [] OTHER -> entries[cursor]
    /\ UNCHANGED <<entries, cursor, copied, current, late>>

Ready == current \notin Waiting
Resolved == IF saved = 0 THEN cursor ELSE saved

Second ==
    /\ target # "none" /\ copied = "none" /\ Ready
    /\ copied' = entries[Resolved] /\ saved' = 0
    /\ UNCHANGED <<entries, cursor, target, current, late>>

Show ==
    /\ entries' = After /\ current' = "shown"
    /\ cursor' = IF entries[cursor] = "c" THEN 2 ELSE 1

Arrive ==
    /\ current = "reading"
    /\ IF saved = 0 THEN Show
       ELSE current' = "held" /\ UNCHANGED <<entries, cursor>>
    /\ UNCHANGED <<saved, target, copied, late>>

Load ==
    /\ current \in Waiting
    /\ IF current = "older" THEN current' = "rename" /\ UNCHANGED <<entries, cursor>>
       ELSE /\ current' = "shown" /\ cursor' = 2
            /\ entries' = IF current = "parent" THEN <<"a", "z">> ELSE <<"aa", "ab">>
    /\ UNCHANGED <<saved, target, copied, late>>

Retire ==
    /\ late /\ late' = FALSE
    /\ UNCHANGED <<entries, cursor, saved, target, copied, current>>

Release ==
    /\ current = "held" /\ saved = 0 /\ Show
    /\ UNCHANGED <<saved, target, copied, late>>

Next == First \/ Second \/ Arrive \/ Load \/ Retire \/ Release
Spec == Init /\ [][Next]_vars /\ WF_vars(Release) /\ WF_vars(Load) /\ WF_vars(Second)

SameTarget == copied = "none" \/ copied = target
ReleaseAfterKeys == (current = "held" /\ saved = 0) ~> (current = "shown")
KeyCompletes == target # "none" ~> copied # "none"
===========================================================================
