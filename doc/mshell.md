# Summary

`mshell` is a concatenative programming language, with an emphasis on:

- Ease of execution of external processes
- Brevity in syntax
- Strong typing as opposed to stringly typed bash or fish

Source code is UTF-8; a byte that is not part of a valid UTF-8 character is a lex error.

## Execution

Execution of external commands or binaries is different in `mshell`.
Instead of it being the main syntactical construct, in `mshell` you build up a list of arguments, and then at a time of your choosing, you execute it.

```mshell
['my-program' 'arg1' 'arg2'];
```

An important feature is that nested lists are flattened before execution.

```
['my-cmd' ['a.pdf' 'b.pdf']]! # Executes: my-cmd a.pdf b.pdf
```

This is most useful when you have a command or definition that *produces* a list of arguments.
You can just leave that nested list on the stack and it all works out.

```
# Assume myVar variable is a list with ['1.pdf' '2.pdf']
['my-cmd' @myVar]! # Executes: my-cmd 1.pdf 2.pdf
```

Often there are different things you want out of your execution, or you want different behavior depending on the exit code.
`mshell` gives you full flexibility to decide with concise syntax.

To initiate execution, you use one of 3 operators:

- `;`: Execute command, always continue. Don't provide any information on the exit code.
- `!`: Execute command, but stop the running script execution on any non-zero exit code.
- `?`: Execute command, leaving the exit code integer on the stack.

```mshell
['false']; # mshell will continue past this point
['true']! # Will execute and continue because of 0 exit code
['my-command']? exitCode!
$"Exit code was {@exitCode}" wl
```

A command that cannot even start (not found, no permission, bad format, ...) is
no longer a fatal error: under `;` and `?` execution continues, and `?` leaves a
*negative* exit code describing exactly what went wrong.
Real processes only return `0`–`255`, so negative codes never collide with a
genuine exit status, and they still count as a failure in `if`/`iff` (only `0`
is success).
The negative codes are organized into bands that carry the underlying OS error
verbatim:

Code              | Meaning                                          | Decode
------------------|--------------------------------------------------|------------------------
`0`–`255`         | Normal exit status from the process.             | —
`-(128 + N)`      | Killed by signal `N`.                            | `signal = -code - 128`
`-255`            | Command not found while searching `PATH`.        | (fixed)
`-256`            | Failed to start, OS error could not be read.     | (fixed)
`-(256 + errno)`  | POSIX start failure, carrying the raw `errno`.   | `errno = -code - 256`
`-(1024 + err)`   | Windows start failure, carrying the raw error.   | `winErr = -code - 1024`

Because the codes carry the *raw* OS error number, they are platform-specific.
Common Linux examples (see `man errno` / `asm-generic/errno.h` for the full set):

Code   | errno      | Meaning
-------|------------|-------------------------------------------
`-258` | `ENOENT`   | Not found at exec time (e.g. missing `#!` interpreter).
`-264` | `ENOEXEC`  | Exec format error (not a runnable binary).
`-269` | `EACCES`   | Permission denied — no execute bit, or the target is a directory.
`-130` | —          | Killed by `SIGINT` (Ctrl-C); `-(128 + 2)`.
`-137` | —          | Killed by `SIGKILL`; `-(128 + 9)`.

mshell does not normalize these across operating systems — if you need a check
that works on more than one platform, OR the relevant codes together yourself:

```mshell
# "Was it not found?" on both Linux (-258 at exec, -255 on PATH) and Windows (-1026)
['my-cmd']? notFound!
@notFound -255 = @notFound -258 = @notFound -1026 = or or
```

The other choice you often have when executing commands is what to do with the standard output. Sometimes you will want to redirect it to a file, other times you will want to leave the contents on the stack to process further. For that, you use the `>`, `>>`, `*`, and `*b` operators.

```mshell
['yourCommand'] `fileToRedirectTo` > !  # Redirects stdout to the file, truncating it.
['yourCommand'] `fileToRedirectTo` >> ! # Redirects stdout to the file, appending.
['yourCommand'] * !                     # Puts all of stdout on the stack as a string.
['yourCommand'] *b !                    # Puts all of stdout on the stack as a binary.
```

You can do similar things with standard error. To redirect standard error to a file, use `2>`, and `^` instead of `*`.

To redirect both standard output and standard error to the same file, use `&>` (truncate) or `&>>` (append). This ensures both streams share the same file descriptor, preserving the order of output.

```mshell
['yourCommand'] `output.log` &> !  # Redirects both stdout and stderr to the file, truncating it.
['yourCommand'] `output.log` &>> ! # Redirects both stdout and stderr to the file, appending.
```

If you manually use `>` and `2>` with exactly the same path string, mshell will automatically use a single file descriptor for both streams, avoiding race conditions. However, if the append modes differ (e.g., `>` and `2>>` to the same file), an error will be raised.

```mshell
['yourCommand'] `errors.log` 2> !   # Redirects stderr to the file, truncating it.
['yourCommand'] `errors.log` 2>> !  # Redirects stderr to the file, appending.
['yourCommand'] ^ !                # Puts all of stderr on the stack as a string.
['yourCommand'] ^b !               # Puts all of stderr on the stack as a binary.
```

If you want to put both standard output and standard error onto the stack, you can do that.
Standard output will always be pushed first, and then standard error.

So the following are equivalent:

```mshell
['yourCommand'] *b ^b ! # Order here does not matter
['yourCommand'] ^b *b !
```

#### Merging one stream into the other

Use `2>&1` to send stderr to wherever stdout ends up, or `1>&2` to send stdout to wherever stderr ends up.
These are complete tokens: no spaces are allowed inside them.
Unlike POSIX shells, they are not order-sensitive fd duplication:
a merge means "this stream goes to the other stream's *final* destination",
so there is no `> file 2>&1` vs `2>&1 > file` ordering trap.
Both streams share a single destination, preserving output order, on every platform.

```mshell
['yourCommand'] 2>&1 * !                 # Captures stdout and stderr interleaved as one string.
[['make'] 2>&1 ['grep' '-i' 'error']] |; # stderr flows through the pipe.
['yourCommand'] 1>&2 ;                   # stdout appears on stderr.
['yourCommand'] `output.log` > 2>&1 !    # Both streams into output.log; equivalent to &>.
```

#### Each stream has exactly one destination

A stream's destination can be set once: a file redirect, a capture, an in-place redirect, or a merge.
Applying a second destination to the same stream is an error, caught both by the static type checker and at runtime.
For example, ``['cmd'] * `f` >`` (capture and file redirect on stdout), `['cmd'] 2>&1 ^` (merge and capture on stderr),
and `['cmd'] 2>&1 1>&2` (circular merge) are all rejected.
`2>&1` also cannot be combined with `<>`, since stderr text would be written back into the edited file.

Summary of external command operators:

Operator | Effect on external commands                | Notes
---------|--------------------------------------------|-----------------------------------------------------
`;`      | Execute and continue.                      | No exit code on the stack.
`!`      | Execute and stop on non-zero exit.         | Uses the command exit code.
`?`      | Execute and push the exit code.            | Integer left on the stack; negative if the command could not start (see codes above).
`>`      | Redirect stdout to a file.                 | Truncates the file.
`>>`     | Redirect stdout to a file.                 | Appends to the file.
`*`      | Capture stdout to the stack.               | As a string.
`*b`     | Capture stdout to the stack.               | As binary.
`2>`     | Redirect stderr to a file.                 | Truncates the file.
`2>>`    | Redirect stderr to a file.                 | Appends to the file.
`&>`     | Redirect both stdout and stderr to a file. | Truncates the file.
`&>>`    | Redirect both stdout and stderr to a file. | Appends to the file.
`^`      | Capture stderr to the stack.               | As a string.
`^b`     | Capture stderr to the stack.               | As binary.
`2>&1`   | Merge stderr into stdout's destination.    | Single token, no spaces. Not order-sensitive: stderr follows stdout's final destination.
`1>&2`   | Merge stdout into stderr's destination.    | Single token, no spaces.
`<`      | Feed stdin from a value.                   | String, path, or binary.
`<>`     | In-place file modification.                | Reads file to stdin, writes stdout back on success.
`&`      | Mark the command list to run asynchronously. | Marks the list; the trailing `;`/`!` starts the subprocess and returns immediately without waiting. Stdout and stderr default to discarded.

### Redirection on quotations

The redirection operators that don't change the stack also work on quotations:
file redirects (`>`, `>>`, `2>`, `2>>`, `&>`, `&>>`), stdin (`<`), and the merges (`2>&1`, `1>&2`).
This is useful when you want to redirect the output of mshell code that uses `wl`, `wle`, or other built-in functions that write to stdout or stderr.
It is also useful when you have many commands that you want to run while appending all the outputs to a single file, without having to put the redirection on each command invocation.

The captures (`*`, `*b`, `^`, `^b`) and the in-place redirect (`<>`) are *not* allowed on quotations,
because they would change the quotation's stack effect.
Capture the individual command lists inside the quotation instead, e.g. `[['cmd1'] ['cmd2']] (deepCopy * !) map` to run each command and collect stdouts.

Destination conflicts on quotations (e.g. two `>` redirects, or `2>&1` plus `2>`) are caught at runtime.
Since redirects never change a quotation's stack effect, they are invisible to the static type checker.

A quotation's redirect is resolved each time the quotation executes.
So a `>`-redirected quotation run repeatedly — stored and executed with `x` several times, or passed to `each` or `map` — truncates the file on every execution, leaving only the last run's output.
Use `>>` when a repeatedly-executed quotation should accumulate output.
The exception is `loop`: the file is opened once when the loop starts, so all iterations write to the same open file.

```mshell
(
    "Hello from stdout" wl
    "Hello from stderr" wle
) `output.log` &> x # Redirects both stdout and stderr from the quotation to output.log
```

```mshell
(
    ['echo' "Running step 1"]!
    ['echo' "Running step 2"]!
    ['echo' "Running step 3"]!
) `build.log` >> x # All command outputs appended to build.log
```

### Input Redirection

Use `<` to feed data into stdin. The type of the value on top of the stack determines how the input is provided.

`String` values are encoded as UTF-8 and streamed as text; use a path to read a file.

```mshell
['wc' '-l'] "line 1\nline 2\n" < ; # Counts the lines from the provided string
```

`Path` values open the referenced file and stream its contents.

```mshell
['wc' '-l'] `myfile.txt` < ; # Equivalent to shell input redirection from a file
```

`Binary` values are written directly without any string conversion.

```mshell
['md5sum'] `binary_stdin.bin` readFileBytes < ; # Streams raw bytes into the command
```

### In-place file modification

The `<>` operator enables in-place file modification. It reads a file's contents, passes them to the command's stdin, and on successful completion (exit code 0), writes the command's stdout back to the same file. This is similar to the `sponge` command from moreutils.

```mshell
['sort' '-u'] `file.txt` <> !
```

This is equivalent to, but safer than:

```mshell
['sort' '-u'] `file.txt` < `file.txt.tmp` > !
['mv' 'file.txt.tmp' 'file.txt'] !
```

#### Semantics

- The file is read when `<>` is evaluated, capturing its contents at that moment.
- If the command exits with code 0 (success), stdout replaces the file contents.
- If the command exits with a non-zero code (failure), the original file is preserved unchanged.
- File permissions are preserved.

#### Requirements

- Only works with lists (external commands), not quotations.
- Requires a `Path` type (backtick-quoted), not a string.
- The file must exist at the time `<>` is evaluated.

#### Examples

```mshell
# Sort a file in place, removing duplicates
['sort' '-u'] `data.txt` <> !

# Format JSON in place
['jq' '.'] `config.json` <> !

# Filter lines in place (keep only lines containing "error")
['grep' 'error'] `log.txt` <> !

# Using with ? to check exit code without failing
['sort' '-u'] `file.txt` <> ?
0 = if
    "File sorted successfully" wl
else
    "Sort failed, file unchanged" wl
end
```

### How mshell finds binaries

When executing an external command, `mshell` resolves the binary name using a two-step process. First it checks the bin map file for an override, and if none is found it falls back to `PATH`.

The bin map file lives alongside the history files (for example, `$XDG_DATA_HOME/msh/msh_bins.txt` or `~/.local/share/msh/msh_bins.txt` on Linux/macOS, or `%LOCALAPPDATA%\\msh\\msh_bins.txt` on Windows). Each non-empty line is a tab-separated pair of fields: the binary name and the absolute path to the binary. Both fields are trimmed, the name must not contain path separators, and the line must contain exactly two fields.

```
mytool	/usr/local/bin/mytool
another	/home/me/bin/another
```

To manage the file, use the `msh bin` subcommands:

- `msh bin add <path>`: add/replace using the file basename and absolute path
- `msh bin add <name> <path>`: add/replace using an explicit name
- `msh bin remove <name>`: remove an entry by name
- `msh bin list`: print the bin map file contents
- `msh bin path`: print the bin map file path
- `msh bin edit`: edit the file in `$EDITOR`, or the platform default opener if `$EDITOR` is unavailable
- `msh bin audit`: report invalid or missing entries
- `msh bin debug <name>`: show lookup details for a binary

## Process Substitution

Process substitution is done using the `psub` operator.

```mshell
['my_command_needing_file' "my test" psub];
```

## Startup Files

`msh` loads the standard library and then the user init file before running code.

- The standard library is built into the `msh` binary. It is not read from a file, and it cannot be replaced.
- The user init file is version-specific. It is loaded from
  `$XDG_CONFIG_HOME/msh/<version>/init.msh` on Linux/macOS
  (falling back to `~/.config/msh/<version>/init.msh`)
  or `%LOCALAPPDATA%\msh\<version>\init.msh` on Windows.
- For scripts without `VER`, `msh` uses the current executable version.
- For scripts without `VER` and interactive use, missing `init.msh` is allowed unless `MSHINIT` is explicitly set.
- If a script declares `VER "vX.Y.Z"` and the current executable is a different version, `msh` looks for `msh-vX.Y.Z` on `PATH` and re-executes the script with that binary.
- When `VER` is present, the version-specific `init.msh` is required.
- When `VER` is present, `MSHINIT` is cleared so the init file comes from the versioned location.
- `MSHINIT` only overrides the init file for interactive use and scripts without `VER`.
- `msh edit init` opens the current init file path using `$EDITOR`; if `$EDITOR` is not set or cannot be started, it falls back to the platform default opener (`xdg-open` on Linux, `open` on macOS, `Start-Process` via PowerShell on Windows).

## Tilde Substitution

When encountering a literal token that begins with `~/` or is `~` alone,
the token will be replaced with the user's home directory.

## Environment Variables

