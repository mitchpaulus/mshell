(* What the calls say became of an entry. *)
Inductive fate := unsure | stayed | moved.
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

(* Each attempt is at a distinct entry of a batch. calls is what the calls of
   an allowed attempt say became of the entry. That they say so truthfully is
   not shown here: see Honest and Exact in Commit.tla. *)
Record attempt := Attempt {
  cancelled : bool; same_target : bool; present : bool;
  authorized : bool; calls : fate
}.

Definition publish (x : attempt) : fate :=
  match go_decide (cancelled x) (same_target x) (present x) (authorized x) with
  | Create | Replace => calls x
  | _ => stayed
  end.

(* Independent abstract rule for a permitted filesystem effect. *)
Definition allowed (x : attempt) : bool :=
  andb (same_target x) (andb (negb (cancelled x)) (orb (negb (present x)) (authorized x))).

Theorem publish_refines : forall x, publish x = if allowed x then calls x else stayed.
Proof.
  intros [c s e a r]. unfold publish. rewrite decision_refines.
  destruct c, s, e, a; reflexivity.
Qed.

(* (retire, count, more): the cut leaves the clipboard, the entry counts as
   pasted, and the batch goes on. *)
Theorem batch_step : forall o f c, go_batch o f c =
  match o with
  | stayed => (false, false, false)
  | unsure => (true, false, false)
  | moved => (true, true, negb (orb f c))
  end.
Proof. intros [] [] []; reflexivity. Qed.

(* The two extra inputs can stop a batch after a completed item. *)
Record outcome := Outcome { item : attempt; warning : bool; escaped : bool }.

(* How many cuts leave the clipboard, and how many entries count as pasted. *)
Fixpoint run (xs : list outcome) : nat * nat :=
  match xs with
  | nil => (0, 0)
  | cons x rest =>
      let '(retire, count, more) := go_batch (publish (item x)) (warning x) (escaped x) in
      let '(n, m) := if more then run rest else (0, 0) in
      (if retire then S n else n, if count then S m else m)
  end.

(* Both are prefixes of the batch. They differ by at most the last entry that
   was tried, and only if nobody knows what became of it. *)
Inductive prefix : list outcome -> nat * nat -> Prop :=
| Empty : prefix nil (0, 0)
| Stop : forall x xs, publish (item x) = stayed -> prefix (cons x xs) (0, 0)
| Lose : forall x xs, publish (item x) = unsure -> prefix (cons x xs) (1, 0)
| Last : forall x xs, publish (item x) = moved ->
    orb (warning x) (escaped x) = true -> prefix (cons x xs) (1, 1)
| Done : forall x xs n m, publish (item x) = moved ->
    orb (warning x) (escaped x) = false ->
    prefix xs (n, m) -> prefix (cons x xs) (S n, S m).

Theorem batch_refines : forall xs, prefix xs (run xs).
Proof.
  induction xs as [|x xs ih].
  - constructor.
  - simpl. rewrite batch_step.
    destruct (publish (item x)) eqn:H.
    + apply Lose; assumption.
    + apply Stop; assumption.
    + destruct (orb (warning x) (escaped x)) eqn:E; simpl.
      * apply Last; assumption.
      * destruct (run xs) as [n m]. apply Done; assumption.
Qed.

Print Assumptions publish_refines.
Print Assumptions batch_refines.
