--------------------------- MODULE CutMistakes ----------------------------
EXTENDS Cut
LatePin == FALSE
LoseResult == committed /\ clip = "first" /\ ~escaped
ByPath == committed
===========================================================================
