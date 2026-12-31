# File manager models

- [FileManager.tla](FileManager.tla): the event loop of one file manager.
- [Responsiveness.tla](Responsiveness.tla) checks input progress with stalled output and background work.
- [FileOps.tla](FileOps.tla) checks that leaving does not drop a paste, delete or other operation without a word.
- [Replay.tla](Replay.tla) checks observed Go transitions against `FileOps`.
- [Commit.tla](Commit.tla): putting one entry under its final name while other programs change the same names.
- [CommitGraph.tla](CommitGraph.tla) checks that the Go code and `Commit` have the same states and steps.
- [Outcomes.tla](Outcomes.tla): the ways in which putting an entry under its name can end. `Commit` ends in exactly these, and `Cut` starts from them.
- [Commit.v](Commit.v) checks the compiled decision and batch step for all inputs, and proves a prefix property for batches of any length, given what the filesystem calls say of each entry.
- [Cut.tla](Cut.tla) checks that only the entry that was cut is ever moved, over any number of pastes, and identity lifetime, cancellation, retirement of a particular cut, and what the user is told.
- [CutReplay.tla](CutReplay.tla) checks that the Go code and `Cut` end in the same ways for every order of events.
- [Recovery.tla](Recovery.tla): taking the old file to the trash and saying where it is, while its directory is moved. [RecoveryReplay.tla](RecoveryReplay.tla) compares it with the Go code.
- [PaneSync.tla](PaneSync.tla): how file managers in several panes share the clipboard and the bookmarks.
- [Replies.tla](Replies.tla) checks what a pane can infer from a reply and when it may quit without a warning.
- [Listing.tla](Listing.tla): how one pane keeps the directory it shows up to date.
- [PendingKeys.tla](PendingKeys.tla) checks that a key sequence acts on the intended entry.
- [Watcher.tla](Watcher.tla) checks delivery of changes from the Linux directory watcher.

## Run the checks

