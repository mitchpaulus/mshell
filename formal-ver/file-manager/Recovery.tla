------------------------------ MODULE Recovery ------------------------------
\* Taking the old entry of an overwrite to the trash, and saying where it is.
\* We hold its directory open, but a trash and a message need a path. Another
\* program can give the directory another path at any time, any number of times,
\* and put another directory in its place. toTrash in FileManagerCommit.go and
\* fmTrashOld in Trash_linux.go do this.
VARIABLES can,    \* the system tells where an open directory is now
          fails,  \* the trash does not take the entry
          at,     \* where the directory is: first is where it was
          path,   \* the path that we work with
          info,   \* where the trash says that the entry belongs
          entry,  \* where the entry is: in dir or in trash
          told,   \* nothing, first or second for a message that it is there,
                  \* unsure for one that says that this is not known, or trash
                  \* for one that it is there but belongs somewhere else now
          during, \* the steps before which the directory was moved
          pc
vars == <<can, fails, at, path, info, entry, told, during, pc>>

Init ==
    /\ can \in BOOLEAN /\ fails \in BOOLEAN /\ at = "first" /\ path = "none" /\ info = "none"
    /\ entry = "dir" /\ told = "nothing" /\ during = {} /\ pc = "find"
Relocate ==
    /\ pc # "end" /\ at' = IF at = "first" THEN "second" ELSE "first"
    /\ during' = during \cup {pc} /\ UNCHANGED <<can, fails, path, info, entry, told, pc>>

\* A path is only good if it leads to the directory that we hold.
Where == IF at = "first" \/ can THEN at ELSE "unsure"
Find ==
    /\ pc = "find" /\ path' = Where /\ pc' = IF Where = "unsure" THEN "tell" ELSE "open"
    /\ UNCHANGED <<can, fails, at, info, entry, told, during>>
\* The trash opens the directory by its path, and the entry has to be in it.
Opens ==
    /\ pc = "open" /\ info' = IF at = path THEN path ELSE "none"
    /\ pc' = IF at = path THEN "move" ELSE "tell"
    /\ UNCHANGED <<can, fails, at, path, entry, told, during>>
\* From here on the path does not matter for the call.
Move ==
    /\ pc = "move" /\ UNCHANGED <<can, fails, at, path, told, during>>
    /\ IF fails THEN info' = "none" /\ entry' = entry /\ pc' = "tell"
       ELSE info' = info /\ entry' = "trash" /\ pc' = "check"
Checked == IF at = info THEN "nothing" ELSE "trash"
Check ==
    /\ pc = "check" /\ told' = Checked /\ pc' = "end"
    /\ UNCHANGED <<can, fails, at, path, info, entry, during>>
Place == Where
Tell ==
    /\ pc = "tell" /\ told' = Place /\ pc' = "end"
    /\ UNCHANGED <<can, fails, at, path, info, entry, during>>
Steps == Find \/ Opens \/ Move \/ Check \/ Tell
Next == Relocate \/ Steps
Spec == Init /\ [][Next]_vars /\ WF_vars(Steps)

\* An entry in the trash can be restored, and one that is not there is told of.
Accounted == pc = "end" =>
    /\ entry = "trash" => info # "none" /\ told \in {"nothing", "trash"}
    /\ entry = "dir" => info = "none" /\ told \in {"first", "second", "unsure"}
\* A path that we give, to the user or to the trash, was right when we gave the
\* message or said nothing. After that anyone can move the directory, as ever.
Right == [][pc # "end" /\ pc' = "end" =>
    /\ told' \in {"first", "second"} => told' = at'
    /\ told' = "nothing" => info' = at']_vars
Ending == <>(pc = "end")
=============================================================================
