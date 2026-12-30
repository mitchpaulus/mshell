----------------------------- MODULE CommitGraph -----------------------------
\* CommitStates has every state that the Go code got to on a real disk, and the
\* states one step after each. Check that Commit has the same ones.
EXTENDS Commit, CommitStates
VARIABLE at \* index of a state in States, or 0 after a step of the model
all == <<vars, at>>

At(s) ==
    /\ over = s[1] /\ staged = s[2] /\ discard = s[3] /\ swap = s[4] /\ flag = s[5]
    /\ src = s[6] /\ dst = s[7] /\ held = s[8] /\ spare = s[9] /\ trash = s[10]
    /\ seen = s[11] /\ theirs = s[12] /\ lost = s[13]
    /\ atSrc = s[14] /\ atDst = s[15] /\ fate = s[16] /\ pc = s[17]
Becomes(s) ==
    /\ over' = s[1] /\ staged' = s[2] /\ discard' = s[3] /\ swap' = s[4] /\ flag' = s[5]
    /\ src' = s[6] /\ dst' = s[7] /\ held' = s[8] /\ spare' = s[9] /\ trash' = s[10]
    /\ seen' = s[11] /\ theirs' = s[12] /\ lost' = s[13]
    /\ atSrc' = s[14] /\ atDst' = s[15] /\ fate' = s[16] /\ pc' = s[17]

Begin == \E i \in DOMAIN States : at = i /\ At(States[i])

\* From every state, take each step that the Go code took.
GoStep == at # 0 /\ \E j \in Steps[at] : at' = j /\ Becomes(States[j])
GoSpec == Begin /\ [][GoStep]_all
GoIsAllowed == [][Next]_vars

\* From every state, take each step that the model has.
ModelStep == at # 0 /\ Next /\ at' = 0
ModelSpec == Begin /\ [][ModelStep]_all
GoDoesAll == [][\E j \in Steps[at] : Becomes(States[j])]_vars

\* With the same starts, the two are then the same graph.
ASSUME {States[i] : i \in Starts} =
    {<<k[1], k[2], k[3], w, f, "chosen", IF k[1] THEN "old" ELSE None, None, None, None, FALSE, FALSE, FALSE,
      FALSE, FALSE, "stayed", "src1">> :
        k \in {k \in BOOLEAN \X BOOLEAN \X BOOLEAN : k[3] => k[1] /\ k[2]}, w \in BOOLEAN, f \in BOOLEAN}
=============================================================================
