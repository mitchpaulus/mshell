------------------------------ MODULE Replay ------------------------------
EXTENDS FileOps, Observations
VARIABLE run, pos
all == <<run, pos, vars>>
ReadState(s) ==
    /\ op = s[1] /\ left = s[2] /\ later = s[3]
    /\ message = s[4] /\ open = s[5] /\ sameDir = s[6]
Begin == /\ run \in DOMAIN Traces /\ pos = 1 /\ ReadState(Traces[run][pos])
Advance ==
    /\ pos < Len(Traces[run]) /\ pos' = pos + 1 /\ UNCHANGED run
    /\ LET s == Traces[run][pos + 1] IN
           /\ op' = s[1] /\ left' = s[2] /\ later' = s[3]
           /\ message' = s[4] /\ open' = s[5] /\ sameDir' = s[6]
ReplaySpec == Begin /\ [][Advance]_all
StartsRight == pos = 1 => Init
Refines == [][Next]_vars
===========================================================================