Run `./check.sh` with Go, Java and a [TLA+ tools jar](https://github.com/tlaplus/tlaplus/releases).
It uses `~/.local/share/tlaplus/tla2tools.jar`, or the absolute path in `TLA2TOOLS`.

It runs the Go fixtures, which write what they observed to a fresh temporary directory, before checking each model.
The same command also runs the Go regression tests for failed navigation, rename and pending parent keys.
No generated inputs are kept in the repository.
Then it swaps in each wrong step from the corresponding `*Mistakes.tla` module and requires the specified property to fail.
Run `./check-proof.sh` with Go and Coq (`coqc`) or Rocq (set `ROCQBIN` to its bin directory).
It regenerates the table and compiles the proof.
Run [check-mutations.sh](check-mutations.sh) to temporarily substitute 26 faulty Go implementations through overlays.
The script requires the named regression test and the expected assertion to fail for each change.
With `--proof`, as run in CI, the script also requires Rocq to reject the changed batch step.
The Tests workflow runs all three scripts and the Linux race tests.
It also runs the filesystem tests on native macOS and Windows runners.

TLC explores finite models.
The implementation supplies all of its states and steps to `CommitGraph`, all of its outcomes to `CutReplay` and `RecoveryReplay`, and observations of some runs to `Replay`.
The other models have independent Go regression tests and no automatic correspondence check.

Two different things can be wrong: the Go code can differ from the model, or the model can leave out what a real system does.
The comparisons only help with the first.
For the second, see [what the models assume](#what-a-file-system-has-to-do), and add to `Other` in `Commit` and `commitEvents` in Go when something is missing there.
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

### Putting an entry under its name

Rename, move, copy, overwrite, trash on Linux and `writeFile` in a binding all end in `fmPublication` in [FileManagerCommit.go](../../mshell/FileManagerCommit.go).
Another program can change the source or the destination between any two calls, and no call says "only if it is still this file".
So there is no check that makes it safe to destroy a file.
Instead the calls that move a file exchange two names, or fail when the new name is taken, and then a look tells what was really moved.
The old file of an overwrite goes to the trash, not away, because nothing can tell that nobody has it open and writes to it.
A `writeFile` in a binding gives up the old contents, so it does remove the old file.

| System has | New name | Overwrite |
| --- | --- | --- |
| Exchange and exclusive rename (Linux on most local file systems, macOS on APFS) | Exclusive rename | Exchange the two, look at both, trash the old file |
| Exclusive rename only (Windows, sshfs) | Exclusive rename | Set the old file aside as `name.fm-old-*`, exclusive rename, look, trash the old file |
| Neither (NFS, Windows drives in WSL) | Hard link, look, remove the source | Set aside, hard link, look, remove the source, trash the old file |

A file at a public name is never removed there. It first moves to a random name and is looked at once more.
With hard links, the source is the second name of one file.
It is removed right after a look saw the file under its new name, and another look follows.
Another program can replace the new name between the first look and the removal.
The file is then gone, just as when a program replaces it right after an ordinary rename, and the last look reports it.
If the first look already sees another file there, the source goes back.

An exchange that took another file than the old one is not taken back.
The new file has had a public name by then. Anyone can have saved to it or have it open, and no look can tell.
So the message names both, and nothing is removed.
Our own copy is ours only until its first public name. It is removed when the outcome is `stayed`, which for a copy means that it never had one.
After a hard link that did not work out this is not certain, so the copy stays and the message has its name.
All removals of a copy are in `fmRemoveCopy`. Before `publish` nobody knows its random name. After that it is the step `clean` of the model.

A file system without exclusive rename and without hard links refuses files, and says so.
Without a trash, the old file stays under its random name, the batch goes on, and the message at the end has the path.

`Commit` has one step for each of those calls, of the same name as in Go, and no bound on what the other program does.
The other program can remove, rename and replace files without keeping a copy, write to the old file through its name,
write to it through a handle while it only has a random name, and do that without a change of size or time.
It can give the chosen or the old file a second name with a hard link, and it can move the chosen file away and back later.
Every call can also fail, before it did its work or after, as when a network drive loses the reply.

An error therefore never tells what became of the entry.
Whoever moves one returns that separately, as `fmOutcome`: it stayed, it moved, or this is unsure.
It is what a look at both names saw: at the old one only, at the new one only, or anything else.
`settle` does this after every call that can move the entry, and nothing else sets the outcome.
It does not say who moved the entry, since no look can tell that.
With both names nobody knows whose the second one is, so it is unsure, both names stay and the user is told.
Only after a hard link that had a reply do we take away the first name.
Two callers depend on it. A paste keeps a cut on the clipboard only if the entry stayed, and the Linux trash removes its `.trashinfo` only then.

- `NoLoss`: we destroy no file that someone still wants. That leaves the old file of a `writeFile`, our own copy while it never had a public name, and a second name right after a look at the first.
- `Quiet`: unless the message says so, no file was left under another name, and nothing but the old file went to the trash. `retry` stands for a message that nothing was moved.
- `Kept`, and `Named` with nobody else around: the chosen file exists until another program destroys it, under one of its two names.
  Invariants hold in every state, so also in the one that a kill leaves.
- `Honest`: when we say that the chosen file stayed, no name has a file that our calls put there.
  When we say that it moved, we gave it the new name or another program took the old one. No message means that it moved.
  The outcome and the message together are one of `Outcomes`.
- `Exact`: with no other program around, what we say is so, whichever calls fail.
- `NoGap`: with an exchange, the destination always holds the old or the new file.
- `Works`, `Ending`: undisturbed it succeeds and the old file is in the trash, and it always ends.

| Mistake | What goes wrong |
| --- | --- |
| CheckThenRename | A file that appears after the check is overwritten. |
| UnlinkOld | A program writes to the old file through a handle after the last look, and it is removed. |
| DropUnseen | A program replaces the new name of a linked file, and then its last name is removed. |
| DeleteInPlace | A file saved at the source name just before the old one is removed there is removed instead. |
| BlindRetire | The same, with the source set aside but not looked at. |
| SilentSpare | A file that could not be put back stays under a random name, without a message. |
| UndoSwap | Another program saves to our copy after an exchange. The exchange is undone, and the copy is removed with what was saved. |
| ForgetLink | The same after a hard link of ours that another program used and then replaced. |
| BlindLook | The file moved but the look after that fails, and we say that it stayed. The next paste of the cut moves the old file, and the trash forgets where a file came from. |
| TrustError | The same, after a call that did its work and returned an error. |
| SeenIsMoved | Another program links the chosen file to the new name. Our rename fails, we see the file there and say that it moved. |
| AnyLink | The same where a hard link stands in for a rename, and then the first name is removed too. |
| HideSource | A kill leaves the chosen file only under a random name, as with the private directory used before. |

An earlier version of this model moved whatever the other program replaced to a safe place, and had no writes through a handle.
`UnlinkOld` and `DropUnseen` were then in the Go code, and every check passed.
A later version had looks that fail, but no property of what we then say, and `Cut` assumed that a failed call moved nothing.
`BlindLook` was then in the Go code, and every check passed.
The next one had no hard links by another program, and `Cut` had no failure after a move.
`SeenIsMoved` and `AnyLink` were then in the Go code, `IgnoreFailure` was in `Cut` though not in Go, and every check passed.

The one after that let us remove our own copy at any time, though it had been public, and `UndoSwap` was in the Go code.
`Cut` had one paste only and no second program at the source, and nothing had a directory that moves.

Each time the Go code concluded something that it had not seen, and the model left out what would have shown it.
So the outcome now is only what was seen, and the parts share `Outcomes` in place of each having its own idea of the other.

### Go and the model have the same graph

[TestFmCommitGraph](../../mshell/FileManagerCommitGraph_test.go) runs the Go code on real files and acts as the other program.
Before every call it stops, reads the disk, and tries each thing that the other program can do, and a failure of the call, again from every state that this leads to.
Without `FM_MODEL_DIR`, as in an ordinary `go test`, nobody moves the chosen file away and back, which saves half of the states.
It keeps its own account of the files, by identity, to see whether any was destroyed. The code under test only gives the name of the next call, and what it says became of the entry, which is what `Honest` checks.
The result is the states and the steps between them, for each combination of operation and system.

`CommitGraph` then compares in both directions.
`GoIsAllowed` requires each step that Go took to be one of the model, and `GoDoesAll` requires each step of the model to be one that Go took.
It also requires the ends of all these states to be exactly those of `Outcomes`.
The Go test checks the main invariants by itself too, on macOS and Windows, and that a message has the path of everything left under another name.

A state has the disk, the next call and what we would say of the entry. It does not have the variables of the Go code, and the test does not go on from a state that it had before.
That is only right if two runs in one state cannot go on in different ways.
[TestFmCommitState](../../mshell/FileManagerCommitGraph_test.go) checks this.
The code has no input but the kind of operation and the answers of its calls: no clock, no other goroutine, and random names that make no difference.
So the test gives it every answer to every call in every order, about 49000 runs, also those that no disk could give.
The next call and the outcome have to depend only on the last call, the outcome then, and its answer.
Its first run found two cases where the code also used an earlier answer. These now have steps of their own, `retireGone` and `asideErr`.

What this establishes: the two graphs are equal, and for the code between `src1` and the end the graph has every run, for one entry, regular files, and the events in `commitEvents`.
What it does not:

- What another program does that is not in `commitEvents`, and system calls that do not behave as their manuals say.
- That each step makes the call of its name. The graph only shows that its effect was that of the model each time.
- Contents are compared by a label. Files that another program saves at one name are the same to the graph, and to the code, which compares identity, size and time.
- Anything outside `fmPublication`, except as in the sections below.

[TestFmKill](../../mshell/FileManagerKill_test.go) kills a process of its own at each call, also while another program saves files and while the old ones are put back.
That covers the calls that move a file to the trash, and copies of whole directories.
Then it deletes `.fm-copy-*` and `.fm-stage-*`, as the user documentation says one can, and requires that everything anyone saved is still on the disk.
For that, a finished copy gets a `name.fm-old-*` name before it can get a public one.

### Where the old file is

The calls in the graph are relative to directories that we hold open, so it does not matter if one is moved meanwhile.
A trash and a message need a path, and that can be wrong by then.
`where` in `fmPublication` gives a path only if it leads to the directory that we hold: the one it had, or else the one that Linux gives for the open directory.
Otherwise the message says that the directory may have been moved. The old file then stays beside the new one, since a trash would remember a wrong place.

`Recovery` has these steps while another program moves the directory at any time, any number of times, and puts another one in its place.

- `Accounted`: a file in the trash has its `.trashinfo`, and a message tells of one that is not there.
- `Right`: a path that we give was right at the last look, and without a message the trash has the right one.
  Later anyone can move the directory. No program can prevent that.

[TestFmRecoveryGraph](../../mshell/FileManagerTrash_linux_test.go) moves a real directory before every set of steps, with a trash that works or fails, and with and without a system that can tell where it is.
`RecoveryReplay` requires its rows to be exactly the ends of `Recovery`.

| Mistake | What goes wrong |
| --- | --- |
| TrustPath | The message has the path from before the directory was moved, and there is nothing there. |
| TrustInfo | The directory is moved while the file goes to the trash, which then restores it to another directory without a word. |

### What is promised when

| What happens | What still holds |
| --- | --- |
| Another program changes the names or the contents meanwhile | Everything above. |
| A call fails, or did its work and says that it failed | Everything above. |
| The file manager is killed | No file is lost. One can be under a random name, and nobody is told. The cut can still be on the clipboard, also when the entry moved or the old one is now at its name. Pasting it then fails, since that is not the entry that was cut. |
| The directory of an entry is moved meanwhile | Everything above. The message and the trash have its new path, or the message says that it is not certain. |
| A network drive goes away | No file is lost by us. The outcome is unsure, the cut leaves the clipboard, and the message has the names. |
| Another computer changes the same names on a network drive | Not supported. Nothing holds if either computer keeps old answers. |
| Power cut, or a crash of the system | Not supported, except for the contents of a `writeFile` in a binding. Those are synced before the old file is replaced, since nothing keeps that. On a file system that keeps the order of renames and removals, such as ext4, the name then has all of the old or all of the new contents. No directory is synced, so the write itself can be lost. No test covers this. Copies are not synced: one can be empty, but its source is still there and what it replaced is in the trash. |
| A disk or a file system that breaks its promises | Not supported. |
| A program that looks for our random names and changes those files | Not supported, except for writes through a handle that it had before. |

### What a file system has to do

| | Linux, local | macOS, APFS | Windows, NTFS | Network drives, WSL |
| --- | --- | --- | --- | --- |
| Calls behave as their manuals say | yes | yes | yes | Assumed, but a call that was done can report a failure. |
| Identity of a file | device and inode | device and inode | volume and file ID | As the server gives it. It has to stay the same while we hold the file open. |
| Identity of a cut, which nobody holds open | also when it was made, or else last changed | also when it was made | also when it was made | The same. If the server or the driver gives a file another ID later, the cut is refused. |
| Changes by another computer | | | | Seen at the next look, if nothing is cached. Do not let two computers change the same names at once. |
| Overwritten file | trash | trash, under a random name | recycle bin, under a random name. The system asks where there is none. | trash if one can be made at the top of the drive, else beside the new file |
| Checked by | TestFmCommitGraph and TestFmKill, with real calls. The missing ones are simulated. | the same tests in CI, with a stand-in for the trash | the same | the simulated systems only |

- Handles stay open meanwhile, so an ID cannot be reused.
- If another program made a hard link from the source to the new name just before an exclusive rename, Linux refuses the rename and both names stay. NTFS does it: the old name goes, and the file has its new name only. That is the move that was asked for, so it counts as one. `Commit` has the Linux behavior. The Go test checks the other on Windows.
- Nobody else uses our random names, but a program can still have the file open.
- The directories of both names are held open, and checked against those that the user saw. On Linux and macOS the calls are relative to them, so another directory at the same path does not matter. On Windows they take paths, but there a directory with an open entry in it cannot be renamed.
- Another program can also put a link or a directory at a name. The graph has only files there. All that the code compares is identity, and no call follows a link.
- A write to the chosen file through a handle makes no difference to a move, which never reads it.
- Another program moves only the chosen file away and back, and only from the source.
- The files in the graph are regular files. `TestFmEntryKinds` covers links, directories and permissions without a second program.
  Without exclusive rename a directory can replace an empty directory that appears at that moment.
- `changeCase`, for `Foo` to `foo` where these are one name, is outside the graph. `TestFmRenameCase` covers it.
- The trash of macOS and Windows takes a path. A file saved there just before goes to the trash. On macOS a directory moved at that moment is not noticed, and restoring uses the path from before.
- A copy reads its source once. A program that writes to the source meanwhile can leave a mix of both in the copy. The source keeps everything.
- A kill is not a power cut. What the disk has after that depends on the file system, and only a `writeFile` in a binding is synced.

[TestFmCommitTable](../../mshell/FileManagerTrace_test.go) calls [decideCommit](../../mshell/FileManagerCommit.go) on all 16 combinations of cancellation, matching identity, occupancy and permission,
and the [batch step](../../mshell/FileManagerProtocol.go) on all eight of installation, failure and cancellation.
`decision_refines` and `batch_step` check these against independent definitions in Rocq.
`publish_refines` and `batch_refines` prove that a batch of any length completes a prefix of its entries,
and that the cuts that leave the clipboard are the same ones, and at most one more, which is unsure.
They take what the calls say of an entry as given. That this is true is `Honest` and `Exact`.

[Cut](Cut.tla) separates the identity held during a prompt, a worker that has yet to start, a call under way, and the result that the UI must account for.
A path does not say what was cut: any program can put another file there before the paste, during it, or before the next try.
So the ID of a cut has which entry it was made of (`fmEntryID`), and a paste moves only that one.
It has the time when the entry was made too, since nobody holds it open and an inode can be used again.
A program that saves by replacing the file makes another entry. The paste then refuses, and the user has to cut it again.

The user can paste again after any paste that left the cut on the clipboard, and `Cut` has any number of these.
[TestFmCutGraph](../../mshell/FileManagerEffects_test.go) runs a paste of two cut entries for every order of a replaced source, a replaced destination, a newer cut and Escape, with calls that end in each way of `Outcomes`.
Each row has when these happened, and what was then on the disk, on the clipboard and in the message.
[CutReplay](CutReplay.tla) requires every row to be an end of `Cut`, and every end of `Cut` to be a row.
A paste starts from what the cut says of the entry at its path: the same, another one, or unknown. A row has how the paste started and how the next one would.
All of those are starts that the rows have, so they cover any sequence of pastes.
This takes the clipboard and the disk as all that goes from one paste to the next. `TestReviewCutRetry` does two in a row.

- `Same`: no paste moves another entry than the one that was cut.
- `Settled`, `NewerSurvives`: a cut stays on the clipboard exactly when its entry is known to have stayed, and a newer cut always does.
- `InTime`: Escape before the call starts changes nothing.
- `Stops`, `Silent`: after an Escape or a failure the second entry stays and the user is told, and without a message everything was done.

| Mistake | What goes wrong |
| --- | --- |
| LatePin | The identity is not held during the question, and a new file with the same one is overwritten. |
| AnyEntry | A program replaces the source, the paste is refused, and the next one moves the replacement. |
| AnyUnknown | The same with a cut from an older version, which does not say what was cut. |
| LoseResult | Escape during a finished call leaves the entry on the clipboard. |
| KeepUnsure | A cut stays although its entry may have moved, and the next paste can only refuse. |
| ByPath | A newer cut of the same path is retired. |
| IgnoreFailure | The entry moved, but what it left behind could not be taken away. The next entry moves all the same. |
| IgnoreEscape | The next entry moves after Escape. In Go two checks prevent this: the batch step, and `fmRunJob`, which starts nothing after a cancellation. |
| Hush | Escape comes too late for the first entry, and nothing says so. |

| Mutation of Go in CI | Test that must reject it |
| --- | --- |
| Remove the old file in place of moving it to the trash | TestFmCommitGraph |
| Remove the second name without a look at the first | TestFmCommitGraph |
| Put a file back without a look before its other name goes | TestFmCommitGraph |
| Remove the source by its public name | TestFmCommitGraph |
| Do not look at the source once it is set aside | TestFmCommitGraph |
| Ignore that the old file was written to | TestFmCommitGraph |
| Use a replacing rename in place of a hard link | TestFmCommitGraph |
| Say that the entry stayed after a look that failed | TestFmCommitGraph |
| Say that the entry stayed after any error | TestFmCommitGraph |
| Say that the entry moved when it has both names | TestFmCommitGraph |
| Take any second name for a link of our own | TestFmCommitGraph |
| Say that nothing was moved without a look at the destination | TestFmCommitGraph |
| Go on with a batch after a failure that came once the entry had moved | TestFmCutGraph |
| Say that a cut is already in place without a look | TestFmCutInPlace |
| Keep a cut on the clipboard when it is unsure whether it moved | TestFmFaults |
| Remove the `.trashinfo` when it is unsure whether the entry is in the trash | TestFmFaults |
| Exchange the old file into a `.fm-copy-*` name | TestFmKill |
| Discard a move completed during Escape | TestFmCutGraph |
| Retire a newer cut by path alone | TestFmCutGraph |
| Undo an exchange, and remove our copy | TestFmCommitGraph |
| Forget that our copy had a hard link | TestFmCommitGraph |
| Remove our copy whatever became of it | TestFmCommitGraph |
| Use an earlier answer that the state does not have | TestFmCommitState |
| Move whatever is at the path that was cut | TestFmCutGraph |
| Give a path without a look at its directory | TestFmRecoveryGraph |
| Do not look again once the old file is in the trash | TestFmRecoveryGraph |

### The parts together

`Commit` ends with what we say of the entry and the message, and `Cut` starts from that. Both use `Outcomes`:
`Honest` allows `Commit` no other end, `CommitGraph` requires that the Go code gets to each one, and `CutReplay` that a real paste does.
`Commit.v` has any combination of an outcome, a failure and a cancellation, so it does not depend on which ones occur.
`Recovery` has the trash as one call that takes the entry or not. That it keeps what it needs after any other failure is only tested.
[TestFmFaults](../../mshell/FileManagerFaults_test.go) checks the whole: it pastes, trashes and renames as a user does, on real files, with the real trash on Linux.
It lets each call fail in turn, also those that move a replaced file to the trash. The call fails before or after its work, and then the drive works again or stays gone.
At the end the disk, the trash, the clipboard and the message have to fit together:

- What is on the clipboard as cut is still the entry that was cut.
- Every file is somewhere, and one in the trash can be restored.
- The message names every file that is not where it should be. Without a message, everything was done.

It has one failure per run and no other program. `TestFmCommitGraph` has all orders of both, for one entry and with a stand-in for the trash.

| Requirement | Property | Go code | Correspondence | A mutation it rejects |
| --- | --- | --- | --- | --- |
| No file is destroyed that someone wants | `NoLoss`, `Kept` | `fmPublication` | `CommitGraph`, both ways | UnlinkOld, DropUnseen, ReplaceOnMove, UndoSwap, ForgetLink |
| The states tell all that matters | None. Only tested, for all answers. | `fmPublication` | TestFmCommitState | HiddenState |
| The user hears of every file left elsewhere | `Quiet` | `strange`, `leftover`, `putBack` | `CommitGraph`, TestFmFaults | SilentMismatch, IgnoreWrites |
| What we say of an entry is so | `Honest`, `Exact` | `settle` | `CommitGraph`, both ways | BlindLook, TrustError, SeenIsMoved, AnyLink |
| No paste of a cut ever moves another entry than the one that was cut | `Same`, `Settled` | `checkCut`, `fmBatchStep`, `clipboardPaste` | `CutReplay`, `batch_step`, TestFmFaults | AnyEntry, KeepUnsure, DropCompletion, IgnoreFailure |
| A path in a message or in the trash is right, or said to be uncertain | `Right` | `where`, `fmTrashOld` | `RecoveryReplay`, both ways | TrustPath, TrustInfo |
| A file in the trash can be restored | `Accounted` | `trashInto` | `RecoveryReplay`, TestFmFaults, TestFmTrashReplaced | DropMetadata |
| A kill loses nothing | `Kept` in every state | `stage`, `fmPublication` | TestFmKill | KeepCopyName |

What each depends on is under [what a file system has to do](#what-a-file-system-has-to-do). When a row changes, change the others with it.

| Boundary | Check |
| --- | --- |
| Cancellation | The last look for Escape is before the first call that changes a name. After it the operation runs to its end. `TestFmEscapeBeforeMutation`, `TestFmBindingWrite` and `TestFmCommitBoundary`. |
| Confirmed targets | `TestFmReplacedDuringQuestion` replaces an entry, the source or a directory while a question is open. `TestFmReusedID` reuses the inode, on file systems that do that. |
| Paths and aliases | `TestFmBindingWriteSymlinkParent` compares the binding's target with an ordinary read through a link and `..`. `TestFmCutHardLink` checks that a move between aliases cannot retire a cut. |
| Partial progress | `TestFmPartialCutAndOtherPane` checks the clipboard snapshot and retirement of completed cuts while another pane edits it. `TestFmCopyTree` checks explicit directory merging. |
| Trash | `TestFmTrashElsewhere` and `TestFmTopTrash` check that each file system on Linux has its own trash, `TestFmTrashReplaced` that a replaced file can be restored, and `TestFmNoTrash` that a batch goes on without one. |
| Terminal | `TestFmFrameReceipt` checks coalescing and failed writes. `TestFmLeftoverReceipt` checks that a warning with two paths reaches the screen. |

An interrupted batch can leave completed entries in place, and a merge publishes its children one by one.
There is no atomic transaction between a filesystem rename and saving the shared clipboard.
After an exchange, a kill can leave the old file at the source of a cut that is still on the clipboard. The next paste refuses that one.

## Pane sync

The Go code is in `mshell/FileManagerShare.go`, the pane's side, and `mshell/FileManagerHub.go`.
A cut carries an edit ID through the wire protocol and the saved clipboard.
A completed batch only retires matching IDs.
Older saved cuts have an empty ID, and cannot be pasted until recut.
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
