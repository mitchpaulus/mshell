(* Compute with every output of the compiled Go function. The test writes
   only the match cases. The decision type and specification live here. *)
Inductive decision := Cancel | Changed | Conflict | Create | Replace.
Inductive action := Start | Save | CheckSaved | Capture | CheckIncoming
                  | Publish | RestoreSource | RestoreDestination
                  | Cleanup | Installed | Rejected.
Load "DecisionTable".

Definition spec (cancel same occupied permitted : bool) : decision :=
  if cancel then Cancel else
  if same then
    if occupied then (if permitted then Replace else Conflict) else Create
  else Changed.

Theorem decision_refines : forall c s e a, go_decide c s e a = spec c s e a.
Proof. intros [] [] [] []; reflexivity. Qed.

(* Each attempt is at a distinct entry of a batch. arrived means another
   writer substituted the source or occupant before capture or took the vacant name.
   io_ok covers the calls up to and including installation. *)
Record attempt := Attempt {
  cancelled : bool; same_target : bool; present : bool;
  authorized : bool; arrived : bool; io_ok : bool
}.

Definition published (x : attempt) : bool :=
  match go_decide (cancelled x) (same_target x) (present x) (authorized x) with
  | Create => if arrived x then false else io_ok x
  | Replace => if arrived x then false else io_ok x
  | _ => false
  end.

(* Independent abstract rule for a permitted filesystem effect. *)
Definition allowed (x : attempt) : bool :=
  if io_ok x then
    if same_target x then
      if cancelled x then false else
      if arrived x then false else
      if present x then authorized x else true
    else false
  else false.

Theorem publish_refines : forall x, published x = allowed x.
Proof.
  intros [c s e a r ok]. unfold published. rewrite decision_refines.
  destruct c, s, e, a, r, ok; reflexivity.
Qed.

(* A failure after private capture owes both restores. Always attempt
   the second one, independent of the first result. A cleanup failure
   is a committed entry, never grounds to restore the old destination. *)
Definition undo_old (replace : bool) :=
  if replace then RestoreDestination else Rejected.

Definition required (s : action) (replace ok : bool) : action :=
  match s with
  | Start => if replace then Save else Capture
  | Save => if ok then CheckSaved else Rejected
  | CheckSaved => if ok then Capture else RestoreDestination
  | Capture => if ok then CheckIncoming else undo_old replace
  | CheckIncoming => if ok then Publish else RestoreSource
  | Publish => if ok then (if replace then Cleanup else Installed) else RestoreSource
  | RestoreSource => undo_old replace
  | RestoreDestination | Rejected => Rejected
  | Cleanup | Installed => Installed
  end.

Theorem transition_refines : forall s r ok, go_next s r ok = required s r ok.
Proof. intros [] [] []; reflexivity. Qed.

(* For any finite sequence of action results, every edge of the execution
   is allowed. No nonterminal action can repeat or cycle. Termination still
   depends on the filesystem calls returning. *)
Fixpoint execute (step : action -> bool -> bool -> action)
  (s : action) (r : bool) (results : list bool) : list action :=
  match results with
  | nil => cons s nil
  | cons ok rest => cons s (execute step (step s r ok) r rest)
  end.

Theorem execution_refines : forall results s r,
  execute go_next s r results = execute required s r results.
Proof.
  induction results as [|ok rest ih]; intros s r; simpl.
  - reflexivity.
  - rewrite transition_refines, ih. reflexivity.
Qed.

Definition rank (s : action) : nat :=
  match s with
  | Start => 8 | Save => 7 | CheckSaved => 6 | Capture => 5
  | CheckIncoming => 4 | Publish => 3 | RestoreSource => 2
  | RestoreDestination | Cleanup => 1 | Installed | Rejected => 0
  end.

Theorem progress : forall s r ok,
  rank s = 0 \/ rank (go_next s r ok) < rank s.
Proof.
  intros [] [] []; simpl; try (left; reflexivity); right; repeat constructor.
Qed.

Theorem both_restores : forall s ok,
  s = CheckIncoming \/ s = Publish ->
  go_next (go_next s true false) true ok = RestoreDestination.
Proof. intros s [] [-> | ->]; reflexivity. Qed.

Theorem batch_step : forall i f c,
  go_batch i f c = (i, andb i (negb (orb f c))).
Proof. intros [] [] []; reflexivity. Qed.

(* The two extra inputs can stop a batch after a completed item. *)
Record outcome := Outcome { item : attempt; warning : bool; escaped : bool }.

Fixpoint run (xs : list outcome) : nat :=
  match xs with
  | nil => 0
  | cons x rest =>
      let '(count, more) := go_batch (published (item x)) (warning x) (escaped x) in
      let n := if more then run rest else 0 in if count then S n else n
  end.

Inductive prefix : list outcome -> nat -> Prop :=
| Empty : prefix nil 0
| Stop : forall x xs, allowed (item x) = false -> prefix (cons x xs) 0
| Last : forall x xs, allowed (item x) = true ->
    orb (warning x) (escaped x) = true -> prefix (cons x xs) 1
| Done : forall x xs n, allowed (item x) = true ->
    orb (warning x) (escaped x) = false ->
    prefix xs n -> prefix (cons x xs) (S n).

Theorem batch_refines : forall xs, prefix xs (run xs).
Proof.
  induction xs as [|x xs ih].
  - constructor.
  - simpl. rewrite batch_step, publish_refines.
    destruct (allowed (item x)) eqn:H.
    + destruct (orb (warning x) (escaped x)) eqn:E; simpl.
      * apply Last; assumption.
      * apply Done; assumption.
    + apply Stop; assumption.
Qed.

Print Assumptions execution_refines.
Print Assumptions progress.
Print Assumptions both_restores.
Print Assumptions batch_refines.
