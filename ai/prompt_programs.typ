// Design: programs that ask the user something at the prompt.
// Build: typst compile ai/prompt_programs.typ

#set document(title: "Prompt programs in mshell", author: "Claude (draft for Mitchell)")
#set page(paper: "us-letter", margin: (x: 1in, y: 1in), numbering: "1")
#set text(font: "Libertinus Serif", size: 11pt)
#set par(justify: true, leading: 0.62em)
#show table: set par(justify: false)
#show table: set text(size: 9.5pt)
#set heading(numbering: "1.1")
#show heading.where(level: 1): it => { v(0.8em); it; v(0.3em) }
#show raw: set text(font: "DejaVu Sans Mono", size: 0.86em)
#set raw(syntaxes: "msh.sublime-syntax")
#show raw.where(block: true): it => block(
  fill: luma(245), inset: 8pt, radius: 3pt, width: 100%, it,
)

#let callout(kind, body) = block(
  width: 100%, inset: (left: 10pt, rest: 8pt), stroke: (left: 2pt + luma(120)),
  fill: luma(250),
  [*#kind.* #body],
)
#let decision(body) = callout("Decision", body)
#let note(body) = callout("Note", body)

#align(center)[
  #text(size: 20pt, weight: "bold")[Prompt programs in mshell]
  #v(0.3em)
  #text(size: 11pt)[Design draft --- 2026-12-03, branch `prompt-programs-design`]
  #v(0.2em)
  #text(size: 10pt, style: "italic")[Written by Claude from the code on `main` (5c635a0).
  Nothing here is implemented. The mshell examples use types that do not exist yet, so they have not been type checked or run.]
]

#v(1em)

= Summary

A _prompt program_ is code from `init.msh` that asks the user something when a prompt is due:
a flash card, a notice that must be acknowledged, a daily check-in.

The design keeps the rule the prompt already follows: *the program never writes to the terminal and never reads from it.*
It returns a typed value that says what to ask.
The shell paints the question with the prompt painter, reads the answer with the line editor, and gives the answer to a quotation.
That quotation returns the next question, or `none` when the program is done.

```msh
enum PromptStep =
      promptAskLine [PromptItem] (str -- Maybe[PromptStep])       # a typed line
    | promptAskKey [PromptItem] [Key] (Key -- Maybe[PromptStep])  # one key out of a list
    | promptRun ( -- )                                            # hand the terminal over, as a line does
end

# setPromptProgram ((PromptInfo -- Maybe[PromptStep]) -- )
(drill) setPromptProgram
```

Your sketch, `Maybe[(PromptInfo -- )]`, is in here: the quotation given to `setPromptProgram` decides cheaply whether there is anything to do,
and `promptRun` is the "offer up the terminal" step.
The two ask steps are added so that the two uses you named, flash cards and acknowledgements, need no handover at all.

What this buys:

- *No new terminal state.* At every moment the shell is in one of the states it already has: running a time-limited quotation (as the prompt quotation runs),
  reading keys with the editor, or running a foreground program (as a line or `editRun` runs). A program is a sequence of those.
- *Text shown is sanitized.* A card deck downloaded from somewhere goes through `promptText`, so it cannot move the cursor, set the title or leave a color on.
- *The user can always leave.* Ctrl-C at any step ends the program and gives a normal prompt. No program can turn that off.
- *Typing ahead is safe.* A program does not start while keys are waiting, so a command typed during the last command is never taken as an answer.
- *The cost when idle is one quotation run per prompt*, about 1.5 µs plus whatever the quotation itself does (section 9).

The main things it gives up: a program cannot draw its own screen (use `promptRun` for that), and the answer line is a plain line, not a form.

= What exists today

All of this is in `mshell/Prompt.go`, `mshell/Main.go` (`printPrompt`) and `mshell/Bindings.go` (`runBindingQuote`).

- `setPrompt` and `setRightPrompt` take a `(PromptInfo -- [PromptItem])`.
  Before each prompt the shell leaves raw mode, turns echo off, runs each quotation on its own stack with a 3 second limit, and paints the list it returns.
  Ctrl-C stops the quotation. A failure prints its error once and shows the built-in prompt.
