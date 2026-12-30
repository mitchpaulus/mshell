------------------------------- MODULE Commit -------------------------------
\* Putting one file under its final name. Every step is one filesystem call of
\* fmPublication in mshell/FileManagerCommit.go, with the same name there.
\* Between any two of them another program can change the files, as often as it
\* likes, and keeps no copy of what it replaces. Any call can fail, before or
\* after it did its work. A kill leaves the disk as it is in some state, so an
\* invariant also says what a kill can leave.
EXTENDS Sequences
CONSTANTS Others, \* whether another program interferes
          Fails   \* whether calls fail
VARIABLES over,    \* the user agreed to overwrite the old file
          staged,  \* the source is our own temporary copy, not a public name
          discard, \* a writeFile: the old contents are given up
          swap, flag, \* what the filesystem has: exchange, rename without replacing
          src, dst, held, spare, \* the two names, and our random ones beside them
          trash,   \* what we put there
          seen,    \* when we got here, the name to remove was a second one
          theirs,  \* another program destroyed the chosen file
          lost,    \* we destroyed a file that nobody gave up
          atSrc,   \* our calls put another file at the source, and it is there
          atDst,   \* our calls put the chosen file at the destination, and it is there
          fate,    \* what we say became of the chosen file: stayed, moved or unsure
          pc
input == <<over, staged, discard, swap, flag>>
disk == <<src, dst, held, spare, trash>>
vars == <<input, disk, seen, theirs, lost, atSrc, atDst, fate, pc>>

\* The files are chosen, old and those that others put at the source (xs), at
\* the destination (xd), or there while we hold an earlier one (x2). The old
\* file is es or ed once someone wrote to it through a public name, and eh
\* through a handle while it only had a random name. It is hid after a write that
\* no look can tell: one that kept its size and time.
None == "-"
Old == {"old", "hid"}
Written == {"es", "ed", "eh"}
\* ok is no message. retry is one that says that nothing was moved. report is
\* one that names every place where something can be now. Those who asked for
\* the move decide by fate what to do next: the paste whether the entry leaves
\* the clipboard, the trash whether to keep what it needs to restore it.
Ends == {"ok", "retry", "report"}

Init ==
    /\ over \in BOOLEAN /\ staged \in BOOLEAN /\ swap \in BOOLEAN /\ flag \in BOOLEAN
    /\ discard \in {FALSE, over /\ staged}
    /\ src = "chosen" /\ dst = IF over THEN "old" ELSE None
    /\ held = None /\ spare = None /\ trash = None
    /\ seen = FALSE /\ theirs = FALSE /\ lost = FALSE
    /\ atSrc = FALSE /\ atDst = FALSE /\ fate = "stayed" /\ pc = "src1"

\* ----- Another program -----
Names == {src, dst, held, spare}
Newcomer(x, taken) == IF taken = x THEN "x2" ELSE x
AtSource ==
    /\ ~staged /\ UNCHANGED <<dst, held, spare, atDst>> /\ atSrc' = FALSE
    /\ src' \in {None, Newcomer("xs", spare)} \ {src}
AtDestination ==
    /\ UNCHANGED <<src, held, spare, atSrc>> /\ atDst' = FALSE
    /\ dst' \in {None, Newcomer("xd", held)} \ {dst}
Write ==
    UNCHANGED <<atSrc, atDst>> /\ \E new \in Written \cup {"hid"} :
        /\ CASE new = "es" -> ~staged /\ src \in Old
             [] new = "ed" -> dst \in Old
             [] new = "eh" -> Names \cap Old # {} /\ dst \notin Old /\ (staged \/ src \notin Old)
             [] new = "hid" -> "old" \in Names
        /\ LET Now(f) == IF f \in Old THEN new ELSE f
           IN src' = Now(src) /\ dst' = Now(dst) /\ held' = Now(held) /\ spare' = Now(spare)
Rename ==
    /\ ~staged /\ UNCHANGED <<held, spare>> /\ src # dst /\ atSrc' = FALSE /\ atDst' = FALSE
    /\ \/ src \in {"chosen"} \cup Old /\ dst' = src /\ src' = None
       \/ dst \in {"chosen"} \cup Old /\ src' = dst /\ dst' = None
