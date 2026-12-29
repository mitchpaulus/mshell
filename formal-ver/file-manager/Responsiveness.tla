------------------------ MODULE Responsiveness ------------------------
\* One frame in the writer, one replaceable frame, one suspended command.
\* None of the external services has a fairness assumption. A quit discards
\* the job, so this is about jobs that only read. FileOps.tla has the others.
VARIABLES key, writing, queued, job, active
vars == <<key, writing, queued, job, active>>

Init == /\ key = "none" /\ active = TRUE /\ writing = FALSE /\ queued = FALSE /\ job = "none"

Receive ==
    /\ active /\ key = "none"
    /\ key' \in {"move", "work", "cancel", "quit"}
    /\ UNCHANGED <<writing, queued, job, active>>


Handle ==
    /\ active /\ key # "none" /\ key' = "none"
    /\ active' = (key # "quit")
    /\ queued' = active'
    /\ IF key \in {"cancel", "quit"} THEN job' = "none"
       ELSE IF key = "work" /\ job = "none" THEN job' \in {"listing", "preview", "socket"}
       ELSE job' = job
    /\ UNCHANGED writing

Dispatch == Handle

Refresh ==
    /\ active /\ queued' = TRUE
    /\ UNCHANGED <<key, writing, job, active>>

StartWrite ==
    /\ active /\ queued /\ ~writing /\ writing' = TRUE /\ queued' = FALSE
    /\ UNCHANGED <<key, job, active>>

FinishWrite ==
    /\ writing /\ writing' = FALSE
    /\ UNCHANGED <<key, queued, job, active>>

FinishJob ==
    /\ active /\ job # "none" /\ job' = "none" /\ queued' = TRUE
    /\ UNCHANGED <<key, writing, active>>

Next == Receive \/ Dispatch \/ Refresh \/ StartWrite \/ FinishWrite \/ FinishJob
Spec == Init /\ [][Next]_vars /\ WF_vars(Dispatch)
InputProgress == key # "none" ~> key = "none"
Stopped == ~active => (key = "none" /\ ~queued /\ job = "none")
======================================================================
