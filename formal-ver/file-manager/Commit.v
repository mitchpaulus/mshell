(* Compute with every output of the compiled Go function. The test writes
   only the match cases. The decision type and specification live here. *)
Inductive decision := Cancel | Changed | Conflict | Create | Replace.
Load "DecisionTable".

Definition spec (cancel same occupied permitted : bool) : decision :=
  if cancel then Cancel else
  if same then
    if occupied then (if permitted then Replace else Conflict) else Create
  else Changed.

Theorem decision_refines : forall c s e a, go_decide c s e a = spec c s e a.
Proof. intros [] [] [] []; reflexivity. Qed.

(* Each attempt is at a distinct entry of a batch. arrived means another
   program changed one of the names before the entry was seen in place.
   io_ok covers the calls up to then. Commit.tla has the calls themselves. *)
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

Print Assumptions batch_refines.