Other ==
    /\ Others /\ pc \notin Ends /\ (AtSource \/ AtDestination \/ Write \/ Rename)
    /\ theirs' = (theirs \/ ("chosen" \in Names /\ "chosen" \notin Names'))
    /\ UNCHANGED <<input, trash, seen, lost, fate, pc>>

\* ----- Our calls -----
Go(next) == pc' = next
\* A call that did its work, and then fails all the same.
Unanswered ==
    CASE pc \in {"swap", "move", "moveLink"} -> pc \o "Dst"
      [] pc = "aside" -> "aside1"
      [] pc = "unswap" -> "src3"
      [] pc = "retire" -> "retireErr"
      [] OTHER -> "report"
Done(next) == pc' = next \/ (Fails /\ pc' = Unanswered)
\* The old file with the contents that the user agreed to replace, as far as a
\* look can tell.
Is(file, want) == file = want \/ (want = "old" /\ file \in Old)
\* A look decides where to go, and what to say of the chosen file.
See(step, is, yes, good, no, bad) ==
    /\ pc = step /\ Go(IF is THEN yes ELSE no) /\ fate' = (IF is THEN good ELSE bad)
    /\ UNCHANGED <<disk, theirs, lost>>
Look(step, file, want, yes, no) == See(step, Is(file, want), yes, fate, no, fate)
\* Not seen is not the same as not there.
Unseen == "unsure"
Arrived(step, yes, no) == See(step, dst = "chosen", yes, "moved", no, Unseen)
\* Removing a name destroys the file, unless it has another one. The chosen
\* file can be our own copy. A writeFile gives up the old file with whatever is
\* written to it once it has a random name.
Destroys(f, others) ==
    /\ f # None /\ f \notin others /\ ~(f = "chosen" /\ staged)
    /\ ~(discard /\ f \in Old \cup {"eh"})
Unlink(step, name, others, next) ==
    /\ pc = step /\ Done(next) /\ name' = None /\ UNCHANGED trash
    \* If the first name went after we saw it, that is as after any rename.
    /\ theirs' = (theirs \/ (seen /\ name = "chosen" /\ Destroys(name, others)))
    /\ lost' = (lost \/ (~seen /\ Destroys(name, others)))
Trash(step, name) ==
    /\ pc = step /\ Done("ok") /\ trash' = name /\ name' = None /\ UNCHANGED <<theirs, lost>>

Finish == IF held = None THEN "ok" ELSE IF discard THEN "drop" ELSE "trashHeld"
\* The chosen file is in place. What is left at the source has to go.
Swapped == over /\ swap
Retire == IF ~staged THEN "retire" ELSE IF Swapped /\ ~discard THEN "trashS" ELSE "unlinkS"
\* The chosen file did not get its new name, or f is unsure.
Refused(f) == IF held # None THEN "putD" ELSE IF f = "stayed" THEN "retry" ELSE "report"

Exchange(next) ==
    /\ Done(next) /\ UNCHANGED <<held, spare, trash, theirs, lost>>
    /\ src' = dst /\ dst' = src
Swap ==
    /\ pc = "swap"
    /\ IF ~swap THEN Go("aside") /\ UNCHANGED <<disk, theirs, lost>>
       ELSE IF None \in {src, dst} THEN Go("swapDst") /\ UNCHANGED <<disk, theirs, lost>>
       ELSE Exchange("src2")
Unswap ==
    /\ pc = "unswap"
    /\ IF ~swap \/ None \in {src, dst} THEN Go("src3") /\ UNCHANGED <<disk, theirs, lost>> ELSE Exchange("src3")
Aside ==
    /\ pc = "aside" /\ UNCHANGED <<src, spare, trash, theirs, lost>>
    /\ held' = dst /\ dst' = None /\ Go("aside1")

Move ==
    /\ pc = "move" /\ UNCHANGED <<held, spare, trash, theirs, lost>>
    /\ IF ~flag THEN Go("moveLink") /\ UNCHANGED <<src, dst>>
       ELSE IF src = None \/ dst # None THEN Go("moveDst") /\ UNCHANGED <<src, dst>>
       ELSE Done("dstF") /\ dst' = src /\ src' = None
