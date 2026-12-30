----------------------------- MODULE CommitGraph -----------------------------
\* CommitStates has every state that the Go code got to on a real disk, and the
\* states one step after each. Check that Commit has the same ones.
EXTENDS Commit, CommitStates, Sequences
VARIABLE at \* index of a state in States, or 0 after a step of the model
all == <<vars, at>>

Is(s) ==
    /\ over = s[1] /\ staged = s[2] /\ swap = s[3] /\ flag = s[4]
    /\ src = s[5] /\ dst = s[6] /\ held = s[7] /\ spare = s[8]
    /\ away = s[9] /\ lost = s[10] /\ pc = s[11]
Becomes(s) ==
    /\ over' = s[1] /\ staged' = s[2] /\ swap' = s[3] /\ flag' = s[4]
    /\ src' = s[5] /\ dst' = s[6] /\ held' = s[7] /\ spare' = s[8]
    /\ away' = s[9] /\ lost' = s[10] /\ pc' = s[11]

Begin == \E i \in DOMAIN States : at = i /\ Is(States[i])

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
    {<<o, t, w, f, "chosen", IF o THEN "old" ELSE None, None, None, FALSE, FALSE, "src1">> :
        o, t, w, f \in BOOLEAN}
=============================================================================
