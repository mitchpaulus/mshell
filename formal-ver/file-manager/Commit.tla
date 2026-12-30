------------------------------- MODULE Commit -------------------------------
\* Putting one file under its final name. Every step is one filesystem call of
\* fmPublication in mshell/FileManagerCommit.go, with the same name there.
\* Between any two of them another program can change the files, as often as it
\* likes, and keeps no copy of what it replaces. Any call can fail. A kill
\* leaves the disk as it is in some state, so an invariant also says what a
\* kill can leave.
EXTENDS Sequences
CONSTANT Others \* whether another program interferes and calls fail
VARIABLES over,    \* the user agreed to overwrite the old file
          staged,  \* the source is our own temporary copy, not a public name
          discard, \* a writeFile: the old contents are given up
          swap, flag, \* what the filesystem has: exchange, rename without replacing
          src, dst, held, spare, \* the two names, and our random ones beside them
          trash,   \* what we put there
          seen,    \* when we got here, the name to remove was a second one
          theirs,  \* another program destroyed the chosen file
          lost,    \* we destroyed a file that nobody gave up
          pc
input == <<over, staged, discard, swap, flag>>
disk == <<src, dst, held, spare, trash>>
vars == <<input, disk, seen, theirs, lost, pc>>

\* The files are chosen, old and those that others put at the source (xs), at
\* the destination (xd), or there while we hold an earlier one (x2). The old
\* file is es or ed once someone wrote to it through a public name, and eh
\* through a handle while it only had a random name. It is hid after a write that
\* no look can tell: one that kept its size and time.
None == "-"
Old == {"old", "hid"}
Written == {"es", "ed", "eh"}
\* ok is no message. retry is one that says that nothing was moved. report is
\* one that names every place where something can be now.
Ends == {"ok", "retry", "report"}

Init ==
    /\ over \in BOOLEAN /\ staged \in BOOLEAN /\ swap \in BOOLEAN /\ flag \in BOOLEAN
    /\ discard \in {FALSE, over /\ staged}
    /\ src = "chosen" /\ dst = IF over THEN "old" ELSE None
    /\ held = None /\ spare = None /\ trash = None
    /\ seen = FALSE /\ theirs = FALSE /\ lost = FALSE /\ pc = "src1"

\* ----- Another program -----
Names == {src, dst, held, spare}
Newcomer(x, taken) == IF taken = x THEN "x2" ELSE x
AtSource ==
    /\ ~staged /\ UNCHANGED <<dst, held, spare>>
    /\ src' \in {None, Newcomer("xs", spare)} \ {src}
AtDestination ==
    /\ UNCHANGED <<src, held, spare>>
    /\ dst' \in {None, Newcomer("xd", held)} \ {dst}
Write ==
    \E new \in Written \cup {"hid"} :
        /\ CASE new = "es" -> ~staged /\ src \in Old
             [] new = "ed" -> dst \in Old
             [] new = "eh" -> Names \cap Old # {} /\ dst \notin Old /\ (staged \/ src \notin Old)
             [] new = "hid" -> "old" \in Names
        /\ LET Now(f) == IF f \in Old THEN new ELSE f
           IN src' = Now(src) /\ dst' = Now(dst) /\ held' = Now(held) /\ spare' = Now(spare)
Rename ==
    /\ ~staged /\ UNCHANGED <<held, spare>> /\ src # dst
    /\ \/ src \in {"chosen"} \cup Old /\ dst' = src /\ src' = None
       \/ dst \in {"chosen"} \cup Old /\ src' = dst /\ dst' = None
Other ==
    /\ Others /\ pc \notin Ends /\ (AtSource \/ AtDestination \/ Write \/ Rename)
    /\ theirs' = (theirs \/ ("chosen" \in Names /\ "chosen" \notin Names'))
    /\ UNCHANGED <<input, trash, seen, lost, pc>>