MoveLink ==
    /\ pc = "moveLink" /\ UNCHANGED <<src, held, spare, trash, theirs, lost>>
    /\ IF src = None \/ dst # None THEN Go("moveLinkDst") /\ UNCHANGED dst
       ELSE Done("linked") /\ dst' = src

\* After an error of one of these three, look whether it did its work. A swap
\* did not only if the old file is still at the destination.
Settle ==
    \/ Arrived("swapDst", "src2", IF dst \in Old THEN "swapSrc" ELSE "report")
    \/ Arrived("moveDst", "dstF", "moveSrc") \/ Arrived("moveLinkDst", "linked", "moveLinkSrc")
    \/ \E step \in {"swapSrc", "moveSrc", "moveLinkSrc"} :
        See(step, src = "chosen", Refused("stayed"), "stayed", Refused("unsure"), "unsure")

UnlinkS == Unlink("unlinkS", src, {dst, held, spare}, Finish) /\ UNCHANGED <<dst, held, spare>>
Drop == Unlink("drop", held, {src, dst, spare}, "ok") /\ UNCHANGED <<src, dst, spare>>
DropSpare == Unlink("dropSpare", spare, {src, dst, held}, "dropped") /\ UNCHANGED <<src, dst, held>>
TrashS == Trash("trashS", src) /\ UNCHANGED <<dst, held, spare>>
TrashSpare == Trash("trashSpare", spare) /\ UNCHANGED <<src, dst, held>>
TrashHeld == Trash("trashHeld", held) /\ UNCHANGED <<src, dst, spare>>

RetireS ==
    /\ pc = "retire" /\ UNCHANGED <<dst, held, trash, theirs, lost>>
    /\ spare' = src /\ src' = None /\ IF src = None THEN Go("retired") ELSE Done("retired")
\* A file that never had to do with this goes back without a word.
Retired ==
    /\ pc \in {"retired", "retireErr"} /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(IF spare = None THEN IF pc = "retired" THEN Finish ELSE "report"
          ELSE IF Swapped THEN IF spare \in Old THEN "trashSpare" ELSE IF spare \in Written THEN "backS" ELSE "putS"
          ELSE IF spare = "chosen" THEN "still" ELSE "putS")

\* Put back something that was not ours to take, if its name is still free.
Put(step, to, from, others, next) ==
    \/ /\ pc = step /\ UNCHANGED <<trash, theirs, lost>>
       /\ IF ~flag THEN Go(step \o "Link") /\ UNCHANGED <<to, from>>
          ELSE IF to = None /\ from # None THEN Done(next) /\ to' = from /\ from' = None
          ELSE Go("report") /\ UNCHANGED <<to, from>>
    \/ /\ pc = step \o "Link" /\ UNCHANGED <<from, trash, theirs, lost>>
       /\ IF to = None /\ from # None THEN Done(step \o "Look") /\ to' = from ELSE Go("report") /\ UNCHANGED to
    \/ /\ pc = step \o "Look" /\ UNCHANGED <<to, from, trash, theirs, lost>>
       /\ Go(IF to = from THEN step \o "Unlink" ELSE "report")
    \/ Unlink(step \o "Unlink", from, {to} \cup others, next) /\ UNCHANGED to
PutS ==
    /\ UNCHANGED <<dst, held>>
    /\ Put("putS", src, spare, {dst, held}, Finish) \/ Put("backS", src, spare, {dst, held}, "report")
PutD == Put("putD", dst, held, {src, spare}, IF fate = "stayed" THEN "retry" ELSE "report") /\ UNCHANGED <<src, spare>>

\* A call that fails before it does anything. A look that fails has not seen
\* the file.
Fail ==
    /\ Fails /\ pc \notin Ends /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(CASE pc \in {"src1", "dst1"} -> "retry"
            [] pc \in {"swap", "move", "moveLink", "unswap", "aside", "retire"} -> Unanswered
            [] pc = "aside1" -> "putD"
            [] pc \in {"swapDst", "moveDst", "moveLinkDst", "swapSrc", "moveSrc", "moveLinkSrc"} -> Refused("unsure")
            [] pc = "src2" -> "dst3"
            [] pc \in {"retired", "retireErr", "still"} -> "backS"
            [] OTHER -> "report")
    /\ fate' = IF pc \in {"swap", "move", "moveLink", "unswap"} THEN "unsure"
               ELSE IF pc \in {"swapDst", "moveDst", "moveLinkDst", "swapSrc", "moveSrc", "moveLinkSrc", "src3",
                               "dst2", "dst3", "dstF", "linked", "still", "dropped"} THEN Unseen
               ELSE fate

