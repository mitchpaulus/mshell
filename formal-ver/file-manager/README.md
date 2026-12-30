# File manager models

- [FileManager.tla](FileManager.tla): the event loop of one file manager.
- [Responsiveness.tla](Responsiveness.tla) checks input progress with stalled output and background work.
- [FileOps.tla](FileOps.tla) checks that leaving does not drop a paste, delete or other operation without a word.
- [Replay.tla](Replay.tla) checks observed Go transitions against `FileOps`.
- [Commit.tla](Commit.tla) checks the Go decision table for publishing one filesystem entry.
- [Commit.v](Commit.v) checks the compiled decision, commit controller and batch step, and proves refinement for arbitrary sequences of step results.
- [EffectReplay.tla](EffectReplay.tla) checks observed filesystem effects after every attempted step.
- [Cut.tla](Cut.tla) checks identity lifetime, cancellation and retirement of a particular cut.
- [CutReplay.tla](CutReplay.tla) checks actual cut outcomes against the accounting step.
- [PaneSync.tla](PaneSync.tla): how file managers in several panes share the clipboard and the bookmarks.
- [Replies.tla](Replies.tla) checks what a pane can infer from a reply and when it may quit without a warning.
- [Listing.tla](Listing.tla): how one pane keeps the directory it shows up to date.
- [PendingKeys.tla](PendingKeys.tla) checks that a key sequence acts on the intended entry.
- [Watcher.tla](Watcher.tla) checks delivery of changes from the Linux directory watcher.

## Run the checks