Environment variables are accessed and set using the `$` prefix.
They can be set like a normal variable using the '!' suffix.
Environment variables are always "exported" to subprocesses.

The presence of an environment variable can be checked using the `?` suffix.

Reading a missing environment variable with `$NAME` is an error.
The `getEnv` built-in takes the name as a string and gives `Maybe[str]`:
`just` the value, or `none` when the variable is not set.

An environment variable can be removed with the `unsetenv` built-in,
which takes the variable name as a string.
Unsetting a variable that does not exist is not an error.

When the variable name is not known statically,
an environment variable can be set with the `setenv` built-in,
which takes the name, then the value, as strings.

Use `envInspect` to get the change history for an environment variable.
It returns events from oldest to newest with `dt`, `kind`, `source`, and `changed` fields.
The `kind` is `inherited`, `set`, or `unset`.
The `changed` field is false when a set writes the existing value or an unset removes a variable that is already absent.
Inherited variables use the time mshell observed them at startup, because mshell cannot know when the parent process originally set them.
History is session-local and limited to the latest 256 events per variable; older events, including the inherited event, are discarded.
Values are not retained in the history.

```mshell
$HOME cd

# Setting and exporting for subprocesses
"Hello, World!" $MSHELL_VAR!

# Checking for variable existence
$MY_ENV_VAR? if "MY_ENV_VAR exists" else "MY_ENV_VAR does not exist" end wl

# Reading a variable that may be missing
"EDITOR" getEnv "vim" maybe wl

# Trying several variables in order
"VISUAL" getEnv ("EDITOR" getEnv) orElse "vim" maybe wl

# Removing an environment variable
"MSHELL_VAR" unsetenv

# Setting with a dynamic name: the name, then the value
"MSHELL_VAR" "Hello, World!" setenv

# Inspecting recent changes
"MSHELL_VAR" envInspect
```

## Indexing

If the indexing is fixed, there is dedicated syntax for it.

```mshell
[ 4 3 2 1 ] :1:  # 3
[ 4 3 2 1 ] 1:3  # [ 3 2 ]
[ 4 3 2 1 ] :3   # [ 4 3 2 ]
[ 4 3 2 1 ] 2:   # [ 2 1 ]
# Works on any list element on the stack, not just list literals
[ 4 3 2 1 ] myList!
@myList :1:  # 3
[ [ 'nested' 'list' ] ['is' 'here'] ] nested!
@nested :1: :0: # 'is'
```

Several indexers separated by commas apply to the same list, and their results are joined into one list.
A trailing comma after the last indexer is a parse error, since commas also separate `match` arms.

```mshell
[ 4 3 2 1 ] :0:, 2:    # [ 4 2 1 ]
[ 4 3 2 1 ] :-1:, :0:  # [ 1 4 ]
```

For non-fixed indexing, you have the `nth` operator.

```mshell
[ 4 3 2 1 ] 2 nth # 2
```

## Error Handling

By default, executing a process that returns with a non-zero exit code does not stop the execution of the script.
If the desired behavior is to stop the execution on any non-zero exit code, the keyword `soe` can be used.

## Script Input

The program to run can come from a file (`msh script.msh [ARG]..`),
from the command line (`msh -c 'INPUT' [ARG]..`),
or from standard input.
Standard input is used when no file or `-c` is given and stdin is not a terminal,
or explicitly with `-` (`some-command | msh - [ARG]..`).
With `-`, arguments after the `-` are positional arguments to the script.

The interactive shell's keys are bindings set in `init.msh` with `bindingAdd`; see Key bindings in the Getting Started documentation.
The file manager's (`msh fm`, `mshFileManager`) are set with `fmBindingAdd`, `fmBindingErase` and `fmBindingList`; see File manager there.

### Definition-based completions

The CLI can use definition metadata to provide argument completions for binaries. Add a `complete` key in the metadata dictionary of a `def` to register it for one or more command names. The definition is invoked with a clean stack containing a single list of argument tokens (excluding the binary name and the current prefix), and it should return a list of strings.

```mshell
def mshCompletion { 'complete': ['msh' 'mshell'] } ([str] -- [str])
    input!
    ['-h' '--help' '--html' '--lex' '--parse' '--type-check-only' '--version' '-c' '-'] options!
    ['lsp' 'bin' 'edit' 'completions'] subcommands!
    @options @subcommands extend
end
```

With a list, Tab offers the matching values and then every file.
Return a dictionary instead to choose what else Tab offers.
Every key is optional:

- `values`: a list of values.
- `preferredFiles`: a glob pattern, or a list of them, like `'*.typ'` or `'*'`.
  Tab offers the matching files, and the directories whose names start with the typed text.
  A matching file whose name only contains the typed text still comes before every other file and directory.
  When none of those fit, Tab falls back to `files`, or to every file when `files` is not given,
  and to directories whose names only contain the typed text.
  Use it when a command usually takes one kind of file but can take any, like an interpreter.
- `files`: a glob pattern, or a list of them, like `'*.typ'` or `'*'`.
  Tab offers the files in the directory being typed whose names match, and every directory, so you can move into one.
- `dirs`: `true` to offer directories only.
- `binaries`: `true` to offer executables on the path.

Patterns match file names, not paths, and are case-sensitive.
A dictionary without `preferredFiles`, `files`, or `dirs` offers no files.
A list is the same as `{ 'values': list, 'files': '*' }`.
Values starting with `-` are only offered once the typed text starts with `-`.
Return values as plain text: Tab quotes a value that would mean something else typed bare, such as `2.0`, `@preview/x` or `<intro>`.

```mshell
def typstCompletion { 'complete': ['typst'] } ([str] -- new CompletionResult)
    len 0 = if
        { 'values': ['compile' 'watch' 'query' 'fonts'] }
    else
        { 'files': '*.typ' }
    end
end
```

The standard library includes completion definitions for
`git`, `fd`, `ssh`, `rg`, `sudo`, `systemctl`, `journalctl`, `cargo`, `typst`,
and `msh` itself (e.g. `__gitCompletion`, `__cargoCompletion`).

### Shell completions

mshell can emit shell completion scripts for:

- bash
- fish
- nushell
- elvish

Run `msh completions <shell>` and source the output:

```
# bash
source <(msh completions bash)

# fish
msh completions fish | source

# elvish
msh completions elvish | eval

# nushell
msh completions nushell | save --force $"($nu.default-config-dir)/completions/msh.nu"
use $"($nu.default-config-dir)/completions/msh.nu" *
```

### Language Server

The bundled language server provides two code actions when the cursor is inside a parsed list value containing bare literal tokens.
`Quote literals in list that are strings` single-quotes the bare words that name nothing, which are errors until they are quoted.
It leaves definitions, builtins, enum members, and `~/` paths unquoted: with a definition `helper`, `[git helper -v]` becomes `['git' helper '-v']`.
`Quote all literals in list` single-quotes every bare literal, so a quoted definition or builtin is no longer called.
Both work on the innermost containing list, including literals in nested child lists.
Existing strings, numbers, variables, paths, and operators are unchanged.

The error on a bare word in a list that names nothing has a quick fix that quotes that word.
`Quote literals in file that are strings` (kind `source.fixAll`), offered anywhere in the file, quotes every such word the type checker reports.

### Binary map overrides

mshell supports a simple bin map file that overrides PATH lookups. The file lives alongside the history files (e.g. `$XDG_DATA_HOME/msh/msh_bins.txt` or `~/.local/share/msh/msh_bins.txt` on Linux/macOS, or `%LOCALAPPDATA%\msh\msh_bins.txt` on Windows).

Each line is a single mapping in the form:

```
binary	/full/path/to/binary
```

mshell expects two tab-separated fields and trims both sides.

CLI helpers:

- `msh bin add <path>`: add/replace an entry using the file basename and absolute path (fails if the file does not exist)
- `msh bin add <name> <path>`: add/replace an entry using the provided name and path (fails if the file does not exist)
- `msh bin remove <name>`: remove an entry by binary name
- `msh bin list`: print the bin map file contents
- `msh bin path`: print the msh_bins.txt file path
- `msh bin edit`: edit the bin map file in `$EDITOR`, or the platform default opener if `$EDITOR` is unavailable
- `msh bin audit`: report entries that are missing, not absolute, broken symlinks, or not executable (and report if the file is missing)
- `msh bin debug <name>`: print PATH/bin map lookup details for a binary

## Data Types

### `str` Strings

Double quoted strings have the following escape sequences:

- `\e`: Escape
- `\n`: Newline
- `\t`: Tab
- `\r`: Carriage return
- `\\`: Backslash
- `\"`: Double quote
- `\{`: Left brace
- `\}`: Right brace

No escaping is done within single quoted strings or paths.

### Format Strings

A double quoted string prefixed with `$` is a format string.
Code inside `{` and `}` is run, and its result is placed into the string.

```mshell
"World" name!
$"Hello, {@name}!" wl                     # Hello, World!
$"{2 3 +} items" wl                       # 5 items
$"total: {2.5 1 toFixed " " 6 leftPad}" wl  # total:    2.5
$"literal \{braces\}" wl                  # literal {braces}
```

Each interpolation runs on its own empty stack and can read the variables in scope.
It must leave exactly one value of type `str`, `path`, or `int`; convert other types first (e.g. `str`, `toFixed`).
Interpolations can hold any code, including strings, dictionaries, and nested format strings.
Code in an interpolation cannot leave it: `break`, `continue`, and `exit` are errors there, except `break` and `continue` in a loop inside the interpolation.
Definitions are not allowed in an interpolation.
Interpolations can span lines. A `#` comment in an interpolation runs to the end of the line, so a comment on the same line as the closing `}` hides it.
There is no formatting mini-language; use functions like `toFixed` and `leftPad` inside the interpolation.
Use `\{` for a literal left brace. A `}` outside an interpolation is literal.

### Paths

Since paths are such a common object to deal with in shell scripts, mshell has a dedicated type for paths.

Paths are created by wrapping a string in backticks. No escaping is done. If you need to escape, then use string interpolation and `toPath`.

```mshell
`/path/to/file`
```

### Booleans

Booleans are represented by `true` and `false`.

### Quotations

Quotations are blocks of code that can be executed. They are created by wrapping code in parentheses.

```mshell
(1 2 +)
```

### Lists

Lists are created by wrapping elements in square brackets.
No commas are required between elements.

```mshell
[1 2 3]
```

A bare word is always a name: a definition, a built-in, or an enum member.
A bare word that names nothing is an error, inside a list literal too, so a string is quoted: write `['ls' '-l']`, not `[ls -l]`.
A path under the home directory (`~/notes.txt`) is written bare, and is a string with `~` replaced.

Lists can be added together with the `+` operator. The result is a new list object.

```mshell
[1 2] [3 4] + # [1 2 3 4]
```

### Dictionaries/Associative Arrays

mshell has the concept of dictionaries or associative arrays, but only with string keys.

Dictionaries can be instantiated using dictionary literals, like:

```
{ "key": 1 }
```

Be careful with some of the lexing around the colon, as it's used with indexing.

```
{ "key":1 } # Bad because ':1' is treated as index
```

### Enums

An `enum` declares a type whose values are one of a fixed set of members.
Each member has a name and may carry payload values of declared types.
Members are separated by `|` (a leading `|` is allowed), and `end` closes the declaration.
A member's name is a word that makes a value, taking its payload from the stack.

```mshell
enum Shape = circle float | rect float float | dot end

2.0 circle str wl     # circle(2)
1.5 2.0 rect toJson wl  # {"rect": [1.5, 2]}
dot toJson wl         # "dot"
```

An enum may have parameters, written in brackets after its name, and may refer to itself.
A type that uses a generic enum gives its arguments the same way, as in `Box[int]`.

```mshell
enum Box[a] = box [a] | empty end
enum Tree = leaf int | node Tree Tree end
```

Two enum values are equal when they are the same member of the same enum with equal payloads.
Member names are global.
A member, an enum, a `type`, a definition and a builtin each need a name of their own.

`Result` is a built-in enum for a value or the error that stopped it: `enum Result[a e] = ok a | err e end`.
`?` unwraps an `ok` and fails on an `err`, with the error's `str` as the message.
`orElse` gives an `ok` back as is, and on an `err` runs a quotation on the error that returns a new `Result`.
`httpGet`, `httpPost`, `parseToml`, `toDt`, `fileSize`, `modTime`, `evalSymLinks` and `linkCount` give `Result[T str]`, with why they failed in the `err`.
Because `ok` and `err` are words, quote them in a command list: `['echo' 'ok']`.

```mshell
def safeDiv (int int -- Result[int str])
    d! n!
    @d 0 = if "divide by zero" err else @n @d / ok end
end

10 2 safeDiv ? str wl     # 5
10 0 safeDiv match
    ok v : @v str wl,
    err e : $"error: {@e}" wl,
end                       # error: divide by zero
```

### Date/Times

Date/times can be entered using a literal syntax, in ISO-8601 format.

```mshell
# All are valid
2023-10-01
2023-10-01T13
2023-10-01T13:01
2023-10-01T13:01:30
```

Dates can be subtracted from each other, and the result is a floating-point number of days.

```mshell
2023-10-02 2023-10-01 - # 1.0
```

### Integers and Floats

Any literal number containing a decimal point is a float; otherwise it is an integer.

Integer literals may be written in octal, hexadecimal, or binary with a `0o`, `0x`, or `0b` prefix (case-insensitive).
The base is only a way of writing the literal — the stack value is a plain integer with no record of its base, and it prints in decimal.
There are no digit separators (`0o6_44` is not a number).

```mshell
0o644 # 420 (octal, e.g. a file mode)
0xFF  # 255 (hexadecimal)
0b101 # 5   (binary)
```

Format an integer to a base-N string with `toBase` / `toHex` / `toOctal` / `toBin` (bare digits, no prefix),
and parse a string in a given base with `fromBase` / `parseHex` / `parseOctal` / `parseBin` (returns `Maybe[int]`).

```mshell
420 toOctal      # "644"
"644" parseOctal # Some 420
```

### Runes

A rune is one Unicode code point (U+0000 to U+10FFFF, without the surrogates U+D800 to U+DFFF). Its type is `rune`, which is never a `str`.
`r'…'` holds exactly one code point and has no escapes; `U+` and 4 to 6 hex digits gives one by number.
Write the apostrophe, control characters and combining marks with `U+`.
`r` is not a raw-string prefix: `r'abc'` is a lexer error.

```mshell
r'a'            # a rune
U+001B          # Escape
'héllo' runes   # [r'h' r'é' r'l' r'l' r'o']
r'a' toInt      # 97
97 toRune       # Just(a): Maybe[rune]
r'a' str        # "a"
```

