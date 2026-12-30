------------------------------- MODULE Commit -------------------------------
\* Putting one file under its final name. Every step is one filesystem call of
\* fmPublication.run in mshell/FileManagerCommit.go, with the same name there.
\* Between any two of them another program can change the public names, as
\* often as it likes. A kill leaves the disk as it is in some state, so an
\* invariant also says what a kill can leave.
CONSTANT Others \* whether another program interferes
VARIABLES over,   \* the user agreed to overwrite the old file
          staged, \* the source is our own temporary copy, not a public name
          swap, flag, \* what the filesystem has: exchange, rename without replacing
          src, dst, held, spare, \* the two names, and our random ones beside them
          away,   \* another program took the chosen file elsewhere
          lost,   \* we destroyed a file that nobody agreed to
          pc
input == <<over, staged, swap, flag>>
disk == <<src, dst, held, spare, away, lost>>
vars == <<input, disk, pc>>

\* xs and xd are other files, put at the source or the destination. es and ed
\* are the old file with contents written through that name since the question.
None == "-"
\* ok is no message. retry is one that says that nothing was moved. report is
\* one that names every place where something can be now.
Ends == {"ok", "retry", "report"}

Init ==
    /\ over \in BOOLEAN /\ staged \in BOOLEAN /\ swap \in BOOLEAN /\ flag \in BOOLEAN
    /\ src = "chosen" /\ dst = IF over THEN "old" ELSE None
    /\ held = None /\ spare = None /\ away = FALSE /\ lost = FALSE /\ pc = "src1"

\* ----- Another program -----
Edited(f, new) == IF f = "old" THEN new ELSE f
AtSource ==
    /\ ~staged /\ UNCHANGED <<dst, held, spare>>
    /\ src' \in {None, "xs"} \ {src} /\ away' = (away \/ src = "chosen")
AtDestination ==
    /\ UNCHANGED <<src, held, spare>>
    /\ dst' \in {None, "xd"} \ {dst} /\ away' = (away \/ dst = "chosen")
Edit ==
    \E new \in {"es", "ed"} :
        /\ IF new = "es" THEN ~staged /\ src = "old" ELSE dst = "old"
        /\ src' = Edited(src, new) /\ dst' = Edited(dst, new)
        /\ held' = Edited(held, new) /\ spare' = Edited(spare, new) /\ UNCHANGED away
Rename ==
    /\ ~staged /\ UNCHANGED <<held, spare>> /\ src # dst
    /\ \/ src \in {"chosen", "old"} /\ dst' = src /\ src' = None /\ away' = (away \/ dst = "chosen")
       \/ dst \in {"chosen", "old"} /\ src' = dst /\ dst' = None /\ away' = (away \/ src = "chosen")
Other ==
    /\ Others /\ pc \notin Ends /\ (AtSource \/ AtDestination \/ Edit \/ Rename)
    /\ UNCHANGED <<input, lost, pc>>

\* ----- Our calls -----
Go(next) == pc' = next
Look(step, file, want, yes, no) ==
    /\ pc = step /\ Go(IF file = want THEN yes ELSE no) /\ UNCHANGED disk
\* Removing a name destroys the file, unless the chosen one is also elsewhere.
Destroys(f, others) == f \notin {None, "old"} /\ ~(f = "chosen" /\ (away \/ "chosen" \in others))

Finish == IF held = None THEN "ok" ELSE "drop"
\* The chosen file is in place. What is left at the source has to go.
Retire == IF staged THEN "unlinkS" ELSE "retire"
Expected == IF over /\ swap THEN "old" ELSE "chosen"
\* The destination is taken, or the source is gone.
Refused == IF held = None THEN "retry" ELSE "putD"

Swap ==
    /\ pc = "swap" /\ UNCHANGED <<held, spare, away, lost>>
    /\ IF ~swap THEN Go("aside") /\ UNCHANGED <<src, dst>>
       ELSE IF None \in {src, dst} THEN Go("retry") /\ UNCHANGED <<src, dst>>
       ELSE Go("src2") /\ src' = dst /\ dst' = src
Unswap ==
    /\ pc = "unswap" /\ Go("report") /\ UNCHANGED <<held, spare, away, lost>>
    /\ IF None \in {src, dst} THEN UNCHANGED <<src, dst>> ELSE src' = dst /\ dst' = src
Aside ==
    /\ pc = "aside" /\ UNCHANGED <<src, spare, away, lost>>
    /\ held' = dst /\ dst' = None /\ Go(IF dst = None THEN "retry" ELSE "aside1")