\* ----- Our calls -----
Go(next) == pc' = next
\* The old file with the contents that the user agreed to replace, as far as a
\* look can tell.
Is(file, want) == file = want \/ (want = "old" /\ file \in Old)
Look(step, file, want, yes, no) ==
    /\ pc = step /\ Go(IF Is(file, want) THEN yes ELSE no) /\ UNCHANGED <<disk, theirs, lost>>
\* Removing a name destroys the file, unless it has another one. The chosen
\* file can be our own copy. A writeFile gives up the old file with whatever is
\* written to it once it has a random name.
Destroys(f, others) ==
    /\ f # None /\ f \notin others /\ ~(f = "chosen" /\ staged)
    /\ ~(discard /\ f \in Old \cup {"eh"})
Unlink(step, name, others, next) ==
    /\ pc = step /\ Go(next) /\ name' = None /\ UNCHANGED trash
    \* If the first name went after we saw it, that is as after any rename.
    /\ theirs' = (theirs \/ (seen /\ name = "chosen" /\ Destroys(name, others)))
    /\ lost' = (lost \/ (~seen /\ Destroys(name, others)))
Trash(step, name) ==
    /\ pc = step /\ Go("ok") /\ trash' = name /\ name' = None /\ UNCHANGED <<theirs, lost>>

Finish == IF held = None THEN "ok" ELSE IF discard THEN "drop" ELSE "trashHeld"
\* The chosen file is in place. What is left at the source has to go.
Swapped == over /\ swap
Retire == IF ~staged THEN "retire" ELSE IF Swapped /\ ~discard THEN "trashS" ELSE "unlinkS"
\* The destination is taken, or the source is gone.
Refused == IF held = None THEN "retry" ELSE "putD"

Exchange(next) ==
    /\ Go(next) /\ UNCHANGED <<held, spare, trash, theirs, lost>>
    /\ src' = dst /\ dst' = src
Swap ==
    /\ pc = "swap"
    /\ IF ~swap THEN Go("aside") /\ UNCHANGED <<disk, theirs, lost>>
       ELSE IF None \in {src, dst} THEN Go("retry") /\ UNCHANGED <<disk, theirs, lost>>
       ELSE Exchange("src2")
Unswap ==
    /\ pc = "unswap"
    /\ IF None \in {src, dst} THEN Go("report") /\ UNCHANGED <<disk, theirs, lost>> ELSE Exchange("report")
Aside ==
    /\ pc = "aside" /\ UNCHANGED <<src, spare, trash, theirs, lost>>
    /\ held' = dst /\ dst' = None /\ Go(IF dst = None THEN "retry" ELSE "aside1")

Move ==
    /\ pc = "move" /\ UNCHANGED <<held, spare, trash, theirs, lost>>
    /\ IF ~flag THEN Go("moveLink") /\ UNCHANGED <<src, dst>>
       ELSE IF src = None \/ dst # None THEN Go(Refused) /\ UNCHANGED <<src, dst>>
       ELSE Go("dstF") /\ dst' = src /\ src' = None
MoveLink ==
    /\ pc = "moveLink" /\ UNCHANGED <<src, held, spare, trash, theirs, lost>>
    /\ IF src = None \/ dst # None THEN Go(Refused) /\ UNCHANGED dst
       ELSE Go("linked") /\ dst' = src

UnlinkS == Unlink("unlinkS", src, {dst, held, spare}, Finish) /\ UNCHANGED <<dst, held, spare>>
Drop == Unlink("drop", held, {src, dst, spare}, "ok") /\ UNCHANGED <<src, dst, spare>>
DropSpare == Unlink("dropSpare", spare, {src, dst, held}, "dropped") /\ UNCHANGED <<src, dst, held>>
TrashS == Trash("trashS", src) /\ UNCHANGED <<dst, held, spare>>
TrashSpare == Trash("trashSpare", spare) /\ UNCHANGED <<src, dst, held>>
TrashHeld == Trash("trashHeld", held) /\ UNCHANGED <<src, dst, spare>>

RetireS ==
    /\ pc = "retire" /\ UNCHANGED <<dst, held, trash, theirs, lost>>
    /\ spare' = src /\ src' = None /\ Go(IF src = None THEN Finish ELSE "retired")