`str`, `w` and `wl` give the character; inside a list a rune prints as `r'a'` or `U+XXXX`, so the list reads back.
`toJson` gives a one-character string.
`=` and `!=` compare runes, and `<`, `<=`, `>`, `>=` order them by code point.

## Type System

Every script is type-checked before it runs; if the check fails, nothing runs.
`msh --type-check-only script.msh` checks and exits.
The checker checks every def body and the top-level code, and the startup file's defs too, on every run: code that calls a startup def with a type error is refused, and a script that does not call it runs with a warning.
The startup files' top-level code is checked before it runs, and the script is checked from the stack and variables it leaves, with their types.
Startup top-level code that does not check is not run, and then no script runs.
It only accepts or rejects: no word behaves differently because of it.

Signatures list inputs before `--` and outputs after it; the rightmost input is the top of the stack.
A single letter, optionally followed by digits, that is not a type is a generic (`def first ([a] -- a)`, `T1`); any other unknown name is an error.
In a signature, `dict` is short for `{T}` and `list` for `[T]`, each with its own generic.

```mshell
def addOne (int -- int)
    1 +
end
```

Type expressions:

```mshell
int float bool str path datetime binary null  # base types; null is JSON null
[str]                 # list of str
{int}                 # dictionary: any keys, int values
{str: int}            # long form of {int}; error messages use it
{name: str, age?: int} # shape: name present, age may be missing, other keys unknown
{url: str, *: int}    # shape whose other keys hold int
Maybe[int]            # just an int, or none (none is a value, not a type)
int | str | null      # union; members must be of different kinds
(int int -- bool)     # quotation type
Box[int]              # generic enum instance
Grid GridView GridRow # grids whose columns are not known
```

Union members must be of different kinds (each base type, list, dict, quotation, Maybe, each enum, each grid kind): `[int] | [str]` and `{a: int} | {b: str}` are errors; declare an enum instead.
A generic cannot be a union member.
`match` takes a union apart by kind (`int n :`, `list xs :`), binding the member's own type.

`type Name = T` is an alias, interchangeable with `T`; it may be recursive through a list, dict, field, quotation or enum (`type Person = {name: str, friends: [Person]}`).
Built-in aliases: `Json` (`null | bool | int | float | str | [Json] | {Json}`, what `parseJson` gives), `Toml` (`bool | int | float | str | datetime | [Toml] | {Toml}`, the values in the dict `parseToml` gives), `HtmlNode`, and the dicts builtins take or give: `HttpRequest`, `HttpResponse`, `Cookie`, `PackEntry`, `TarDest`, `ExtractOptions`, `ExtractEntryOptions`, `ZipEntryInfo`, `TarEntryInfo`, `NumFmtOptions`, `Link`, `EnvEvent`, `CompletionResult`, `PromptInfo`, `Abbr`, `AbbrInfo`, `Key` (`rune | NamedKey | ModifiedKey`), `EditState`, `Binding`, `FmLine`, `FmState`, `FmProgram` (`[FmOp | EditOp]`), `FmBinding`, `Encrypted` (`{nonce: binary, ciphertext: binary, tag: binary}`); `ExcelCell` (`str | float | bool | ExcelError`, a cell `parseExcel` gives); and `UrlEncodable` (`str | path | int | [str | path | int]`), the values `urlEncode` takes in a dict.
The interactive prompt's enums are built in: `PromptItem`, `Base16Color`, `BaseBrightness`, `TextAttribute`, `CursorShape`; so is `Cipher` (`cipherAesGcm | cipherChaCha20Poly1305 | cipherXChaCha20Poly1305`), which `encrypt` and `decrypt` take, and `Compression` (`compressionZlib | compressionGzip | compressionDeflate`), which `compress` and `decompress` take.
The abbreviation enums are built in too: `AbbrMatch`, `AbbrPosition`, `AbbrExpansion`.
So are the key binding enums: `NamedKey` (`keyEnter`, `keyF1`, ...), `ModifiedKey` (`keyCtrl`, `keyAlt`, `keyShift`, `keySuper`), `EditMode`, `EditOp` (`editAccept`, `editRun`, ...), `BindingAction`.
So are the file manager's binding enums: `FmMode`, `FmPrompt`, `FmDistance`, `FmOp` (`fmDown`, `fmCd`, ...), `FmAction`.
`ExcelError` (`excelError str`) is an error cell `parseExcel` gives, holding the error's text, such as `"#DIV/0!"`.
Their names and member names (`baseRed`, `attrBold`, `resetStyle`, `cipherAesGcm`, ...) cannot be declared or defined again.

### New and stored values

Lists, dicts and grids are shared by reference, so a stored one keeps its type: lists, dict values and shape fields are invariant.
A value nothing else refers to yet is new and may be given any type it fits: literals of new values, results of `parseJson`, `lines`, `split`, `deepCopy` and other words whose outputs are marked `new`.
Storing, passing to a def, putting in a container, or `dup` makes a value stored.
`map`, `filter`, `take`, `skip`, `reverse`, `sort` and slices give a new list when the elements hold no list or dict.
A literal around a stored value is new only on the outside: `{a: @xs} as {a: [int], b?: int}` is fine, `{a: @xs} as {a: [int | str]}` is not.

```mshell
[1 2] as [int | str] xs!       # ok: the literal is new
[1 2] ys!
@ys as [int | str]             # error: ys is stored
@ys deepCopy as [int | str]    # ok: a copy is new
```

`deepCopy` copies every list, dict and grid inside a value, once per path; strings and numbers are shared; a value that contains itself is an error.
Words that change a type in place need a new value: a redirect (`['cmd'] *` and `['cmd' @args] *` are fine; `@c *` on a stored list is an error, use `@c deepCopy *`), a type-changing `updateCol`, `gridAddCol`, `gridRemoveCol`, `gridRenameCol`, and an `extend` that widens a column.

A def output marked `new` is fresh for callers (`def load ( -- new Json)`).
The mark must match the body exactly: missing on an output that is new on every path, or present on one that may be shared, is an error.

`as T` does nothing at run time, so it needs evidence: the value's type must fit `T`, or the value must be new and fit `T` when widened.
`"5" parseJson as int` is an error; use `tryAs`.

### Validating data

`tryAs T` checks at run time that the value conforms to `T`, giving `Result[T str]`: `ok` with the same value, or `err` with why it does not conform; it never copies.
The reason gives the path to a failing part and what was expected there, e.g. `not of type [Person]: at [1].age, expected int, found str "41"`.
When several parts fail, the same value always gets the same reason, but it need not name the earliest one.
`?` stops the program with that reason.
Every element, dict value and enum payload is checked; a written shape allows other keys; a value that contains itself conforms to a type it has.
`T` cannot be a quotation type, an enum holding one, or a def's generic.
A check over 67,108,864 (1 << 26) steps stops the program.
On a new value (`parseJson tryAs T ?`) any `T` is allowed; a stored value can only be checked against a type it already has, or one with no list or dict in it (otherwise `deepCopy tryAs T`).
`is T name` in a match arm does the same check and binds the value.

```mshell
type Person = {name: str, age: int}
'[{"name": "Ada", "age": 36}]' parseJson tryAs [Person] ? (:age?) map sum wl
$"{$HOME}/people.json" toPath parseJson tryAs [Person] match
    ok people : @people len wl,
    err why : @why wle,
end
```

### Dicts

`{T}` allows any key to be read, set (`setd`, `set`) and deleted (`del`).
A written shape `{name: str}` says nothing about other keys; a shape literal's type is exact.
`name?: T` is an optional key, which differs from `name: Maybe[T]` (key present, value may be `none`).
`:field` gives `Maybe[T]`, `:field?` unwraps it; `get` with a literal key right before it reads that field.
`get` with a key known only at run time gives `Maybe` of a type covering every field (unknown for a written shape).
`keys`, `values`, `in`, `len` take any dict; `setd`, `del` and runtime-key `set` need `{T}`.
A shape fits another that names fewer of its fields; a value lacking an optional key fits `timeout?: int` only when new; a shape never fits `{T}`; a `{T}` fits a shape only whose fields are all optional of type `T`.
A new dict may gain keys: `{} "name" "Ada" set "age" 36 set` is a `{name: str, age: int}`.

### Lists, grids, quotations

A list has one element type; `[1 "a"]` is `[int | str]`, and indexing gives the element type.
A stored `[int]` does not fit a `[int | str]` parameter.
A grid's type includes each column's type, worked out from literals and grid words (no syntax); reading a missing column is an error; a grid with unknown columns (`Grid`, `toGrid`) is read only.