- `promptText` is sanitized by `terminalSafeText`, and style items take no cells, so the shell knows exactly which cells the prompt covers.
- `editRun ( -- )`, bound to a key, runs a quotation "as a line runs": cooked mode, foreground, the terminal is its own, no time limit.
  Afterwards the prompt is drawn again. Nothing goes in history and `PromptInfo` is not changed.
- The file manager has `fmPromptAsk str str (str FmState -- Maybe[FmProgram])`: a label, a line edited with the shell's line edits, and a quotation that gets the line.
  This is the closest thing to a prompt program today, and the design copies its shape.
- `printPrompt` is called in four places: at startup, after a line ran, after a line failed to parse, and after `editRun` (a redraw).
- Raw mode, bracketed paste and the kitty keyboard protocol are switched together by `enterRawMode` and `leaveRawMode`, so a child never inherits them.

What cannot be done today: the prompt quotation cannot wait for the user (3 seconds, echo off), and `editRun` only starts when the user presses a key.
A notice can be shown by adding lines to the prompt, but nothing can require an answer.

= What a program must not break

These are the requirements the rest of the design is measured against.

+ *The shell knows what is on the screen.* The prompt is laid out cell by cell; a program must not leave the cursor, the colors or the modes somewhere the shell does not know about.
+ *Keys go where the user meant them.* A command typed ahead must not answer a question, a paste must not answer a question, and an answer must never run as a command.
+ *The user is never locked out.* A program with a bug, or one written to nag, cannot keep the user from a prompt.
+ *A prompt with nothing to ask costs almost nothing.* The check runs at every prompt.
+ *Text from files is data.* A program shows text it did not write: cards, notices, mail subjects.
+ *One failure does not repeat forever.* A program that fails prints its error once, as the prompt does.

= Three shapes, and the choice

== A: hand the terminal over

`setPromptProgram ((PromptInfo -- ))`: before each prompt, run the quotation exactly as `editRun` does.
It can run `fzf`, a flash card program written in anything, `read`.

- About thirty lines of Go: it is `runBindingQuote` called from `printPrompt`.
- It runs before *every* prompt with no time limit, because the shell cannot tell "deciding whether to ask" from "asking".
  A slow check makes every prompt slow, and Ctrl-C is the only limit.
- In cooked mode the kernel gives the program whatever was typed ahead. `git push` typed during a build becomes the answer to a card.
  The shell cannot see this happen, so it cannot prevent it.
- What the program prints is not sanitized, and afterwards the shell does not know the state of the terminal. It copes, as it does after any command, but requirement 1 is not met in between.
- A program written in mshell has only `read`, a whole line in cooked mode. There is no single-key input, so "press space to show the answer" needs an external tool.

Painting the prompt first and then handing over, as you suggested, does not help here: once other code writes to the terminal the painted prompt's position is unknown,
so the prompt has to be painted again afterwards, as `editRun` does. Running before the prompt gives the same screen with less work.

== B: typed steps, the shell keeps the terminal

The program returns a value saying what to ask. The shell paints it and reads the answer.
The question *is* a prompt, painted by the same code, and the answer *is* a line, edited by the same code; only where the line goes on Enter differs.

- Meets all six requirements, and the reasons are structural, not rules the program has to follow.
- Deciding and asking are separate, so the decision can have the prompt's 3 second limit and the asking can wait forever.
- Cannot draw a screen, show an image, or run a pager.

== C: typed steps, plus a step that hands over

B, with one more step, `promptRun ( -- )`, that does what A does.
The handover is a value the program returns, so the shell knows when it starts and ends, runs it only after the cheap decision said so, and applies the typing-ahead rule before it.

#decision[C. The typed steps are the normal way and cover flash cards and acknowledgements.
`promptRun` is the way out for anything else, with the guarantees of a line the user ran and no more.
`promptRun` is the last stage of the implementation plan and can be left out without changing the rest; if you would rather have the strict sandbox, drop that stage.]

= The design

== Types

Added to the built-in declarations in `Prompt.go`:

```msh
enum PromptStep =
      promptAskLine [PromptItem] (str -- Maybe[PromptStep])
    | promptAskKey [PromptItem] [Key] (Key -- Maybe[PromptStep])
    | promptRun ( -- )
end
```

