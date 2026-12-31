------------------------------- MODULE Commit -------------------------------
\* Putting one file under its final name. Every step is one filesystem call of
\* fmPublication in mshell/FileManagerCommit.go, with the same name there.
\* Between any two of them another program can change the files, as often as it
\* likes, and keeps no copy of what it replaces. Any call can fail, before or
\* after it did its work. A kill leaves the disk as it is in some state, so an
\* invariant also says what a kill can leave.
EXTENDS Sequences, Outcomes
CONSTANTS Others, \* whether another program interferes
          Fails   \* whether calls fail
VARIABLES over,    \* the user agreed to overwrite the old file
          staged,  \* the source is our own temporary copy, not a public name
          discard, \* a writeFile: the old contents are given up
          swap, flag, \* what the filesystem has: exchange, rename without replacing
          src, dst, held, spare, \* the two names, and our random ones beside them
          away,    \* where another program keeps the chosen file for a while
          trash,   \* what we put there
          seen,    \* when we got here, the name to remove was a second one
          theirs,  \* another program destroyed the chosen file
          lost,    \* we destroyed a file that nobody gave up
          atSrc,   \* our calls put another file at the source, and it is there
          atDst,   \* our calls put the chosen file at the destination, and it is there
          did,     \* our calls gave the chosen file its new name, or another
                   \* program took its old one
          fate,    \* what we say became of the chosen file: stayed, moved or unsure
          pc
input == <<over, staged, discard, swap, flag>>
disk == <<src, dst, held, spare, away, trash>>
vars == <<input, disk, seen, theirs, lost, atSrc, atDst, did, fate, pc>>

\* The files are chosen, old and those that others put at the source (xs), at
\* the destination (xd), or there while we hold an earlier one (x2). The old
\* file is es, ed or eb once someone wrote to it at the source, the destination or
\* both, and eh if it also had a random name, or only that: then a handle is
\* enough, and it can be after our last look. It is hid after a write that
\* no look can tell: one that kept its size and time.
None == "-"
Old == {"old", "hid"}
Written == {"es", "ed", "eb", "eh"}
\* It stops at one of Ends. Those who asked for the move decide by fate what to
\* do next: the paste whether the entry leaves the clipboard, the trash whether
\* to keep what it needs to restore it.

Init ==
    /\ over \in BOOLEAN /\ staged \in BOOLEAN /\ swap \in BOOLEAN /\ flag \in BOOLEAN
    /\ discard \in {FALSE, over /\ staged}
    /\ src = "chosen" /\ dst = IF over THEN "old" ELSE None
    /\ held = None /\ spare = None /\ away = None /\ trash = None
    /\ seen = FALSE /\ theirs = FALSE /\ lost = FALSE
    /\ atSrc = FALSE /\ atDst = FALSE /\ did = FALSE /\ fate = "stayed" /\ pc = "src1"

\* ----- Another program -----
Names == {src, dst, held, spare, away}
Newcomer(x, taken) == IF taken = x THEN "x2" ELSE x
AtSource ==
    /\ ~staged /\ UNCHANGED <<dst, held, spare, atDst>> /\ atSrc' = FALSE
    /\ src' \in {None, Newcomer("xs", spare)} \ {src}
AtDestination ==
    /\ UNCHANGED <<src, held, spare, atSrc>> /\ atDst' = FALSE
    /\ dst' \in {None, Newcomer("xd", held)} \ {dst}
Random == {held, spare} \cap Old # {} \/ (staged /\ src \in Old)
Write ==
    UNCHANGED <<atSrc, atDst>> /\ \E new \in Written \cup {"hid"} :
        /\ CASE new = "es" -> ~Random /\ src \in Old /\ dst \notin Old
             [] new = "ed" -> ~Random /\ src \notin Old /\ dst \in Old
             [] new = "eb" -> ~Random /\ src \in Old /\ dst \in Old
             [] new = "eh" -> Random
             [] new = "hid" -> "old" \in Names
        /\ LET Now(f) == IF f \in Old THEN new ELSE f
           IN src' = Now(src) /\ dst' = Now(dst) /\ held' = Now(held) /\ spare' = Now(spare)
