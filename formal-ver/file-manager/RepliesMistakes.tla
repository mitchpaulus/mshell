-------------------------- MODULE RepliesMistakes -------------------------
EXTENDS Replies

\* A writer already awake takes the new count before the snapshot changes.
SplitAnswer(n, history, failed) ==
    queued' = Frame(n, IF queued.present THEN queued.snapshot ELSE history,
                    failed \/ queued.problem)

\* Every edit got an answer, so the pane assumes every save succeeded.
IgnoreRejection ==
    /\ phase = "closing" /\ confirmed = made /\ ChangePhase("success")

\* Replacing a queued snapshot loses the error on the earlier edit.
DropProblem(n, history, failed) == queued' = Frame(n, history, failed)

\* Taking a later successful reply makes the pane forget a rejection.
ForgetFailure ==
    /\ wire.present /\ confirmed' = wire.count /\ wire' = NoReply
    /\ saveFailed' = wire.problem
    /\ UNCHANGED <<phase, made, handled, disk, rejected, queued, restarted>>
===========================================================================
