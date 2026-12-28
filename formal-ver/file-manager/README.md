# File manager models

- [FileManager.tla](FileManager.tla): the event loop of one file manager.
- [PaneSync.tla](PaneSync.tla): how file managers in several panes share the clipboard and the bookmarks.
- [Listing.tla](Listing.tla): how one pane keeps the directory it shows up to date.

## Run the checks

Run `./check.sh` with Java and a [TLA+ tools jar](https://github.com/tlaplus/tlaplus/releases).
It uses `~/.local/share/tlaplus/tla2tools.jar`, or the absolute path in `TLA2TOOLS`.

It checks each model.
Then it swaps in each wrong step from [Mistakes.tla](Mistakes.tla), [PaneSyncMistakes.tla](PaneSyncMistakes.tla) and [ListingMistakes.tla](ListingMistakes.tla), and requires the check to fail.

## Event loop

[FileManager.tla](FileManager.tla) models the event loop of the file manager, both built in and as `msh fm`.
The Go code is in `mshell/FileManagerLoop.go`.

There is one UI loop, which does all the drawing, one goroutine that reads the terminal, and one preview worker.

| Mistake | What goes wrong |
| --- | --- |
| RedrawOnChange | The terminal shrinks and grows back before the UI looks. The size looks unchanged, so the damage stays. |
| ReadAhead | The reader is reading again when a child gets the terminal, and takes the child's input. |
| JoinWorker | A preview hangs, and so does leaving. |
| KeepPreview | A preview made for the old size is shown at the new one. |
| AcceptOld | A preview requested before a resize arrives after it and is kept. |

### What the Go code must do

- **Resize**: nothing polls, so every resize must be reported, though several may be reported once.
  On Unix that is SIGWINCH. Ask for it before the first size query.
  On Windows it is a window size record in the console input, so read input as records.
- **Redraw**: after a report, clear it, then query the size, then draw a full frame, even if the size is the same.
  In another order, a resize in between is missed.
  If the query fails, keep the last size.
- **Receive, Dispatch**: the reader hands over what it read and waits.
  The UI loop tells it to read again only after handling that, and only if it still has the terminal.
  Leaving always starts from something read, so there is never a read to cancel.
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

## Pane sync

The Go code is in `mshell/FileManagerShare.go`, the pane's side, and `mshell/FileManagerHub.go`.

One background process, the hub, holds the clipboard and the bookmarks.
Panes connect to it over a socket, send it edits, and get the new contents back.
Everything waits on a socket or a lock, so nothing polls.
Only the hub uses the file, which is there so that the contents outlive it.

| Mistake | What goes wrong |
| --- | --- |
| NoGate | Two panes each start a hub, and one hub's save drops the other's edits. |
| SaveLater | A pane shows an edit, the hub crashes, and the edit is gone. |
| MissHubLoss | The hub crashes, and its panes never connect to the next one. |
| NoResend | The hub crashes before saving an edit, and the pane does not send it again. |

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
  If hubs keep going away, or none can start, the pane says so, works on its own, and tries again at its next edit.

### What is left out

- Removing entries. If a hub crashes after saving an edit but before confirming it, the edit is made twice.
  That only matters if another pane undid it in between.
- A hub that hangs without stopping. Panes keep working, but do not see each other's edits.

## Listings

The Go code is in `mshell/FileManagerListing.go` and `mshell/DirWatch.go`.

Each file manager watches the directories it shows, with the system's own directory watch.
The hub has no part in this: a pane's watch also reports what other panes and other programs do.
A report only says that something changed, and the pane then reads the directory again.

| Mistake | What goes wrong |
| --- | --- |
| WatchLate | A file appears after the read and before the watch starts, and is never shown. |
| ClearLate | A file appears during a read, and its report is thrown away when the read ends. |
| ShowAny | A slow read ends after the user has left, and replaces the listing of the new directory. |
| OneRead | A read of a dead network drive hangs, and no other directory can be shown. |

### What the Go code must do

- **Go**: stop the old watch and show that the new directory is loading.
- **Read**: clear the report, start the watch, then read, outside the UI loop.
  Keep showing the old listing meanwhile, and keep the cursor on the same name after.
- **Change**: treat an error, lost events, or the end of a watch as a report, and start the watch again.
  Read once more after any number of reports, so a busy directory causes no queue.
  A watch rests for a tenth of a second after a report.
- **Done**: drop a read of a directory that the pane has left.
  While a key sequence is pending, wait for it to end: it can put the cursor back by its position.
- After **Go**, the UI loop waits up to a quarter of a second for the read, so that keys typed ahead find the new listing.

A previewed folder has a watch of its own, and its preview is made again after a report.

### What is left out

- Changes the system does not report, such as those made by another machine on a network drive.
  Nothing polls, so these show at the next read.
- On macOS, a file that is written to. Only entries that come, go or change names are reported.
- A directory that is removed while another program still uses it, or, except on Linux and macOS, that gets another name.
  Neither is reported on every system, and the pane follows it only at the next read.