Rename ==
    /\ ~staged /\ UNCHANGED <<held, spare>> /\ src # dst /\ atSrc' = FALSE /\ atDst' = FALSE
    /\ \/ src \in {"chosen"} \cup Old /\ dst' = src /\ src' = None
       \/ dst \in {"chosen"} \cup Old /\ src' = dst /\ dst' = None
\* A second name for the same file. No look can tell it from one that we made.
Link ==
    /\ ~staged /\ UNCHANGED <<held, spare>> /\ src # dst
    /\ \/ src \in {"chosen"} \cup Old /\ dst' = src /\ atDst' = FALSE /\ UNCHANGED <<src, atSrc>>
       \/ dst \in {"chosen"} \cup Old /\ src' = dst /\ atSrc' = FALSE /\ UNCHANGED <<dst, atDst>>
\* Move the chosen file away and back later. There can be another one meanwhile.
Stash ==
    /\ ~staged /\ UNCHANGED <<dst, held, spare, atDst>> /\ atSrc' = FALSE
    /\ \/ src = "chosen" /\ away = None /\ away' = src /\ src' = None
       \/ src # "chosen" /\ away # None /\ src' = away /\ away' = None
Other ==
    /\ Others /\ pc \notin Ends /\ (((AtSource \/ AtDestination \/ Write \/ Rename \/ Link) /\ UNCHANGED away) \/ Stash)
    /\ did' = (did \/ (src = "chosen" /\ src' # "chosen"))
    /\ theirs' = (theirs \/ ("chosen" \in Names /\ "chosen" \notin Names'))
    /\ UNCHANGED <<input, trash, seen, lost, fate, pc>>

\* ----- Our calls -----
Go(next) == pc' = next
\* The calls that can move the chosen file.
Shifts == {"swap", "move", "moveLink"}
\* What was taken aside cannot go back. A copy of ours still has to go.
Stuck(step) == IF step = "putD" /\ fate = "stayed" /\ staged THEN "cleanUp" ELSE "report"
PutDs == {"putD", "putDLink", "putDLook", "putDUnlink"}
\* A call that did its work, and then fails all the same.
Unanswered ==
    CASE pc \in Shifts -> pc \o "Src"
      [] pc = "aside" -> "asideErr"
      [] pc = "retire" -> "retireErr"
      [] pc \in PutDs -> Stuck("putD")
      [] OTHER -> "report"
Done(next) == pc' = next \/ (Fails /\ pc' = Unanswered)
\* The old file with the contents that the user agreed to replace, as far as a
\* look can tell.
Is(file, want) == file = want \/ (want = "old" /\ file \in Old)
Look(step, file, want, yes, no) ==
    /\ pc = step /\ Go(IF Is(file, want) THEN yes ELSE no) /\ UNCHANGED <<disk, theirs, lost, fate>>
\* Not seen is not the same as not there.
Unseen == "unsure"
\* The chosen file is a copy of ours that never had a public name. After that it
\* is a file as any other: someone can have saved to it, or have it open, and no
\* look can tell. So there is no action for a write to it.
Private == staged /\ ~did
\* Removing a name destroys the file, unless it has another one. A writeFile
\* gives up the old file with whatever is written to it once it has a random
\* name.
Destroys(f, others) ==
    /\ f \notin others \cup {None, away} /\ ~(f = "chosen" /\ Private)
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
Swapped == over /\ held = None
\* What comes after that: a look, if the source was the second of two names.
Retired == IF Swapped THEN "ok" ELSE "unlinkedSrc"
Retire == IF ~staged THEN "retire" ELSE IF Swapped /\ ~discard THEN "trashS" ELSE "unlinkS"
\* Nothing was moved. A copy of ours has to go then.
Back == IF staged THEN "clean" ELSE "retry"
\* The chosen file did not get its new name, or f is unsure.
Refused(f) == IF held # None THEN "putD" ELSE IF f = "stayed" THEN Back ELSE "report"

