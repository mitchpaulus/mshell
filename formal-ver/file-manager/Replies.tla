----------------------------- MODULE Replies ------------------------------
EXTENDS Naturals, Sequences

\* Refine PaneSync's Apply, Tell and Stop for one connection. Two edits of
\* the same path (copy then clear), and another pane's cut at any point.
\* A snapshot is the history that produced the clipboard, including replay.
\* Only its last value goes on the wire. The history lets the checker tell
\* which edits the snapshot covers even after an overwrite.
Edits == <<"copy", "clear">>
Includes(history, e) == \E i \in 1..Len(history) : history[i] = e
Frame(n, history, failed) ==
    [present |-> TRUE, count |-> n, snapshot |-> history, problem |-> failed]
Empty == Frame(0, <<>>, FALSE)
NoReply == [Empty EXCEPT !.present = FALSE]

VARIABLES phase, made, handled, confirmed, disk, rejected, queued, wire,
          saveFailed, restarted
vars == <<phase, made, handled, confirmed, disk, rejected, queued, wire,
          saveFailed, restarted>>

Init ==
    /\ phase = "open" /\ made = 0 /\ handled = 0 /\ confirmed = 0
    /\ disk = <<>> /\ rejected = {} /\ queued = Empty /\ wire = NoReply
    /\ saveFailed = FALSE /\ restarted = FALSE

Edit ==
    /\ phase = "open" /\ made < Len(Edits) /\ made' = made + 1
    /\ UNCHANGED <<phase, handled, confirmed, disk, rejected, queued,
                   wire, saveFailed, restarted>>

\* One mutex protects all three fields. A new snapshot can replace a queued
\* one, but the writer still owes the pane any rejection in that reply.
Publish(n, history, failed) ==
    queued' = Frame(n, history, failed \/ queued.problem)

Apply ==
    /\ handled < made /\ handled' = handled + 1
    /\ \E failed \in BOOLEAN :
        /\ disk' = IF failed THEN disk ELSE Append(disk, Edits[handled'])
        /\ rejected' = IF failed THEN rejected \union {handled'} ELSE rejected
        /\ Publish(handled', disk', failed)
    /\ UNCHANGED <<phase, made, confirmed, wire, saveFailed, restarted>>

Other ==
    /\ ~Includes(disk, "cut") /\ disk' = Append(disk, "cut")
    /\ Publish(handled, disk', FALSE)
    /\ UNCHANGED <<phase, made, handled, confirmed, rejected, wire, saveFailed, restarted>>

Write ==
    /\ queued.present /\ ~wire.present /\ wire' = queued /\ queued' = NoReply
    /\ UNCHANGED <<phase, made, handled, confirmed, disk, rejected, saveFailed, restarted>>

Receive ==
    /\ wire.present /\ confirmed' = wire.count /\ wire' = NoReply
    /\ saveFailed' = (saveFailed \/ wire.problem)
    /\ UNCHANGED <<phase, made, handled, disk, rejected, queued, restarted>>

\* One disconnect and rejoin. Counts include the confirmed prefix here,
\* whereas the implementation starts the new connection's count at zero.
\* Apply can repeat every unconfirmed edit, even one that reached disk.
Restart ==
    /\ ~restarted /\ restarted' = TRUE /\ handled' = confirmed
    /\ rejected' = rejected \intersect (1..confirmed)
    /\ queued' = Frame(confirmed, disk, FALSE)
    /\ wire' = NoReply
    /\ UNCHANGED <<phase, made, confirmed, disk, saveFailed>>

ChangePhase(p) ==
    /\ phase' = p
    /\ UNCHANGED <<made, handled, confirmed, disk, rejected, queued, wire,
                   saveFailed, restarted>>

Close ==
    /\ phase = "closing" /\ confirmed = made
    /\ ChangePhase(IF saveFailed THEN "warning" ELSE "success")

Timeout == phase = "closing" /\ confirmed < made /\ ChangePhase("warning")
Quit == phase = "open" /\ ChangePhase("closing")

Active == phase \in {"open", "closing"}
Next ==
    /\ Active
    /\ Edit \/ Apply \/ Other \/ Write \/ Receive \/ Restart
       \/ Quit \/ Close \/ Timeout \/ ChangePhase("crash")

Spec == Init /\ [][Next]_vars /\ WF_vars(Close) /\ WF_vars(Timeout)

\* Check what the writer actually picked up. An edit the pane will retire
\* is included in that snapshot or its rejection travels with it.
Coherent ==
    wire.present =>
        \A i \in (confirmed+1)..wire.count :
            IF i \in rejected THEN wire.problem ELSE Includes(wire.snapshot, Edits[i])

CleanExit ==
    phase = "success" =>
        /\ confirmed = made /\ rejected = {}
        /\ \A i \in 1..made : Includes(disk, Edits[i])

QuitProgress == phase = "closing" ~> ~Active
===========================================================================
