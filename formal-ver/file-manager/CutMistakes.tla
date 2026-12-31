--------------------------- MODULE CutMistakes ----------------------------
EXTENDS Cut
LatePin == FALSE
LoseResult == when.call \in {"moved", "unsure"} /\ clip = "first" /\ ~Escaped
\* Take any failure for an entry that stayed.
KeepUnsure == when.call = "moved" /\ clip = "first"
ByPath == moved # "no"
\* Take whatever is at the path for what was cut.
AnyEntry == TRUE
\* The same for a cut that does not say what it was made of.
AnyUnknown == source = "mine"
IgnoreEscape == when.end \in Fine
\* Go on after a failure that came once the entry had moved.
IgnoreFailure == when.call = "moved" /\ ~Escaped
Hush == IF when.end \in Fine THEN "nothing" ELSE "failure"
===========================================================================
