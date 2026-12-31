--------------------------- MODULE CommitMistakes ---------------------------
EXTENDS Commit
\* Look and then use a rename that replaces.
CheckThenRename ==
    /\ pc = "moveLink" /\ src # None /\ Go("linkedSrc") /\ dst' = src /\ src' = None
    /\ lost' = (lost \/ Destroys(dst, {src, held, spare})) /\ UNCHANGED <<held, spare, trash, theirs>>
\* Remove the source by its public name after looking at it.
DeleteInPlace == "unlinkS"
\* Remove the old file after a look, in place of moving it to the trash.
UnlinkOld == Unlink("trashSpare", spare, {src, dst, held}, "ok") /\ UNCHANGED <<src, dst, held>>
\* Set the source aside but take it away without a look.
BlindRetire ==
    /\ pc = "retired" /\ UNCHANGED <<disk, theirs, lost>> /\ Go(IF Swapped THEN "trashSpare" ELSE "dropSpare")
\* Remove the second name of the chosen file without a look at the first.
DropUnseen ==
    /\ pc = "retired" /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(IF Swapped THEN IF spare \in Old THEN "trashSpare" ELSE "backS"
          ELSE IF spare = "chosen" THEN "dropSpare" ELSE "putS")
\* Keep going without a word when the newcomer cannot be put back.
SilentSpare ==
    /\ pc = "putS" /\ UNCHANGED <<disk, theirs, lost>> /\ Go(Retired)
\* Undo a swap that took another file than the old one, and then remove our copy
\* as if nobody had seen it.
Undo == pc = "swapOther" /\ dst = "chosen" /\ staged
UndoSwap ==
    \/ ~Undo /\ (\E step \in Settled : SettleSrc(step) \/ SettleDst(step)) /\ UNCHANGED <<disk, theirs, lost>>
    \/ Undo /\ fate' = "stayed" /\ Exchange("clean")
\* Take a copy of ours for private because the link that we made is gone.
ForgetLink == {}
\* Take the chosen file at the destination for one that we moved there, though
\* another program can have linked it.
SeenIsMoved == "moved"
\* The same where a link stands in for a rename, and then remove the first name.
AnyLink == {"linked", "moveLink"}
\* Take a look that failed for one that saw that the file did not arrive.
BlindLook == "stayed"
\* Take an error for a call that did nothing.
TrustError ==
    CASE pc \in Shifts -> Refused("stayed")
      [] pc = "aside" -> Back
      [] pc = "retire" -> "retireErr"
      [] pc \in PutDs -> Stuck("putD")
      [] OTHER -> "report"
\* Take the source first, as with a private directory.
HideSource ==
    /\ pc = "move" /\ spare' = src /\ src' = None /\ Go("moveSrc")
    /\ UNCHANGED <<dst, held, trash, theirs, lost>>
=============================================================================
