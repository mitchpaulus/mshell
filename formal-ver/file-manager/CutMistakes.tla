--------------------------- MODULE CutMistakes ----------------------------
EXTENDS Cut
LatePin == FALSE
LoseResult == committed /\ clip = "first" /\ ~Escaped
ByPath == committed
IgnoreEscape == committed
Hush == IF committed THEN "nothing" ELSE "failure"
===========================================================================
