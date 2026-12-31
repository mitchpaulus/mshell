----------------------------- MODULE CutReplay ----------------------------
\* Rows has what the Go code did in one paste, for each start and each order of
\* events that it can meet: what happened when, and what was on disk, on the
\* clipboard and on the screen at the end. Check that Cut ends in the same ways,
\* no more and no fewer.
EXTENDS Cut, CutRows
VARIABLE row
all == <<vars, row>>
\* How the next paste starts, if there is something to paste.
After == IF clip = "empty" THEN "none" ELSE Match(source, named)
Row == <<start, replaced, when.sub, when.recut, when.first, when.escape, when.call, when.end, moved # "no", clip, After, rest, told>>

GoDoesAll == phase = "done" => Row \in Rows
\* What one paste ends with is a start that Rows has, so any number of them
\* are covered.
ASSUME {r[11] : r \in Rows} \ {"none"} = {r[1] : r \in Rows}

\* Follow the events of one row. The model has to get to its end.
Due(i, event) == row[i] = phase /\ event = "no"
Rest == Due(3, when.sub) \/ Due(4, when.recut) \/ (phase = "prompt" /\ replaced # row[2])
Follow ==
    /\ Once /\ UNCHANGED row
    /\ (when'.sub # when.sub => Due(3, when.sub))
    /\ (when'.recut # when.recut => Due(4, when.recut))
    /\ (when'.first # when.first => when'.first = row[5])
    /\ (when'.escape # when.escape => Due(6, when.escape) /\ ~Rest)
    /\ (when'.call # when.call => when'.call = row[7] /\ when'.end = row[8] /\ (moved' # "no") = row[9])
    /\ (phase' # phase /\ when'.escape = when.escape => ~Rest /\ ~Due(6, when.escape))
    /\ (replaced' => row[2])
RowSpec == Init /\ row \in Rows /\ start = row[1] /\ [][Follow]_all /\ WF_all(Follow)
GoIsAllowed == <>(phase = "done" /\ Row = row)

ModelSpec == Init /\ row = <<>> /\ [][Once /\ UNCHANGED row]_all
===========================================================================