#table(
  columns: (auto, 1fr),
  stroke: 0.5pt + luma(180),
  [*Step*], [*What the shell does*],
  [`promptAskLine items q`], [Paints `items` as a prompt and reads a line. On Enter, runs `q` on the line.],
  [`promptAskKey items keys q`], [Paints `items` and waits for one of `keys`. Any other key does nothing. Runs `q` on the key pressed.],
  [`promptRun q`], [Runs `q` as `editRun` does: in the foreground, with the terminal, with no time limit. The program is then over.],
)

The quotation of an ask step returns `just` the next step, or `none` to end the program.
`PromptItem` and `Key` are the existing types, so a question can use colors, attributes, several lines and links, and a key is written as in a binding: `r'y'`, `keyEnter`, `r'd' keyCtrl`.

The names follow the existing ones: the `prompt` prefix as in `promptText`, and `Ask` as in `fmPromptAsk`.
Member names are global, so the short `askLine` would be too easy to collide with.

== The builtin

```msh
# setPromptProgram ((PromptInfo -- Maybe[PromptStep]) -- )
```

One program, as there is one prompt. Calling it again replaces the program.
There is no builtin to remove it, as there is none for `setPrompt`; a quotation that returns `none` is the same as no program.
A user who wants several programs writes one quotation that tries each in turn.

`PromptInfo` is the same record the prompt gets, built at the same moment.

== Examples

`pendingNotice`, `noticeDone`, `nextCard` and `recordGrade` are the user's own definitions; how they store their data is up to them.

A notice that must be acknowledged by typing a word:

```msh
def ackStep (str -- PromptStep)
    notice!
    [baseYellow baseBright setFgColorBase16 @notice promptText resetStyle promptNewline
     'Type yes to acknowledge: ' promptText]
    (answer! @answer 'yes' = if noticeDone none else @notice ackStep just end)
    promptAskLine
end

# pendingNotice ( -- Maybe[str])
def notices (PromptInfo -- Maybe[PromptStep]) drop pendingNotice (ackStep) map end
(notices) setPromptProgram
```

Flash cards: space shows the answer, then one key grades it, then the next card that is due.

```msh
type Card = {front: str, back: str}

def gradeStep (Card -- PromptStep)
    card!
    [@card :back? promptText promptNewline
     attrFaint setTextAttr '1 again  2 hard  3 good  4 easy ' promptText resetStyle]
    [r'1' r'2' r'3' r'4']
    (key! @card @key recordGrade nextCard (questionStep) map)
    promptAskKey
end

def questionStep (Card -- PromptStep)
    card!
    [attrBold setTextAttr @card :front? promptText resetStyle promptNewline
     attrFaint setTextAttr 'Space shows the answer ' promptText resetStyle]
    [r' ']
    (drop @card gradeStep just)
    promptAskKey
end

# nextCard ( -- Maybe[Card]), none when nothing is due.  recordGrade (Card Key -- )
def drill (PromptInfo -- Maybe[PromptStep]) drop nextCard (questionStep) map end
(drill) setPromptProgram
```

A question that leads to a full-screen program:

```msh
def mailStep (int -- PromptStep)
    n!
    [$"{@n} new messages. Read them now? (y/n) " promptText]
    [r'y' r'n']
    (r'y' = if (['aerc'];) promptRun just else none end)
    promptAskKey
end
```

The data a step needs later (the card, the notice) is held by its quotation, which keeps the variables of the definition it was written in.

= A prompt with a program, step by step

A _fresh prompt_ is one printed at startup, after a line ran, or after a line failed to parse.
A redraw (after `editRun`, a resize, clearing the screen) is not a fresh prompt and never starts a program.

At a fresh prompt, when a program is set:

+ The shell leaves raw mode and puts the cursor on a new line, as today.
+ *If keys are waiting, the program is skipped for this prompt* (section 7). Go to step 7.
+ The quotation given to `setPromptProgram` runs as the prompt quotation runs: on a stack holding the `PromptInfo`, echo off, a 3 second limit, Ctrl-C stops it.
  `none`, a failure, or a timeout: go to step 7.
+ The step is checked (section 8.1) and shown:
  - *An ask step.* Its items are rendered by `renderPrompt` and painted by `paintPrompt`, with no right prompt. The terminal is raw.
    The shell reads keys until the step is answered or cancelled. The cursor then goes below the step, as Enter leaves a command line, so the question and the answer stay in the scrollback.
  - *`promptRun`.* The quotation runs as `editRun` runs one. Then go to step 7.