Move ==
    /\ pc = "move" /\ UNCHANGED <<held, spare, away, lost>>
    /\ IF ~flag THEN Go("moveLink") /\ UNCHANGED <<src, dst>>
       ELSE IF src = None \/ dst # None THEN Go(Refused) /\ UNCHANGED <<src, dst>>
       ELSE Go("dstF") /\ dst' = src /\ src' = None
MoveLink ==
    /\ pc = "moveLink" /\ UNCHANGED <<src, held, spare, away, lost>>
    /\ IF src = None \/ dst # None THEN Go(Refused) /\ UNCHANGED dst
       ELSE Go("linked") /\ dst' = src

UnlinkS ==
    /\ pc = "unlinkS" /\ Go(Finish) /\ src' = None /\ UNCHANGED <<dst, held, spare, away>>
    /\ lost' = (lost \/ Destroys(src, {dst, held, spare}))
RetireS ==
    /\ pc = "retire" /\ UNCHANGED <<dst, held, away, lost>>
    /\ spare' = src /\ src' = None /\ Go(IF src = None THEN Finish ELSE "retired")
DropSpare ==
    /\ pc = "dropSpare" /\ Go(Finish) /\ spare' = None /\ UNCHANGED <<src, dst, held, away>>
    /\ lost' = (lost \/ Destroys(spare, {src, dst, held}))
Drop ==
    /\ pc = "drop" /\ Go("ok") /\ held' = None /\ UNCHANGED <<src, dst, spare, away>>
    /\ lost' = (lost \/ Destroys(held, {src, dst, spare}))

\* Put back something that was not ours to take, if its name is still free.
PutS ==
    /\ UNCHANGED <<dst, held, away, lost>>
    /\ \/ /\ pc = "putS" /\ ~flag /\ Go("putSLink") /\ UNCHANGED <<src, spare>>
       \/ /\ pc = "putS" /\ flag
          /\ IF src = None THEN src' = spare /\ spare' = None /\ Go(Finish)
             ELSE Go("report") /\ UNCHANGED <<src, spare>>
       \/ /\ pc = "putSLink" /\ UNCHANGED spare
          /\ IF src = None THEN src' = spare /\ Go("putSUnlink") ELSE Go("report") /\ UNCHANGED src
       \/ /\ pc = "putSUnlink" /\ spare' = None /\ Go(Finish) /\ UNCHANGED src
PutD ==
    /\ UNCHANGED <<src, spare, away, lost>>
    /\ \/ /\ pc = "putD" /\ ~flag /\ Go("putDLink") /\ UNCHANGED <<dst, held>>
       \/ /\ pc = "putD" /\ flag
          /\ IF dst = None THEN dst' = held /\ held' = None /\ Go("retry")
             ELSE Go("report") /\ UNCHANGED <<dst, held>>
       \/ /\ pc = "putDLink" /\ UNCHANGED held
          /\ IF dst = None THEN dst' = held /\ Go("putDUnlink") ELSE Go("report") /\ UNCHANGED dst
       \/ /\ pc = "putDUnlink" /\ held' = None /\ Go("retry") /\ UNCHANGED dst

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
       \/ UnlinkS \/ RetireS \/ Look("retired", spare, Expected, "dropSpare", "putS")
       \/ DropSpare \/ Drop \/ PutS \/ PutD

Next == Step \/ Other
Spec == Init /\ [][Next]_vars /\ WF_vars(Step)

\* The only file ever destroyed is the unchanged old one, with permission.
NoLoss == ~lost
\* Unless the message says so, no file was left under another name.
Quiet == pc \in {"ok", "retry"} =>
    /\ held = None /\ spare = None /\ (staged => src = IF pc = "ok" THEN None ELSE "chosen")
    /\ src \notin {"xd", "ed"} /\ dst \notin {"xs", "es"}
\* The chosen file is always somewhere, whenever we are killed.
Kept == "chosen" \in {src, dst, held, spare} \/ away
Ending == <>(pc \in Ends)

\* With nobody else around it works, the chosen file always has one of its two
\* names, and a swap leaves no gap at the destination.
Works == ~Others => pc \notin {"retry", "report"} /\ (pc = "ok" => dst = "chosen" /\ src = None)
Named == ~Others => "chosen" \in {src, dst}
NoGap == ~Others /\ over /\ swap => dst # None
=============================================================================