Exchange(next) ==
    /\ Done(next) /\ UNCHANGED <<held, spare, trash, theirs, lost>>
    /\ src' = dst /\ dst' = src
Swap ==
    /\ pc = "swap"
    /\ IF ~swap THEN Go("aside") /\ UNCHANGED <<disk, theirs, lost>>
       ELSE IF None \in {src, dst} THEN Go("swapSrc") /\ UNCHANGED <<disk, theirs, lost>>
       ELSE Exchange("swapSrc")
Aside ==
    /\ pc = "aside" /\ UNCHANGED <<src, spare, trash, theirs, lost>>
    /\ held' = dst /\ dst' = None /\ IF dst = None THEN Go("asideErr") ELSE Done("aside1")

Move ==
    /\ pc = "move" /\ UNCHANGED <<held, spare, trash, theirs, lost>>
    /\ IF ~flag THEN Go("moveLink") /\ UNCHANGED <<src, dst>>
       ELSE IF src = None \/ dst # None THEN Go("moveSrc") /\ UNCHANGED <<src, dst>>
       ELSE Done("moveSrc") /\ dst' = src /\ src' = None
MoveLink ==
    /\ pc = "moveLink" /\ UNCHANGED <<src, held, spare, trash, theirs, lost>>
    /\ IF src = None \/ dst # None THEN Go("moveLinkSrc") /\ UNCHANGED dst
       ELSE Done("linkedSrc") /\ dst' = src

\* After each call that can move the chosen file, look at the source and then at
\* the destination. fate comes from this only. Whether the call failed does not
\* matter, and no look can tell who gave a file its name. So with both names it
\* neither stayed nor moved. That it stayed does not show that we moved nothing:
\* another file can have been at the source for a moment. To say so, the
\* destination has to be as we left it, or the source a name of our own.
Settled == Shifts \cup {"linked", "unlinked"}
Twice == "unsure"
SettleSrc(step) ==
    /\ pc = step \o "Src" /\ fate' = "unsure"
    /\ Go(step \o IF src = "chosen" THEN "Still" ELSE IF src \in Old \cup {None} THEN "Gone" ELSE "Other")
\* Only a link that had a reply is known to be ours, and lets us remove the
\* first name.
Ours == {"linked"}
\* A copy of ours that still has its random name never had another, unless we
\* made a link. Then someone can have used that before it went.
Linked == {"moveLink", "linked"}
SettleDst(step) ==
    \/ /\ pc = step \o "Still"
       /\ fate' = IF dst = "chosen" THEN Twice ELSE IF staged /\ step \in Linked THEN "unsure" ELSE "stayed"
       /\ Go(IF step = "swap" THEN IF dst # "chosen" /\ (staged \/ dst \in Old) THEN Back ELSE "report"
             ELSE IF dst # "chosen" THEN IF staged \/ dst = None THEN Refused(fate') ELSE "report"
             ELSE IF step \in Ours THEN Retire ELSE Refused("unsure"))
    \/ /\ pc \in {step \o "Gone", step \o "Other"} /\ fate' = IF dst = "chosen" THEN "moved" ELSE "unsure"
       /\ Go(IF dst # "chosen" THEN Refused("unsure")
             \* Another file than the old one stays where the swap put it.
             ELSE IF step = "swap" THEN IF pc = "swapOther" THEN "report" ELSE Retire
             ELSE Finish)
Settle == \E step \in Settled : (SettleSrc(step) \/ SettleDst(step)) /\ UNCHANGED <<disk, theirs, lost>>
Settling == {step \o look : step \in Settled, look \in {"Src", "Still", "Gone", "Other"}}