+ Cancelled (Ctrl-C): go to step 7. The step's quotation is not run.
+ Answered: the step's quotation runs on a stack holding the answer, again as the prompt quotation runs (cooked, echo off, 3 seconds).
  `just` a step: go to step 4. `none`, a failure or a timeout: go to step 7.
+ The prompt and right prompt quotations run and the normal prompt is painted, exactly as today, with a `PromptInfo` built now (a step may have changed the directory).

The program quotation runs *before* the prompt quotations, so a prompt that turns into a question does not pay for a prompt nobody sees.
All the quotations of one prompt share one Ctrl-C watcher, as the two prompt quotations do today.

== The line of `promptAskLine`

The line is the editor's line, with the parts that only make sense for a command turned off:

- It is painted as plain text: no command coloring, no suggestion from history, no completion, no abbreviations.
- It is never added to history, and history keys do nothing.
- A binding applies when every op in it is a line edit (the set the file manager's prompt line allows, `isLineEdit`), `editAccept` or `editExit`.
  So keys the user moved, such as delete-word, work in an answer. `editAccept` answers the step. `editExit` on an empty line cancels it. A binding with any other op, or with a quotation, does nothing.
- A paste goes in as text, as in the file manager's prompt line. With bracketed paste, a line break in a paste is not Enter, so a paste cannot answer the step.
- The answer is the line as typed, a `str`. The shell does not parse it, trim it or run it.

== The key of `promptAskKey`

The shell reads key tokens and compares each with the list, using the key decoding the bindings use.
A key that is not in the list is dropped. A paste is never a key, whatever it holds. The key pressed is not echoed; the next step can show what it meant.

== Leaving

*Ctrl-C cancels any ask step.* It is checked before bindings, so nothing bound in `init.msh` changes it.
After a cancel the user gets a normal prompt and can run a line.
The program is asked again at the next fresh prompt, so a notice can come back until it is acknowledged, but it cannot stop the user working.
A program that should stay quiet for a while after being shown records the time when it returns its first step, and returns `none` until that time has passed.

Setting `MSH_PROMPT_PROGRAM=0` in the environment turns programs off for that shell: `setPromptProgram` still type checks and stores the quotation, and it is never run.
This is for getting past a broken `init.msh`, and for agents and scripts that drive an interactive shell through a terminal.

= Keys typed before the question

This is the part with the most ways to go wrong, so the rules are stated one by one.

#table(
  columns: (1.1fr, 1.6fr),
  stroke: 0.5pt + luma(180),
  [*Situation*], [*Rule*],
  [Keys were typed while the last command ran.],
  [The program does not start at this prompt. Its quotation is not run. The keys go to the command line, as today. The program is asked at the next fresh prompt.],
  [Keys arrive in the microseconds the program quotation takes.],
  [Checked again before the first step is painted. If any are waiting, the program ends and they go to the command line.],
  [The user starts typing a command just as a question appears.],
  [Cannot be prevented. In a `promptAskLine` the text is visible in the answer and Ctrl-C leaves. In a `promptAskKey` only listed keys answer, so a program that matters lists keys that are not the start of a command, or asks for a word.],
  [Keys typed while a step's quotation runs, between two steps.],
  [They go to the next step. The user is inside the program and typed them for it. This lets a user go through cards quickly.],
  [Keys typed while the last step's quotation runs.],
  [They go to the command line, as keys typed during any command do.],
  [A paste arrives during a step.],
  [Text for a `promptAskLine`; nothing for a `promptAskKey`.],
  [A reply from the terminal (a width probe, a cursor report) arrives during a step.],
  [The lexer gives these as their own tokens, not keys. They never answer a step.],
)

"Keys are waiting" means: the editor's queue of tokens is not empty, or the reader's buffer is not empty, or the terminal has bytes to read.
The last check has a catch. While a command runs the terminal is in line mode, and the kernel holds a half-typed line back: `poll` says nothing is there until Enter.
So the check sets the terminal to raw, polls with no wait, and sets it back. `readTerminalInput` in `FileManagerImage_unix.go` and its Windows twin already do the poll.
On Windows the console's event count includes events that are not keys, so the check has to look at the events, not count them.
A wrong "keys are waiting" only moves the program to the next prompt; a wrong "nothing is waiting" is the third row of the table. Both are safe.
I have not tested either platform's behavior; it is the first thing to prove when implementing (section 11).

= Failures, limits and edge cases

== Checking a step

A step is checked when it is returned, before anything is painted. Any of these ends the program and prints a message once:

- the items do not render (the errors `renderPrompt` gives today, such as a bad color or a link that is not a valid URL);
- the key list of a `promptAskKey` is empty, or holds a key the terminal cannot report without the kitty protocol when the protocol is off, as for bindings;
- the stack does not hold exactly one `Maybe[PromptStep]`.

`setWindowTitle` in a step's items is accepted and ignored: the title belongs to the prompt.

== Failures

#table(
  columns: (1.2fr, 1.6fr),
  stroke: 0.5pt + luma(180),
  [*What happens*], [*Result*],
  [The program quotation or a step's quotation fails, or runs past 3 seconds.],
  [The program ends. The error is printed once, not again while it keeps failing the same way. The normal prompt is shown. Commands it started are stopped, as for the prompt.],
  [A quotation calls `exit`.],
  [In an ask step's quotation it is a failure and does not end the shell, as in the prompt quotation. In `promptRun` it ends the shell, as in `editRun`.],
  [The terminal is closed during a step.],
  [The read gives end of input and the shell exits as it does at a command line. The step's quotation is not run.],
  [The terminal is resized during a step.],
  [The editor lays the step out again, as it does a prompt and a command line.],
  [A quotation prints to standard output.],
  [The text appears above the next thing painted, as with the prompt quotation. It is not sanitized: it is the user's code writing, not data in a `PromptItem`.],
  [A quotation calls `setPromptProgram`.],
  [The new program is used from the next fresh prompt. The running one continues.],
  [A program never returns `none`.],
  [It keeps asking. Ctrl-C ends it. There is no limit on the number of steps: a deck of a hundred cards is a legitimate program.],
  [Two shells are open and both programs find the same card due.],
  [Both ask. The shell does not coordinate sessions; a program that cares uses a lock file.],
  [The shell is not interactive (`msh file`, `msh -c`, a pipe).],
  [No prompt, so no program.],
  [A step's text has more rows than the screen.],
  [Open. I did not check what `paintPrompt` does with such a prompt. See section 12.],
)

A program does not change `lastLineOk`, `lastExitCode` or `lastDurationMs`: they describe the last line the user ran.
It runs on its own stacks and cannot change the user's.

= Security

The code in `init.msh` is trusted: it already runs at every prompt and can do anything the user can.
What is not trusted is the *text* a program shows, and *which keys reach which reader*.

#table(
  columns: (1.1fr, 1.7fr),
  stroke: 0.5pt + luma(180),
  [*Concern*], [*How the design answers it*],
  [A card or notice holds escape sequences.],
  [Text reaches the terminal only through `promptText`, which is sanitized, and `promptHyperlink`, whose URL is checked. The shell writes a style reset after a step, so no color or attribute outlives it. This is the reason for not giving the program the terminal.],
  [A command typed ahead answers a question, or acknowledges a notice the user never read.],
  [Section 7: no start while keys wait; only listed keys answer; a paste never answers.],
  [An answer is run as a command.],
  [An answer is a `str` given to one quotation. It is not put on the command line, not parsed, and not written to history. What the quotation does with it is the user's code.],
  [An answer is something private.],
  [It is not written to history or to the log. It is shown as typed; a hidden-input step is not in this design.],
  [A program locks the user out.],
  [Ctrl-C always leaves, and `MSH_PROMPT_PROGRAM=0` turns programs off.],
  [Files in the current directory set a program.],
  [Nothing reads a program from a directory. Only code the session runs can call `setPromptProgram`.],
  [A command's output imitates a question to get the user to type something.],
  [Not changed by this design: any command can already print text that looks like a prompt. A step is painted after the cursor is put on a new line, as the prompt is.],
  [`promptRun`.],
  [Everything in this table stops at the handover. The quotation and what it runs have the terminal, with the same risks as a command the user typed, and typed-ahead keys from earlier steps go to it. It is there for programs that need it and is the user's choice to use.],
)

= Cost

Measured on this machine with the existing benchmarks (`go test -bench 'BenchmarkPromptQuotes|BenchmarkRightPrompt'`, i9-13900, Linux under WSL2):

#table(
  columns: (1.6fr, auto),
  stroke: 0.5pt + luma(180),
  [*What*], [*Time*],
  [The prompt and right prompt quotations together, without the Ctrl-C watcher], [3.0 µs, 64 allocations],
  [The same, with one shared watcher], [58 µs],
  [The same, with a watcher for each], [114 µs],
  [Painting a styled prompt], [0.58 µs],
  [Painting one key press on a command line], [0.10 µs],
)

From these:

- *No program set:* one nil check per prompt.
- *A program that returns `none`:* one more quotation under the shared watcher, about 1.5 µs and about 30 allocations, plus the quotation's own work.
  A session with a program and no prompt quotations starts paying for the watcher, about 55 µs.
  The check for waiting keys adds two terminal mode changes and one `poll`; I have not measured it and expect a few microseconds.
- *A program that asks:* the prompt quotations are skipped until it ends, so the first question costs less than a prompt does.
- *A key in an answer line:* less work than a key on a command line, since nothing is colored or completed. It should allocate nothing, as the command line does not; that needs its own benchmark.

The real cost is the user's quotation, which runs at every fresh prompt.
Reading a deck of ten thousand cards each time would be slow, and on a slow file system (this repository is on `/mnt/c`) even one file read is noticeable.
The documentation should say so plainly: decide from something cheap, such as a time held in a variable or one small file, and load the rest only when asking.
The 3 second limit and the error printed once keep a slow program from being silent about it.

= What this does not do

- *No drawing.* A program cannot place text, clear the screen, or show an image. Use `promptRun` with a program that does.
- *No removing a step from the screen once answered.* The shell knows which rows a step covered, so it could be added later as an option on a step; it is left out until someone needs it.
- *No hidden input, no starting text in the answer line, no time limit on an answer.* Each is a small addition to `promptAskLine` and can come later.
- *No schedule in the shell.* The program decides when it is due.
- *No telling the program it was cancelled.* It finds out at the next prompt that the thing is still due.

= Implementation plan

No new source files: the types and the step loop go in `Prompt.go`, the call in `printPrompt` in `Main.go`, the answer-line rules in `Bindings.go`.

+ *Waiting keys.* A function that says whether keys are waiting, on Unix and Windows, with tests through a pseudo-terminal: a half-typed line, a full line, a paste, nothing.
  This is first because every safety rule in section 7 rests on it, and it is the claim in this document I have checked least.
+ *Types and builtin.* `PromptStep` in `builtinDeclSource`; `setPromptProgram` in `Evaluator.go`, `TypeCoreBuiltins.go` and `BuiltInList.go`; a type check failure test like the ones for `setPrompt`.
+ *The loop, with `promptAskKey`.* Fresh prompts only; `MSH_PROMPT_PROGRAM`; failure messages printed once; the shared watcher. `promptAskKey` first because it needs no editor changes.
+ *`promptAskLine`.* The editor's plain-line mode and the binding filter. A benchmark for a key press in an answer line, with zero allocations as the target.
+ *`promptRun`.* Shares `runBindingQuote`'s code for leaving and re-entering the editor.
+ *Documentation.* A section after "Right prompt" in Getting Started, and the CHANGELOG. Not `doc/mshell.md`: this is interactive only.

= Open questions

+ *Is `promptRun` wanted?* Without it the boundary is strict: nothing but the shell ever writes a question or reads an answer. With it, the mail example and anything full-screen is possible. I recommend keeping it, as the last stage.
+ *A step taller than the screen.* Options: refuse it with a message, or paint what fits and say that it was cut. I lean to refusing, since a card nobody can read in full should not be graded, but I have not read how `paintPrompt` handles a tall prompt today and the answer should match.
+ *Should a program be asked after an empty line?* The plan says yes, since an empty Enter is a fresh prompt. It also makes Enter a way to say "ask me now".
+ *Should keys typed in the first moments after a question appears be ignored?* Dialogs that guard something important do this. I left it out: it adds a timer to the input path, and a program that guards something can ask for a word.
+ *One program, or a list?* One is simpler and matches `setPrompt`. A list (`promptProgramAdd`) would let two files each add a program without knowing about each other.

= What I could not find in the documentation

- Whether a quotation keeps the variables of the definition it was written in. The examples depend on it.
  I tested it (`def mk (str -- ( -- str)) s! (@s " captured" +) end`, with the quotation run later at the top level) and it does, but `msh agent-help` does not say so.
- What `paintPrompt` does when the prompt has more rows than the screen.
