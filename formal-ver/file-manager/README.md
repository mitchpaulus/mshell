# File manager resize and terminal ownership

[FileManager.tla](FileManager.tla) models the proposed event loop for both the built-in file manager and `msh fm`.
It starts after successful terminal acquisition.
The existing Go implementation still blocks on keyboard input and does not implement this protocol.

## Reproduce the checks

Run `./check.sh` here with Java and a [TLA+ tools jar](https://github.com/tlaplus/tlaplus/releases).
The script uses `~/.local/share/tlaplus/tla2tools.jar` by default.
Set `TLA2TOOLS` to an absolute path to use another jar.
The script runs TLC in a temporary directory, checks [FileManager.cfg](FileManager.cfg), then requires six faulty variants to fail their respective checks.

With Java 17 and TLC 2.19 (5a47802) and cc8aa01, the baseline generated 78,043 states,
visited 8,788 distinct states from three initial states and exhausted the queue at depth 18.
All configured properties passed and all six negative checks found violations.
Depth 18 describes the breadth-first search.
The temporal checks include infinite behaviors through cycles in the graph.

To inspect a counterexample, copy the module and config to a scratch directory,
change the config to the following and run `java -jar "$TLA2TOOLS" FileManager` there.

```tla
CONSTANT Fault = "noRepair"
SPECIFICATION Spec
PROPERTY Convergence
```

## What the Go implementation must preserve

| Model actions | Implementation contract |
| --- | --- |
| Resize, Notify | Treat SIGWINCH and Windows window events as coalescible hints. They may be absent, late or repeated. Keep one pending bit. |
| Sample, FailedQuery | Query the current output viewport on hints and on an independent timer. Preserve the last valid size on errors or zero dimensions. |
| Paint, Repair | The UI loop serializes complete frames. Redraw after a hint even if dimensions match. A slower independent deadline forces a full repaint even without a hint. |
| Arm, Receive, Dispatch | Keep one pending decoded key. Give a waiting key a turn even under continuous resize traffic. Route answers through the same loop and keep the question in UI state. |
| CancelRead, Release, Resume | Stop issuing reads, cancel and acknowledge any outstanding read, then restore terminal modes before handing off. Reacquire and request a size check and full frame on return. |
| Invalidate, Start, Publish, Consume | Change generation on selection, layout including height, and terminal handoff. Only the UI loop accepts results and schedules paints. Check generation again when consuming a queued result. |
| StopWorker, Finish | A worker must be able to abandon a send to a full result channel on cancellation. Join it before reporting completion. |

The model separates physical size (`actual`), the last successful sample (`layout`) and the size of the last undamaged frame (`screen`).
Only the environment and the checker know when a frame has been damaged.
The UI cannot branch on `screen`.
A shrink and expansion between samples can damage the display while leaving the observed dimensions unchanged.
A periodic repair trades idle output for recovery from that case.
The model chooses no timing interval.

## Checked properties

- **Ownership** requires raw mode during active use and draining, no outstanding read after release, and a stopped worker on exit.
  Paint is an atomic active-only action by construction.
- **Modal** preserves an unanswered question across other activity.
- **Fresh** excludes stale results from the preview selected for painting.
  Already emitted pixels can remain until the next frame.
- **ReaderReady** and **InputProgress** require rearming or leaving active mode and eventual dispatch of each accepted key.
  Only dispatch can empty the slot.
- **Handoff** and **Shutdown** require an accepted run or quit key to reach external ownership or completed shutdown respectively.
- **PreviewProgress** requires a fresh preview once the selection and terminal size settle in an active, preview-capable layout.
- **Convergence** requires the layout and undamaged frame eventually to match a stable terminal size continuously while the manager stays active.

For convergence, after the last resize any mismatch keeps a successful sample enabled.
Once corrected, no sample can restore the previous dimensions.
A dirty frame remains dirty until painted.
If the last resize left a damaged but clean frame, repair remains enabled until something marks it dirty.
Weak fairness therefore gives a correct paint, and every subsequent paint uses the same dimensions.

## Counterexamples

These are representative failure sequences for the variants in `check.sh`.

| Fault | What goes wrong |
| --- | --- |
| signalsOnly | A resize loses its hint. Every repair repaints the obsolete layout. |
| noRepair | A tall frame shrinks and returns to tall between polls. Both hints are lost and the damaged frame can persist forever. |
| priority | A hint repeatedly arrives before dispatch. Dispatch is intermittently disabled, so weak fairness allows a key to wait forever. |
| earlyRelease | A read is rearmed before a run key is dispatched. Release hands the terminal to the child with the read still outstanding. |
| acceptOld | A result queued before a selection change is accepted after invalidation. |
| blockingSend | A stale result occupies the slot, a second job is running and quit stops consumption. The worker waits for space while shutdown waits for the worker. |

## Scope and assumptions

TLC exhaustively checks a finite abstraction.
The sizes are tiny, short and tall, with short and tall representing equal widths and different heights.
A single worker has at most one job and one buffered result.
Freshness tracks equality with the current generation, assuming no generation identifier reuse while work is outstanding.
There is no numeric counter wraparound in the model.

Weak fairness in `Spec` requires continuously enabled internal actions eventually to run.
This includes successful size sampling, rendering, scheduling pending input, read cancellation and worker progress.
A Go implementation must service deadlines and pending work in bounded batches and provide interruptible reads or finite waits.
The model allows indefinite external command execution and makes no assumption that another key or notification arrives.
Environment actions can mask a stuck UI in an ordinary deadlock check, so the progress properties are essential.

The checks give no wall-clock bounds and do not verify Go code, signal delivery, Windows input translation,
partial writes, terminal restoration errors, layout arithmetic, key decoding, or multiple interacting workers.
Test those separately with tiny dimensions, real terminals, cancellation during input, and the race detector.