UnlinkS == Unlink("unlinkS", src, {dst, held, spare}, Retired) /\ UNCHANGED <<dst, held, spare>>
Drop == Unlink("drop", held, {src, dst, spare}, "ok") /\ UNCHANGED <<src, dst, spare>>
DropSpare == Unlink("dropSpare", spare, {src, dst, held}, Retired) /\ UNCHANGED <<src, dst, held>>
TrashS == Trash("trashS", src) /\ UNCHANGED <<dst, held, spare>>
TrashSpare == Trash("trashSpare", spare) /\ UNCHANGED <<src, dst, held>>
TrashHeld == Trash("trashHeld", held) /\ UNCHANGED <<src, dst, spare>>

RetireS ==
    /\ pc = "retire" /\ UNCHANGED <<dst, held, trash, theirs, lost>>
    /\ spare' = src /\ src' = None
    \* It can also say that there was nothing after it did its work.
    /\ IF src = None THEN Go("retireGone") ELSE Done("retired") \/ (Fails /\ Go("retireGone"))
\* A file that never had to do with this goes back without a word.
LookSpare ==
    /\ pc \in {"retired", "retireGone", "retireErr"} /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(IF spare = None THEN IF pc = "retireGone" THEN Retired ELSE "report"
          ELSE IF Swapped THEN IF spare \in Old THEN "trashSpare" ELSE IF spare \in Written THEN "backS" ELSE "putS"
          ELSE IF spare = "chosen" THEN "still" ELSE "putS")

\* Put back something that was not ours to take, if its name is still free.
Put(step, to, from, others, next) ==
    \/ /\ pc = step /\ UNCHANGED <<trash, theirs, lost>>
       /\ IF ~flag THEN Go(step \o "Link") /\ UNCHANGED <<to, from>>
          ELSE IF to = None /\ from # None THEN Done(next) /\ to' = from /\ from' = None
          ELSE Go(Stuck(step)) /\ UNCHANGED <<to, from>>
    \/ /\ pc = step \o "Link" /\ UNCHANGED <<from, trash, theirs, lost>>
       /\ IF to = None /\ from # None THEN Done(step \o "Look") /\ to' = from ELSE Go(Stuck(step)) /\ UNCHANGED to
    \/ /\ pc = step \o "Look" /\ UNCHANGED <<to, from, trash, theirs, lost>>
       /\ Go(IF to = from THEN step \o "Unlink" ELSE Stuck(step))
    \/ Unlink(step \o "Unlink", from, {to} \cup others, next) /\ UNCHANGED to
PutS ==
    /\ UNCHANGED <<dst, held>>
    /\ Put("putS", src, spare, {dst, held}, Retired) \/ Put("backS", src, spare, {dst, held}, "report")
PutD == Put("putD", dst, held, {src, spare}, IF fate = "stayed" THEN Back ELSE "report") /\ UNCHANGED <<src, spare>>

\* Remove our own copy. cleanUp is after a failure that says more.
Clean ==
    /\ UNCHANGED <<dst, held, spare>>
    /\ Unlink("clean", src, {dst, held, spare}, "retry") \/ Unlink("cleanUp", src, {dst, held, spare}, "report")

\* A call that fails before it does anything. A look that fails has not seen
\* the file.
Fail ==
    /\ Fails /\ pc \notin Ends /\ UNCHANGED <<disk, theirs, lost>>
    /\ Go(CASE pc \in {"src1", "dst1"} -> Back
            [] pc \in Shifts \cup {"aside", "retire"} -> Unanswered
            [] pc \in {"aside1", "asideErr"} -> "putD"
            [] pc \in Settling -> Refused("unsure")
            [] pc \in {"retired", "retireGone", "retireErr", "still"} -> "backS"
            [] pc \in {"trashS", "trashSpare", "trashHeld"} -> "kept"
            [] OTHER -> Unanswered)
    /\ fate' = IF pc \in Shifts THEN "unsure" ELSE IF pc \in Settling THEN Unseen ELSE fate

