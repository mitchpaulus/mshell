----------------------------- MODULE Watcher ------------------------------
\* One inotify reader for two watches. Events coalesce by watch in the
\* kernel queue, in the batch being handled, and in each UI channel.
Watches == {"listing", "preview"}
VARIABLES queued, batch, reported, due, reading
vars == <<queued, batch, reported, due, reading>>

Init ==
    /\ queued = {} /\ batch = {} /\ reported = {} /\ due = {}
    /\ reading = TRUE

\* Overflow counts as an event on every watch. due records the obligation
\* to deliver, independent of whether the implementation keeps the event.
Change(ds) ==
    /\ queued' = queued \union ds /\ due' = due \union ds
    /\ UNCHANGED <<batch, reported, reading>>

\* The final batch can be large or small. Another batch need never arrive.
Take(large) ==
    /\ reading /\ queued # {}
    /\ batch' = batch \union queued /\ queued' = {} /\ reading' = FALSE
    /\ UNCHANGED <<reported, due>>

Report ==
    /\ ~reading /\ reading' = TRUE
    /\ reported' = reported \union batch /\ batch' = {}
    /\ due' = due \ (reported' \ queued)
    /\ UNCHANGED queued

Consume(d) ==
    /\ d \in reported /\ reported' = reported \ {d}
    /\ UNCHANGED <<queued, batch, due, reading>>

Read == \E large \in BOOLEAN : Take(large)
Next == Read \/ Report \/ Change(Watches)
        \/ \E d \in Watches : Change({d}) \/ Consume(d)

\* The pause eventually ends. The UI need not consume a report for the
\* reader to send another. Once events stop, the last one must be reported.
Spec == Init /\ [][Next]_vars /\ WF_vars(Read) /\ WF_vars(Report)
Settled(d) == <>[][~(Change({d}) \/ Change(Watches))]_vars
Delivery == \A d \in Watches : Settled(d) => <>[](d \notin due)
===========================================================================