\* The two names are of one file when we get to the call that removes one.
Second ==
    CASE pc' = "dropSpare" -> dst' = "chosen"
      [] pc' \in {"putSUnlink", "backSUnlink"} -> src' = spare'
      [] pc' = "putDUnlink" -> dst' = held'
      [] OTHER -> FALSE

Looks ==
    \/ Look("src1", src, "chosen", IF over THEN "dst1" ELSE "move", "retry")
    \/ Look("dst1", dst, "old", "swap", "retry")
    \/ Settle
    \/ Look("src2", src, "old", "dst2", "dst3")
    \/ Arrived("dst2", Retire, "report") \/ Arrived("dst3", "unswap", "report")
    \/ See("src3", src = "chosen", "report", "stayed", "report", "unsure")
    \/ Look("aside1", held, "old", "move", IF held = None THEN "retry" ELSE "putD")
    \/ Arrived("dstF", Finish, "report") \/ Arrived("linked", Retire, "report")
    \/ Arrived("still", "dropSpare", "backS") \/ Arrived("dropped", Finish, "report")
Calls ==
    /\ \/ Swap \/ Unswap \/ Aside \/ Move \/ MoveLink \/ UnlinkS \/ TrashS \/ RetireS \/ Retired
       \/ TrashSpare \/ DropSpare \/ TrashHeld \/ Drop \/ PutS \/ PutD
    \* Until a look, nobody knows what these did, unless the system lacks them.
    /\ fate' = IF pc \in {"swap", "move", "moveLink", "unswap"} /\ pc' \notin {"aside", "moveLink"} THEN "unsure" ELSE fate

Step ==
    /\ UNCHANGED input
    /\ Looks \/ Calls \/ Fail
    /\ seen' = Second
    /\ atSrc' = IF src' = src THEN atSrc ELSE src' \notin {None, "chosen"}
    /\ atDst' = IF dst' = dst THEN atDst ELSE dst' = "chosen" /\ held # "chosen"

Next == Step \/ Other
Spec == Init /\ [][Next]_vars /\ WF_vars(Step)

\* We destroy only what someone gave up: the old file of a writeFile. That of
\* an overwrite is in the trash, with everything that was written to it.
NoLoss == ~lost
\* Unless the message says so, no file was left under another name, and nothing
\* went to the trash that was not the old file the user agreed to replace.
Quiet == pc \in {"ok", "retry"} =>
    /\ held = None /\ spare = None /\ (staged => src = IF pc = "ok" THEN None ELSE "chosen")
    /\ src \notin {"xd", "ed", "eh"} /\ dst \notin {"xs", "es"}
    /\ trash \in {None, "old", "hid", "eh"}
\* The chosen file is always somewhere, whenever we are killed, until another
\* program replaces it.
Kept == staged \/ "chosen" \in Names \/ theirs
\* Who hears that the chosen file stayed can act as if we did nothing: no name
\* has a file that our calls put there. This is what Cut and the trash rely on.
Honest == pc \in Ends =>
    /\ fate = "stayed" => ~atSrc /\ ~atDst
    /\ pc = "retry" => fate = "stayed"
    /\ pc = "ok" => fate = "moved"
\* With nobody else around, what we say is so, whatever fails.
Exact == ~Others /\ pc \in Ends =>
    /\ fate = "stayed" => src = "chosen" /\ dst # "chosen"
    /\ fate = "moved" => dst = "chosen"
Ending == <>(pc \in Ends)

\* With nobody else around it works, the chosen file always has one of its two
\* names, a swap leaves no gap at the destination, and an overwrite can be
\* undone from the trash.
Works == ~Others /\ ~Fails =>
    /\ pc \notin {"retry", "report"}
    /\ pc = "ok" => /\ dst = "chosen" /\ src = None
                    /\ trash = IF over /\ ~discard THEN "old" ELSE None
Named == ~Others => "chosen" \in {src, dst}
NoGap == ~Others /\ over /\ swap => dst # None
=============================================================================
