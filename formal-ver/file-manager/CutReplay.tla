----------------------------- MODULE CutReplay ----------------------------
\* Rows has what the Go code did for each order of events that it can meet:
\* what happened when, and what was on disk, on the clipboard and on the screen
\* at the end. Check that Cut ends in the same ways, no more and no fewer.
EXTENDS Cut, CutRows
VARIABLE row
all == <<vars, row>>
Row == <<replaced, when.recut, when.escape, when.call, when.end, committed, clip, rest, told>>

GoDoesAll == phase = "done" => Row \in Rows

\* Follow the events of one row. The model has to get to its end.
Due(i, event) == row[i] = phase /\ event = "no"
Follow ==
    /\ Next /\ UNCHANGED row
    /\ (when'.recut # when.recut => Due(2, when.recut))
    /\ (when'.escape # when.escape => Due(3, when.escape) /\ ~Due(2, when.recut))
    /\ (when'.call # when.call => when'.call = row[4] /\ when'.end = row[5] /\ committed' = row[6])
    /\ (phase' # phase /\ when'.escape = when.escape =>
            ~Due(2, when.recut) /\ ~Due(3, when.escape) /\ replaced = row[1])
    /\ (when'.escape # when.escape => replaced = row[1])
    /\ (replaced' => row[1])
RowSpec == Init /\ row \in Rows /\ [][Follow]_all /\ WF_all(Follow)
GoIsAllowed == <>(phase = "done" /\ Row = row)

ModelSpec == Init /\ row = <<>> /\ [][Next /\ UNCHANGED row]_all
===========================================================================