Run `./check.sh` with Go, Java and a [TLA+ tools jar](https://github.com/tlaplus/tlaplus/releases).
It uses `~/.local/share/tlaplus/tla2tools.jar`, or the absolute path in `TLA2TOOLS`.

It runs the Go trace fixtures and generates the decision table in a fresh temporary directory before checking each model.
The same command also runs the Go regression tests for source and destination races, recovery, failed navigation, rename and pending parent keys.
The fixtures also export filesystem actions and clipboard outcomes.
No generated inputs are kept in the repository.
Then it swaps in each wrong step from the corresponding `*Mistakes.tla` module and requires the specified property to fail.
Run `./check-proof.sh` with Go and Coq (`coqc`) or Rocq (set `ROCQBIN` to its bin directory).
It regenerates the table and compiles the proof.
Run [check-mutations.sh](check-mutations.sh) to temporarily substitute three faulty Go implementations through overlays.
The script requires the named regression test and the expected assertion to fail for each change.
With `--proof`, as run in CI, the script also requires Rocq to reject the changed rollback transition.
The Tests workflow runs all three scripts and the Linux race tests.
It also runs the filesystem tests on native macOS and Windows runners.

TLC explores finite models.
The implementation supplies observations to `Replay`, `Commit`, `EffectReplay` and `CutReplay`.
The last of these checks the `Account` action from `Cut`.
The other models have independent Go regression tests and no automatic correspondence check.
The tables below pair the counterexamples with Go regression tests.
Run those from `mshell/` with `go test -run 'Test(Fm|DirWatch|Hub|Share|ReplaceFile|TerminalRead)'` on Linux.
For new rows, check that the named Go test fails when the corresponding mistake is made in Go.

## Event loop

[FileManager.tla](FileManager.tla) models the event loop of the file manager, both built in and as `msh fm`.
The Go code is in `mshell/FileManagerLoop.go`.

The UI loop constructs complete frames and owns the input lexer.
A readiness worker waits for the terminal, a writer sends the frames and two workers can make previews for different paths.
The model treats those workers as one outstanding request for a given preview.

| Mistake | What goes wrong | Go test |
| --- | --- | --- |
| RedrawOnChange | The terminal shrinks and grows back before the UI looks. The size looks unchanged, so the damage stays. | TestFmResizeRedraws |
| ReadAhead | The worker reads the input itself. When a child has the terminal, that is the child's input. | None. Only the UI loop has code that reads. |
| TrustReport | A child took the input that was reported, and the UI loop blocks in a read. | TestTerminalReadAfterChild |
| JoinWorker | A preview hangs, and so does leaving. | TestFmStalledPreviewDoesNotBlockNewSelection |
| KeepPreview | A preview made for the old size is shown at the new one. | TestFmResizeRemakesPreview |
| AcceptOld | A preview requested before a resize arrives after it and is kept. | TestFmResizeDropsLatePreview |

### What the Go code must do

- **Resize**: nothing polls, so every resize must be reported, though several may be reported once.
  On Unix that is SIGWINCH. Ask for it before the first size query.
  On Windows it is a window size record in the console input, so read input as records.
- **Redraw**: after a report, clear it, then query the size, then draw a full frame, even if the size is the same.
  In another order, a resize in between is missed.
  If the query fails, keep the last size.
- **Receive, Dispatch**: the worker reports readiness without consuming bytes.
  The UI reads only while it owns input and checks readiness again after a foreground command.
  Terminal capability replies go through the same lexer as keys.
- **Questions** wait in the same place as everything else, with the open question kept as UI state.
  Reading the terminal directly would stop redraws until the answer.
- **Dispatch** must not wait for the preview worker, and a stream of other events must not keep a key waiting.
- **Resume**: query the size and draw a full frame when the terminal comes back.
- **Request, Deliver**: a preview belongs to a size as well as a path.
  Drop it when the size changes, and check a result against the current size before keeping it.
  Take results only while the file manager has the terminal.

### What is left out

- Selection changes. The model covers only the size a preview was made for, not the path.
- Leaving for a reason other than input, such as a signal. That would need a way to cancel a read.
- How long anything takes, errors from the terminal, and the Go code itself.

## Stalled services

[Responsiveness.tla](Responsiveness.tla) separates submitting a frame from writing it.
The writer can stall forever and the UI can replace the queued frame on every redraw.
The job represents a dependency on a filesystem, preview or socket.
It has no obligation to finish.
The model checks that the UI can still handle a key, and that a quit does not wait for a job that only reads.
Operations that a quit must not discard are in `FileOps`.
It abstracts away type-ahead and the time allotted for terminal restoration and saving edits after the UI closes.

| Mistake | What goes wrong | Go tests |
| --- | --- | --- |
| WaitForOutput | A full frame queue prevents dispatch. | TestFmUndrainedTerminal |
| WaitForJob | A stalled service prevents dispatch. | TestFmSizeDoesNotBlockDrawing, TestFmStalledPreviewDoesNotBlockNewSelection, TestFmSilentUnixHub, TestFmReloadAndQuitWhileReadStuck, TestFmNavigateWhileClipboardToolStalls, TestFmCancelStalledBinding |

## File operations

[FileOps.tla](FileOps.tla) models one two-item operation and up to two queued quit or parent keys.
The implementation accepts up to 1024 queued tokens.

- `Kept` checks that an operation is never silently dropped and that completion agrees with the remaining count.
- `Intended` requires a failed start in another directory to leave both items untouched.
- `Told` requires completion or a successful terminal write of a failure before a normal quit.
  The writer can stall forever. In that case an outstanding error can keep the pane open.
- `KeyProgress` checks that pending keys drain or the pane closes if listing and work eventually progress.
  Escape discards the queue.

| Mistake | What goes wrong | Go test |
| --- | --- | --- |
| LeaveNow | `pq` quits before the paste is done, and says nothing. | TestFmLeavingFinishesWork |
| LeaveWaiting | `xyq` typed while the directory loads quits without the delete. | TestFmLeavingFinishesWork |
| QuitOnError | `pq` or `pqq` closes the screen on a paste error. | TestFmLeavingFinishesWork, TestFmFileOpsTraces |
| Retarget | `xyq` trashes an entry in the fallback directory. | TestFmFallbackDropsTrash |
| SkipWork | Every sample satisfies the invariants but the trace skips a required work step. | TestFmFileOpsTraces supplies the positive traces. ReplayMistakes supplies the invalid trace. |

### How replay connects to Go

[TestFmFileOpsTraces](../../mshell/FileManagerTrace_test.go) drives real input handling, listing, paste workers and frame writing in temporary directories.
It holds the first listing until the type-ahead has been consumed.
The seven runs cover success, a missing source with one or two quits, partial completion, failed startup, Escape and a name conflict with two queued quits.
In the conflict run, a queued quit declines the question before its frame is written.
This is the same `Escape` transition as cancellation during a wait.
The fixture checks that the original file survives and that the next quit cannot close the pane before the cancellation is written.
On failure the test withholds the output writer through another quit, then checks the text sent and presses quit again.

| FileOps variable | Observation |
| --- | --- |
| `op` | The fixture begins idle. Listing state, cancellation, a failure receipt and the UI's completed count distinguish waiting, stopped, failed, running and done. |
| `left` | Count the two destination files whose expected contents have yet to appear. |
| `later` | Map queued Go tokens to quit keys. Reject unexpected tokens. |
| `message` | Retain the failure receipt and read its successful-write flag even after dismissal. |
| `open`, `sameDir` | Check the quit flag and compare the current directory to the requested path. |

The UI samples before worker dispatch, at waits, queue insertions and token dispatch.
After each paste result the fixture independently checks the exact ordered prefix on disk against the completed count. The test also samples frame submission and completion.
`StartsRight` checks the initial state of each run.
`Refines` requires every adjacent pair to satisfy `FileOps.Next` or leave all projected variables unchanged.
This covers the recorded schedules and their observation points.
It cannot exclude a transient effect between samples, an incorrect projection, untested inputs or an infinite wait.
Terminal acceptance of bytes does not establish that a person read the message.
EOF, a broken terminal and process termination are outside normal quit. The UI attempts to report an unwritten error on stderr.

### Commit rule and assumptions

[TestFmCommitTable](../../mshell/FileManagerTrace_test.go) calls [decideCommit](../../mshell/FileManagerCommit.go) on all 16 combinations of cancellation, matching identity, occupancy and overwrite permission.
The same exporter enumerates all 44 combinations of action, replacement and last action result,
and all eight combinations of installation, failure and cancellation for [the production controller](../../mshell/FileManagerProtocol.go).
The installer dispatches one action and calls this controller to select the next action.
The paste loop uses its batch step to count the result and decide whether to continue.

- `decision_refines` and `transition_refines` check the compiled tables against independent definitions in Rocq.
  `execution_refines` lifts this equality to every finite sequence of results.
  `progress` checks a decreasing rank for nonterminal steps, assuming the calls return.
  `both_restores` requires an attempt to restore the destination even when restoring the source failed.
- `publish_refines` reasons about a single abstract attempt.
  It represents substitution or competing creation by `arrived` and successful I/O by `io_ok`.
  `batch_step` and `batch_refines` prove a prefix property over such results, including a warning or Escape after completion.
- `KeepsOld` and `KeepsIncoming` check the location of each captured entry on failed installation.
  A failed restore can leave an entry in recovery even if the intended name is vacant.
  `DropOld` and `DropIncoming` have to violate the respective properties.
  `IgnoreCancel` and `IgnoreLateCancel` exercise cancellation at decision and before publication.
- [TestFmProtocolEffects](../../mshell/FileManagerEffects_test.go) records the actual identity and contents at each public and private name,
  along with the action, result and cancellation state.
  Eleven deterministic schedules cover create and replace, cancellation at both checks, substitution, late arrivals and failed restores.
  [EffectReplay](EffectReplay.tla) checks the action order, the exact effects on all four names and a terminal result for each schedule.
- [Cut](Cut.tla) separates the identity held during a prompt, an in-flight call, and the result that the UI must account for.
  [CutReplay](CutReplay.tla) checks the accounting step for a changed destination, a newer cut and Escape after publication.
  The tests measure installation by source and destination identity and observe which cut remains.
  They supply the precondition of the accounting step from the scheduled input.
  The rest of this model is checked independently of Go.

The proof assumes the Go compiler and exporter faithfully map these pure, deterministic functions and their finite input domains.
It does not verify the interpreter that runs each filesystem action, the collection of the inputs,
the wiring of the batch loop, the kernel, the scheduling of Go workers or the recovery of interrupted processes.
The replays exercise those boundaries on specific schedules.
They cannot establish equivalence for all executions of the file manager.

| Mutation of Go in CI | Test that must reject it |
| --- | --- |
| Skip destination restore when cancellation follows backup | TestFmCancelBeforeCapture |
| Discard a move completed during Escape | TestFmEscapeAfterMove |
| Retire a newer cut by path alone | TestFmRetireCut |

| Boundary | Assumption and executable check |
| --- | --- |
| New name | Linux uses `RENAME_NOREPLACE`, macOS uses `RENAME_EXCL` and Windows omits `MOVEFILE_REPLACE_EXISTING`. The OS must reject an occupied name atomically. An unsupported operation fails. `TestFmExclusiveInstall` inserts a competing file or directory at the final check. `BlindRename` must violate `Preserved`. |
| Cancellation | Staged writes and moves sample cancellation before the rename. `IgnoreCancel` must violate `Authorized`. `TestFmBindingWrite` and `TestFmCommitBoundary` cover cancellation, write failure and completed replacement. A syscall past this boundary may still finish. |
| Confirmed targets | `TestFmReplacedDuringQuestion` replaces an entry or parent while a question is open. `TestFmRenameConflict` checks that rename cannot replace an occupied name. |
| Source capture | `TestFmSourceChange` substitutes the incoming entry just before capture, for both create and overwrite. `BlindSource` must violate `Accounted`. |
| Source recovery | `TestFmCaptureRecovery` cancels after capture and races new arrivals at one or both names. `BlindSourceRestore` must violate `Preserved`. |
| Replacement and rollback | `TestFmExclusiveReplace` substitutes an occupant, takes the name during backup and forces a failed installation. `BlindReplace` and `BlindRestore` must both violate `Preserved`. |
| Paths and aliases | `TestFmBindingWriteSymlinkParent` compares the binding's target with an ordinary read through a link and `..`. `TestFmCutHardLink` checks that a move between aliases cannot retire a cut. |
| Partial progress | `TestFmPartialCutAndOtherPane` checks the clipboard snapshot and retirement of completed cuts while another pane edits it. `TestFmCopyTree` checks explicit directory merging. |
| Terminal | `TestFmFrameReceipt` checks coalescing and failed writes. A submitted frame alone cannot acknowledge a failure. |

An overwrite moves the current occupant to a fresh backup directory using a no-replace rename.
Only a matching backup allows the operation to continue.
For both create and overwrite, the incoming entry moves into the private directory before its identity is checked again.
The final no-replace rename publishes that captured entry.
`Accounted` requires a completed publication to contain the chosen entry.
A failure restores the incoming entry and then the old destination independently, using a no-replace rename for each.
`Preserved` requires competing entries to survive.
Both public names can be briefly absent.
If a restore fails, the affected entry needs manual recovery from `incoming` or `original`.
The model assumes exclusive access to the private backup, and treats cleanup of an authorized backup after installation as successful.
Linux and macOS pin the source, destination and backup directories for the renames.
Paste holds handles from the first observation of source and destination through the question and verification.
Rename and trash keep the selected entries open across confirmation.
`TestFmReusedID` unlinks and recreates a destination on platforms allowing that interleaving.
Use a filesystem that promptly reuses inode numbers when running this test locally.
This prevents an unlink from freeing either ID for immediate reuse during those checks.
Windows captures the file ID from a handle before confirmation because Go can defer the ID lookup for path-based stat results.
Windows renames and trash still depend on path lookups.
`os.SameFile` alone cannot prevent swaps after validation, detect edits to the same inode or exclude inode reuse before the handle is opened.
Clipboard entries and selections identify paths until the operation snapshots them.
The proof covers publication of one entry at a time.
Merges publish children separately, and trash, direct append, concurrent content changes, metadata preservation and cleanup after a crash are outside that proof.
An interrupted batch can leave completed entries in place.
On failure the installer attempts to write and sync a recovery record beside retained files.
There is no atomic transaction between a filesystem rename and saving the shared clipboard.
The model assumes a live process, successful reporting and storage that retains acknowledged operations.
A deployment requiring power-loss safety needs a durable journal, restart reconciliation and fault injection on its own filesystems.

## Pane sync

The Go code is in `mshell/FileManagerShare.go`, the pane's side, and `mshell/FileManagerHub.go`.
A cut carries an edit ID through the wire protocol and the saved clipboard.
A completed batch only retires matching IDs.
Older saved cuts have an empty ID until recut.
The model assumes fresh IDs and successful delivery of retirement edits.

One background process, the hub, holds the clipboard and the bookmarks.
Panes connect to it over a socket, send it edits, and get the new contents back.
Idle panes wait on the socket. Joining retries a busy lock until the connection deadline or cancellation.
Only the hub uses the file, which is there so that the contents outlive it.

| Mistake | What goes wrong | Go test |
| --- | --- | --- |
| NoGate | Two panes each start a hub, and one hub's save drops the other's edits. | TestHubManyPanes |
| SaveLater | A pane shows an edit, the hub crashes, and the edit is gone. | TestHubCannotSave |
| MissHubLoss | The hub crashes, and its panes never connect to the next one. | TestHubKilled |
| NoResend | The hub crashes before saving an edit, and the pane does not send it again. | TestHubKilled |
| StayApart | A pane that gave up on hubs does not try again at the next edit. | TestHubCannotStart |

### What the Go code must do

- **Join**: take a lock that the system releases when the process ends, and connect.
  If nothing answers, start a hub, wait for it to say that it is listening, and connect.
  The hub removes the old socket.
  Then release the lock. Nothing holds it at any other time.
- **Edit**: the UI loop never waits for the hub.
  A pane draws its own unconfirmed edits on top of what it was told, so a paste right after a cut works.
  The model's `view` is only what it was told.
  A pane that quits waits up to two seconds for its edits to be confirmed.
- **Apply**: save, then tell the panes.
- **Tell**: send the full contents, and keep only the newest for a pane that is slow to read.
  A stuck pane then holds up nothing.
  An edit that cannot be saved is not made, and its pane is told so.
- **StopHub**: the hub finishes saving before it closes its socket, so two hubs never use the file at once.
  When a pane's connection closes, it joins again and sends the edits that were not confirmed.
  The hub also holds a lock of its own while it runs, so there is one at most even if someone removes its socket.
  The hub stays for a moment after the last pane left. Otherwise panes that come and go quickly keep connecting to a hub that is stopping.
- **GiveUp**: if hubs keep going away, or none can start, the pane says so, works on its own, and tries again at its next edit.
  Until then it does not see what other panes do, so `Convergence` holds only for panes that did not give up.

### Replies and closing a pane

`PaneSync` checks hub lifetime with one additive edit per pane.
Its `Stop` can happen at any point, including a crash.
`EditProgress` therefore allows an edit to disappear when its pane stops.

In `Replies`, one pane copies a path and clears the clipboard, and another pane can cut that path.
The hub can reject edits, replace a queued reply while another is in flight, or restart once and receive unconfirmed edits again.
The model keeps the history behind each snapshot so it can check which edits the snapshot covers, even after an overwrite.
The actual file and messages hold the current contents.

- `Coherent` checks that a reply covers every edit it retires or reports the rejection.
  In `hubPane.tell`, the count, snapshot and any outstanding error change under one lock.
- `CleanExit` requires confirmation of every edit and no rejection when a pane quits without a warning.
  In `shareLink.receive`, a rejection retires the edit and sets `saveFailed` for the rest of the session.
- `QuitProgress` checks that closing ends.
  A timeout can end the wait with a warning. A crash makes no promise about unsaved edits.

| Mistake | What goes wrong | Go test |
| --- | --- | --- |
| SplitAnswer | A writer takes a new count with the preceding snapshot. | TestHubConcurrentAnswers |
| DropProblem | A later snapshot replaces a queued error. | TestHubCoalescedAnswer |
| IgnoreRejection | The last edit failed but the empty queue allows a silent exit. | TestHubCannotSave |
| ForgetFailure | A later success hides an earlier failure at shutdown. | TestHubCannotSave |

### Limits

- Replay can still repeat a saved edit after another pane has changed the same path.
  The checks establish which edits reached disk, with no guarantee of exactly-once delivery.
  `TestHubLostAcknowledgement` disconnects immediately after the hub saves, reloads the file and checks retry and confirmation.
  This tests recovery across a process restart. It assumes the OS retains successful writes and makes no power-loss durability claim.
- A hub can hang without stopping. A pane times out an unanswered initial snapshot or outstanding edit and reconnects.
  Pending edits are bounded by count and memory.
- File replacement and socket addresses depend on the OS.
  `TestReplaceFile` checks that a save leaves an unrelated sibling file alone.
  `TestHubLongHistoryPath` checks sharing and isolation when only the socket moves to a shorter path.

## Listings

The Go code is in `mshell/FileManagerListing.go` and `mshell/DirWatch.go`.

Each file manager watches the directories it shows, with the system's own directory watch.
The hub has no part in this: a pane's watch also reports what other panes and other programs do.
A report says that something changed, and whether names may have.
If so the pane reads the directory again, and otherwise only the sizes of the files in view.
Only Linux tells the two apart. Elsewhere every report is taken as a change of names.

| Mistake | What goes wrong | Go test |
| --- | --- | --- |
| WatchLate | A file appears after the read and before the watch starts, and is never shown. | TestFmChangesAroundRead |
| ClearLate | A file appears during a read, and its report is thrown away when the read ends. | TestFmLateReads |
| ShowAny | A slow read ends after the user has left, and replaces the listing of the new directory. | TestFmLateReads |
| OneRead | A read of a dead network drive hangs, and no other directory can be shown. | TestFmLateReads |
| NamesLate | A new file is reported before the watch says that names changed, so only sizes are read. | TestFmFollowsDirectory |
| SizesDuringRead | A file is written during a read, and the older size in that read replaces the new one. | None. Linux reads the sizes again after every read, and elsewhere every report is taken as a change of names. |
| DeafRest | A file appears while the pane rests after a slow read, and is never shown. | TestFmChangesAroundRead |

### What the Go code must do

- **Go**: stop the old watch and show that the new directory is loading.
- **Read**: clear the report, start the watch, then read, outside the UI loop.
  Keep showing the old listing meanwhile, and keep the cursor on the same name after.
- **Change**: treat an error, lost events, or the end of a watch as a report, and start the watch again.
  Read once more after any number of reports, so a busy directory causes no queue.
  A watch rests for a tenth of a second after a report.
- **See, Report**: note that names changed before reporting. After lost events, assume they did.
- **Take**: after writes alone, read the sizes again, but during a read of the directory, read it once more.
- **Rest**: after a slow read, wait up to four times as long as it took, and at most 5 seconds, before following a change.
  A read the user or an operation asks for does not wait.
- **Done**: drop a read of a directory that the pane has left.
  While a key sequence is pending, wait for it to end: it can put the cursor back by its position.
- After **Go**, actions needing the entries can wait for the first read while the event loop continues.
  Parent navigation, reload and quit can run immediately.
  Size results belong to a listing generation and only update its cache.
- `TestFmReloadBeforeCut` checks ordering within a binding, outside the listing model.
  An older read cannot satisfy an explicit reload, and an unsuccessful named lookup stops the binding before the cut.
- `TestFmFailedCdStopsPaste` checks that a failed `fmCd` stops the binding before a paste can run in the old directory.
  `TestFmCdParent` checks the destination of a paste through a link followed by `..`.

A previewed folder has a watch of its own, and its preview is made again after a report.

### Assumptions behind the listing

`Listing` assumes a watched change reaches the pane, that pending key sequences eventually finish,
and that reading the directory shown and its sizes ends.
Calls that hang elsewhere do not matter until there are too many of them:
after 32 directory reads the pane says so and reads no other directory until one ends, and after 64 size calls it shows no new sizes.
Within one directory, 8 size calls that hang keep the other sizes from being read.
Two smaller models check the steps on either side of the read.

`Watcher` follows events for the listing and preview through the kernel queue, a batch and the UI channels.
Overflow reports both watches. With a reader that eventually runs and finishes its pause, `Delivery` requires a report after the last change.
The UI may leave a previous report waiting, in which case that report covers the change too.

`PendingKeys` lets a read of the current directory and one from an earlier directory finish between the two keys of `yy`.
The current read stays in `reading` while held, so a second result must be from elsewhere.
It also models the first parent listing and the refresh after a rename, including an older read already in flight.
A key typed before the first listing has no saved row. It uses the initial position established at load.
`SameTarget` checks that the copied or cut name matches the intended entry.
`KeyCompletes` checks that the key completes assuming the requested read and second key eventually arrive.
`ReleaseAfterKeys` checks that the held result is shown once the sequence ends.

| Mistake | What goes wrong | Go test |
| --- | --- | --- |
| WaitForMore | A large final batch leaves the reader waiting for another event before reporting. | TestDirWatchLastLargeBatch |
| RestorePlaceholder | An initial row of zero overrides the cursor on the directory just left. | TestFmPendingParent |
| UseOldName | A cut following a rename reads the old name before the refresh finishes. | TestFmRenameThenCut |
| FlushOnLateRead | A late read releases the held listing early and the saved row now names another file. | TestFmLateReadDuringCopy |

### What is left out

- Changes the system does not report, such as those made by another machine on a network drive.
  Nothing polls, so these show at the next read.
- On macOS, a file that is written to. Only entries that come, go or change names are reported.
- A directory that is removed while another program still uses it, or, except on Linux and macOS, that gets another name.
  Neither is reported on every system, and the pane follows it only at the next read.
