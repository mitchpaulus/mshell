--------------------------- MODULE CutMistakes ----------------------------
EXTENDS Cut
LatePin == FALSE
LoseResult == when.call \in {"moved", "unsure"} /\ clip = "first" /\ ~Escaped
\* Take any failure for an entry that stayed.
KeepUnsure == when.call = "moved" /\ clip = "first"
ByPath == committed
IgnoreEscape == when.call = "moved"
Hush == IF when.call = "moved" THEN "nothing" ELSE "failure"
===========================================================================
