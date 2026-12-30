--------------------------- MODULE CommitMistakes ---------------------------
EXTENDS Commit
\* Look and then use a rename that replaces.
CheckThenRename ==
    /\ pc = "moveLink" /\ Go("dstF") /\ dst' = src /\ src' = None
    /\ lost' = (lost \/ Destroys(dst, {src, held, spare})) /\ UNCHANGED <<held, spare, away>>
\* Remove the source by its public name after looking at it.
DeleteInPlace == "unlinkS"
\* Set the source aside but remove it without a look.
BlindRetire ==
    /\ pc = "retire" /\ UNCHANGED <<dst, held, away, lost>>
    /\ spare' = src /\ src' = None /\ Go(IF src = None THEN Finish ELSE "dropSpare")
\* Keep going without a word when the newcomer cannot be put back.
SilentSpare ==
    /\ pc = "putS" /\ UNCHANGED <<disk>> /\ Go(Finish)
\* Say that nothing was moved once the swap is undone.
TrustUndo ==
    /\ pc = "unswap" /\ Go("retry") /\ UNCHANGED <<held, spare, away, lost>>
    /\ IF None \in {src, dst} THEN UNCHANGED <<src, dst>> ELSE src' = dst /\ dst' = src
\* Take the source first, as with a private directory.
HideSource ==
    /\ pc = "move" /\ spare' = src /\ src' = None /\ Go("dstF")
    /\ UNCHANGED <<dst, held, away, lost>>
=============================================================================