A quotation literal given to a word (`map`, `filter`, `each`, a def's quotation parameter) is checked against what the word passes it.
A stored quotation is typed on its own; an overloaded word in it is decided by its later use, or needs an annotation.
A literal followed by `as` and a quotation type is checked against that type, so its body knows its inputs: `(:a?) as ({a: int} -- int)`.
A union with a quotation member, as a parameter or after `as`, checks a literal against that member: `(:a?)` given to an `int | ({a: int} -- int)` parameter.
`x` needs the quotation's arity known.
`break` and `continue` are allowed only in a `loop` body and in quotation literals given to `each`, `map` and similar words inside one.
`map` on a Maybe, `bind`, `map2` and `orElse` run the quotation on the current stack, so a `break` there leaves the loop with what the quotation pushed so far, which must match the loop's stack.

### Control flow and variables

The arms of `if`, `iff` and `match` must leave the same number of values; different types join: `1`/`2.5` gives `int | float`, `none`/`5 just` gives `Maybe[int]`, new `[1]`/`["a"]` gives `[int | str]`, stored lists of different types have no join (error).
New dicts holding stored values, `{a: @xs}`/`{a: @xs, b: [2]}`, give a new `{a: [int], b?: [int]}` that may still gain optional keys; a position stored in one arm and new in the other makes the whole value stored.
The arms are joined all at once, so whether they join does not depend on their order.
An arm that never returns (`exit`, a `never` def, `return`, `break`) is left out.
An error about a union a join made names the arm each member came from.
An overloaded builtin on a union is checked per member; the result is the join (`int | float` through `toFloat` is `float`; `int | float 2.0 /` is an error).

`def die (str -- never)` declares a def that never returns; `never` is allowed only as the whole output side.

A variable has one type per scope (a def body, or the top level): its first store's.
A store that does not fit is an error; widen the first store with `as`, or use a new name.
`none r!` fixes nothing: a later `5 just r!` makes `r` a `Maybe[int]`.
A variable must be set on every path before it is read.
Match bindings are variables of the enclosing scope: two arms binding one name must agree on its type (use `int n`, `str s`).
A kind pattern on a value of unknown type (an undeclared field of a written shape, a cell of an unknown grid) cannot bind a name; keep it on the stack with `:>`, or check it with `tryAs`/`is`.
An error about an unknown names the read that made it; `get` with a runtime key on `{a: str}` gives `Maybe[unknown]`, so write `{a: str, *: str}` or `{str}`.

For more detail, see the generated Type System help page.

## Definitions

Definitions use `def` with an optional metadata dictionary before the type signature.

```mshell
def myfunction { 'key': 10 } (str -- str)
  ...
end
```

Metadata values must be static: strings (single or double quoted), integers, floats, booleans, or nested lists/dicts of the same. Interpolated strings are not allowed.

A definition's name must not be taken already: defining a name twice, whether in the standard library, the init file or the script, is an error, as is defining a builtin's name or an enum member's.

### Tail-Call Optimization

Recursive definitions in tail position are optimized to avoid stack overflow.
A call is in tail position when it is the last operation in a definition body (including inside `iff` branches).

```mshell
# Tail-recursive countdown - optimized
def countdown (int -- int)
    n!
    @n 0 <= (0) (@n 1 - countdown) iff
end

# Tail-recursive factorial with accumulator - optimized
def factorial (int int -- int)
    n!, acc!
    @n 1 <= (@acc) (@n 1 - @acc @n * factorial) iff
end

# Non-tail recursion - not optimized (uses Go stack)
def sumTo (int -- int)
    n!
    @n 0 <= (0) (@n 1 - sumTo @n +) iff
end
```

In the `sumTo` example, the recursive call is not in tail position because `@n +` follows it.
To optimize, convert to an accumulator pattern:

```mshell
def sumTo-acc (int int -- int)
    n!, acc!
    @n 0 <= (@acc) (@n 1 - @acc @n + sumTo-acc) iff
end

# Call with initial accumulator of 0
def sumTo (int -- int)
    0 sumTo-acc
end
```

## Control Flow

### if / else* / else / end

`if` is the primary conditional. The condition is evaluated before `if` and
popped from the stack.

```mshell
true if
    "condition was true" wl
end
```

Add an `else` branch for the false case:

```mshell
false if
    "true branch" wl
else
    "false branch" wl
end
```

Use `else*` and `*if` for else-if chains:

```mshell
2 n!
@n 1 = if
    "one" wl
else* @n 2 = *if
    "two" wl
else* @n 3 = *if
    "three" wl
else
    "other" wl
end
```

Conditions can be booleans or integers.
For integers, `0` is true (like Unix exit codes) and non-zero is false.

```mshell
0 if "zero is true" wl end
1 if "not printed" wl end
```

### iff

`iff` is a postfix conditional that executes quotations based on a condition.
It has a two-argument form (no false branch) and a three-argument form.

```mshell
# Two-argument form: condition (true-quote) iff
true ("was true" wl) iff

# Three-argument form: condition (true-quote) (false-quote) iff
false ("true" wl) ("false" wl) iff
```

It is useful for inline conditionals:

```mshell
@count 0 > (@items process) iff
```

### loop

`loop` repeatedly executes a quotation until `break` is called.

```mshell
0 i!
(
    @i 5 >= if break end
    @i wl
    @i 1 + i!
) loop
# Output: 0 1 2 3 4 (one per line)
```

### break

`break` exits the innermost loop.

```mshell
0 i!
(
    @i 1 + i!
    @i 3 = if
        "breaking" wl
        break
    end
    @i wl
) loop
"done" wl
# Output: 1 2 breaking done (one per line)
```

### continue

`continue` skips the rest of the current iteration and starts the next one.

```mshell
0 i!
(
    @i 5 >= if break end
    @i 1 + i!
    @i 3 = if continue end
    @i wl
) loop
# Output: 1 2 4 5 (3 is skipped)
```

### Prefix Quote Syntax

Prefix quotes are an alternative syntax for applying functions to quotations.
The syntax `functionName. ... end` (a period appended to the function name) is
equivalent to `(...) functionName`.

```mshell
# Traditional postfix syntax
[1 2 3 4 5] (3 >) filter

# Prefix quote syntax
[1 2 3 4 5] filter. 3 > end
```

They work with any function that expects a quotation, including `map`, `filter`,
`each`, and user-defined functions:

```mshell
[1 2 3] map. 2 * end        # [2 4 6]
["a" "b" "c"] each. wl end  # prints a, b, c
```

Prefix quotes can be chained and nested:

```mshell
# Filter positives, then double them
[-1 2 -3 4] filter. 0 > end map. 2 * end   # [4 8]

# For each sublist, filter elements > 5
[[1 2 3] [4 5 6] [7 8 9]] map. filter. 5 > end end   # [[] [6] [7 8 9]]
```

This is also handy for turning the boolean operators `and` and `or` into a more
traditional infix lookup format:

```mshell
true or. false end and. true end   # Like (true | false) & true = true
```

## Pattern Matching

The `match ... end` block provides multi-way dispatch.
Arms are checked top-to-bottom and the first matching arm's body is executed.
If no arm matches, it is a runtime error.

Each arm has the form: `pattern : body ,` or `pattern :> body ,`
The trailing comma on the last arm is optional.

`:` consumes the matched subject before the arm body runs.
`:>` preserves the matched subject on the stack when the arm body runs.
This is independent of pattern kind and bindings.

### Assertive Destructuring: `=>`

When the goal is only to bind parts of a value, `=>` is a compact,
single-pattern form of `match`.

```mshell
# Bind a exactly length 3 arg list to 3 variable names
args => [command source destination]
```

It consumes the subject and makes bindings available to the following code.
It uses the existing match semantics: an exact list pattern requires the same length,
a spread accepts the remaining list elements, a dictionary pattern requires its named
keys but permits extra keys, and `just name` unwraps a Just value.
If the pattern does not match, execution fails before any bindings are installed.
The static checker rejects a pattern when the subject type proves that it can never match.

```mshell
[1 2 3 4] => [first ...middle last]
{ 'name': "Ada", 'age': 36 } => { 'name': name }
"value" just => just value
```

This form is intentionally binding-only, not a general inline switch.
Its pattern must bind at least one name and may be a list, dictionary, or `just name` pattern.
Use `_` to discard one list element or a named dictionary value.
In list patterns, use `..._` to accept and discard zero or more elements.
Each binding name may appear only once in a structural pattern.
List patterns are limited to 256 positions, and dictionary patterns are limited to 256 entries.
Its list and dictionary patterns may test literal values and nest, as in `match`: `args => ['run' file]`.
Type and OR tests remain part of normal `match` syntax.

### Wildcard

`_` matches any value (catch-all).

### Value Matching

Literal values (integers, floats, strings, booleans, paths, runes) match
if the subject equals the pattern value.

```mshell
"hello" match
    "hello" : "greeting",
    "bye"   : "farewell",
    _       : "unknown",
end wl # Output: greeting
```

An arm may list several strings, integers, or paths in a row; it matches if the subject equals any of them.
All alternatives in one arm must be the same kind: all strings, all integers, all paths, or all runes.
Other types are not allowed. For strings, they must be quoted, they cannot be literals.

```mshell
arg match
    '-h' '--help'    : help,
    '-v' '--version' : version,
    _                : unknownArg,
end
```

Use `:>` when the arm body needs the matched subject, for example when matching
on type before sending the value through another function:

```mshell
[1 2 3] match
    list :> len str,
    str  :> len str,
    _    : "other",
end wl # Output: 3
```

### Type Matching

Type keywords match based on the subject's type:
`int`, `float`, `str`, `bool`, `list`, `dict`, `path`, `datetime`, `rune`, `quotation`, `maybe`, `binary`, `null`.

A `null` arm matches the JSON null value (the `null` type), which is distinct from a `none` arm (the empty case of a `Maybe`).
For a union such as `int | null`, the `int` and `null` arms cover it exhaustively with no wildcard needed.

```mshell
42 match
    int : "integer",
    str : "string",
    _   : "other",
end wl # Output: integer
```

Follow a type keyword with a name to bind the matched value (like `just v`):

```mshell
"hello" match
    int n : @n str,
    str s : @s len str,
    _     : "other",
end wl # Output: 5
```

The name of a declared enum is a type pattern too: it matches any member of that enum,
and may be followed by a name for the value, as in `Shape s`.

### Typed Patterns: `is`

`is T name` matches a value that conforms to type `T`, checked at run time as `tryAs` does, and binds it to `name` (`_` binds nothing).
`is` has this meaning only at the start of a match arm.
`is` arms that each name exactly one member of the value's type cover it, with no `_` arm needed.

```mshell
type Config = {url: str, timeout?: float}

"{\"url\": \"http://example.com\"}" parseJson match
    is Config c : @c :url? wl,
    _ : "not a config" wl,
end
```

### Enum Patterns

A member pattern is the member's name followed by a name for each payload value, or `_` to skip one.
A match on an enum covers every member, or has a `_` arm.

```mshell
def area (Shape -- float)
    match
        circle r : @r @r * 3.14159 *,
        rect w h : @w @h *,
        dot : 0.0,
    end
end
```

### Maybe Destructuring

`just v` matches a Maybe that is Just, binding the inner value to `v`.
`none` matches a Maybe that is None.
Use `just _` to match Just without binding.

```mshell
myDict "key" get match
    just v : @v,
    none   : "not found",
end wl # Output: value
```

Bindings and separator choice are independent, so preserving the subject is also valid:

```mshell
myDict "key" get match
    just v :> ?,
    none   :  "not found",
end wl # Output: value
```

### List Destructuring

A list pattern `[a b c]` matches a list of exactly that length,
binding elements to the given names.
Use `_` to discard a position.
Use `...rest` to capture remaining elements.
Use `..._` to accept and discard remaining elements.

```mshell
myList match
    [head ...tail] : @head,
    []             : "empty",
    _              : "not a list",
end wl # Output: 1
```

`...rest` can also appear in the middle of the pattern.
Items before it match from the front, items after it match from the back,
and the spread binding receives everything in between.
The spread binding is a new list, so changing it does not change the matched list.

```mshell
[1 2 3 4 5] match
    [first ...middle last] : [@first @middle @last] (str) map " | " join,
    _                      : "no match",
end wl # Output: 1 | [2 3 4] | 5
```

A position can also be a literal value the element must equal:
a quoted string, a number, `true`, `false`, a path, a rune, `none`, or `null`.

```mshell
args match
    ['cp' from to]     : $"copy {@from} to {@to}",
    ['rm' ...files]    : $"remove {@files len str} files",
    [...rest '--help'] : "help",
    _                  : "unknown command",
end wl
```

A bare word in a pattern is a name: `[GET path]` matches any two element list, so write `['GET' path]`.
A bare word starting with `-` (`-h`) is an error; quote it.
An enum member without payload values tests the element (`[lparen inner rparen]`); a member with payload values cannot be matched in a position, so bind the element and match it on its own.

A position can be a nested list or dict pattern, which matches the element there:

```mshell
[["num" 1] ["op" "+"] ["num" 2]] match
    [["num" a] ["op" "+"] ["num" b]] : $"{@a} plus {@b}",
    _                                : "no parse",
end wl # Output: 1 plus 2
```

A name may appear only once in a pattern, nested patterns included.
The type checker rejects a literal, member, or nested pattern that can never match the elements' type (`'GET'` in an `[int]`).
An arm that tests what is in a position does not cover its lengths for exhaustiveness, so such a match usually needs a `_` arm.

### Dict Destructuring

A dict pattern `{ 'key': v }` matches a dict that contains the given keys,
binding their values to the given names.
Use `_` in place of a binding name to require a key without binding its value.
Dictionary patterns permit extra keys, so they have no spread binding.
The value for a key may also be a literal or a nested pattern: `{ 'cmd': 'move', 'to': [x y] }`.

```mshell
person match
    { 'name': n, 'age': a } : @n,
    _                       : "missing fields",
end wl # Output: Alice
```

Destructuring bindings are added to the outer variable scope,
the same as `if` blocks.

```mshell
1 outerVariable!
10 match
    int :> @outerVariable + str,
    _   : "Not found",
end wl # Output: 11
```

## Built-ins

- `stack`: Print the stack at the current location (--)
- `defs`: Print available definitions at the current location (--)
- `env`: Write all environment variables to stderr in sorted order (--)
- `envInspect`: Get the session-local change history for an environment variable, oldest to newest. Each event contains `dt`, `kind`, `source`, and `changed`. Only the latest 256 events per variable are retained, and values are never included. `(str -- [{dt: datetime, kind: str, source: str, changed: bool}])`
- `completionDefs`: Push a dictionary of completion definitions. Keys are command names, values are lists of quotations. `( -- dict)`
- `getEnv`: Get an environment variable by name, or `none` when it is not set. `(str -- Maybe[str])`
- `setenv`: Set an environment variable by name: the name, then the value. Use when the name is not known statically; otherwise prefer `$NAME!`. `(str str -- )`
- `unsetenv`: Remove an environment variable by name. Unsetting a variable that does not exist is not an error. `(str -- )`
- `dup`: Duplicate (a -- a a)
- `swap`: Swap (a b -- b a)
- `drop`: Drop (a -- )
- `over`: Over, copy second element to top `(a b -- a b a)`
- `rot`: Rotate the top three items, `( a b c -- b c a )`
- `-rot`: Rotate the top three items in the opposite direction `( a b c -- c a b )`
- `nip`: Remove second item, `( a b -- b )`
- `w`: Write to stdout (str|int|rune|binary -- ). Other types must be converted with `str` first.
- `wl`: Write line to stdout (str|int|rune -- ). Binary is not allowed because trailing newlines after raw bytes are rarely intended; use `w` for binary output. Other types must be converted with `str` first.
- `we`: Write error to stderr (str|int|rune|binary -- ).
- `wle`: Write error line stderr (str|int|rune -- ).
- `len`: Length of a string (byte length), list, dictionary, path, binary (byte count), `Grid`/`GridView` (row count), or `GridRow` (column count). `([a] -- int)` / `(str -- int)` / `(binary -- int)`
- `args`: List of string arguments. Does not include the name of the executing file. `( -- [str])`
- `glob`: Run glob against string/literal on top of the stack. Leaves a list of paths on the stack. Relies on golang's [filepath.Glob](https://pkg.go.dev/path/filepath#Glob), which in the current implementation, the response is sorted. `(str -- [path])`
- `/`: Divide numbers or join paths. `(numeric numeric -- numeric)` treats the top of stack as divisor. `(path path -- path)` joins the paths using the OS separator.
- `x`: Interpret/execute quotation `(quote -- )`
- `toFloat`: Convert to float. A `str` is parsed and returns `Maybe[float]` (`none` on parse failure); an `int`/`float` returns a plain `float`. `(str -- Maybe[float])` / `(numeric -- float)`
- `toInt`: Convert to int. A `str` is parsed and returns `Maybe[int]` (`none` on parse failure); an `int`/`float` returns a plain `int` (floats truncate toward zero); a `rune` gives its code point. `(str -- Maybe[int])` / `(numeric -- int)` / `(rune -- int)`
- `toRune`: Convert to a rune. An int that is not a Unicode scalar value, or a string that is not exactly one code point, gives `none`. `(int -- Maybe[rune])` / `(str -- Maybe[rune])`
- `toBase`: Format an integer in the given base (2–36) as bare digits (no `0o`/`0x`/`0b` prefix). `(int int -- str)`
- `fromBase`: Parse a string as an integer in the given base (2–36), returning `none` on failure. Whitespace, an optional sign, and a redundant matching `0o`/`0x`/`0b` prefix are accepted. `(str int -- Maybe[int])`
- `toHex` / `toOctal` / `toBin`: Format an int as a bare hex/octal/binary string (`16`/`8`/`2 toBase`). `(int -- str)`
- `parseHex` / `parseOctal` / `parseBin`: Parse a hex/octal/binary string to `Maybe[int]` (`16`/`8`/`2 fromBase`); an optional matching prefix is accepted. `(str -- Maybe[int])`
- `exit`: Exit the current script with the provided exit code. `(int -- )`
- `return`: Leave the current definition immediately, with the stack as it is, which must match the definition's outputs. Only allowed directly in a definition, or in the body of an `if` or `match` there; it is an error inside a quotation (including ones run by `x`, `iff`, `loop`, or `each`), a list or dict literal, or an else-if condition. To leave a loop early, use `break` and continue after the loop. In top-level code it ends the script. `( -- )`
- `read`: Read a line from stdin. Puts a str and bool of whether the read was successful on the stack. `( -- str bool)`
- `prompt`: Write a prompt string to the controlling TTY and read a line from the controlling TTY. Fails if no controlling TTY is available. `(str -- str)`
- `stdin`: Drop stdin onto the stack `( -- str)`. Fails if the input exceeds `MSH_READ_LIMIT` bytes (default 104857600, `0` for no limit).
- `stdinIsTerminal`: Return whether the current effective stdin is connected to a terminal or Windows console.
  Regular files, pipes, and non-file streams return false.
  Redirections and symlinks are classified by their opened target, so one that resolves to a terminal returns true.
  `( -- bool)`
- `stdoutIsTerminal`: Return whether the current effective stdout is connected to a terminal or Windows console.
  Regular files, pipes, captures, and non-file streams return false.
  Redirections and symlinks are classified by their opened target, so one that resolves to a terminal returns true.
  `( -- bool)`
- `stderrIsTerminal`: Return whether the current effective stderr is connected to a terminal or Windows console.
  Regular files, pipes, captures, and non-file streams return false.
  Redirections and symlinks are classified by their opened target, so one that resolves to a terminal returns true.
  `( -- bool)`
- `foldl`: Fold left. `(quote initial list -- result)`
- `wt`: "Whitespace table", puts stdin split by lines and whitespace on the stack. `( -- [[str]])`
- `ttFile`: "Tab table" from file, puts content from file name split by lines and tabs on the stack. `(str -- [[str]])`
- `unlines`: Join a list of strings into a single string using `\n` line endings. `([str] -- str)`
- `unlinesCrLf`: Join a list of strings into a single string using `\r\n` line endings. `([str] -- str)`
- `uw`: Shorthand for `unlines w` `([str] -- )`
- `tuw`: Shorthand for `(tjoin) map uw` `([[str]] -- )`
- `runtime`: Get the current OS runtime. This is the output of the GOOS environment variable. Common possible values are `linux`, `windows`, and `darwin`. `( -- str)`
- `hostname`: Get the current OS hostname. On failure to get, puts 'unknown' on the stack. `( -- str)`
- `uuid`: Generate a random (version 4) UUID per RFC 9562, as a canonical lowercase hyphenated string (e.g. `9a9fc320-8284-440d-a740-d038cf95b667`). `( -- str)`
- `uuid7`: Generate a time-ordered (version 7) UUID per RFC 9562. The first 48 bits are a Unix millisecond timestamp, so the values sort chronologically; the rest is random. `( -- str)`
- `parseCsv`: Parse a CSV file into a list of lists of strings. Input can be a path/literal file name, or the string contents itself. (`path|str -- [[str]])`
- `toGrid`: Build a Grid from a list of string rows. The first row supplies column headers and remaining rows become string-valued data rows. (`[[str]] -- Grid`)
- `gridValues`: Extract Grid or GridView cell values as row-major lists, without a header row and without coercing cell types. (`Grid|GridView -- [[a]]`)
- `toCsvCell`: Escape a single CSV cell. If the value contains `,`, `"`, or a newline, wraps the value in double quotes and doubles any embedded quotes; otherwise returns the input unchanged. (`str -- str`)
- `toCsv`: Serialize a list of rows, or a `Grid` or `GridView`, to a CSV string. Cells are escaped as `toCsvCell` does, joined with `,`, and each row ends with `\n`. A grid is written with a header row of its column names first; `none` is an empty cell, `just v` is written as `v`, and any other value is written in its `str` form. (`[[str]] -- str`) / (`Grid|GridView -- str`)
- `parseJson`: Parse JSON from a string, binary, or file path into mshell objects. JSON `null` becomes the `null` type (distinct from `none`). A number with no fraction or exponent becomes an `int` (a `float` if it is too large for one), and any other number a `float`. (`path|str|binary -- list|dict|numeric|str|bool|null`)
- `parseToml`: Parse TOML from a string, binary, or file path. Gives an `err` with the reason if the text is not valid TOML; a file that cannot be read is still an error. A document is a table, so a valid one gives a dict. Tables become dicts; arrays and arrays of tables become lists. An offset date-time becomes a `datetime` in UTC; a local date-time or local date keeps its clock time; a local time becomes a `str` such as `"07:32:00"`. (`path|str|binary -- Result[{Toml} str]`)
- `parseExcel`: Parse an `.xlsx` (OOXML) spreadsheet into a list of sheets in workbook (tab) order. Each sheet is a dict with a `name` key (the worksheet name), a `data` key holding a rectangular list of rows (list of lists), a `hidden` key (bool; `true` for hidden or veryHidden sheets), and a `visibility` key (`"visible"`, `"hidden"`, or `"veryHidden"`). Cell values are typed: numbers become floats (dates appear as Excel serial floats), strings become strings (shared, inline, and formula-string results all resolved), booleans become booleans, error cells become `excelError` values holding the error's text (`"#DIV/0!" excelError`; match with `excelError code : ...`), and empty/padding cells are the empty string. Chartsheets are skipped; hidden worksheets are included. Dates are returned as raw Excel serial floats; apply `fromOleDate` at the call site to convert. `parseExcel` assumes the default 1900-based date system, which matches `fromOleDate`'s OLE epoch (1899-12-30). Workbooks saved with the 1904 date system (`<workbookPr date1904="true"/>`, seen on some files originally authored on older Mac Excel or with the "Use 1904 date system" option enabled) have serials offset by 1462 days; on those files, add 1462 to each serial before calling `fromOleDate`, e.g. `@wb :0: :data? :3: :0: 1462 + fromOleDate`. A cell has the built-in type `ExcelCell`, so rows stored before use are typed `[[ExcelCell]]`. (`path|binary -- [{name: str, data: [[ExcelCell]], hidden: bool, visibility: str}]`)
- `seq`: Generate a list of integers, starting from 0. Exclusive end to integer on stack. `2 seq` produces `[0 1]`. A count of 0 or less produces an empty list. `(int -- [int])`
- `repeat`: Create a list containing the provided value repeated `n` times. `(a int -- [a])`
- `binPaths`: Puts a list of lists with 2 items, first is the executable name, second is the full path to the executable. `(-- [[str]])`
- `urlEncode`: URL-encode a string or dictionary of parameters; a list value gives its key once per element. `(str -- str)`, `({UrlEncodable} -- str)`. A dict literal is given that type where it is passed; a stored dict needs it where it is made (`{...} as {UrlEncodable} params!`), with any stored list in it typed `[str | path | int]` where that list is made.
- `deepCopy`: Copy a value, giving every list, dict and grid inside it a new object, so changing the copy never changes the original. A list reached through two places is copied twice; immutable values and quotes are shared. A value that contains itself is an error. `(a -- a)`
- `toJson`: Serialize any value to a JSON string. Binary is base64 encoded; typed wrappers like path, date, Maybe, and pipe preserve their shape. Types that map directly to JSON types round-trip; extended types (like path or date) do not. `(a -- str)`
- `toJsonFractured`: Same JSON as `toJson`, laid out over several lines for reading (FracturedJson style): short lists and dicts stay on one line, long lists of short items go several per line, a list of similar dicts or lists becomes a table with the fields lined up, anything else is one item per line. Lines are at most 120 characters where possible, indent is 4 spaces. Fails on a value nested more than 1000 levels deep. `(a -- str)`
- `toJsonLong`: Same JSON as `toJson`, with every list item and dict entry on its own line, indent 4 spaces; an empty list or dict is `[]` or `{}`. Use for files compared line by line. Fails on a value nested more than 1000 levels deep. `(a -- str)`
- `sleep`: Sleep for a floating-point number of seconds. `(numeric -- )`
- `nullDevice`: Cross-platform reference to either `/dev/null` or `NUL`. `( -- path)`
- `typeof`: Return the type name of the top stack item `(a -- str)`


## File/Directory Functions

- `toPath`: Convert to path. `(str -- path)`
- `absPath`: Convert to absolute path. `(str|path -- path)`
- `isDir`: Check if path is a directory. `(path -- bool)`
- `isFile`: Check if path is a file. `(path -- bool)`
- `fileExists`: Check whether a file or directory exists. `(str|path -- bool)`
- `hardLink`: Create a hard link. `(existingSourcePath newTargetPath -- )`
- `evalSymLinks`: Follow every symlink in a path and return the path it ends at (Go `filepath.EvalSymlinks`; a relative path gives a relative result). An `err` with the reason if the path does not exist, a symlink in it is broken, or the symlinks loop. `(str|path -- Result[path str])`
- `linkCount`: Number of hard links (names) the file has, following symlinks. An `err` with the reason if the file is missing or cannot be read. `(str|path -- Result[int str])`
- `sameFile`: Whether two paths are the same file, following symlinks (hard links and symlink targets give `true`). `false` if either path does not exist; any other error reading a path fails. `(str|path str|path -- bool)`
- `hardLinks`: Every name of a file as sorted absolute paths, following symlinks; includes the given path. Windows only: fails on other systems. On Unix, compare `linkCount` with a search using `lsDir` and `sameFile`. `(str|path -- [path])`
- `tempFile`: Create a temporary file with go [`os.CreateTemp`](https://pkg.go.dev/os#CreateTemp) using `dir=""` (defaults to [`os.TempDir`](https://pkg.go.dev/os#TempDir)) and pattern `msh-`, so the filename starts with `msh-` plus a random suffix. Pushes the full path. The file is not removed automatically; use `rm`/`rmf` when you are done. `( -- path)`
- `tempFileExt`: Create a temporary file with a required extension. The extension input is canonicalized to start with `.` if needed. Uses go [`os.CreateTemp`](https://pkg.go.dev/os#CreateTemp) with `dir=""` (defaults to [`os.TempDir`](https://pkg.go.dev/os#TempDir)) and pattern `msh-*` plus the canonicalized extension, so the filename ends with the extension. Pushes the full path. The file is not removed automatically; use `rm`/`rmf` when you are done. `(str|path -- path)`
- `tempDir`: Return path to the OS specific temporary directory. No checks on permission or existence, so never fails. See [`os.TempDir`](https://pkg.go.dev/os#TempDir) in golang. `$TMPDIR` or `/tmp` for Unix, `%TMP%`, `%TEMP%, %USERPROFILE%`, or the Windows directory (`C:\Windows`). `( -- path)`
- `rm`: Remove file. Will stop execution on IO error, including file not found. `(str -- )`
- `rmf`: Remove file. Will not stop execution on IO error, including file not found. `(str -- )`
- `cp`: Copy file or directory. `(str:source str:dest -- )`
- `mv`: Move file or directory. `(str:source str:dest -- )`
- `readFile`: Read file into string. `(str -- str)`
- `readFileBytes`: Read file into binary data. `(str -- binary)`
- `readTsvFile`: Read a TSV file into list of list of strings. `(str | path -- [[str]])`
- `cd`: Change directory `(str -- )`
- `pwd`: Get current working directory `( -- str)`
- `mshFileManager`: Open the built-in file manager.
   Pops a starting directory from the stack.
   On exit, changes the working directory to the directory the user navigated to.
   On Windows, pressing `h` at the root of a drive shows the mounted drive letters so you can switch volumes.
   The preview pane short-circuits common binary extensions and shows first-level contents for `.zip` and `.tar.gz` archives.
   PNG, JPEG, and GIF files show their size in pixels, and the image itself in terminals that support sixel graphics.
   If images look stretched, set `MSH_CELL_PIXELS` to the real size of a text cell in pixels, such as `9x20`.
   Windows Terminal always reports 10x20 cells, so fonts with a different cell shape need this.
   Yank bindings copy text about the selected entry to the system clipboard: `yf` (file name), `yp` (full path), `yg` (path relative to the enclosing `.git` directory). `(str -- )`
- `clip`: Copy a string to the system clipboard. Cross-platform: uses `pbcopy` on macOS, `clip` on Windows, and the first available of `wl-copy`, `xclip`, or `xsel` on Linux. `(str | path -- )`
- `writeFile`: Write a string (UTF-8) or raw binary data to file. Overwrites file if it exists. `(str|binary content str|path file -- )`
- `appendFile`: Append a string (UTF-8) or raw binary data to file. `(str|binary content str|path file -- )`
- `fileSize`: Get size of file in bytes. An `err` with the reason if the file is missing or cannot be read. `(str|path -- Result[int str])`
- `modTime`: Get a file's last modification time. An `err` with the reason if the file is missing or cannot be read. This is the only file timestamp that is portable across operating systems and filesystems; reported in local time. `(str|path -- Result[datetime str])`
- `lsDir`: Get list of all items (files and directories) in directory. Full paths to the items. `(str|path -- [path])`
- `sha256sum`: Get SHA256 checksum of file. `(path -- str)`
- `md5`: Get md5 checksum. A `path` hashes the file's contents; a `str` or `binary` hashes its own bytes. `(path|str|binary -- str)`
- `files`: Get list of files in the current directory. Not recursive. Takes no argument; entries are paths. `( -- [path])`
- `dirs`: Get list of directories in the current directory. Not recursive. Takes no argument; entries are paths. `( -- [path])`
- `isCmd`: Check whether item is a command that can be found in PATH. `(str -- bool)`
- `removeWindowsVolumePrefix`: Remove volume prefix from a Windows path `(str -- str)`

## Math Functions

- `abs`: Absolute value `(numeric -- numeric)`
- `inc`: Increment an integer `(int -- int)`
- `max2`: Maximum of two numbers `(numeric numeric -- numeric)`
- `max`: Maximum of list of numbers or datetimes `([numeric] -- numeric) | ([datetime] -- datetime)`
- `transpose`: Transpose list of lists `([[a]] -- [[a]])`
- `min2`: Minimum of two numbers `(numeric numeric -- numeric)`
- `min`: Minimum of list of numbers or datetimes `([numeric] -- numeric) | ([datetime] -- datetime)`
- `mod`: Modulus `(numeric numeric -- numeric)`
- `floor`: Round a number down to the nearest integer. `(numeric -- int)`
- `ceil`: Round a number up to the nearest integer. `(numeric -- int)`
- `round`: Round to nearest integer. Rounds half-way away from zero. `(numeric -- int)`
- `pow`: Raise a base to an exponent. Both must be the same type. With integers the result is exact, and it fails on a negative exponent or a result too large for an integer. `(int int -- int) | (float float -- float)`
- `sqrt`: Square root. `(float -- float)`
- `ln`: Natural logarithm. `(float -- float)`
- `ln2`: Logarithm base 2. `(float -- float)`
- `ln10`: Logarithm base 10. `(float -- float)`
- `sin`: Sine (input in radians). `(float -- float)`
- `cos`: Cosine (input in radians). `(float -- float)`
- `tan`: Tangent (input in radians). `(float -- float)`
- `arctan`: Arctangent (returns radians). `(float -- float)`
- `random`: Random float in the range `[0, 1)`. `( -- float)`
- `randomFixed`: Deterministic random float using the Go default seed. `( -- float)`
- `randomNorm`: Random float from a standard normal distribution (mean 0, stddev 1). `( -- float)`
- `randomTri`: Random float from a triangular distribution given `min`, `mode`, and `max`. `(float float float -- float)`

## String Functions

- `str`: Convert to string
- `findReplace`: Find and replace in string. `findReplace (str str, str find, str replace -- str)`
- `leftPad`: Pad the left side of a string to reach the requested length, counted in code points. `(str str int -- str)`
- `rightPad`: Pad the right side of a string to reach the requested length, counted in code points. `(str str int -- str)`
- `lines`: Split string into list of string lines
- `split`: Split string into list of strings by delimiter. (str delimiter -- [str])
- `splitOnce`: Split string at the first occurrence of delimiter into `[before after]`, or `none` when the delimiter is not in the string. An empty delimiter splits after the first character, as `split` does. Unwrap and destructure: `just parts : @parts => [before after] ...`. `(str delimiter -- Maybe[[str]])`
- `wsplit`: Split string into list of strings by runs of whitespace. (str -- [str])
- `join`: Join list of strings into a single string, (list delimiter -- str)
- `unlines`: Join list of strings into a single string using `\n` line endings. `([str] -- str)`
- `unlinesCrLf`: Join list of strings into a single string using `\r\n` line endings. `([str] -- str)`
- `in`: Check for substring in string, or for key membership in a dictionary. `(str:totalString str:subString -- bool)` / `(dict str:key -- bool)`
- `chomp`: Strip a single trailing newline from a string. Handles both `\n` and `\r\n`. Similar to bash command-substitution behavior. `(str -- str)`
- `strEscape`: Transform a string into its double-quoted msh string literal, including the surrounding double quotes (e.g. `a\b` becomes `"a\\b"`). `(str -- str)`
- `index`: Get index of first occurrence of substring in string. Returns Maybe[int] with None for the substring not being found. `(str str -- Maybe[int])`
- `lastIndexOf`: Get index of last occurrence of substring in string. Returns Maybe[int] with None for the substring not being found. `(str str -- Maybe[int])`
- `tab`: Puts a tab character on the stack `( -- str)`
- `tsplit`: Split string into list of strings by tabs. `(str -- [str])`
- `trim`: Trim whitespace from string. `(str -- str)`
- `trimStart`: Trim whitespace from start of string. `(str -- str)`
- `trimEnd`: Trim whitespace from end of string. `(str -- str)`
- `startsWith`: Check if string starts with substring. `(str str -- bool)`
- `endsWith`: Check if string ends with substring. `(str str -- bool)`
- `longestCommonPrefix`: Longest leading substring shared by every string in the list. Byte-based; an empty list gives `""`. `([str] -- str)`
- `title`: Convert string to title case (English, uses [`cases.Title`](https://pkg.go.dev/golang.org/x/text/cases#Title)). `(str -- str)`
- `lower`: Convert string to lowercase. `(str -- str)`
- `upper`: Convert string to uppercase. `(str -- str)`
- `toFixed`: Convert number to string with fixed number of decimal places. `(numeric int -- str)`
- `numFmt`: Format numbers with an options dictionary `(numeric dict -- str)`. Keys (all optional):
  - `'decimals'` (int): fixed decimal places.
- `'sigFigs'` (int): minimum significant digits; ignored when `'decimals'` is present; defaults to 3 when neither is set.
- `'preserveInt'` (bool): when true, don't round integers longer than `'sigFigs'`.
  - `'decimalPoint'` (str): character(s) to use instead of `"."`.
  - `'thousandsSep'` (str): separator (default `","`, only applied when `'grouping'` is provided).
  - `'grouping'` (list[int]): LC_NUMERIC-style group sizes (reused from the end); if `'thousandsSep'` is set without `'grouping'`, `[3]` is assumed.
- `countSubStr`: Count occurrences of substring in string. `(str str -- int)`
- `skip`: Skip first n characters from string using the same indexing logic as string slicing. `(str int -- str)`
- `take`: Take first n characters from string using the same indexing logic as string slicing. `(str int -- str)`
- `base64encode`: Encode binary data as base64. `(binary -- str)`
- `base64decode`: Decode base64 string into binary data. `(str -- binary)`
- `runes`: Split a string into its code points. `(str -- [rune])`
- `utf8Str`: Decode UTF-8 bytes into a string. `(binary -- str)`
- `utf8Bytes`: Encode a string as UTF-8 bytes. `(str -- binary)`

## Binary Functions

Binary values support `len` (byte count), `+` (join), and indexes and slices as on strings, including negative ones (`-16:` is the last 16 bytes).
`take` and `skip` give the first `n` bytes and the bytes after them.
Joining onto a binary in a loop (`@acc @chunk + acc!`) does not copy the bytes so far on each join.
`str` on a binary gives its bytes as lowercase hexadecimal.

- `and` / `or` / `xor`: Bitwise on two ints, or on each byte of two binaries of the same length (different lengths are an error). On bools, `and`/`or` are logical and `xor` is true when exactly one is true. `(int int -- int)` / `(binary binary -- binary)` / `(bool bool -- bool)`
- `shl` / `shr`: Shift an int left or right by a number of bits, value first (`1 4 shl` is `16`, `1024 3 shr` is `128`). Ints are 64-bit signed. `(int int -- int)`
  - `shl` fills with zeros and drops bits past the top with no error, unlike `pow` and `*`: `1 63 shl` is `-9223372036854775808`, `3 62 shl` is `-4611686018427387904`, `1 64 shl` is `0`. While the result fits it multiplies by 2 per bit, negatives too (`-3 2 shl` is `-12`).
  - `shr` copies the sign bit into the top, so negatives stay negative and round down, not toward zero like `/`: `-8 1 shr` is `-4`, `-7 1 shr` is `-4` (`-7 2 /` is `-3`), `-1 1 shr` is `-1`. For zeros at the top, mask after: `-1 60 shr 15 and` is `15`.
  - 0 bits leaves the int unchanged. 64 or more bits shifts everything out: `shl` gives `0`, `shr` gives `0`, or `-1` for a negative int.
  - A negative number of bits is an error, as is a float or binary operand.
- `toBinary`: Make binary from byte values, each 0 to 255. `([int] -- binary)`
- `byteList`: Each byte as an int from 0 to 255. `(binary -- [int])`
- `hexDecode`: Decode a hexadecimal string (two digits per byte, either case) into binary; any other character or an odd digit count is an error. `(str -- binary)`
- `crc32`: CRC-32 checksum, 0 to 4294967295, as PNG chunks, zip entries and gzip files hold (`"123456789" utf8Bytes crc32 toHex` is `cbf43926`). `(binary -- int)`
- `cryptoRandom`: Secure random bytes from the operating system, for keys and nonces. `(int -- binary)`
- `encrypt`: Encrypt data with a key and a `Cipher`, using a new random nonce. `(binary:data binary:key Cipher -- Encrypted)`
- `decrypt`: Decrypt with the key and `Cipher` used to encrypt; `none` when the key is wrong or any part was changed. A nonce or tag of the wrong length is an error. `(Encrypted binary:key Cipher -- Maybe[binary])`
- `compress`: Compress data into the format a `Compression` names. `(binary Compression -- binary)`
- `decompress`: Decompress data in the format a `Compression` names; `err` with the reason when the data is in another format, cut short, corrupt, fails its checksum, has other bytes after its end, or decompresses to more than `MSH_READ_LIMIT` bytes (default 104857600, `0` for no limit). `(binary Compression -- Result[binary str])`

`Encrypted` is `{nonce: binary, ciphertext: binary, tag: binary}`; the ciphertext is as long as the data and the tag is 16 bytes.
`Cipher` members and their key and nonce sizes in bytes:

- `cipherAesGcm`: AES-GCM; key 16, 24 or 32; nonce 12.
- `cipherChaCha20Poly1305`: key 32; nonce 12.
- `cipherXChaCha20Poly1305`: key 32; nonce 24.

```mshell
32 cryptoRandom key!
"attack at dawn" utf8Bytes @key cipherAesGcm encrypt e!
@e toJson wl   # each field as base64
@e @key cipherAesGcm decrypt ? utf8Str wl
```

`Compression` members:

- `compressionZlib`: zlib, RFC 1950 (PNG image data, git objects, PDF streams).
- `compressionGzip`: gzip, RFC 1952 (`.gz` files). The header `compress` writes holds no file name and no time. `decompress` joins gzip data written one after another into one binary.
- `compressionDeflate`: DEFLATE alone, RFC 1951, with no header and no checksum (zip file entries).

```mshell
`notes.txt` readFileBytes compressionGzip compress `notes.txt.gz` writeFile
`notes.txt.gz` readFileBytes compressionGzip decompress ? utf8Str w
```

## List Functions

- `append`: Append, `([a] a -- [a])`
- `map`: Map a quotation over a list, `([a] (a -- b) -- [b])`
- `enumerate`: Pair each element with its zero-based index, returning `{"item": a, "index": int}` dicts. Access the fields with `:item?` and `:index?`. `([a] -- [{"item": a, "index": int}])`
- `enumerateN`: Pair elements with indices starting from the supplied offset, returning `{"item": a, "index": int}` dicts. `([a] int -- [{"item": a, "index": int}])`
- `each`: Execute a quotation for each element in a list, `([a] (a -- ) -- )`
- `eachWhile`: Execute a quotation for each element in a list, stopping when a false is left on the stack `([a] (a -- bool) -- )`
- `takeWhile`: Return the leading elements of a list while the predicate remains true. `([a] (a -- bool) -- [a])`
- `dropWhile`: Drop leading elements while the predicate remains true. `([a] (a -- bool) -- [a])`
- `2unpack`: Unpack a two-element list onto the stack. `([a] -- a a)`
- `2apply`: Apply a binary quotation to a two-element list. `([a] (a a -- c) -- c)`
- `2each`: Apply a quotation to the two values on the stack individually, returning results in the original order. `(a a (a -- c) -- c c)`
- `id`: Identity quote — leaves the top stack value unchanged. Useful as a no-op value selector (e.g. for `listToDict`). `(T -- T)`
- `2id`: Two-argument identity quote. `(T1 T2 -- T1 T2)`
- `3id`: Three-argument identity quote. `(T1 T2 T3 -- T1 T2 T3)`
- `2tuple`: Pack the top two stack values into a new two-element list, `(a b -- [a b])`
- `del`: Delete element from list, `(list index -- list)` or `(index list -- list)`. On a dictionary, remove a key (nothing happens when it is absent): `({a} str -- {a})`
- `extend`: Extends an existing list with items from another list, or a `Grid`/`GridView` with rows from another `Grid`/`GridView`. Difference between this and `+` is that it modifies the receiver in place. For grids, see the Grid section below. `(originalList toAddList -- list)` or `(Grid|GridView Grid|GridView -- Grid|GridView)`
- `insert`: Insert element into list, `(list element index -- list)`
- `setAt`: Set element at index, negative index is allowed.  `(list element index -- list)`
- `nth`: Nth element of list (0-based) `([a] int -- a)`
- `reverse`: Reverse a list, Grid, or GridView. See Sorting section. `(list -- list)` / `(Grid|GridView -- Grid)`
- `sum`: Sum of list, `([numeric] -- numeric)`
- `filter`: Filter a list or dictionary, returning a new collection. The input list or dictionary is not modified in place. For dictionaries, the quotation is applied to each value and matching entries are preserved. `([a] (a -- bool) -- [a])`, `(dict (a -- bool) -- dict)`
- `findMap`: Apply the quotation to each element in order and return the first result that is not `none`. Stops at the first match, so it is cheaper than `map` followed by a search: `["a" "12" "7"] (toInt) findMap` gives `Just(12)`. `([a] (a -- Maybe[b]) -- Maybe[b])`
- `linearSearch`: Return the first element that satisfies the predicate, or `none` if nothing matches. `([a] (a -- bool) -- Maybe[a])`
- `linearSearchIndex`: Return the zero-based index of the first element that satisfies the predicate, or `none` if nothing matches. `([a] (a -- bool) -- Maybe[int])`
- `any`: Check if any element in list satisfies a condition, `([a] (a -- bool) -- bool)`
- `all`: Check if all elements in list satisfy a condition, `([a] (a -- bool) -- bool)`
- `skip`: Skip first n elements of list, first n characters of string, or first n bytes of binary. `(list int -- list)` / `(str int -- str)` / `(binary int -- binary)`
- `uniq`: Remove duplicate elements from list. Works for all non-compound types. `([a] -- [a])`
- `zip`: Zip two lists together. If the two list are different lengths, resulting list will be the same length as the shorter of the two lists. `([a] [b] (a b -- c) -- [c])`
- `concat`: Flatten list of lists one level. Useful for things like a `flatMap`, which can be defined like `map concat`. `([[a]] -- [a])`
- `toSvgPathStr`: Build an SVG path `d` string from a list of `[x y]` pairs. First pair uses `M`, remaining pairs use `L`. `([[int | float]] -- str)`
- `scaleLinear`: Build a linear scaler from a domain/range pair; returns a quotation that maps input values. `([float] [float] -- (float -- float))`
- `cartesian`: Extends each list in an accumulator with every element of a new list, producing the Cartesian product. Designed for chaining: start with the identity `[[]]` and apply `cartesian` once per list. `([[a]] [a] -- [[a]])`
- `groupBy`: Groups items of a list into a dictionary based on a key function. The key function should take each item as input and produce a string.
  The output is a dictionary with the unique keys and values that are lists of the corresponding items. `([a] (a -- str) -- dict)`
- `listToDict`: Transform a list into a dictionary with a key and value selector function. `([a] (a -- b) (a -- c) -- { b: c })`
- `take`: Take the first `n` number of elements from list, first n characters of string, or first n bytes of binary. `([a] int -- [a])` / `(str int -- str)` / `(binary int -- binary)`
- `repeat`: Build a list by repeating the value the requested number of times. `(a int -- [a])`
- `chunk`: Group a list into consecutive sublists of size `n`. The final chunk may be shorter if the list length isn't divisible by `n`. A size of 0 or less is an error. `([a] int -- [[a]])`
- `pop`: Remove the final element from the list in place and return it as a Maybe (`none` for the empty list). The list is mutated, not pushed. `([a] -- Maybe[a])`

## Grid Functions

The `:name` getter and the `get` built-in accept a `Grid` or `GridView` in addition to `dict` and `GridRow`. On a grid the lookup returns the named column as `Maybe[[T]]` — the materialized column when present, `none` when absent — making `:n?` a shorthand for `"n" gridCol`. On a `GridView` the values are projected through the view's row indices.

- `gridRows`: Get the number of rows in a `Grid` or `GridView`. `(Grid|GridView -- int)`
- `gridCols`: Get the list of column names from a `Grid` or `GridView`. `(Grid|GridView -- [str])`
- `gridCol`: Extract a single column as a list of values. Errors if the column is absent. `(Grid|GridView str:colname -- [a])`
- `gridMeta`: Get the grid-level metadata dictionary. Returns `none` if no metadata. `(Grid|GridView -- Maybe[dict])`
- `gridColMeta`: Get the metadata dictionary for a named column. Returns `none` if no metadata. `(Grid|GridView str:colname -- Maybe[dict])`
- `gridSetCell`: Set a single cell value and return the modified grid. Negative `rowIdx` counts from the end. Requires a concrete `Grid` (not a `GridView`). `(Grid str:colname int:rowIdx value -- Grid)`
- `gridAddCol`: Add a new column to a grid. The third argument is either a list of values (length must equal the row count) or a single default value broadcast to all rows. Requires a concrete `Grid`. `(Grid str:colname [values]|default -- Grid)`
- `gridRemoveCol`: Remove a column from a grid by name. Requires a concrete `Grid`. `(Grid str:colname -- Grid)`
- `gridRenameCol`: Rename a column in a grid. Requires a concrete `Grid`. `(Grid str:oldname str:newname -- Grid)`
- `gridCompact`: Materialize a `GridView` into a real `Grid` (copies the filtered rows). If already a `Grid`, returns it unchanged. `(Grid|GridView -- Grid)`
- `select`: Project a `Grid` or `GridView` to a requested ordered list of column names, returning a materialized `Grid`. `(Grid|GridView [str] -- Grid)`
- `exclude`: Drop a list of column names from a `Grid` or `GridView`, returning a materialized `Grid`. `(Grid|GridView [str] -- Grid)`
- `derive`: Append a derived column to a `Grid` or `GridView`. The metadata dictionary is attached to the new column. `(Grid|GridView str dict (GridRow -- any) -- Grid)`
- `groupBy`: Group rows by key columns and return a summarized `Grid`. `(Grid|GridView [str]:keys [{"agg": (GridView -- any), "name"?: str, "meta"?: dict}]:aggs -- Grid)`
- `pivot`: Reshape into a pivot table. Rows are grouped by `rowKeys` (first-seen order); the distinct values of the `colKey` column become new column names, ordered by version-aware natural sort. The aggregation quotation runs once per (row-group, column-value) cell with a `GridView` of matching source rows. Empty cells are filled with `none` and the quotation is not invoked for them. The `colKey` column must contain only strings; column-value collisions with a row-key column name are an error. `(Grid|GridView [str]:rowKeys str:colKey (GridView -- any) -- Grid)`
- `updateCol`: Mutate a column in a `Grid` by applying a quotation to each cell. When used on a `GridView`, a new `Grid` is materialized from the viewed rows, the quotation is applied to that column, all result columns are retyped, and the backing `Grid` is left unchanged. The quotation must return exactly one non-container value. `(Grid|GridView str (any -- any) -- Grid)`
- `gridValues`: Extract cell values as row-major lists. The result does not include a header row and does not coerce cell types. `(Grid|GridView -- [[a]])`
- `toCsv`: Write a grid as CSV: a header row of the column names, then one line per row. `none` is an empty cell, `just v` is `v`, other values use their `str` form. `(Grid|GridView -- str)`
- `join`: Inner equi-join of two grids using key extractor quotations on each side.
  `join` is polymorphic with the string-join built-in: when the top of the stack is a quotation, the grid form is used.
  Keys must be a non-container scalar or a flat list of scalars (treated as a tuple key).
  Quotation results that are `none` never match anything (SQL `NULL ≠ NULL` semantics).
  Output columns are all left columns followed by all right columns; the output grid carries the left grid's metadata.
  Column-name collisions on non-key columns raise an error before any work — resolve with `select`, `exclude`, or `gridRenameCol` first.
  `(Grid|GridView Grid|GridView (GridRow -- a) (GridRow -- a) -- Grid)`
- `leftJoin`: Left outer equi-join. Same shape as `join`; unmatched left rows are emitted with right-side cells filled with `none`. `(Grid|GridView Grid|GridView (GridRow -- a) (GridRow -- a) -- Grid)`
- `outerJoin`: Full outer equi-join. Same shape as `join`; unmatched rows from either side appear with the absent side filled with `none`. Affected columns fall back to generic storage. `(Grid|GridView Grid|GridView (GridRow -- a) (GridRow -- a) -- Grid)`
- `+` (Grid|GridView): Vertical concatenation. Returns a new `Grid` whose rows are the left operand's rows followed by the right operand's rows. Column matching is strict-by-name; the left grid's column order is preserved. Per-column types resolve dynamically: matching non-generic types stay; any other combination (including int+float) becomes `COL_GENERIC` — there is no numeric promotion. Grid-level and column-level metadata merge with left-wins on key conflicts. The result is a deep copy and shares no storage with the inputs. `(Grid|GridView Grid|GridView -- Grid)`
- `extend` (Grid|GridView): In-place vertical concatenation. Mutates the lower operand to include the upper operand's rows after its own and returns the same object on the stack. Column-name matching, type widening to `COL_GENERIC`, and metadata merging follow the same rules as `+`. Both operands may be `GridView`; when the receiver is a view, the underlying source grid is the storage that grows, and the view's indices extend to include the new row indices — other handles to the same source grid will observe the new rows. `(Grid|GridView Grid|GridView -- Grid|GridView)`

Grid `groupBy` aggregation specs are dictionaries.
Each spec requires an `agg` quotation and may include `name` and `meta`.
The `agg` quotation receives a `GridView` for one non-empty group and must return exactly one non-container value.
`name` defaults to `AggCol<N>`, and `meta` defaults to `{}`.
Key column metadata is copied from the source grid.
Groups are emitted in first-seen order, and key comparison is type-aware.
An empty aggregation list acts like distinct over the key columns.
An empty key list aggregates the whole table into one group when input has rows.
For empty input, `groupBy` returns the output schema with zero rows and does not evaluate aggregation quotations.

```mshell
[| region, sales; "East", 10; "West", 5; "East", 7 |]
["region"]
[
    { "name": "n", "agg": (gridRows) }
    { "name": "sales_total", "meta": { "unit": "USD" }, "agg": ("sales" gridCol sum) }
]
groupBy
```

## Sorting

- `sort`: Sort list. Converts all items to strings, then sorts using go's `sort.Strings` `(list -- list)`
- `sortV`: Version sort list. Converts all items to strings, then sorts like GNU `sort -V` (`list -- list`)
- `sortBy`: Sort a Grid or GridView by one or more columns ascending. Spec is a column name (str) or list of column names ([str]); priority is left-to-right. Stable; `none` cells sort last; cross-type values in a generic column error. Compose with `reverse` for descending. `(Grid|GridView str|[str] -- Grid)`
- `sortByCmp`: Sort a list, Grid, or GridView using a comparison function. The function/quotation receives two items (or two `GridRow`s) and should return -1 when a < b, 0 when a = b, or 1 when a > b. Stable. `[a] (a a -- int) -- [a]` / `(Grid|GridView (GridRow GridRow -- int) -- Grid)`
- `reverse`: Reverse a list, Grid, or GridView, returning a new value with elements/rows in reverse order. `(list -- list)` / `(Grid|GridView -- Grid)`
- `strCmp`: Compare two strings lexicographically using Go's [`strings.Compare`](https://pkg.go.dev/strings#Compare); returns -1, 0, or 1. Useful with `sortByCmp`. `(str str -- int)`
- `versionSortCmp`: A comparison function for use with `sortByCmp`. Used to implement "version sort" or "natural sort". `(str str -- int)`
- `floatCmp`: Compare two floats and return -1, 0, or 1. Useful with `sortByCmp` for numeric sorting. `(float float -- int)`
- `intCmp`: Compare two ints and return -1, 0, or 1. Useful with `sortByCmp` for numeric sorting. `(int int -- int)`
- `dateTimeCmp`: Compare two datetimes and return -1, 0, or 1. Useful with `sortByCmp` for chronological sorting. `(datetime datetime -- int)`

## Dictionary Functions

- `get`: Get value from dictionary by key. Returns a Maybe, with None representing a key not being found. Shorthand: `:key`, `:"key"`, or `:'key'`. `(dict str -- Maybe[a])`
- `getDef`: Get value from dictionary by key. Returns default value if key not found. `(dict str a -- a)`
- `set`: Set value in dictionary by key. `(dict str a -- dict)`
- `setd`: Set value in dictionary by key. Drop dict after. `(dict str a --)`
- `keys`: Get keys from dictionary. Sorted. `(dict -- [str])`
- `values`: Get values from dictionary. Values keep their original types and are sorted by each value's string representation. `(dict -- [a])`
- `keyValues`: Get key/value pairs from dictionary as a list of `{k, v}` dictionaries.
Each pair dict has a `k` field with the key and a `v` field with the value, so the two halves can be typed independently.
Sorted by key.
Access the parts with `:k?` and `:v?`.
`(dict -- [{k: str, v: a}])`
- `map`: Map a quotation over dictionary values. Keys are preserved. `(dict (a -- b) -- dict)`
- `filter`: Filter dictionary values with a predicate quotation, returning a new dictionary. Keys are preserved for matching entries, and the original dictionary is not modified in place. `(dict (a -- bool) -- dict)`
- `in`: Check if key exists in dictionary. `(dict str -- bool)`

## Date Functions

- `toDt`: Convert string to date/time. An `err` says why a string does not parse, such as an ambiguous order or an out of range component. `(str -- Result[datetime str])`
  Separators are ignored, month names are accepted, and a time with optional AM/PM may follow.
  A number after the seconds is the fraction of a second and is kept, so `2026-08-17T15:00:32.1463Z` is 15:00:32.1463.
  A UTC offset such as `+05:30`, `-0500` or `+05` is ignored, not applied, so `2026-08-17T15:00:32-05:00` is 15:00:32.
  Anything after the fraction or the offset is ignored.
  A leading four digit year is always year-month-day, so ISO dates like `2026-01-02` are never ambiguous.
  Other dates are tried as year-month-day, month-day-year, and day-month-year.
  If exactly one reading is a valid date, it is used (`16/06/2025`, `12/16/25`).
  If several readings are valid (`01/02/2026`), the order learned from the most recent unambiguous
  non-ISO date in this evaluation decides. With no such date yet, the result is an `err`.
  Out of range components (month 13, Feb 30, hour 25) give an `err` rather than rolling over.
- `now`: Push current local date/time onto the stack `( -- datetime)`
- `date`: Drop the time portion from a datetime `(datetime -- datetime)`
- `year`: Get year from date `(datetime -- int)`
- `month`: Get month from date (1-12) `(datetime -- int)`
- `day`: Get day from date (1-31) `(datetime -- int)`
- `hour`: Get hour from date (0-23) `(datetime -- int)`
- `minute`: Get minute from date (0-59) `(datetime -- int)`
- `dateFmt`: Format a date using the [golang format string](https://pkg.go.dev/time#Layout) `(datetime str -- str)`. Jan 2, 2006 at 3:04pm (MST) is the reference time.
- `isoDateFmt`: Format a date using the ISO 8601 format YYYY-MM-DD `(datetime -- str)`
- `isoDateTimeFmt`: Format a date/time using ISO 8601 with seconds YYYY-MM-DDTHH:MM:SS `(datetime -- str)`
- `isWeekend`: Check if date is a weekend `(datetime -- bool)`
- `isWeekday`: Check if date is a weekday `(datetime -- bool)`
- `dow`: Get day of week from date (0-6). Sunday = 0, .., Saturday = 6 `(datetime -- int)`
- `toUnixTime`: Get unix time in seconds from date `(datetime -- int)`
- `toUnixTimeMilli`: Get unix time in milliseconds from date `(datetime -- int)`
- `toUnixTimeMicro`: Get unix time in microseconds from date `(datetime -- int)`
- `toUnixTimeNano`: Get unix time in nanoseconds from date `(datetime -- int)`
- `fromUnixTime`: Get date from unix time in seconds `(int -- datetime)`
- `fromUnixTimeMilli`: Get date from unix time in milliseconds int `(int -- datetime)`
- `fromUnixTimeMicro`: Get date from unix time in microseconds int `(int -- datetime)`
- `fromUnixTimeNano`: Get date from unix time in nanoseconds int `(int -- datetime)`
- `toOleDate`: Convert a date to an OLE Automation date float `(datetime -- float)`
- `fromOleDate`: Convert an OLE Automation date float to a date `(numeric -- datetime)`
- `addDays`: Add days to date `(datetime numeric -- datetime)`
- `utcToCst`: Convert a UTC datetime to US Central Time `(datetime -- datetime)`
- `cstToUtc`: Convert a US Central Time datetime to UTC `(datetime -- datetime)`

## Regular Expression Functions

All regular expression functions use the [Go regular expression syntax](https://pkg.go.dev/regexp/syntax).
See [Regexp.Expand](https://pkg.go.dev/regexp#Regexp.Expand) for replacement syntax.

- `reMatch`: Match a regular expression against a string. Returns boolean true/false. `(str:string str:re -- bool)`
- `reFindAll`: Get all matches of a regular expression. Each result row starts with the full match, followed by capture groups. `(str:string str:re -- [[str]])`
- `reFindAllIndex`: Get all match index pairs (start and end offsets) for a regular expression. Offsets are 0-based, the start offset is inclusive, and the end offset is exclusive. Each result row contains start/end pairs for the full match, followed by capture groups. `(str:string str:re -- [[int]])`
- `reReplace`: Replace all occurrences of a regular expression in a string with a replacement string. `(str:orig str:re str:replacement -- str)`
- `reSplit`: Split a string by a regular expression delimiter. `(str:string str:re -- [str])`

```mshell
"abc 123 def 456" "([a-z]+) ([0-9]+)" reFindAll str wl
# Output: [["abc 123" "abc" "123"] ["def 456" "def" "456"]]

"abc 123 def 456" "([a-z]+) ([0-9]+)" reFindAllIndex str wl
# Output: [[0 7 0 3 4 7] [8 15 8 11 12 15]]
```

## Paths

- `dirname`: Get directory name from path `(path -- path)`
- `basename`: Get base name (aka file name or not directory portion) from path `(path -- path)`
- `ext`: Get extension from path, includes period. Returns a string. `(path -- str)`
- `stem`: Get path without the final extension `(path -- path)`

## Shell Utilities

- `mkdir`: Make directory `(str -- )`
- `mkdirp`: Make directory and required parents `(str -- )`

## Maybe

- `isNone`: Check if Maybe is None. `(Maybe[a] -- bool)`
- `just`: Wrap value in Maybe. `(a -- Maybe[a])`
- `none`: Create a None Maybe. `( -- Maybe[a])`
- `?`: If Maybe is None, fail immediately. If it is Just, unwrap and continue. On a `Result`, `ok` unwraps and `err` fails with the error's `str` as the message. `(Maybe[a] -- a)` / `(Result[a e] -- a)`
- `maybe`: Unwrap a Maybe, returning a default value if it is None. `(Maybe[a] a -- a)`
- `bind`: This is a monadic bind operation. Allows for chaining operations on Maybe values with functions that themselves return Maybe values. `(Maybe[a] (a -- Maybe[b]) -- Maybe[b])`
- `map`: Map a function over a Maybe value. If the Maybe is None, it returns None. If it is Just, it applies the function to the value. `(Maybe[a] (a -- b) -- Maybe[b])`
- `map2`: Map a binary function over a pair of Maybe values. Returns None if either input is None, otherwise applies the function to both inner values. `(Maybe[a] Maybe[b] (a b -- c) -- Maybe[c])`
- `orElse`: Give back a `just` or `ok` as is. On `none`, run the quotation and give what it returns; on an `err`, run the quotation on the error and give what it returns (the error type may change). The quotation only runs when needed. `(Maybe[a] (-- Maybe[a]) -- Maybe[a])` / `(Result[a e] (e -- Result[a f]) -- Result[a f])`
- `whenJust`: Run a quotation on the inner value for its side effects if the Maybe is Just; does nothing on None. `(Maybe[a] (a -- ) -- )`

## Null

- `null`: Push the JSON null value. Distinct from `none` (the empty case of `Maybe`); serializes to `null` via `toJson`. `( -- null)`

## HTML

- `parseHtml`: Parse HTML from string or file. Returns a dictionary of node data. The dictionaries have keys `tag`, `attr`, `children`, and `text`. `(str | path -- dict)`
- `htmlDescendents`: Get all descendants of a node. Returns a list of dictionaries with the same keys as `parseHtml`. Includes the starting node.  `(dict -- [dict])`
- `findByTag`: Find all nodes with a given tag name. `(dict str -- [dict])`

## HTTP Requests

- `httpGet`: Make a HTTP GET request. Signature is `(HttpRequest -- Result[HttpResponse str])`, where `HttpResponse` is `{status: int, reason: str, headers: {str: [str]}, body: binary, cookieJar?: [Cookie]}`. Takes the request information in a dictionary that should have the following keys:

  - `url`: Full URL, including all the query parameters (required, string)
  - `timeout`: Request timeout in seconds (optional, positive integer; default 30)
  - `followRedirects`: Whether to follow redirects (optional, bool; default `true`).
    Set to `false` to get the first response back as-is,
    e.g. to inspect the `Location` or `Set-Cookie` headers of a `3xx` response after a login POST.
  - `headers`: A dictionary of key-value pairs for the request headers (optional)
  - `cookieJar`: A shared list of cookie dictionaries (optional); start with `[]`.
    The list is updated in place and reused across GET and POST requests.
    See [Cookie jars](#cookie-jars) for the record format and behavior.

  Returns a `Result` with a response dictionary.
  It is an `err` with the reason if there is no response, like a timeout, a refused connection, or a bad certificate, or if the body cannot be read.
  Any status code, including `404` or `500`, is a response, so it is an `ok` with fields

  - `status`: Integer status code
  - `reason`: Full reason line, ex: `"200 OK"`
  - `headers`: Dictionary of header name to a list of values
  - `body`: Body of response, as raw `binary`. Decode with `utf8Str` if you want a UTF-8 string.
  - `cookieJar`: Present only when supplied on the request, referencing the same list.

- `httpPost`: Make a HTTP POST request. Signature is the same as `httpGet`. The only difference is that on the request dictionary, you can also set the `body` field to a stringable value.
- `parseLinkHeader`: Parse an HTTP `Link` header string into a list of dictionaries. Each dictionary contains `url` and `rel` strings plus a `params` dictionary of any additional attributes. `(str -- [dict])`

### Cookie jars

A cookie jar is an ordinary list of dictionaries, with no new runtime type or constructor.
The list is the complete state; there is no hidden jar attached to it.

```mshell
[] jar!
{'url': 'https://example.com/login', 'body': @form,
 'cookieJar': @jar} httpPost ? login!
{'url': 'https://example.com/account',
 'cookieJar': @jar} httpGet ? account!
```

The request sends only cookies matching the destination domain, path, and transport.
Secure cookies are sent only over HTTPS, including on localhost.
Cookies are accepted and updated on every response, including redirects and HTTP error statuses.
With `followRedirects: false`, cookies from the first response are still stored.
If a later redirect or body read fails, updates from responses already received remain in the list.
Omitting `cookieJar` leaves automatic cookie management disabled and omits the response field.
Combining a jar with an explicit `Cookie` request header is an error, regardless of header capitalization.

The response's `cookieJar` is a live reference, not a snapshot.
Later requests change the list visible through earlier responses too.
Only the list identity is guaranteed; individual cookie dictionaries may be replaced.

Each stored dictionary has all of the following fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name` | `str` | Cookie name. |
| `value` | `str` | Cookie value. |
| `domain` | `str` | Normalized lowercase ASCII hostname (IDNs use punycode), or IP address; no leading dot or port. |
| `path` | `str` | Effective cookie path, starting with `/`; a default is calculated when the response omits a valid path. |
| `hostOnly` | `bool` | If true, send only to the exact hostname; otherwise eligible subdomains also match. |
| `secure` | `bool` | Send only over HTTPS. |
| `httpOnly` | `bool` | Preserved attribute; does not prevent mshell scripts from inspecting the record. |
| `sameSite` | `str` | `""` (unspecified/unrecognized), `"lax"`, `"strict"`, or `"none"`; preserved metadata. |
| `expires` | `int \| float \| null` | Absolute whole Unix seconds, or `null` for a session cookie. |
| `lastAccess` | `int \| float` | Whole Unix seconds when received or last selected for a request. |
| `quoted` | `bool` | Whether the value was quoted in the response; preserved when sending. |

Cookies are identified by `(domain, path, name)`, so a name can occur more than once.
New cookies are appended; replacements keep the original list position; expired or deleted cookies are removed.
The list therefore preserves creation order, without a counter or creation-order field.
Sending sorts a separate selection by decreasing path length, preserving list order for equal lengths.
It does not reorder the jar.
`Max-Age` takes precedence over `Expires` and is converted to an absolute deadline once, when received.
Reusing or restoring the jar never restarts that countdown.
Expiration is checked when using the jar; there is no background expiration timer.

Domain validation rejects unrelated domains and public-suffix cookies (including private suffixes such as `github.io`).
The `__Secure-` and `__Host-` cookie prefix requirements are enforced.
These HTTP methods have no browser top-level site or navigation context, so browser `SameSite` policies are not enforced.
Incoming `Partitioned` cookies are ignored rather than stored as unpartitioned cookies.

You may inspect or edit records using normal list/dictionary operations.
Supplied records must contain the fields above with valid types and values; duplicate `(domain, path, name)` entries are errors.
Validation happens before sending the request.
The whole jar round-trips through `toJson` and `parseJson`:

```mshell
@jar toJson `cookies.json` writeFile
`cookies.json` parseJson tryAs [Cookie] ? restoredJar!
{'url': 'https://example.com/account',
 'cookieJar': @restoredJar} httpGet ?
```

Timestamps are integers, and `parseJson` reads them back as integers; whole-number floats are also accepted.
Session cookies live as long as the caller retains them in the jar.
Explicitly saving and restoring the list also saves session cookies; discard those records if starting a new session is desired.

## Archive (Zip) Functions

- `zipDirInc`: Create/overwrite a `.zip` from a directory; the archive root contains the directory's contents (no parent folder). `(path:sourceDir path:zipPath -- )`
- `zipDirExc`: Create/overwrite a `.zip` that includes the source directory itself at the archive root (entries are prefixed with the directory name). `(path:sourceDir path:zipPath -- )`
- `zipPack`: Create/overwrite a `.zip` by packing a list of entries.
  Each entry is either a bare string/path (the file or directory to add,
  keeping its base name and mode) or a dictionary.
  Each dictionary entry requires `path` (the file or directory to add);
  `archivePath` (override the in-archive name) and `mode` are optional.
  `mode` is a Go `os.FileMode`; write it with an octal literal,
  e.g. `0o644` (`rw-r--r--`), `0o755` (`rwxr-xr-x`), `0o600`.
  On Linux/macOS these are the POSIX permission bits restored on extraction;
  on Windows file permissions are synthesized by Go and largely ignored
  (the executable bit is still preserved for Unix consumers).
  If `mode` is omitted, the entry keeps the source file's own mode.
  Type: `([str | path | {path: str | path, archivePath?: str | path, mode?: int}] str | path -- )`
- `zipList`: List archive entries as dictionaries with keys: `name` (string, forward-slash paths, directories end with `/`), `compressedSize` (int bytes), `uncompressedSize` (int bytes), `isDir` (bool), `perm` (int POSIX permission bits), `executable` (bool), and `modified` (datetime from the archive entry). `(path -- [dict])`
- `zipExtract`: Extract an entire archive. Options dict is required; defaults: `overwrite=false`, `skipExisting=false` (mutually exclusive), `stripComponents=0`, `pattern=""` (glob matched before stripping), `preservePermissions=true`, `maxBytes=0` (0 = unlimited; caps the total uncompressed bytes written to guard against decompression bombs). Destination is created if missing. `sanitize=false`: when `true`, entry names are rewritten so they are valid on every operating system, and the result is the same on every OS: each of `< > : " | ? *` and each control character becomes `_`, names are taken to be UTF-8 and each byte that is not valid UTF-8 becomes `_`, each trailing dot or space of a name becomes `_`, and a Windows device name such as `NUL` or `com1.txt` gets a `_` prefix. `pattern` and `stripComponents` see the original names. Two different entries that end up with the same name (compared ignoring case) are an error, even with `overwrite`, raised before anything is written; a file already on disk under the rewritten name follows `overwrite`/`skipExisting` as usual. `(path:zipPath path:destDir dict:options -- )`
- `zipExtractEntry`: Extract a single entry (file or directory subtree) to a destination path. Options dict is required; defaults: `overwrite=false`, `skipExisting=false` (mutually exclusive), `preservePermissions=true`, `mkdirs=true`, `maxBytes=0` (0 = unlimited uncompressed-byte cap), `sanitize=false` (as for `zipExtract`; applies to the names below an extracted directory, not to `dest`). `(path:zipPath str:entry path:dest dict:options -- )`
- `zipRead`: Read an entry's bytes directly onto the stack without writing to disk. Returns `none` when the entry does not exist. `(path:zipPath str:entry -- Maybe[binary])`

## Archive (Tar) Functions

The tar functions mirror the `zip*` surface exactly: same names with a `tar`
prefix, same argument order, and the same option dictionaries.
Two things differ, both driven by the tar format:

- Compression is selected by the destination extension when writing:
  `.tar.gz` or `.tgz` produce a gzip-compressed tarball, `.tar` is uncompressed.
  When reading, the gzip magic bytes are auto-detected, so a gzipped tarball is
  read transparently regardless of its filename.
  The write destination (`tarDirInc`/`tarDirExc`/`tarPack`) may also be a dictionary
  `{path: str|path, compress?: bool}`, where `compress` overrides the extension
  inference in either direction.
  This is useful for destinations without a meaningful extension,
  e.g. `redo`'s `$3` temp files: `` `src` { "path": @dest, "compress": true } tarDirExc ``.
- Symlinks are preserved: `tarPack`/`tarDir*` store symlinks as symlink entries,
  and `tarExtract`/`tarExtractEntry` recreate them (rejecting any whose target
  would escape the destination directory). Extraction also refuses to write
  through a symlink that already exists in the destination and points outside
  it. Hard links and device/fifo nodes are rejected with an error.

The extract functions accept an optional `maxBytes` cap (total uncompressed
bytes; `0` = unlimited) to guard against decompression bombs, and packing never
follows a source symlink, so a symlink loop or a link to `/dev/zero` cannot hang
or inflate the archive.

- `tarDirInc`: Create/overwrite a `.tar`/`.tar.gz` from a directory; the archive root contains the directory's contents (no parent folder). `(str | path str | path | {path: str | path, compress?: bool} -- )`
- `tarDirExc`: Create/overwrite a `.tar`/`.tar.gz` that includes the source directory itself at the archive root (entries are prefixed with the directory name). `(str | path str | path | {path: str | path, compress?: bool} -- )`
- `tarPack`: Create/overwrite a `.tar`/`.tar.gz` by packing a list of entries.
  Each entry is either a bare string/path (the file or directory to add,
  keeping its base name and mode) or a dictionary.
  Each dictionary entry requires `path` (the file or directory to add);
  `archivePath` (override the in-archive name) and `mode` are optional.
  `mode` is a Go `os.FileMode`; write it with an octal literal,
  e.g. `0o644` (`rw-r--r--`), `0o755` (`rwxr-xr-x`), `0o600`.
  If `mode` is omitted, the entry keeps the source file's own mode.
  Type: `([str | path | {path: str | path, archivePath?: str | path, mode?: int}] str | path | {path: str | path, compress?: bool} -- )`
- `tarList`: List archive entries as dictionaries with keys: `name` (string, forward-slash paths, directories end with `/`), `compressedSize` and `uncompressedSize` (int bytes; equal, since tar has no per-entry compressed size), `isDir` (bool), `perm` (int POSIX permission bits), `executable` (bool), `modified` (datetime from the archive entry), `type` (`"file"`/`"dir"`/`"symlink"`), and `linkTarget` (symlink target, empty otherwise). `(path -- [dict])`
- `tarExtract`: Extract an entire archive. Options dict is required; defaults: `overwrite=false`, `skipExisting=false` (mutually exclusive), `stripComponents=0`, `pattern=""` (glob matched before stripping), `preservePermissions=true`, `maxBytes=0` (0 = unlimited; caps the total uncompressed bytes written to guard against decompression bombs). Destination is created if missing. `sanitize=false`: when `true`, entry names are rewritten so they are valid on every operating system, and the result is the same on every OS: each of `< > : " | ? *` and each control character becomes `_`, names are taken to be UTF-8 and each byte that is not valid UTF-8 becomes `_`, each trailing dot or space of a name becomes `_`, and a Windows device name such as `NUL` or `com1.txt` gets a `_` prefix. `pattern` and `stripComponents` see the original names. Two different entries that end up with the same name (compared ignoring case) are an error, even with `overwrite`. A tarball is read once, so the error is raised on reaching the second entry, after earlier entries were written; a file already on disk under the rewritten name follows `overwrite`/`skipExisting` as usual. Symlink targets are rewritten the same way. `(path:tarPath path:destDir dict:options -- )`
- `tarExtractEntry`: Extract a single entry (file or directory subtree) to a destination path. Options dict is required; defaults: `overwrite=false`, `skipExisting=false` (mutually exclusive), `preservePermissions=true`, `mkdirs=true`, `maxBytes=0` (0 = unlimited uncompressed-byte cap), `sanitize=false` (as for `tarExtract`; applies to the names below an extracted directory, not to `dest`). `(path:tarPath str:entry path:dest dict:options -- )`
- `tarRead`: Read an entry's bytes directly onto the stack without writing to disk. Returns `none` when the entry does not exist. `(path:tarPath str:entry -- Maybe[binary])`

## Variables

You can store to several variables in one go by separating the store tokens with commas.
Values are consumed from the stack for each store.
A trailing comma after the last store is a parse error, since commas also separate `match` arms.
When storing with the comma separated list, make sure you understand the ordering!

```mshell
# Storing
10 my_var!
# Retrieving
@my_var

# Storing multiple values at once. Note the order!
1 2 3 a!, b!, c!  # a is 1, b is 2, c is 3.
@a @b @c
```


## Object Types

The current object types supported by `mshell` are:

1. Literal
2. Bool
3. Quotation
4. List
5. String
6. Pipe
7. Integer
8. Path
9. Date/Times
10. Dictionary
11. Maybe
12. Enum values
13. Rune

## LLM Notes

- `mshell` is concatenative and stack-based: words run left-to-right, consuming values from the stack and pushing results.
- External commands are lists of strings; execute them with `;` (always continue), `!` (stop on non-zero), or `?` (push exit code).
- Comments use `#` and run to the end of the line.
- Paths are backticked literals with no escaping; use string interpolation with `toPath` when you need escapes.
- Quotations are `(...)` blocks; execute a quotation with `x`.