\* The two names are of one file when we get to the call that removes one.
Second ==
    CASE pc' = "dropSpare" -> dst' = "chosen"
      [] pc' = "unlinkS" -> src' = dst'
      [] pc' \in {"putSUnlink", "backSUnlink"} -> src' = spare'
      [] pc' = "putDUnlink" -> dst' = held'
      [] OTHER -> FALSE

Looks ==
    \/ Look("src1", src, "chosen", IF over THEN "dst1" ELSE "move", Back)
    \/ Look("dst1", dst, "old", "swap", Back)
    \/ Look("aside1", held, "old", "move", "putD")
    \/ Look("asideErr", held, "old", "move", IF held = None THEN Back ELSE "putD")
    \/ Look("still", dst, "chosen", "dropSpare", "backS")
    \/ Settle
Calls ==
    /\ \/ Swap \/ Aside \/ Move \/ MoveLink \/ UnlinkS \/ TrashS \/ RetireS \/ LookSpare
       \/ TrashSpare \/ DropSpare \/ TrashHeld \/ Drop \/ PutS \/ PutD \/ Clean
    \* Until a look, nobody knows what these did, unless the system lacks them.
    /\ fate' = IF pc \in Shifts /\ pc' \notin {"aside", "moveLink", "report"} THEN "unsure" ELSE fate

Step ==
    /\ UNCHANGED <<input, away>>
    /\ Looks \/ Calls \/ Fail
    /\ seen' = Second
    /\ atSrc' = IF src' = src THEN atSrc ELSE src' \notin {None, "chosen"}
    /\ atDst' = IF dst' = dst THEN atDst ELSE dst' = "chosen" /\ held # "chosen"
    /\ did' = (did \/ atDst')

Next == Step \/ Other
Spec == Init /\ [][Next]_vars /\ WF_vars(Step)

\* We destroy only what someone gave up: the old file of a writeFile. That of
\* an overwrite is in the trash, with everything that was written to it.
NoLoss == ~lost
\* Unless the message says so, no file was left under another name, and nothing
\* went to the trash that was not the old file the user agreed to replace.
Quiet == pc \in {"ok", "retry"} =>
    /\ held = None /\ spare = None /\ (staged => src = None)
    /\ src \notin {"xd", "ed"} /\ ~(atSrc /\ src = "eh" /\ trash = None) /\ dst \notin {"xs", "es"}
    /\ trash \in {None, "old", "hid", "eh"}
\* The chosen file is always somewhere, whenever we are killed, until another
\* program replaces it.
Kept == Private \/ "chosen" \in Names \/ theirs
\* Who hears that the chosen file stayed can act as if we did nothing: no name
\* has a file that our calls put there. Who hears that it moved can rely on that:
\* it did not merely get a second name from another program. This is what Cut and
\* the trash rely on.
Honest == pc \in Ends =>
    /\ <<fate, pc>> \in Fates
    /\ fate = "stayed" => ~atSrc /\ ~atDst
    /\ fate = "moved" => did
\* With nobody else around, what we say is so, whatever fails.
Exact == ~Others /\ pc \in Ends =>
    /\ fate = "stayed" => (staged \/ src = "chosen") /\ dst # "chosen"
    /\ fate = "moved" => dst = "chosen" /\ src # "chosen"
Ending == <>(pc \in Ends)

\* With nobody else around it works, a chosen file that is not a private copy has one of its two
\* names, a swap leaves no gap at the destination, and an overwrite can be
\* undone from the trash.
Works == ~Others /\ ~Fails =>
    /\ pc \in Ends => pc = "ok"
    /\ pc = "ok" => /\ dst = "chosen" /\ src = None
                    /\ trash = IF over /\ ~discard THEN "old" ELSE None
Named == ~Others => Private \/ "chosen" \in {src, dst}
NoGap == ~Others /\ over /\ swap => dst # None
=============================================================================
