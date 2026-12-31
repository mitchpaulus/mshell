--------------------------- MODULE RecoveryReplay ---------------------------
\* Rows has how the Go code ended for each set of steps before which the
\* directory was moved. Check that Recovery ends in the same ways. Nothing in Go
\* comes between the last failure and the message, so that has no event.
EXTENDS Recovery, RecoveryRows
VARIABLE row
all == <<vars, row>>
Row == <<can, fails, during, entry, info, told>>
Move1 == Relocate /\ pc # "tell" /\ pc \notin during

ModelSpec == Init /\ row = <<>> /\ [][(Move1 \/ Steps) /\ UNCHANGED row]_all
GoDoesAll == pc = "end" => Row \in Rows

Follow ==
    /\ UNCHANGED row
    /\ IF pc \in row[3] \ during THEN Move1 ELSE Steps
RowSpec == Init /\ row \in Rows /\ can = row[1] /\ fails = row[2] /\ [][Follow]_all /\ WF_all(Follow)
GoIsAllowed == <>(pc = "end" /\ Row = row)
=============================================================================