\* A file that never had to do with this goes back without a word.
Retired ==
    /\ pc = "retired" /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(IF Swapped THEN IF spare \in Old THEN "trashSpare" ELSE IF spare \in Written THEN "backS" ELSE "putS"
          ELSE IF spare = "chosen" THEN "still" ELSE "putS")

\* Put back something that was not ours to take, if its name is still free.
Put(step, to, from, others, next) ==
    \/ /\ pc = step /\ UNCHANGED <<trash, theirs, lost>>
       /\ IF ~flag THEN Go(step \o "Link") /\ UNCHANGED <<to, from>>
          ELSE IF to = None THEN Go(next) /\ to' = from /\ from' = None
          ELSE Go("report") /\ UNCHANGED <<to, from>>
    \/ /\ pc = step \o "Link" /\ UNCHANGED <<from, trash, theirs, lost>>
       /\ IF to = None THEN Go(step \o "Look") /\ to' = from ELSE Go("report") /\ UNCHANGED to
    \/ /\ pc = step \o "Look" /\ UNCHANGED <<to, from, trash, theirs, lost>>
       /\ Go(IF to = from THEN step \o "Unlink" ELSE "report")
    \/ Unlink(step \o "Unlink", from, {to} \cup others, next) /\ UNCHANGED to
PutS ==
    /\ UNCHANGED <<dst, held>>
    /\ Put("putS", src, spare, {dst, held}, Finish) \/ Put("backS", src, spare, {dst, held}, "report")
PutD == Put("putD", dst, held, {src, spare}, "retry") /\ UNCHANGED <<src, spare>>

\* A call that fails does nothing. A look that fails has not seen the file.
Fail ==
    /\ Others /\ pc \notin Ends /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(CASE pc \in {"src1", "dst1", "swap", "aside"} -> "retry"
            [] pc \in {"aside1", "move", "moveLink"} -> Refused
            [] pc = "src2" -> "dst3"
            [] pc \in {"retired", "still"} -> "backS"
            [] OTHER -> "report")

\* The two names are of one file when we get to the call that removes one.
Second ==
    CASE pc' = "dropSpare" -> dst' = "chosen"
      [] pc' \in {"putSUnlink", "backSUnlink"} -> src' = spare'
      [] pc' = "putDUnlink" -> dst' = held'
      [] OTHER -> FALSE

Step ==
    /\ UNCHANGED input
    /\ \/ Look("src1", src, "chosen", IF over THEN "dst1" ELSE "move", "retry")
       \/ Look("dst1", dst, "old", "swap", "retry")
       \/ Swap \/ Look("src2", src, "old", "dst2", "dst3")
       \/ Look("dst2", dst, "chosen", Retire, "report")
       \/ Look("dst3", dst, "chosen", "unswap", "report") \/ Unswap
       \/ Aside \/ Look("aside1", held, "old", "move", "putD")
       \/ Move \/ Look("dstF", dst, "chosen", Finish, "report")
       \/ MoveLink \/ Look("linked", dst, "chosen", Retire, "report")
       \/ UnlinkS \/ TrashS \/ RetireS \/ Retired \/ TrashSpare
       \/ Look("still", dst, "chosen", "dropSpare", "backS") \/ DropSpare
       \/ Look("dropped", dst, "chosen", Finish, "report")
       \/ TrashHeld \/ Drop \/ PutS \/ PutD \/ Fail
    /\ seen' = Second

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
Ending == <>(pc \in Ends)

\* With nobody else around it works, the chosen file always has one of its two
\* names, a swap leaves no gap at the destination, and an overwrite can be
\* undone from the trash.
Works == ~Others =>
    /\ pc \notin {"retry", "report"}
    /\ pc = "ok" => /\ dst = "chosen" /\ src = None
                    /\ trash = IF over /\ ~discard THEN "old" ELSE None
Named == ~Others => "chosen" \in {src, dst}
NoGap == ~Others /\ over /\ swap => dst # None
=============================================================================
