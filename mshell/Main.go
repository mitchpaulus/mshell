package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	// "bufio"
	"golang.org/x/term"
	"slices"
	"strings"
	"sync/atomic"
	// "runtime/pprof"
	// "runtime/trace"
	"runtime"
	// "time"
	// "unicode"
	// "sort"
	"strconv"
	// "runtime/debug"
	"crypto/sha256"
	"encoding/binary"
	"github.com/cespare/xxhash"
	"github.com/mitchpaulus/mshell/doc"
	"github.com/mitchpaulus/mshell/lib"
	"html"
	"path/filepath"
	"time"
	"unicode/utf8"
	"github.com/rivo/uniseg"
)

type CliCommand int

const (
	CLILEX CliCommand = iota
	CLIPARSE
	CLIEXECUTE
	CLIHTML
)

const mshellVersion = "v0.14.0"
const tabCompletionColumnLimit = 10

var tempFiles []string

func parseMShellInput(input string, inputFile *TokenFile) (*MShellFile, error) {
	lexer := NewLexer(input, inputFile)
	parser := MShellParser{lexer: lexer}
	return parser.ParseFile()
}

// stdLibTokenFile is the file of every token of the standard library,
// which is built into the binary (lib/std.go). Its Path is the name the
// standard library has in error messages and call stacks: no file has it.
var stdLibTokenFile = &TokenFile{"<built-in std.msh>"}

// parseStdLib parses the built-in standard library.
func parseStdLib() (*MShellFile, error) {
	file, err := parseMShellInput(lib.Std, stdLibTokenFile)
	if err != nil {
		return nil, fmt.Errorf("error parsing the built-in standard library: %w", err)
	}
	return file, nil
}

type startupFileSpec struct {
	path        string
	description string
	envVar      string
	required    bool
}

type startupLoadOptions struct {
	version            string
	allowEnvOverrides  bool
	requireInit        bool
	// script is the path of the file being run or checked, or "". When it
	// is the init file, that file is the program, and it is not also
	// loaded as a startup file (startupFilesBefore).
	script string
	// stdLibSource is the file --is-std-lib names, or "": the file the
	// built-in standard library is built from (lib/std.msh). When script
	// is that file, it is the program, and no startup file is loaded: the
	// built-in standard library has the same definitions, and the init
	// file uses them.
	stdLibSource string
	// checkOnly says the startup files' top-level code is checked but not
	// run (--type-check-only).
	checkOnly bool
}

func getStartupConfigDir() (string, error) {
	if runtime.GOOS == "windows" {
		localAppData, ok := os.LookupEnv("LOCALAPPDATA")
		if !ok || strings.TrimSpace(localAppData) == "" {
			return "", fmt.Errorf("LOCALAPPDATA is not set")
		}
		return filepath.Join(localAppData, "msh"), nil
	}

	xdgConfigHome, ok := os.LookupEnv("XDG_CONFIG_HOME")
	if ok && strings.TrimSpace(xdgConfigHome) != "" {
		return filepath.Join(xdgConfigHome, "msh"), nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(homeDir, ".config", "msh"), nil
}

// getInitPath is where the init file for version is, when MSHINIT does not
// name another.
func getInitPath(version string) (string, error) {
	if version == "" {
		return "", fmt.Errorf("startup version is empty")
	}

	configDir, err := getStartupConfigDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(configDir, version, "init.msh"), nil
}

func getInitFileSpec(options startupLoadOptions) (startupFileSpec, error) {
	initPath, err := getInitPath(options.version)
	if err != nil {
		return startupFileSpec{}, err
	}

	initSpec := startupFileSpec{
		path:        initPath,
		description: fmt.Sprintf("user init file for %s", options.version),
		required:    options.requireInit,
	}

	if options.allowEnvOverrides {
		if envPath, ok := os.LookupEnv("MSHINIT"); ok && strings.TrimSpace(envPath) != "" {
			initSpec.path = envPath
			initSpec.description = "user init file from MSHINIT"
			initSpec.envVar = "MSHINIT"
			initSpec.required = true
		}
	}

	return initSpec, nil
}

// readInitFile reads and parses the init file, and registers its
// definitions and declarations. Its top-level code is not run.
func readInitFile(spec startupFileSpec, state *EvalState, definitions *[]MShellDefinition) (*MShellFile, error) {
	sourceBytes, err := os.ReadFile(spec.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s not found at %s: %w", spec.description, spec.path, err)
		}
		return nil, fmt.Errorf("error reading %s at %s: %w", spec.description, spec.path, err)
	}

	parsedFile, err := parseMShellInput(string(sourceBytes), &TokenFile{spec.path})
	if err != nil {
		return nil, fmt.Errorf("error parsing %s at %s: %w", spec.description, spec.path, err)
	}

	if err := registerStartupFile(parsedFile, state, definitions); err != nil {
		return nil, fmt.Errorf("error loading %s at %s: %s", spec.description, spec.path, strings.TrimSpace(err.Error()))
	}
	return parsedFile, nil
}

// registerStartupFile registers a parsed startup file's definitions and
// declarations. Its top-level code is not run.
func registerStartupFile(file *MShellFile, state *EvalState, definitions *[]MShellDefinition) error {
	// Definitions first: a failed enum registration then records nothing.
	if err := state.CheckDefinitionNames(*definitions, file.Definitions); err != nil {
		return err
	}
	if err := state.RegisterDeclarations(file.Items, append(slices.Clone(*definitions), file.Definitions...)); err != nil {
		return err
	}
	*definitions = append(*definitions, file.Definitions...)
	state.AddCompletionDefinitions(file.Definitions)
	state.StartupDecls = append(state.StartupDecls, declarationItems(file.Items)...)
	return nil
}

// runStartupFile runs a startup file's top-level code.
func runStartupFile(file *MShellFile, path string, description string, stack *MShellStack, context ExecuteContext, state *EvalState, definitions []MShellDefinition) error {
	if len(file.Items) == 0 {
		return nil
	}
	callStackItem := CallStackItem{
		MShellParseItem: file.Items[0],
		Name:            path,
		CallStackType:   CALLSTACKFILE,
	}
	result := state.Evaluate(file.Items, stack, context, definitions, callStackItem)
	if !result.Success {
		return fmt.Errorf("error evaluating %s at %s", description, path)
	}
	return nil
}

// startupTopLevel is a startup file's top-level code, as a line for the
// type checker's session: its declarations are already in the base.
func startupTopLevel(file *MShellFile) *MShellFile {
	top := &MShellFile{}
	for _, item := range file.Items {
		switch item.(type) {
		case *MShellTypeDecl, *MShellEnumDecl:
		default:
			top.Items = append(top.Items, item)
		}
	}
	return top
}

// checkStartupTopLevel checks a startup file's top-level code as the next
// line of the startup session, and says whether it may run. A top level
// that does not check is not run, as a line in the interactive shell is
// not; its errors, naming the file, are kept in state.StartupTypeErrors.
func checkStartupTopLevel(file *MShellFile, path string, state *EvalState) bool {
	top := startupTopLevel(file)
	if len(top.Items) == 0 {
		return true
	}
	session := state.StartupSession
	diags, ok := session.Check(top)
	if ok {
		session.Commit()
		return true
	}
	for _, e := range diags {
		if e.Severity == SeverityError {
			e.Pos = withFile(e.Pos, &TokenFile{path})
			state.StartupTypeErrors = append(state.StartupTypeErrors, formatStartupError(e, session.Arena(), session.Names()))
		}
	}
	session.Abort()
	return false
}

func clearStartupOverrideEnv(state *EvalState) error {
	return state.EnvironmentHistory().Unset("MSHINIT", "msh startup")
}

func envWithoutStartupOverrides() []string {
	filteredEnv := make([]string, 0, len(os.Environ()))
	for _, envVar := range os.Environ() {
		if strings.HasPrefix(envVar, "MSHINIT=") {
			continue
		}
		filteredEnv = append(filteredEnv, envVar)
	}
	return filteredEnv
}

// startupLoadError wraps a failure to load the init file with the spec that
// was being loaded, so callers can build a rich diagnostic describing the
// lookup process.
type startupLoadError struct {
	spec    startupFileSpec
	options startupLoadOptions
	cause   error
}

func (e *startupLoadError) Error() string { return e.cause.Error() }
func (e *startupLoadError) Unwrap() error { return e.cause }

// loadStartupDefinitions loads the built-in standard library and then the
// user's init file.
func loadStartupDefinitions(options startupLoadOptions, stack *MShellStack, context ExecuteContext, state *EvalState) ([]MShellDefinition, error) {
	initSpec, err := getInitFileSpec(options)
	if err != nil {
		return nil, err
	}
	initError := func(err error) error {
		return &startupLoadError{spec: initSpec, options: options, cause: err}
	}

	// Every startup file's definitions and declarations are registered
	// before any top-level code runs, so the code sees the same names the
	// type checker does.
	definitions := make([]MShellDefinition, 0)
	n := startupFilesBefore(options.script, options.stdLibSource, initSpec.path)
	var stdlibFile, initFile *MShellFile
	if n >= 1 {
		file, err := parseStdLib()
		if err != nil {
			return nil, err
		}
		if err := registerStartupFile(file, state, &definitions); err != nil {
			return nil, fmt.Errorf("error loading the built-in standard library: %s", strings.TrimSpace(err.Error()))
		}
		stdlibFile = file
	}
	if n >= 2 {
		file, err := readInitFile(initSpec, state, &definitions)
		if err != nil && (initSpec.required || !errors.Is(err, os.ErrNotExist)) {
			return nil, initError(err)
		}
		initFile = file
	}

	// The top-level code of each file is checked as a line of the
	// session the script or the interactive shell continues, and runs only
	// if it checks (ai/startup-checking.md).
	state.StartupBase = NewCoreBase(definitions, state.StartupDecls)
	state.StartupSession = state.StartupBase.NewSession(0)
	stdlibName := stdLibTokenFile.Path
	if stdlibFile != nil && checkStartupTopLevel(stdlibFile, stdlibName, state) && !options.checkOnly {
		if err := runStartupFile(stdlibFile, stdlibName, "standard library", stack, context, state, definitions); err != nil {
			return nil, err
		}
	}
	if initFile != nil && checkStartupTopLevel(initFile, initSpec.path, state) && !options.checkOnly {
		if err := runStartupFile(initFile, initSpec.path, initSpec.description, stack, context, state, definitions); err != nil {
			return nil, initError(err)
		}
	}
	return definitions, nil
}

// startupFilesBefore is how many of the startup files, in the order they
// load, come before script: all of them, unless script is one of them.
// Then that file is the program being run or checked, and loading it as a
// startup file too would define everything in it twice; the files after it
// may use it, so they are left out as well.
func startupFilesBefore(script string, paths ...string) int {
	if script == "" {
		return len(paths)
	}
	info, err := os.Stat(script)
	if err != nil {
		return len(paths)
	}
	for i, p := range paths {
		if pi, err := os.Stat(p); err == nil && os.SameFile(info, pi) {
			return i
		}
	}
	return len(paths)
}

// formatStartupErrorMessage builds a multi-line explanation of how msh searches
// for the init file and where the lookup failed, so users can understand
// what to do next without having to read the source.
//
// inputFilePath is the script being run (empty if reading stdin or -c input).
// fileVersion is the value of any `VER "x.y.z"` directive in that script, or "".
// verLine/verCol are the location of the VER token (1-based); ignored when fileVersion is "".
func formatStartupErrorMessage(err error, inputFilePath, fileVersion string, verLine, verCol int) string {
	var sle *startupLoadError
	if !errors.As(err, &sle) {
		return fmt.Sprintf("Error loading startup files: %s", err)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Error loading startup files: %s\n", sle.cause)
	b.WriteString("\n")

	src := inputFilePath
	if src == "" {
		src = "<stdin or -c input>"
	}
	fmt.Fprintf(&b, "While loading startup files for: %s\n", src)

	if fileVersion != "" {
		loc := ""
		if verLine > 0 {
			loc = fmt.Sprintf(" at line %d, column %d", verLine, verCol)
			if inputFilePath != "" {
				loc = fmt.Sprintf(" at %s:%d:%d", inputFilePath, verLine, verCol)
			}
		}
		fmt.Fprintf(&b, "Version pinned by `VER \"%s\"` directive%s; running msh (%s) matches, so the MSHINIT environment variable override is ignored.\n", fileVersion, loc, mshellVersion)
	} else {
		fmt.Fprintf(&b, "Version not pinned in the script; using the current msh version %s. The MSHINIT environment variable override is honored.\n", mshellVersion)
	}

	initPath, pathErr := getInitPath(sle.options.version)
	envInit, envInitSet := os.LookupEnv("MSHINIT")

	b.WriteString("\nInit file (init.msh) lookup order:\n")
	if sle.options.allowEnvOverrides {
		if envInitSet && strings.TrimSpace(envInit) != "" {
			fmt.Fprintf(&b, "  1. MSHINIT env var = %q  (used)\n", envInit)
		} else {
			fmt.Fprintf(&b, "  1. MSHINIT env var (not set)\n")
		}
	} else {
		envDisplay := "(not set)"
		if envInitSet {
			envDisplay = fmt.Sprintf("= %q", envInit)
		}
		fmt.Fprintf(&b, "  1. MSHINIT env var %s  (ignored: version pinned)\n", envDisplay)
	}
	if pathErr != nil {
		fmt.Fprintf(&b, "  2. Standard location: <unavailable: %s>\n", pathErr)
	} else {
		fmt.Fprintf(&b, "  2. Standard location: %s\n", initPath)
	}
	if sle.options.requireInit {
		b.WriteString("  (init file is required because the script pinned a version)\n")
	} else {
		b.WriteString("  (init file is optional; missing init is not an error when no version is pinned)\n")
	}

	b.WriteString("\nThe standard location is derived from:\n")
	if runtime.GOOS == "windows" {
		b.WriteString("  - config dir: %LOCALAPPDATA%\\msh\\<version>\\init.msh\n")
	} else {
		b.WriteString("  - config dir: $XDG_CONFIG_HOME/msh/<version>/init.msh, falling back to $HOME/.config/msh/<version>/init.msh\n")
	}
	if configDir, err := getStartupConfigDir(); err == nil {
		fmt.Fprintf(&b, "  - resolved config dir: %s\n", configDir)
	}

	fmt.Fprintf(&b, "\nWhat failed: loading the init file from %s\n", sle.spec.path)

	b.WriteString("\nTo resolve:\n")
	if errors.Is(sle.cause, os.ErrNotExist) {
		if pathErr == nil {
			fmt.Fprintf(&b, "  - Create an init.msh at %s\n", initPath)
		} else {
			fmt.Fprintf(&b, "  - Create an init.msh at the standard location (could not resolve: %s)\n", pathErr)
		}
		if sle.options.allowEnvOverrides {
			b.WriteString("  - Or set MSHINIT to point at an existing init.msh file\n")
		}
		if sle.options.requireInit {
			b.WriteString("  - Or remove the VER directive from the script if you don't need a versioned init\n")
		}
	} else {
		b.WriteString("  - Fix the underlying error reported above (parse/eval/permissions) at the indicated path\n")
	}

	return b.String()
}

func main() {
	// Enable profiling
	// runtime.SetCPUProfileRate(1000)
	// f, err := os.Create("mshell.prof")
	// if err != nil {
	// fmt.Println(err)
	// os.Exit(1)
	// return
	// }
	// pprof.StartCPUProfile(f)
	// defer pprof.StopCPUProfile()

	// Enable tracing
	// f, err := os.Create("mshell.trace")
	// if err != nil {
	// fmt.Println(err)
	// os.Exit(1)
	// return
	// }

	// trace.Start(f)
	// defer trace.Stop()

	defer cleanupTempFiles()
	var err error

	if len(os.Args) >= 2 && os.Args[1] == "lsp" {
		if runErr := RunLSP(os.Stdin, os.Stdout); runErr != nil {
			if runErr == errExitBeforeShutdown {
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "LSP error: %v\n", runErr)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "bin" {
		os.Exit(runBinCommand(os.Args[2:]))
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "completions" {
		os.Exit(runCompletionsCommand(os.Args[2:]))
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "edit" {
		os.Exit(runEditCommand(os.Args[2:]))
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "keys" {
		os.Exit(runKeysCommand(os.Args[2:]))
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "agent-help" {
		os.Exit(runAgentHelpCommand(os.Args[2:]))
		return
	}

	if len(os.Args) == 3 && os.Args[1] == hubArgument {
		os.Exit(RunFileManagerHub(os.Args[2]))
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "fm" {
		startDir := ""
		if len(os.Args) >= 3 {
			startDir = os.Args[2]
		}
		os.Exit(RunFileManager(startDir))
		return
	}

	command := CLIEXECUTE

	// printLex := false
	// printParse := false

	i := 1

	input := ""
	inputSet := false
	positionalArgs := []string{}
	var inputFile *TokenFile
	inputFile = nil
	inputFilePath := ""
	// A script is type checked, and runs only if it checks (plan question
	// 26). --check-types is accepted and changes nothing.
	typeCheckOnly := false
	inputFromStdin := false
	// --debug opens the interactive debug log. It is for development, so
	// it is left out of --help and the completions.
	debugLog := false
	// --is-std-lib FILE says FILE is the file the built-in standard library
	// is built from, so that it can be run or checked as the program:
	// msh --is-std-lib lib/std.msh --type-check-only lib/std.msh. It is for
	// development, so it is left out of --help and the completions.
	stdLibSource := ""

	if len(os.Args) == 1 {
		// Enter interactive mode

	}

	for i < len(os.Args) {
		arg := os.Args[i]
		i++
		if arg == "--lex" {
			command = CLILEX
			// printLex = true
		} else if arg == "--check-types" {
			// Checking is the default; kept so existing command lines work.
		} else if arg == "--type-check-only" {
			typeCheckOnly = true
		} else if arg == "--parse" {
			command = CLIPARSE
			// printParse = true
		} else if arg == "--html" {
			command = CLIHTML
		} else if arg == "-h" || arg == "--help" {
			fmt.Println("Usage: mshell [OPTION].. FILE [ARG]..")
			fmt.Println("Usage: mshell [OPTION].. < FILE")
			fmt.Println("Usage: mshell [OPTION].. -c INPUT [ARG]..")
			fmt.Println("Usage: mshell [OPTION].. - [ARG].. < FILE")
			fmt.Println("Usage: msh bin <command>")
			fmt.Println("Usage: msh edit <target>")
			fmt.Println("Usage: msh completions <shell>")
			fmt.Println("Usage: msh lsp")
			fmt.Println("Usage: msh fm")
			fmt.Println("Usage: msh keys")
			fmt.Println("Usage: msh agent-help")
			fmt.Println("")
			fmt.Println("Options:")
			fmt.Println("  --html       Render the input as HTML")
			fmt.Println("  --lex        Print the tokens lexed from the input")
			fmt.Println("  --parse      Print the parsed Abstract Syntax Tree as JSON")
			fmt.Println("  --type-check-only Type check the input and exit without running it")
			// fmt.Println("  --typecheck  Type check the input and report any errors") Ignore this for now.
			fmt.Println("  --version    Print version information and exit")
			fmt.Println("  -c INPUT     Execute INPUT as the program, before positional args")
			fmt.Println("  -            Read the program from standard input, before positional args")
			fmt.Println("  -h, --help   Print this help message")
			fmt.Println("  bin          Manage msh_bins.txt entries")
			fmt.Println("  edit         Edit common msh files")
			fmt.Println("  completions  Print shell completion script")
			fmt.Println("  fm           Open the built-in file manager")
			fmt.Println("  keys         Show each key pressed as a key binding writes it")
			fmt.Println("  agent-help   Print the language reference written for AI agents")
			os.Exit(0)
			return
		} else if arg == "--version" {
			fmt.Fprintln(os.Stdout, mshellVersion)
			os.Exit(0)
		} else if arg == "--debug" {
			debugLog = true
		} else if arg == "--is-std-lib" {
			if i >= len(os.Args) {
				fmt.Println("Error: --is-std-lib requires an argument")
				os.Exit(1)
				return
			}
			stdLibSource = os.Args[i]
			i++
		} else if arg == "--check-terminal" {
			os.Exit(runTerminalCheck())
		} else if arg == "-c" {
			if i >= len(os.Args) {
				fmt.Println("Error: -c requires an argument")
				os.Exit(1)
				return
			}

			input = os.Args[i]
			inputSet = true
			positionalArgs = append(positionalArgs, os.Args[i:]...)
			break
		} else if arg == "-" {
			inputBytes, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Println(err)
				os.Exit(1)
				return
			}
			input = string(inputBytes)
			inputSet = true
			inputFromStdin = true
			positionalArgs = append(positionalArgs, os.Args[i:]...)
			break
		} else {
			inputSet = true
			inputFilePath = arg
			inputFile = &TokenFile{arg}
			inputBytes, err := os.ReadFile(arg)
			if err != nil {
				fmt.Println(err)
				os.Exit(1)
				return
			}
			input = string(inputBytes)
			// If there are more arguments, add them to positionalArgs.
			positionalArgs = append(positionalArgs, os.Args[i:]...)
			break
		}
	}

	// The Windows stdOutFd is not 0. Seen stuff like 124.
	stdOutFd := int(os.Stdout.Fd())

	// isTerminal := term.IsTerminal(fd)
	// fmt.Fprintf(os.Stdout, "Is terminal: %t %d\n", isTerminal, fd)
	if command == CLIHTML {
		if !inputSet {
			inputBytes, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Println(err)
				// Set exit code to 1
				os.Exit(1)
				return
			}
			input = string(inputBytes)
		}

		html := HtmlFromInput(input)
		fmt.Fprintf(os.Stdout, "%s", html)
		return
	}

	if !inputSet && term.IsTerminal(stdOutFd) && term.IsTerminal(int(os.Stdin.Fd())) {
		// fmt.Fprintf(os.Stdout, "Got here\n")
		numCols, numRows, err := term.GetSize(stdOutFd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting terminal size: %s\n", err)
			os.Exit(1)
		}

		var f *os.File
		if debugLog {
			f, err = openDebugLog()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error opening debug log: %s\n", err)
				os.Exit(1)
				return
			}
			defer f.Close()
		}

		callStack := make(CallStack, 0, 10)

		stdInFd := int(os.Stdin.Fd())
		termState := TermState{
			stdInFd:        stdInFd,
			numRows:        numRows,
			numCols:        numCols,
			resizeReflow:   os.Getenv("MSHREFLOW") != "0",
			currentCommand: "",
			index:          0,
			readBuffer:     make([]byte, 1024),
			homeDir:        os.Getenv("HOME"),

			tabCompletions0:    make([]string, 0, 10),
			tabCompletions1:    make([]string, 0, 10),
			currentTabComplete: 0,
			tabCycleActive:     false,
			tabCycleIndex:      -1,
			tabCycleMatches:    make([]string, 0, 10),

			stack: make(MShellStack, 0),
			lastLineOk: true,

			context: ExecuteContext{
				StandardInput:  nil, // These should be nil as that represents using a "default", not os.Stdin/os.Stdout
				StandardOutput: nil,
				Variables:      map[string]MShellObject{},
				Pbm:            NewPathBinManager(),
			},

			callStack: callStack,
			f:         f,
			logInstanceID: newLogInstanceID(),
			evalState: EvalState{
				PositionalArgs: make([]string, 0),
				LoopDepth:      0,
				StopOnError:    false,
				CallStack:      callStack,
			},
			initCallStackItem: CallStackItem{
				MShellParseItem: nil,
				Name:            "main",
				CallStackType:   CALLSTACKFILE,
			},
		}
		termState.evalState.EnvironmentHistory()

		PrebuildCoreBuiltins()
		err = termState.InteractiveMode()
		if err != nil {
			fmt.Fprint(os.Stderr, err.Error())
			os.Exit(1)
		} else {
			os.Exit(0)
		}

		return
	}

	if command == CLIEXECUTE {
		// Every script is checked; the table is built while it is read and
		// the startup files load.
		PrebuildCoreBuiltins()
	}

	if !inputSet {
		inputBytes, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Println(err)
			// Set exit code to 1
			os.Exit(1)
			return
		}
		input = string(inputBytes)
	}

	if command == CLILEX {
		l := NewLexer(input, inputFile)
		tokens, _ := l.Tokenize()
		fmt.Println("Tokens:")
		for _, t := range tokens {
			//                 Console.Write($"{t.Line}:{t.Column}:{t.TokenType} {t.RawText}\n");
			fmt.Printf("%d:%d:%s %s\n", t.Line, t.Column, t.Type, t.Lexeme)
		}
		return
	}

	sourceName := "stdin"
	if inputFilePath != "" {
		sourceName = inputFilePath
	} else if inputFile != nil {
		sourceName = inputFile.Path
	} else if inputSet && !inputFromStdin {
		sourceName = "-c input"
	}
	if inputFile == nil {
		inputFile = &TokenFile{sourceName}
	}

	file, err := parseMShellInput(input, inputFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing file %s: %s\n", sourceName, err)
		os.Exit(1)
		return
	}

	if command == CLIPARSE {
		fmt.Println(file.ToJson())
		return
	}

	effectiveVersion := mshellVersion
	allowStartupEnvOverrides := true
	requireVersionedInit := false
	if file.Version != "" {
		effectiveVersion = file.Version
		allowStartupEnvOverrides = false
		requireVersionedInit = true
	}

	if file.Version != "" && file.Version != mshellVersion && inputFilePath != "" {
		altName := "msh-" + file.Version
		altExe, lookErr := exec.LookPath(altName)
		if lookErr != nil {
			fmt.Fprintf(os.Stderr, "Script requires msh %s (current: %s); could not find %s on PATH\n", file.Version, mshellVersion, altName)
			os.Exit(1)
			return
		}
		cmd := exec.Command(altExe, os.Args[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Env = envWithoutStartupOverrides()
		runErr := cmd.Run()
		if runErr != nil {
			if exitErr, ok := runErr.(*exec.ExitError); ok {
				os.Exit(exitErr.ExitCode())
			}
			os.Exit(1)
		}
		os.Exit(0)
	}

	var callStack CallStack
	callStack = make([]CallStackItem, 0, 10)

	state := EvalState{
		PositionalArgs: positionalArgs,
		LoopDepth:      0,
		CallStack:      callStack,
	}
	state.EnvironmentHistory()

	if file.Version != "" {
		if err := clearStartupOverrideEnv(&state); err != nil {
			fmt.Fprintf(os.Stderr, "Error clearing startup override environment variables: %s\n", err)
			os.Exit(1)
			return
		}
	}

	var stack MShellStack
	stack = []MShellObject{}
	context := ExecuteContext{
		StandardInput:  nil,
		StandardOutput: nil,
		Variables:      map[string]MShellObject{},
		Pbm:            NewPathBinManager(),
	}

	var allDefinitions []MShellDefinition

	startupDefinitions, err := loadStartupDefinitions(startupLoadOptions{
		version:           effectiveVersion,
		allowEnvOverrides: allowStartupEnvOverrides,
		requireInit:       requireVersionedInit,
		script:            inputFilePath,
		stdLibSource:      stdLibSource,
		checkOnly:         typeCheckOnly,
	}, &stack, context, &state)
	if err != nil {
		fmt.Fprintln(os.Stderr, formatStartupErrorMessage(err, inputFilePath, file.Version, file.VersionLine, file.VersionCol))
		os.Exit(1)
		return
	}
	if err := state.CheckDefinitionNames(startupDefinitions, file.Definitions); err != nil {
		fmt.Fprint(os.Stderr, err.Error())
		os.Exit(1)
	}
	if err := state.RegisterDeclarations(file.Items, append(slices.Clone(startupDefinitions), file.Definitions...)); err != nil {
		fmt.Fprint(os.Stderr, err.Error())
		os.Exit(1)
	}
	allDefinitions = append(allDefinitions, startupDefinitions...)
	allDefinitions = append(allDefinitions, file.Definitions...)
	state.AddCompletionDefinitions(file.Definitions)

	// The program runs only if it type checks, as the next line of the
	// session the startup files' top-level code was checked in: it starts
	// from the stack and variables they left (ai/startup-checking.md).
	base, session := state.StartupBase, state.StartupSession
	if defErrs := base.DefinitionErrors(); len(defErrs) > 0 {
		fmt.Fprintln(os.Stderr, "Warning: type errors in the startup files; code that calls a definition with one is refused:")
		for _, e := range defErrs {
			fmt.Fprintln(os.Stderr, e)
		}
	}
	ok := true
	if len(state.StartupTypeErrors) > 0 {
		// The startup code that does not check did not run, so the script
		// does not either.
		fmt.Fprintln(os.Stderr, "Type errors in the startup files' top-level code, which was not run:")
		for _, e := range state.StartupTypeErrors {
			fmt.Fprintln(os.Stderr, e)
		}
		ok = false
	}
	diags, _ := session.Check(file)
	errs, scriptOk := base.formatCheck(diags, session.Arena(), session.Names())
	for _, e := range errs {
		fmt.Fprintln(os.Stderr, e)
	}
	ok = ok && scriptOk
	if typeCheckOnly {
		if ok {
			os.Exit(0)
		}
		os.Exit(1)
	}
	if !ok {
		os.Exit(1)
	}

	if len(file.Items) == 0 {
		os.Exit(0)
	}

	callStackItem := CallStackItem{
		MShellParseItem: nil,
		Name:            "main",
		CallStackType:   CALLSTACKFILE,
	}

	result := state.Evaluate(file.Items, &stack, context, allDefinitions, callStackItem)

	if !result.Success {
		if result.ExitCode != 0 {
			os.Exit(toProcessExitStatus(result.ExitCode))
		} else {
			os.Exit(1)
		}
	}
}

// toProcessExitStatus maps an internal exit code to a valid 0-255 process exit
// status for msh itself. The negative start-failure/signal codes used on the
// mshell data stack would wrap mod 256 if passed to os.Exit directly, so at this
// boundary we translate them to POSIX-conventional statuses (the precise reason
// remains available on the stack via the '?' operator).
func toProcessExitStatus(code int) int {
	switch {
	case code >= 0:
		return code
	case code >= -192 && code <= -129:
		return -code // killed by signal N -> 128 + N
	case code == ExitNotFoundOnPath:
		return 127 // command not found
	default:
		return 126 // any other start failure
	}
}

type TermState struct {
	stdInFd        int
	numRows        int // Number of rows in the terminal
	numCols        int // Number of columns in the terminal
	promptRow      int // Row where the prompt ends, 1-based
	numPromptLines int // Number of lines the prompt takes up
	promptText     SourceText // Text of the prompt on screen, repainted after a resize.
	promptStyles   []promptStyle // Escape sequences within promptText.
	// userPromptRender is what the setPrompt quote last returned; the next
	// prompt is rendered into its memory.
	userPromptRender promptRender
	promptAtoms    []DisplayAtom // Memory paintPrompt lays promptText out in, kept for the next prompt.
	promptRows     []LayoutRow
	// promptProblem is the last error the prompt quote gave, printed once.
	promptProblem string
	// rightPrompt is what the setRightPrompt quote returned for this prompt.
	// Its lines go with the prompt's lines, counted from the top. The line
	// beside the prompt's last line is painted at the right edge of the
	// command's row while the command is one row and leaves a blank cell
	// before it. The lines above it are painted once, with the prompt.
	rightPrompt      promptRender
	rightPromptAtoms []DisplayAtom    // rightPrompt.Text with widths resolved, set by paintPrompt.
	rightPromptWidth Cells            // Cells the right prompt's line on the command's row takes, with any blank cells kept after it; 0 when there is none.
	rightPromptPaint []byte           // The bytes that paint that line from its first cell, set by paintPrompt.
	rightPromptRows  []rightPromptRow // The lines painted on prompt rows above the command's row, set by paintPrompt.
	// rightPromptProblem is the last error the right prompt quote gave, printed once.
	rightPromptProblem string
	// abbrProblem is the last error an abbreviation's quote gave, and
	// abbrMessage the one shown below the command line until the next key
	// (Abbr.go).
	abbrProblem string
	abbrMessage string
	// keys is what the key resolver keeps between keys, and abbrCursor
	// where an abbreviation the running program expanded put its cursor
	// marker (Bindings.go).
	keys       keyResolver[editSnapshot, editMode, *bindingEntry]
	abbrCursor abbrExpansion
	// lineArena holds the command line's strings, and lineTokens its
	// tokens, lexed once per edit (CommandBuffers.go).
	lineArena  lineArena
	lineTokens lineTokens
	// What the prompt quote is told about the last line that was not empty
	// (Prompt.go): whether it ran without an error, the exit code of the
	// last process it ran, and how long it took.
	lastLineOk       bool
	lastLineExit     int
	lastLineExitSet  bool
	lastLineDuration time.Duration
	lineStart        time.Time
	lineRan          bool
	// cursorShapeSet is whether the shell set the cursor shape, and owes
	// the terminal a reset before a command runs.
	cursorShapeSet bool
	// Whether the terminal rejoins autowrapped rows on resize. Default true;
	// MSHREFLOW=0 for terminals like xterm that keep the old rows.
	resizeReflow   bool
	currentCommand SourceText
	index          ByteOffset // Source byte offset at a grapheme boundary.
	readBuffer     []byte
	oldState       term.State
	homeDir        string
	l              *Lexer
	p              *MShellParser
	historyIndex   int
	f              *os.File // The debug log, nil unless --debug was given.
	logInstanceID  string
	// tokenChan chan TerminalToken
	stdInState *StdinReaderState
	bracketedPasteEnabled bool
	// kittyKeys is whether the terminal has the kitty keyboard protocol,
	// and kittyKeysPushed whether its flags are pushed now (TerminalMode.go).
	kittyKeys       bool
	kittyKeysPushed bool

	previousHistory []HistoryItem // Previous history items loaded from file

	historyComplete SourceText // Completed history search for current command
	completeHistory bool

	renderBuffer []byte // Buffer for rendering the current command

	tabCompletions0    []string // Tab completions for the current command
	tabCompletions1    []string // Tab completions for the current command
	currentTabComplete int
	completionListing  DirListing // Directory buffers reused across Tab presses.
	tabCycleActive     bool
	tabCycleIndex      int
	tabCycleStart      ByteOffset
	tabCycleEnd        ByteOffset
	tabCycleSource SourceText
	tabCycleTokenType  TokenType
	tabCycleAllFiles   bool
	tabCycleMatches    []string
	// tabCycleQuoteWords[i] is quotesWords for tabCycleMatches[i].
	tabCycleQuoteWords []bool
	// tabQuoteAllWords is set when the word being completed is not one of
	// a command line's own words: in a list literal, or on a line that is
	// not a command line, a string is always quoted.
	tabQuoteAllWords bool
	// insertTokens is reused by buildCompletionInsert and
	// buildSharedCompletionInsert to lex a match without allocating.
	insertTokens []Token
	lastArgCycleActive bool
	lastArgCycleIndex  int
	lastArgCycleStart  ByteOffset
	lastArgCycleEnd    ByteOffset
	lastArgCycleSource SourceText
	historySearchPrefix string
	historySearchIndex  int
	historySearchActive bool
	historySearchOriginal string

	stack             MShellStack
	context           ExecuteContext
	evalState         EvalState
	callStack         CallStack
	stdLibDefs        []MShellDefinition
	// checker checks each line before it runs; nil when checking is off.
	checker *replChecker
	initCallStackItem CallStackItem
	// pathBinManager IPathBinManager

	// Keyboard tokens that arrived while the terminal was being read for a
	// cursor report (a width probe batch or a prompt position query). They are
	// replayed by readInputToken, in arrival order, before any new stdin is
	// read, so measurement never drops or reorders keystrokes.
	queuedInput []TerminalToken
	// Next queuedInput entry to replay. A frame is only painted when the queue
	// has been fully drained, since queued keys may still edit the command.
	queuedInputIndex int
	// Set when a probe batch produced an invalid observation or failed I/O.
	// While true no further widths are probed for the current command and
	// unknown clusters render as placeholders. Cleared on the next command
	// submission and by the user's width reset (Alt+Shift+R).
	widthProbesBlocked bool
	// Session-wide grapheme cluster -> terminal cell width, populated from
	// committed probe batches. Never expires on its own; the user's width
	// reset clears it after a font change or reattach.
	widthCache WidthCache
	// Remembers whether a candidate string is even worth probing (well formed,
	// under the size limit). Avoids re-segmenting rejected candidates on every
	// frame. Independent of what the terminal actually reports.
	eligibilityCache CandidateEligibilityCache
	// Reusable storage for one in-flight measureWidths transaction: the probe
	// burst bytes, the frozen candidate order, and the staged replies that are
	// committed to widthCache only when every reply validates.
	widthBatch WidthProbeBatch
	// Anchored editing region for the replacement renderer. Valid after
	// printPrompt until the next prompt, screen clear, or resize re-anchor.
	commandRegion ProbeRegion

	// The fields below describe the most recently prepared display frame
	// (see prepareCommandDisplay). They are inputs and outputs of layout,
	// kept on the state so slices are reused across frames. paintCommandDisplay
	// refuses to paint unless they still match the live editor and region.

	// Exact text that was laid out: currentCommand plus any ghost suggestion.
	// Compared against the editor before painting to detect a stale frame.
	displaySource SourceText
	// Value of state.index when the frame was prepared; the layout's cursor
	// position is only valid for this byte offset.
	displayCursor ByteOffset
	// Column where the command text begins (after the prompt) on the first
	// row, as of preparation. Painting checks it against the region.
	displayStartCol Cells
	// Terminal width used for wrapping this frame; a mismatch with the region
	// means a resize happened and the frame must be prepared again.
	displayColumns Cells
	// Segmented clusters of displaySource with resolved widths. Empty for the
	// all-printable-ASCII fast path, which lays out directly from text.
	displayAtoms []DisplayAtom
	// Cluster strings in this frame (command and completion trailer) whose
	// width is not yet in widthCache. Handed to measureWidths as candidates.
	widthMisses []string
	// Wrapped rows plus cursor row/column produced by layout; what the painter
	// actually emits.
	displayLayout LayoutResult
	// Syntax highlighting spans over displaySource, sorted and non-overlapping.
	// Applied while painting; they never affect width or wrapping.
	displayStyles []styleSpan
	// Scratch for the completion-match trailer painted under the command.
	// Trailer rows use only cached widths; their misses are folded into
	// widthMisses so they are measured alongside the command's clusters.
	trailerSource []byte       // Completion matches joined with '\n' for width resolution.
	trailerAtoms  []DisplayAtom // Segmented clusters of trailerSource, or of one trailer row.
	trailerLayout []LayoutRow   // Single-row layout of the trailer line being painted.
	trailerMisses []string      // Unknown cluster widths found in the trailer.
	// Number of bytes at the end of displaySource that are history ghost
	// text rather than the command itself. Zero when no suggestion is shown.
	displaySuggestion int
	// Whether the ghost history suggestion is rendered this frame. False on
	// submission so the command runs and is painted without the suggestion.
	showSuggestion bool
}

type SourceText string
type ByteOffset int
type Cells int
const UnresolvedWidth Cells = -1

type AtomKind int

const (
	AtomAscii AtomKind = iota
	AtomControl
	AtomGrapheme
	AtomPlaceholder
	AtomHardBreak
)

type DisplayAtom struct {
	SourceStart ByteOffset
	SourceEnd ByteOffset
	Width Cells
	RequiredCells Cells // Space needed before painting, including a guard for measured text.
	Kind AtomKind
}

const tabGlyph = "\u25B8"
const placeholderGlyph = "?"

func (a DisplayAtom) displayText(src SourceText) string {
	switch a.Kind {
	case AtomAscii, AtomGrapheme:
		return string(src[a.SourceStart:a.SourceEnd])
	case AtomControl:
		if src[a.SourceStart] == '\t' {
			return tabGlyph
		}
		return controlCaretText(src[a.SourceStart])
	case AtomPlaceholder:
		return placeholderGlyph
	default: // AtomHardBreak
		return ""
	}
}

type WidthCache struct {
	Entries map[string]Cells
	missSeen map[string]bool // Reused resolution scratch; cleared before returning.
}

const maxWidthCacheEntries = 4096
const maxWidthProbes = 256
const maxWidthCandidateBytes = 256

// candidateWidthBound bounds every prefix advance, not just the final width.
func candidateWidthBound(text string) Cells {
	return 2 * Cells(utf8.RuneCountInString(text))
}

// remember accepts a validated measurement of complete display text.
// It returns false for unsupported widths, conflicting entries, or a full cache.
func (cache *WidthCache) remember(text string, width Cells) bool {
	if len(text) == 0 || len(text) > maxWidthCandidateBytes || (width < 1 || width > candidateWidthBound(text)) {
		return false
	}

	if previous, ok := cache.Entries[text]; ok {
		return previous == width
	}

	if len(cache.Entries) >= maxWidthCacheEntries {
		return false
	}

	if cache.Entries == nil {
		cache.Entries = make(map[string]Cells)
	}

	cache.Entries[strings.Clone(text)] = width
	return true
}

var caretText [32]string

func init() {
	for i := range caretText {
		caretText[i] = string([]byte{'^', byte(i) + 0x40})
	}
}

func controlCaretText(b byte) string {
	if b == 0x7f {
		return "^?"
	}
	return caretText[b]
}

func asciiAtom(b byte) (Cells, AtomKind) {
	switch {
	case b >= 0x20 && b <= 0x7e:
		return 1, AtomAscii
	case b == '\t':
		return UnresolvedWidth, AtomControl
	default:
		return 2, AtomControl
	}
}

// asciiAtomsInto atomizes a seven-bit command without segmentation: every byte is its own atom,
// except \r\n, which is one hard break. Reports false and an empty slice when any byte is outside ASCII;
// the caller then takes the general (uniseg) path over the complete buffer. No prefix is retained on failure.
func asciiAtomsInto(dst []DisplayAtom, command SourceText) ([]DisplayAtom, bool) {
	atoms := dst[:0]
	for i := 0; i < len(command); i++ {
		if command[i] >= 0x80 {
			return atoms, false
		}
	}

	for i := 0; i < len(command); i++ {
		b := command[i]
		atom := DisplayAtom{SourceStart: ByteOffset(i), SourceEnd: ByteOffset(i + 1)}
		switch {
		case b == '\n':
			atom.Width = 0
			atom.Kind = AtomHardBreak
		case b == '\r' && i + 1 < len(command) && command[i+1] == '\n':
			atom.Width = 0
			atom.SourceEnd++
			atom.Kind = AtomHardBreak
			i++
		default:
			atom.Width, atom.Kind = asciiAtom(b)
		}
		atom.RequiredCells = atom.Width
		atoms = append(atoms, atom)
	}
	return atoms, true
}

func isAllPrintableAscii(command SourceText) bool {
	for i := 0; i < len(command); i++ {
		if command[i] < 0x20 || command[i] > 0x7e {
			return false
		}
	}
	return true
}

// layoutPrintableAsciiInto requires printable ASCII, columns >= 2,
// 0 <= startCol < columns, and 0 <= cursor <= len(command).
func layoutPrintableAsciiInto(dst []LayoutRow, command SourceText, cursor ByteOffset, startCol Cells, columns Cells) LayoutResult {
	if columns < 2 || startCol < 0 || startCol >= columns {
		panic("layoutPrintableAsciiInto: invalid terminal geometry")
	}
	if cursor < 0 || int(cursor) > len(command) {
		panic("layoutPrintableAsciiInto: cursor outside command")
	}

	rows := dst[:0]
	res := LayoutResult{}
	start := ByteOffset(0)
	col := startCol

	for {
		count := min(len(command)-int(start), int(columns-col))
		end := start + ByteOffset(count)
		final := int(end) == len(command)

		endType := RowEndSoftExact
		if final {
			endType = RowEndFinal
		}

		if cursor >= start && (cursor < end || final) {
			res.CursorRow = RowIndex(len(rows))
			res.CursorCol = col + Cells(cursor-start)
		}

		rows = append(rows, LayoutRow{
			Text:    string(command[start:end]),
			Width:   Cells(count),
			EndType: endType,
		})

		if final {
			res.PendingWrap = col+Cells(count) == columns
			break
		}

		start = end
		col = 0
	}

	res.Rows = rows
	return res
}


func isC1(cluster string) bool {
	return len(cluster) == 2 && cluster[0] == 0xc2 && cluster[1] < 0xa0
}

// segmentAtomsInto atomizes any command by extended grapheme cluster,
// so a combining mark joins its ASCII base. Grapheme widths (and the tab glyph) are
// left unresolved for the width cache to fill before layout.
// Lone invalid bytes and C1 controls become fixed one-cell placeholders; they are never measured or painted raw.
func segmentAtomsInto(dst []DisplayAtom, command SourceText) []DisplayAtom {
	atoms := dst[:0]
	rest := string(command)
	offset := 0
	state := -1
	var cluster string
	for len(rest) > 0 {
		cluster, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
		atom := DisplayAtom{SourceStart: ByteOffset(offset), SourceEnd: ByteOffset(offset + len(cluster))}
		switch {
		case cluster == "\n" || cluster == "\r\n":
			atom.Width, atom.Kind = 0, AtomHardBreak
		case len(cluster) == 1 && cluster[0] < 0x80:
			atom.Width, atom.Kind = asciiAtom(cluster[0])
		case len(cluster) == 1 || isC1(cluster):
			atom.Width, atom.Kind = 1, AtomPlaceholder
		default:
			atom.Width, atom.Kind = UnresolvedWidth, AtomGrapheme
		}
		atom.RequiredCells = atom.Width
		atoms = append(atoms, atom)
		offset += len(cluster)
	}
	return atoms
}

const maxCandidateEligibilityEntries = 4096

type CandidateEligibilityCache struct {
	Entries map[string]bool
}

// allows checks segmentation eligibility, not terminal rendering behavior.
// Cache overflow and oversized candidates conservatively use placeholders.
func (cache *CandidateEligibilityCache) allows(candidate string) bool {
	if len(candidate) == 0 || len(candidate) > maxWidthCandidateBytes {
		return false
	}

	if allowed, found := cache.Entries[candidate]; found {
		return allowed
	}

	if len(cache.Entries) >= maxCandidateEligibilityEntries {
		return false
	}

	rest := "A" + candidate + "A"
	state := -1
	allowed := true

	for _, expected := range [...]string{"A", candidate, "A"} {
		if len(rest) == 0 {
			allowed = false
			break
		}

		var cluster string
		cluster, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
		if cluster != expected {
			allowed = false
			break
		}
	}

	allowed = allowed && len(rest) == 0

	if cache.Entries == nil {
		cache.Entries = make(map[string]bool)
	}
	cache.Entries[strings.Clone(candidate)] = allowed
	return allowed
}

// resolveCachedWidths updates atoms in place and returns distinct cache misses.
// Hard breaks remain zero-width. Uncached display text remains unresolved.
// Re-segment the source before each call, including after a geometry change.
func resolveCachedWidths(dst []string, command SourceText, atoms []DisplayAtom, cache *WidthCache, eligibility *CandidateEligibilityCache, columns Cells) []string {
	clear(dst)
	misses := dst[:0]
	seen := cache.missSeen
	defer func() { clear(cache.missSeen) }()
	limit := min(maxWidthProbes, max(0, maxWidthCacheEntries - len(cache.Entries)))

	for i := range atoms {
		atom := &atoms[i]
		if atom.Width != UnresolvedWidth {
			continue
		}

		text := atom.displayText(command)
		// allows also checks text length
		if !eligibility.allows(text) || columns < 4 || candidateWidthBound(text) >= columns {
			atom.Kind = AtomPlaceholder
			atom.Width = 1
			atom.RequiredCells = 1
			continue
		}

		atom.RequiredCells = candidateWidthBound(text) + 1
		if width, ok := cache.Entries[text]; ok {
			atom.Width = width
			continue
		}

		if len(misses) >= limit {
			continue
		}

		if !seen[text] {
			if seen == nil {
				seen = make(map[string]bool)
				cache.missSeen = seen
			}
			seen[text] = true
			misses = append(misses, text)
		}
	}

	return misses
}

// finishWidthResolution applies newly cached widths and replaces remaining
// unresolved display atoms with placeholders, preserving their source ranges.
// Atoms must first pass resolveCachedWidths for the same terminal geometry.
func finishWidthResolution(command SourceText, atoms []DisplayAtom, cache *WidthCache) {
	for i := range atoms {
		atom := &atoms[i]
		if atom.Width != UnresolvedWidth {
			continue
		}

		text := atom.displayText(command)

		if len(text) > maxWidthCandidateBytes {
			atom.Kind = AtomPlaceholder
			atom.Width = 1
			atom.RequiredCells = 1
			continue
		}

		atom.RequiredCells = candidateWidthBound(text) + 1
		if width, ok := cache.Entries[text]; ok {
			atom.Width = width
		} else {
			atom.Kind = AtomPlaceholder
			atom.Width = 1
			atom.RequiredCells = 1
		}
	}
}

type RowEnd int
type AtomIndex int
type RowIndex int

const (
	RowEndFinal RowEnd = iota // Final row
	RowEndSoftExact  	// Filled to exactly the perfect width
	RowEndSoftEarly  	// We had a wide character at the end, at it didn't fit, so had to end early.
	RowEndForcedHardWrap // Renderer emits CRLF before the next atom.
	RowEndHard   		// A literal new line has caused us to move
)

type LayoutRow struct {
	Text      string    // direct source slice for ASCII layout
	AtomStart AtomIndex // general layout: first atom inclusive
	AtomEnd   AtomIndex // general layout: exclusive; excludes a hard-break atom
	Width     Cells     // terminal cells occupied, excluding the prompt
	EndType   RowEnd
}

type LayoutResult struct {
	Rows []LayoutRow
	CursorRow RowIndex
	CursorCol Cells // zero-based screen column; may equal terminal width at a full row's end
	PendingWrap bool
}

// layoutAtomRowsInto wraps resolved atoms without splitting them.
// Hard breaks have zero width and required space. Printable atoms require
// 1 <= Width <= RequiredCells <= columns; resolution handles oversized candidates.
func layoutAtomRowsInto(dst []LayoutRow, atoms []DisplayAtom, startCol Cells, columns Cells) []LayoutRow {
	if columns < 2 || startCol < 0 || startCol >= columns {
		panic("layoutAtomRowsInto: invalid terminal geometry")
	}

	rows := dst[:0]
	rowStart := AtomIndex(0)
	rowStartCol := startCol
	col := startCol

	endRow := func(end AtomIndex, kind RowEnd) {
		rows = append(rows, LayoutRow{
			AtomStart: rowStart,
			AtomEnd:   end,
			Width:     col - rowStartCol,
			EndType:   kind,
		})
		rowStart = end
		rowStartCol = 0
		col = 0
	}

	for i, atom := range atoms {
		index := AtomIndex(i)

		if atom.Kind == AtomHardBreak {
			if atom.Width != 0 || atom.RequiredCells != 0 {
				panic("layoutAtomRowsInto: nonzero hard-break width")
			}
			endRow(index, RowEndHard)
			rowStart = index + 1
			continue
		}

		if atom.Width < 1 || atom.RequiredCells < atom.Width || atom.RequiredCells > columns {
			panic("layoutAtomRowsInto: unresolved or unsupported atom width")
		}

		if atom.RequiredCells > columns-col {
			kind := RowEndForcedHardWrap
			if atom.RequiredCells == 1 && col == columns {
				kind = RowEndSoftExact
			}
			endRow(index, kind)
		}

		col += atom.Width
	}

	endRow(AtomIndex(len(atoms)), RowEndFinal)
	return rows
}

func layoutAtomsInto(dst []LayoutRow, atoms []DisplayAtom, cursor ByteOffset, startCol Cells, columns Cells) LayoutResult {
	if len(atoms) == 0 {
		if columns < 2 || startCol < 0 || startCol >= columns {
			panic("layoutAtomsInto: invalid terminal geometry")
		}
		if cursor != 0 {
			panic("layoutAtomsInto: cursor outside command")
		}

		return LayoutResult{
			Rows: append(dst[:0], LayoutRow{
				EndType: RowEndFinal,
			}),
			CursorCol: startCol,
		}
	}

	rows := layoutAtomRowsInto(dst, atoms, startCol, columns)
	res := LayoutResult{Rows: rows}

	sourceEnd := atoms[len(atoms) - 1].SourceEnd

	if cursor < 0 {
		panic(fmt.Sprintf("cursor < 0; cursor=%d", cursor))
	} else if cursor > sourceEnd {
		panic(fmt.Sprintf("cursor %d is beyond source end %d", cursor, sourceEnd))
	}

	lastCol := rows[len(rows) - 1].Width
	if len(rows) == 1 {
		lastCol += startCol // Remember we might not have started at 0 from prompt.
	}
	res.PendingWrap = lastCol == columns

	for i, row := range rows {
		col := Cells(0)
		if i == 0 {
			col = startCol
		}

		for j := row.AtomStart; j < row.AtomEnd; j++ {
			atom := atoms[j]
			if cursor == atom.SourceStart {
				res.CursorRow = RowIndex(i)
				res.CursorCol = col
				return res
			}
			col += atom.Width
		}

		// The gap before a newline belongs to the row it ends.
		if row.EndType == RowEndHard && cursor == atoms[row.AtomEnd].SourceStart {
			// atoms[row.AtomEnd] is the newline atom excluded from this row.
			res.CursorRow = RowIndex(i)
			res.CursorCol = col
			return res
		}

		if row.EndType == RowEndFinal && cursor == sourceEnd {
			res.CursorRow = RowIndex(i)
			res.CursorCol = col
			return res
		}
	}

	panic(fmt.Sprintf("layoutAtomsInto: cursor %d not found in any row (source end %d)", cursor, sourceEnd))
}

func newLogInstanceID() string {
	return strconv.FormatInt(time.Now().UnixNano(), 10)
}

// openDebugLog opens the debug log for appending, next to the history
// files, private to the current user.
func openDebugLog() (*os.File, error) {
	dir, err := GetHistoryDir()
	if err != nil {
		return nil, err
	}
	return openHistoryFile(filepath.Join(dir, "mshell.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY)
}

// Logf writes to the debug log. Without --debug it returns at once, so
// keep calls off the per-key path.
func (state *TermState) Logf(format string, args ...interface{}) {
	if state == nil || state.f == nil {
		return
	}

	msg := fmt.Sprintf(format, args...)
	timestamp := time.Now().Format(time.RFC3339Nano)
	fmt.Fprintf(state.f, "%s %s %s", timestamp, state.logInstanceID, msg)
}

func historyPrefixMatch(prefix string, candidate string) bool {
	if len(prefix) == 0 {
		return true
	}
	if len(candidate) < len(prefix) {
		return false
	}
	return strings.EqualFold(candidate[:len(prefix)], prefix)
}

func (state *TermState) resetHistorySearch() {
	state.historySearchActive = false
	state.historySearchIndex = -1
	state.historySearchPrefix = ""
	state.historySearchOriginal = ""
}

func (state *TermState) resetTabCycle() {
	state.tabCycleActive = false
	state.tabCycleIndex = -1
	state.tabCycleSource = ""
	state.tabCycleStart = 0
	state.tabCycleEnd = 0
	state.tabCycleTokenType = EOF
	state.tabCycleAllFiles = false
	if state.tabCycleMatches != nil {
		state.tabCycleMatches = state.tabCycleMatches[:0]
	}
	state.tabCycleQuoteWords = state.tabCycleQuoteWords[:0]
}

func (state *TermState) resetLastArgCycle() {
	state.lastArgCycleActive = false
	state.lastArgCycleIndex = 0
	state.lastArgCycleSource = ""
	state.lastArgCycleStart = 0
	state.lastArgCycleEnd = 0
}

func isAltDotWordToken(tokenType TokenType) bool {
	switch tokenType {
	case LITERAL, STRING, SINGLEQUOTESTRING, PATH, INTEGER, FLOAT, DATETIME, RUNE, FORMATSTRING, TRUE, FALSE:
		return true
	case VARRETRIEVE, VARSTORE, ENVRETREIVE, ENVSTORE, ENVCHECK, POSITIONAL, TILDEEXPANSION:
		return true
	default:
		return false
	}
}

func lastArgumentFromCommand(command string) (string, bool) {
	l := NewLexer(command, nil)
	tokens, err := l.Tokenize()
	if err != nil {
		parts := strings.Fields(command)
		if len(parts) == 0 {
			return "", false
		}
		return parts[len(parts)-1], true
	}

	for i := len(tokens) - 1; i >= 0; i-- {
		if tokens[i].Type == FORMATSTRINGEND {
			return formatStringSource(command, tokens, i)
		}
		if isAltDotWordToken(tokens[i].Type) {
			return tokens[i].Lexeme, true
		}
	}

	return "", false
}

// formatStringEndIndex returns the index of the FORMATSTRINGEND matching the
// FORMATSTRINGSTART at tokens[start], or of the last token before EOF if the
// format string is unterminated.
func formatStringEndIndex(tokens []Token, start int) int {
	depth := 0
	last := start
	for i := start; i < len(tokens) && tokens[i].Type != EOF; i++ {
		last = i
		switch tokens[i].Type {
		case FORMATSTRINGSTART:
			depth++
		case FORMATSTRINGEND:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return last
}

// formatStringSource returns the source of the whole format string whose
// FORMATSTRINGEND is tokens[end], interpolations included.
func formatStringSource(command string, tokens []Token, end int) (string, bool) {
	depth := 0
	for i := end; i >= 0; i-- {
		switch tokens[i].Type {
		case FORMATSTRINGEND:
			depth++
		case FORMATSTRINGSTART:
			depth--
			if depth == 0 {
				runes := []rune(command)
				stop := tokens[end].Start + len([]rune(tokens[end].Lexeme))
				return string(runes[tokens[i].Start:stop]), true
			}
		}
	}
	return "", false
}

func (state *TermState) cycleLastArgument() {
	if len(history) == 0 {
		fmt.Fprintf(os.Stdout, "\a")
		return
	}

	if !state.lastArgCycleActive {
		state.lastArgCycleActive = true
		state.lastArgCycleIndex = 0
		state.lastArgCycleSource = state.currentCommand
		state.lastArgCycleStart = state.index
		state.lastArgCycleEnd = state.index
	}

	for i := state.lastArgCycleIndex; i < len(history); i++ {
		command := history[len(history)-1-i]
		lastArg, ok := lastArgumentFromCommand(command)
		if !ok || len(lastArg) == 0 {
			continue
		}

		state.currentCommand = state.lastArgCycleSource
		state.replaceText(lastArg, state.lastArgCycleStart, state.lastArgCycleEnd)
		state.lastArgCycleIndex = i + 1
		return
	}

	fmt.Fprintf(os.Stdout, "\a")
}

type completionLayout struct {
	columns    int
	rows       int
	colHeights []int
	colWidths  []int
}

func completionLayoutFor(matches []string, rowLimit int, maxWidth int) completionLayout {
	layout := completionLayout{columns: 1}
	total := len(matches)
	if total == 0 {
		return layout
	}

	effectiveLimit := rowLimit
	if effectiveLimit <= 0 {
		effectiveLimit = 1
	}

	if total <= effectiveLimit {
		return completionLayoutWithRows(matches, total, 1)
	}

	rows := min(effectiveLimit, total)
	columns := (total + rows - 1) / rows
	layout = completionLayoutWithRows(matches, rows, columns)
	if maxWidth <= 0 {
		return layout
	}

	if completionLayoutWidth(layout) <= maxWidth {
		return layout
	}

	for columns > 1 {
		columns--
		rows = (total + columns - 1) / columns
		layout = completionLayoutWithRows(matches, rows, columns)
		if completionLayoutWidth(layout) <= maxWidth {
			break
		}
	}

	return layout
}

func completionLayoutWithRows(matches []string, rows int, columns int) completionLayout {
	total := len(matches)
	if total == 0 {
		return completionLayout{}
	}
	if rows < 1 {
		rows = 1
	}
	if rows > total {
		rows = total
	}
	if columns < 1 {
		columns = 1
	}
	if columns > total {
		columns = total
	}
	if rows*columns < total {
		rows = (total + columns - 1) / columns
	}
	colHeights := make([]int, columns)
	colWidths := make([]int, columns)
	for col := 0; col < columns; col++ {
		start := col * rows
		if start >= total {
			colHeights[col] = 0
			colWidths[col] = 0
			continue
		}
		end := min(start+rows, total)
		colHeights[col] = end - start
		colWidths[col] = completionMaxWidth(matches[start:end])
	}

	return completionLayout{
		columns:    columns,
		rows:       rows,
		colHeights: colHeights,
		colWidths:  colWidths,
	}
}

func completionLayoutWidth(layout completionLayout) int {
	width := 0
	visibleCols := 0
	for i, colWidth := range layout.colWidths {
		if i < len(layout.colHeights) && layout.colHeights[i] > 0 {
			width += colWidth
			visibleCols++
		}
	}
	if visibleCols > 1 {
		width += 2 * (visibleCols - 1)
	}
	return width
}

func completionMaxWidth(matches []string) int {
	maxWidth := 0
	for _, match := range matches {
		width := utf8.RuneCountInString(match)
		if width > maxWidth {
			maxWidth = width
		}
	}
	return maxWidth
}

type highlightRange struct{ Start, End int }

// completionDisplayRowsPlain returns unstyled rows and, per row, the byte
// range of the highlighted item (empty when none). Callers apply styling.
func completionDisplayRowsPlain(matches []string, highlightIndex int, rowLimit int, availableRows int, maxWidth int) ([]string, []highlightRange) {
	if len(matches) == 0 || availableRows <= 0 {
		return nil, nil
	}

	layout := completionLayoutFor(matches, rowLimit, maxWidth)
	if layout.rows <= availableRows {
		return completionRowsPlain(matches, highlightIndex, layout, layout.rows)
	}

	rowsToShow := availableRows - 1
	if rowsToShow <= 0 {
		return []string{fmt.Sprintf("[%d] more items..", len(matches))}, []highlightRange{{}}
	}

	rows, highlights := completionRowsPlain(matches, highlightIndex, layout, rowsToShow)
	hiddenCount := len(matches) - completionDisplayedCount(layout, rowsToShow)
	rows = append(rows, fmt.Sprintf("[%d] more items..", hiddenCount))
	highlights = append(highlights, highlightRange{})
	return rows, highlights
}

func completionRowsPlain(matches []string, highlightIndex int, layout completionLayout, rows int) ([]string, []highlightRange) {
	if rows <= 0 {
		return nil, nil
	}
	if rows > layout.rows {
		rows = layout.rows
	}

	lines := make([]string, 0, rows)
	highlights := make([]highlightRange, 0, rows)
	for row := 0; row < rows; row++ {
		line := ""
		highlight := highlightRange{}
		for col := 0; col < layout.columns; col++ {
			index := col*layout.rows + row
			if index >= len(matches) {
				break
			}
			raw := matches[index]
			if index == highlightIndex {
				highlight = highlightRange{Start: len(line), End: len(line) + len(raw)}
			}
			line += raw
			nextIndex := index + layout.rows
			if nextIndex < len(matches) {
				pad := layout.colWidths[col] - utf8.RuneCountInString(raw)
				if pad < 0 {
					pad = 0
				}
				line += strings.Repeat(" ", pad+2)
			}
		}
		if len(line) > 0 {
			lines = append(lines, line)
			highlights = append(highlights, highlight)
		}
	}

	return lines, highlights
}

func completionDisplayedCount(layout completionLayout, rows int) int {
	if rows <= 0 {
		return 0
	}
	displayed := 0
	for _, height := range layout.colHeights {
		displayed += min(rows, height)
	}
	return displayed
}

// TODO: Why is this necessary.
func (state *TermState) setTabCompletions(matches []string) {
	if state.currentTabComplete == 0 {
		state.tabCompletions0 = append(state.tabCompletions0, matches...)
	} else {
		state.tabCompletions1 = append(state.tabCompletions1, matches...)
	}
}

func allMatchesAreFiles(matches []TabMatch) bool {
	if len(matches) == 0 {
		return false
	}

	for _, m := range matches {
		if m.TabMatchType != TABMATCHFILE {
			return false
		}
	}

	return true
}

// escapeFormatStringText escapes text for the inside of a format string.
func escapeFormatStringText(text string) string {
	return formatStringTextEscaper.Replace(text)
}

var formatStringTextEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `{`, `\{`, `}`, `\}`)

// quotesWords reports whether a match of this kind is an argument, which
// is quoted when typing it bare would mean something else: `2.0` is read
// as the number 2, `@x` as a variable, and `sort` runs the builtin. A
// binary, builtin or definition name is left as it is.
func quotesWords(kind TabMatchType) bool {
	return kind == TABMATCHVALUE || kind == TABMATCHFILE
}

// isWord reports whether name, typed bare, names a builtin, a definition
// or an enum member of the session. Any other bare word is a string on a
// command line, and an error anywhere else.
func (state *TermState) isWord(name string) bool {
	if _, ok := BuiltInList[name]; ok {
		return true
	}
	if _, ok := state.evalState.EnumMembers[name]; ok {
		return true
	}
	return IsDefinitionDefined(name, state.stdLibDefs)
}

// inOpenBracket reports whether the end of tokens is inside a list, dict
// or quote that is still open.
func inOpenBracket(tokens []Token) bool {
	depth := 0
	for i := range tokens {
		switch tokens[i].Type {
		case LEFT_SQUARE_BRACKET, LEFT_PAREN, LEFT_CURLY:
			depth++
		case RIGHT_SQUARE_BRACKET, RIGHT_PAREN, RIGHT_CURLY:
			if depth > 0 {
				depth--
			}
		}
	}
	return depth > 0
}

// wordReadsAsText reports whether tok, the only token of text, is read as
// the string text where it is being completed. On a command line that is
// a plain word that is not a builtin, a definition or an enum member;
// anywhere else (tabQuoteAllWords) no plain word is. A path under the
// home directory, which is expanded, and an integer written the way it
// prints are read as their text everywhere.
func (state *TermState) wordReadsAsText(tok Token, text string) bool {
	switch tok.Type {
	case LITERAL:
		if tok.Lexeme != text {
			return false
		}
		if state.tabQuoteAllWords {
			return strings.HasPrefix(text, "~/")
		}
		return !state.isWord(text)
	case INTEGER:
		n, err := parseIntLiteral(text)
		return err == nil && strconv.Itoa(n) == text
	}
	return false
}

// buildCompletionInsert gives the text that replaces the typed prefix with
// match. quoteWords is quotesWords for the match's kind.
func (state *TermState) buildCompletionInsert(match string, tokenType TokenType, preferPathQuote bool, quoteWords bool) string {
	switch tokenType {
	case UNFINISHEDFORMATSTRING:
		// Replaces only the text after the opener; see completionTokenPrefix.
		return escapeFormatStringText(match)
	case UNFINISHEDSINGLEQUOTESTRING:
		// A value is a whole argument, so its string is closed. A file
		// name stays open, since it may be a directory to go on into.
		if quoteWords && !preferPathQuote {
			return "'" + match + "'"
		}
		return "'" + match
	case UNFINISHEDPATH:
		insertString := "`" + match
		if !strings.HasSuffix(match, string(os.PathSeparator)) {
			insertString += "` "
		}
		return insertString
	default:
		state.l.resetInput(match)
		tokens, err := state.l.TokenizeInto(state.insertTokens)
		state.insertTokens = tokens
		// Quote when the completion needs multiple tokens to parse, or when
		// its one token would not be read as its own text.
		needsQuote := err == nil && (len(tokens) > 2 ||
			(quoteWords && len(tokens) == 2 && !state.wordReadsAsText(tokens[0], match)))
		if needsQuote {
			if preferPathQuote {
				insertString := "`" + match
				if !strings.HasSuffix(match, string(os.PathSeparator)) {
					insertString += "` "
				}
				return insertString
			}
			return "'" + match + "'"
		}
		return match
	}
}

// buildSharedCompletionInsert gives the text that replaces the typed prefix
// with the start every match shares. quoteWords is true when every match
// is quoted as an argument (quotesWords).
func (state *TermState) buildSharedCompletionInsert(longestCommonPrefix string, tokenType TokenType, allFileMatches bool, quoteWords bool) string {
	switch tokenType {
	case UNFINISHEDFORMATSTRING:
		return escapeFormatStringText(longestCommonPrefix)
	case UNFINISHEDSINGLEQUOTESTRING:
		return "'" + longestCommonPrefix
	case UNFINISHEDPATH:
		return "`" + longestCommonPrefix
	default:
		needsQuoteForWhitespace := strings.ContainsAny(longestCommonPrefix, " \t\r\n")
		state.l.resetInput(longestCommonPrefix)
		tokens, err := state.l.TokenizeInto(state.insertTokens)
		state.insertTokens = tokens
		needsQuote := (len(tokens) > 2 && err == nil) || needsQuoteForWhitespace
		if !needsQuote && quoteWords && err == nil && len(tokens) == 2 {
			switch tokens[0].Type {
			case LITERAL, MINUS, DOUBLEDASH:
				// The start of a word or an option: on a command line,
				// what it reads as is decided once the whole match is
				// in. Anywhere else it is quoted whatever it ends as.
				needsQuote = state.tabQuoteAllWords && !strings.HasPrefix(longestCommonPrefix, "~/")
			case INTEGER, FLOAT:
				// The start of a number: what it reads as is decided
				// once the whole match is in.
			default:
				// `@preview/` or `<`: no match can be typed bare.
				needsQuote = true
			}
		}
		if needsQuote {
			// Add only the opening quote while user keeps typing to disambiguate.
			if allFileMatches {
				return "`" + longestCommonPrefix
			}
			return "'" + longestCommonPrefix
		}
		return longestCommonPrefix
	}
}

// tabCycleQuotesWords is quotesWords for the cycled match i.
func (state *TermState) tabCycleQuotesWords(i int) bool {
	return i < len(state.tabCycleQuoteWords) && state.tabCycleQuoteWords[i]
}

func (state *TermState) cycleTabCompletion(direction int) {
	if len(state.tabCycleMatches) == 0 {
		return
	}
	state.tabCycleIndex += direction
	if state.tabCycleIndex >= len(state.tabCycleMatches) {
		state.tabCycleIndex = 0
	} else if state.tabCycleIndex < 0 {
		state.tabCycleIndex = len(state.tabCycleMatches) - 1
	}
	insertString := state.buildCompletionInsert(state.tabCycleMatches[state.tabCycleIndex], state.tabCycleTokenType, state.tabCycleAllFiles, state.tabCycleQuotesWords(state.tabCycleIndex))
	state.currentCommand = state.tabCycleSource
	state.replaceText(insertString, state.tabCycleStart, state.tabCycleEnd)
	state.setTabCompletions(state.tabCycleMatches)
}

func (state *TermState) selectTabCompletion(index int) {
	if len(state.tabCycleMatches) == 0 {
		return
	}
	if index < 0 {
		index = 0
	}
	if index >= len(state.tabCycleMatches) {
		index = len(state.tabCycleMatches) - 1
	}
	state.tabCycleIndex = index
	insertString := state.buildCompletionInsert(state.tabCycleMatches[state.tabCycleIndex], state.tabCycleTokenType, state.tabCycleAllFiles, state.tabCycleQuotesWords(state.tabCycleIndex))
	state.currentCommand = state.tabCycleSource
	state.replaceText(insertString, state.tabCycleStart, state.tabCycleEnd)
	state.setTabCompletions(state.tabCycleMatches)
}

func (state *TermState) cycleTabCompletionColumn(direction int) {
	if len(state.tabCycleMatches) == 0 {
		return
	}

	state.UpdateSize()
	availableRows := state.numRows - state.commandRegion.PaintedRows
	if availableRows < 0 {
		availableRows = 0
	}
	rowLimit := min(tabCompletionColumnLimit, availableRows)
	layout := completionLayoutFor(state.tabCycleMatches, rowLimit, state.numCols)
	if layout.columns <= 1 || layout.rows <= 0 {
		return
	}

	index := state.tabCycleIndex
	if index < 0 || index >= len(state.tabCycleMatches) {
		index = 0
	}

	row := index % layout.rows
	col := index / layout.rows
	targetCol := col + direction
	if targetCol < 0 {
		targetCol = layout.columns - 1
	} else if targetCol >= layout.columns {
		targetCol = 0
	}

	targetRow := row
	if targetCol < len(layout.colHeights) && targetRow >= layout.colHeights[targetCol] {
		targetRow = layout.colHeights[targetCol] - 1
	}
	if targetRow < 0 {
		targetRow = 0
	}

	newIndex := targetCol*layout.rows + targetRow
	state.selectTabCompletion(newIndex)
}

func (state *TermState) historySearch(direction int) {
	if len(history) == 0 {
		fmt.Fprintf(os.Stdout, "\a")
		return
	}

	if !state.historySearchActive {
		state.historySearchPrefix = string(state.currentCommand)
		state.historySearchOriginal = string(state.currentCommand)
		state.historySearchActive = true
		if direction < 0 {
			state.historySearchIndex = len(history)
		} else {
			state.historySearchIndex = len(history) - 1
		}
	}

	current := string(state.currentCommand)
	start := state.historySearchIndex
	if direction < 0 {
		for i := start - 1; i >= 0; i-- {
			if !historyPrefixMatch(state.historySearchPrefix, history[i]) {
				continue
			}
			if history[i] == current {
				continue
			}
			state.historySearchIndex = i
			state.currentCommand = SourceText(history[i])
			state.index = state.commandEnd()
			state.historyIndex = len(history) - i
			return
		}
	} else {
		for i := start + 1; i < len(history); i++ {
			if !historyPrefixMatch(state.historySearchPrefix, history[i]) {
				continue
			}
			if history[i] == current {
				continue
			}
			state.historySearchIndex = i
			state.currentCommand = SourceText(history[i])
			state.index = state.commandEnd()
			state.historyIndex = len(history) - i
			return
		}
	}

	if direction > 0 && current != state.historySearchOriginal {
		state.currentCommand = SourceText(state.historySearchOriginal)
		state.index = state.commandEnd()
		state.resetHistorySearch()
		return
	}

	fmt.Fprintf(os.Stdout, "\a")
}

func (s *TermState) commandLiteralTokenIndex(tokens []Token) int {
	for i, t := range tokens {
		if t.Type == WHITESPACE || t.Type == LINECOMMENT {
			continue
		}

		if t.Type != LITERAL {
			return -1
		}

		literalStr := t.Lexeme
		firstTokenIsCmd := false
		_, isInPath := s.context.Pbm.Lookup(literalStr)
		if isInPath {
			firstTokenIsCmd = true
		} else {
			_, firstTokenIsCmd = knownCommands[literalStr]
		}

		isExecutablePath := strings.Contains(literalStr, string(os.PathSeparator)) && s.context.Pbm.IsExecutableFile(literalStr)
		if (isExecutablePath || firstTokenIsCmd) && !IsDefinitionDefined(literalStr, s.stdLibDefs) {
			return i
		}

		return -1
	}

	return -1
}

func (s *TermState) isFirstTokenBinary(tokens []Token) (Token, bool) {
	for _, token := range tokens {
		if token.Type == WHITESPACE || token.Type == LINECOMMENT {
			continue
		}
		if token.Type != LITERAL {
			return Token{}, false
		}

		literalStr := token.Lexeme
		firstTokenIsCmd := false
		_, isInPath := s.context.Pbm.Lookup(literalStr)
		if isInPath {
			firstTokenIsCmd = true
		} else {
			// This is a secondary check to capture things like 'cd'.
			_, firstTokenIsCmd = knownCommands[literalStr]
		}

		if ((strings.Contains(literalStr, string(os.PathSeparator)) && s.context.Pbm.IsExecutableFile(literalStr)) || firstTokenIsCmd) && !IsDefinitionDefined(literalStr, s.stdLibDefs) {
			return token, true
		}

		return Token{}, false
	}

	return Token{}, false
}

type HistoryItem struct {
	UnixTimeUtc int64
	Directory   string
	Command     string
}

func IsDefinitionDefined(name string, definitions []MShellDefinition) bool {
	for _, def := range definitions {
		if def.Name == name {
			return true
		}
	}
	return false
}

func completionMetadataNames(def MShellDefinition) ([]string, error) {
	for _, item := range def.Metadata.Items {
		if item.Key != "complete" {
			continue
		}
		if len(item.Value) != 1 {
			return nil, fmt.Errorf("metadata key 'complete' expects a single list value")
		}
		list, ok := item.Value[0].(*MShellParseList)
		if !ok {
			return nil, fmt.Errorf("metadata key 'complete' expects a list value")
		}
		names := make([]string, 0, len(list.Items))
		for _, listItem := range list.Items {
			token, ok := listItem.(*Token)
			if !ok {
				return nil, fmt.Errorf("metadata key 'complete' list items must be strings")
			}
			name, err := completionMetadataString(*token)
			if err != nil {
				return nil, err
			}
			names = append(names, name)
		}
		return names, nil
	}

	return nil, nil
}

func completionMetadataString(token Token) (string, error) {
	switch token.Type {
	case STRING:
		return ParseRawString(token.Lexeme)
	case SINGLEQUOTESTRING:
		if len(token.Lexeme) < 2 {
			return "", fmt.Errorf("empty single-quoted string in completion metadata")
		}
		return token.Lexeme[1 : len(token.Lexeme)-1], nil
	default:
		return "", fmt.Errorf("expected string token for completion metadata, got %s", token.Type)
	}
}

func completionArgString(token Token) (string, error) {
	switch token.Type {
	case STRING:
		return ParseRawString(token.Lexeme)
	case SINGLEQUOTESTRING:
		if len(token.Lexeme) < 2 {
			return "", fmt.Errorf("empty single-quoted string in completion args")
		}
		return token.Lexeme[1 : len(token.Lexeme)-1], nil
	case PATH:
		if len(token.Lexeme) < 2 {
			return "", fmt.Errorf("empty path literal in completion args")
		}
		return token.Lexeme[1 : len(token.Lexeme)-1], nil
	default:
		return token.Lexeme, nil
	}
}

// completionArgsFromTokens lists the arguments after the binary for a
// completion definition. tokens were lexed from source. A format string with
// interpolations spans several tokens and is passed as its source text.
func (state *TermState) completionArgsFromTokens(source string, tokens []Token, prefix string) []string {
	args := make([]string, 0, len(tokens))
	excludeIndex := -1
	if prefix != "" && len(tokens) >= 2 {
		excludeIndex = len(tokens) - 2
	}

	foundBinary := false
	var runes []rune // Token offsets are rune offsets; converted once, when first needed.
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token.Type == WHITESPACE || token.Type == LINECOMMENT || token.Type == EOF {
			continue
		}
		if token.Type == FORMATSTRINGSTART {
			end := formatStringEndIndex(tokens, i)
			excluded := excludeIndex >= i && excludeIndex <= end
			if foundBinary && !excluded {
				if runes == nil {
					runes = []rune(source)
				}
				stop := tokens[end].Start + len([]rune(tokens[end].Lexeme))
				args = append(args, string(runes[token.Start:stop]))
			}
			foundBinary = true
			i = end
			continue
		}
		if !foundBinary {
			foundBinary = true
			continue
		}
		if i == excludeIndex {
			continue
		}
		arg, err := completionArgString(token)
		if err != nil {
			state.Logf("Completion arg error for token %s: %s\n", token, err)
			continue
		}
		args = append(args, arg)
	}

	return args
}

// runCompletionDefinitions merges what every definition for a binary asks
// for. ok is false when none of them produced a usable answer, so the caller
// can fall back to plain file completion.
func (state *TermState) runCompletionDefinitions(defs []MShellDefinition, args []string) (spec CompletionSpec, ok bool) {
	if len(defs) == 0 {
		return spec, false
	}
	var seen map[string]struct{}

	// A completion definition answers on the stack. Anything it or the
	// processes it runs would print belongs to nobody: the editor owns the
	// screen while a completion runs, so a stray "fatal: not a git
	// repository" from a helper command would land in the command area.
	completionContext := state.context
	completionContext.StandardOutput = io.Discard
	completionContext.StandardError = io.Discard
	completionContext.ShouldCloseOutput = false
	completionContext.ShouldCloseError = false

	for _, def := range defs {
		completionList := NewList(len(args))
		for i, arg := range args {
			completionList.Items[i] = MShellString{Content: arg}
		}
		completionStack := MShellStack{completionList}
		// A def runs in a scope of its own, as a call to it would: the REPL's
		// variables are not its to change.
		completionContext.Variables = map[string]MShellObject{}
		callStackItem := CallStackItem{MShellParseItem: &def.NameToken, Name: def.Name, CallStackType: CALLSTACKDEF}
		result := state.evalState.Evaluate(def.Items, &completionStack, completionContext, state.stdLibDefs, callStackItem)
		if !result.Success {
			state.Logf("Completion definition '%s' failed to evaluate\n", def.Name)
			continue
		}
		if result.ExitCalled {
			state.Logf("Completion definition '%s' called exit\n", def.Name)
			continue
		}
		if len(completionStack) == 0 {
			state.Logf("Completion definition '%s' left an empty stack\n", def.Name)
			continue
		}
		if len(completionStack) > 1 {
			state.Logf("Completion definition '%s' left %d items on the stack\n", def.Name, len(completionStack))
		}
		var values *MShellList
		switch top := completionStack[len(completionStack)-1].(type) {
		case *MShellList:
			values = top
			spec.Files = append(spec.Files, CompletionGlob{Kind: globAny})
		case *MShellDict:
			values = state.mergeCompletionDict(def.Name, top, &spec)
		default:
			state.Logf("Completion definition '%s' did not return a list or dictionary\n", def.Name)
			continue
		}
		ok = true
		if values == nil {
			continue
		}
		if seen == nil {
			seen = make(map[string]struct{}, len(values.Items))
		}
		for _, item := range values.Items {
			str, err := item.CastString()
			if err != nil {
				state.Logf("Completion definition '%s' returned a non-string: %s\n", def.Name, err)
				continue
			}
			if _, dup := seen[str]; dup {
				continue
			}
			seen[str] = struct{}{}
			spec.Values = append(spec.Values, str)
		}
	}

	return spec, ok
}

// mergeCompletionDict folds a completion dictionary into spec and returns its
// 'values' list, if any. Malformed fields are logged and skipped so one typo
// does not lose the rest of the completion.
func (state *TermState) mergeCompletionDict(defName string, dict *MShellDict, spec *CompletionSpec) *MShellList {
	var values *MShellList
	for key, value := range dict.Items {
		switch key {
		case "values":
			list, isList := value.(*MShellList)
			if !isList {
				state.Logf("Completion definition '%s': 'values' must be a list\n", defName)
				continue
			}
			values = list
		case "preferredFiles":
			spec.PreferredFiles = state.appendCompletionGlobs(defName, key, value, spec.PreferredFiles)
		case "files":
			spec.Files = state.appendCompletionGlobs(defName, key, value, spec.Files)
		case "dirs", "binaries":
			flag, isBool := value.(MShellBool)
			if !isBool {
				state.Logf("Completion definition '%s': '%s' must be a bool\n", defName, key)
				continue
			}
			if key == "dirs" {
				spec.Dirs = spec.Dirs || flag.Value
			} else {
				spec.Binaries = spec.Binaries || flag.Value
			}
		default:
			state.Logf("Completion definition '%s': unknown key '%s'\n", defName, key)
		}
	}
	return values
}

// appendCompletionGlobs accepts a single pattern or a list of them.
func (state *TermState) appendCompletionGlobs(defName string, key string, value MShellObject, globs []CompletionGlob) []CompletionGlob {
	add := func(item MShellObject) {
		pattern, err := item.CastString()
		if err != nil || pattern == "" {
			state.Logf("Completion definition '%s': '%s' patterns must be non-empty strings\n", defName, key)
			return
		}
		glob, err := CompileCompletionGlob(pattern)
		if err != nil {
			state.Logf("Completion definition '%s': bad pattern '%s': %s\n", defName, pattern, err)
			return
		}
		globs = append(globs, glob)
	}
	if list, isList := value.(*MShellList); isList {
		for _, item := range list.Items {
			add(item)
		}
	} else {
		add(value)
	}
	return globs
}

func (state *TermState) ScrollDown(numLines int) {
	// See https://github.com/microsoft/terminal/issues/17320
	// and https://github.com/microsoft/terminal/issues/11078
	// Some terminals are erasing text in scrollback buffer using the \e[nS escape sequence.

	// Implement using \n's instead.

	// Send off cursor position request
	state.UpdateSize()
	curRow, curCol, err := state.getCurrentPos()
	if err != nil {
		state.Logf("Error getting cursor position: %s\n", err)
		return
	}

	// TODO: Limit to current size of the terminal.

	// rowsToScroll := curRow - state.numPromptLines
	state.Logf("Cur Row: %d, Lines to scroll: %d\n", curRow, numLines)

	// Move cursor to bottom of terminal, if you have a terminal that has over 10000 lines, I'm sorry.
	fmt.Fprintf(os.Stdout, "\033[10000B")
	// print out rowsToScroll newlines
	for range numLines {
		fmt.Fprintf(os.Stdout, "\n")
	}

	// Move cursor
	fmt.Fprintf(os.Stdout, "\033[%d;%dH", curRow-numLines, curCol)
	state.promptRow = state.promptRow - numLines
	state.commandRegion.OriginRow -= OneBasedTerminalCoord(numLines)
}

func (state *TermState) ClearScreen() {
	// See https://github.com/microsoft/terminal/issues/17320
	// and https://github.com/microsoft/terminal/issues/11078
	// Some terminals are erasing text in scrollback buffer using the \e[nS escape sequence.

	// Implement using \n's instead.

	// Send off cursor position request
	state.UpdateSize()
	row, _, err := state.getCurrentPos()
	if err != nil {
		state.Logf("Error getting cursor position: %s\n", err)
		return
	}
	// Clearing needs an absolute row; ordinary prompt painting does not.
	state.commandRegion.OriginRow = OneBasedTerminalCoord(row-int(state.commandRegion.CursorRow))
	state.commandRegion.RelativeOrigin = false
	state.promptRow = int(state.commandRegion.OriginRow)

	// The cursor may sit on a later row of a wrapped command; scroll so the
	// prompt's first line reaches the top, not the cursor's row.
	rowsToScroll := max(0, int(state.commandRegion.OriginRow) - state.numPromptLines)
	state.ScrollDown(rowsToScroll)
	state.Logf("Cleared screen, scrolled %d rows\n", rowsToScroll)
	// fmt.Fprintf(state.f, "%d %d %d\n", curRow, state.numPromptLines, rowsToScroll)

	// // Move cursor to bottom of terminal, if you have a terminal that has over 10000 lines, I'm sorry.
	// fmt.Fprintf(os.Stdout, "\033[10000B")
	// // print out rowsToScroll newlines
	// for i := 0; i < rowsToScroll; i++ {
	// fmt.Fprintf(os.Stdout, "\n")
	// }

	// // Move cursor
	// fmt.Fprintf(os.Stdout, "\033[%d;%dH", state.numPromptLines, curCol)
	// state.promptRow = state.numPromptLines
}

var history []string

var historyToSave []HistoryItem

var knownCommands = map[string]struct{}{
	"cd":  {},
	"cdh": {},
	"cdp": {},
}

// replaceText expands a nonempty selection to whole source graphemes.
// Insertion and the resulting cursor snap forward if resegmentation joins text.
func (state *TermState) replaceText(newText string, replaceStart ByteOffset, replaceEnd ByteOffset) {
	replaceStart = max(0, min(replaceStart, state.commandEnd()))
	replaceEnd = max(0, min(replaceEnd, state.commandEnd()))
	replaceStart = min(replaceStart, replaceEnd)
	if replaceStart == replaceEnd {
		replaceStart = graphemeCeil(state.currentCommand, replaceStart)
		replaceEnd = replaceStart
	} else {
		replaceStart = graphemeFloor(state.currentCommand, replaceStart)
		replaceEnd = graphemeCeil(state.currentCommand, replaceEnd)
	}
	state.currentCommand = SourceText(state.lineArena.concat(string(state.currentCommand[:replaceStart]), newText, string(state.currentCommand[replaceEnd:])))
	state.index = graphemeCeil(state.currentCommand, replaceStart + ByteOffset(len(newText)))
	state.resetHistorySearch()
}

type TerminalToken interface {
	String() string
}

// PasteToken is one literal edit. Its contents must never pass through key
// bindings, even when they contain Enter, Tab, escape sequences, or chords.
type PasteToken struct {
	Text string
}

func (t PasteToken) String() string {
	return fmt.Sprintf("PasteToken: %q", t.Text)
}

type AsciiToken struct {
	Char byte
}

type MutliByteToken struct {
	Char rune
}

func (t MutliByteToken) String() string {
	return fmt.Sprintf("MultiByteToken: %d %s", t.Char, string(t.Char))
}

func (t AsciiToken) String() string {
	return fmt.Sprintf("AsciiToken: %d %c", t.Char, t.Char)
}

type CsiToken struct {
	FinalChar byte
	Params    []byte
}

// OneBasedTerminalCoord is a terminal-reported row or column, starting at 1.
type OneBasedTerminalCoord int

// This is a supported-terminal limit, not a limit imposed by the CSI protocol.
const maxTerminalCoordinate OneBasedTerminalCoord = 9999

type CursorReport struct {
	Row    OneBasedTerminalCoord
	Column OneBasedTerminalCoord
}

func parseCursorReport(token CsiToken) (CursorReport, error) {
	if token.FinalChar != 'R' {
		return CursorReport{}, fmt.Errorf("cursor report: expected final R")
	}

	var coordinates [2]OneBasedTerminalCoord
	field := 0
	for _, b := range token.Params {
		if b == ';' {
			if field != 0 || coordinates[0] == 0 {
				return CursorReport{}, fmt.Errorf("cursor report: expected positive row;column")
			}
			field = 1
			continue
		}
		if b < '0' || b > '9' {
			return CursorReport{}, fmt.Errorf("cursor report: invalid coordinate byte %q", b)
		}

		// Each previous value is at most 9999, so this cannot overflow an int.
		value := coordinates[field]*10 + OneBasedTerminalCoord(b-'0')
		if value > maxTerminalCoordinate {
			return CursorReport{}, fmt.Errorf("cursor report: coordinate exceeds %d", maxTerminalCoordinate)
		}
		coordinates[field] = value
	}
	if field != 1 || coordinates[1] == 0 {
		return CursorReport{}, fmt.Errorf("cursor report: expected positive row;column")
	}

	return CursorReport{Row: coordinates[0], Column: coordinates[1]}, nil
}

// widthFromCursorReport interprets a probe started at column one.
// The caller must use a cleared scratch row, at least four columns, and
// candidateWidthBound(candidate) < columns before emitting any probe bytes.
// This validates one observation; it does not update the width cache.
func widthFromCursorReport(report CursorReport, scratchRow OneBasedTerminalCoord, bound Cells) (Cells, error) {
	if scratchRow < 1 || scratchRow > maxTerminalCoordinate {
		return 0, fmt.Errorf("width probe: invalid scratch row %d", scratchRow)
	}
	if report.Row != scratchRow {
		return 0, fmt.Errorf("width probe: expected row %d, got %d", scratchRow, report.Row)
	}

	width := Cells(report.Column) - 1
	if bound < 1 || report.Column > maxTerminalCoordinate || width < 1 || width > bound {
		return 0, fmt.Errorf("width probe: reply column %d exceeds supported advance 1..%d", report.Column, bound)
	}
	return width, nil
}

type WidthProbeBatch struct {
	output []byte // Reused for the probe burst and subsequent cleanup write.
	seen map[string]bool // Reused candidate deduplication scratch.
	ScratchRow OneBasedTerminalCoord
	ScratchMinRow OneBasedTerminalCoord // Nonzero permits learning the row from the first width reply.
	ScratchMaxRow OneBasedTerminalCoord
	Candidates []string // Frozen in the order probes were sent.
	Widths []Cells      // Staged observations, matching Candidates.
	Failure error       // First failure; prevents accepting further results.
	RepliesReceived int
}

func (batch *WidthProbeBatch) Clear() {
	batch.output = batch.output[:0]
	clear(batch.seen)
	clear(batch.Candidates)
	batch.Candidates = batch.Candidates[:0]
	batch.Widths = batch.Widths[:0]
	batch.ScratchRow = 0
	batch.ScratchMinRow = 0
	batch.ScratchMaxRow = 0
	batch.Failure = nil
	batch.RepliesReceived = 0
}


// acceptReply receives a token routed to this batch by the query coordinator.
// Ordinary keyboard tokens must be handled separately.
func (batch *WidthProbeBatch) acceptReply(token CsiToken) error {
	batch.RepliesReceived++

	if batch.Failure != nil {
		return batch.Failure
	}

	if len(batch.Widths) >= len(batch.Candidates) {
		batch.Failure = fmt.Errorf("width batch: unexpected extra reply")
		return batch.Failure
	}

	report, err := parseCursorReport(token)
	if err != nil {
		batch.Failure = err
		return err
	}

	if batch.ScratchRow == 0 && batch.ScratchMinRow > 0 {
		if report.Row < batch.ScratchMinRow || report.Row > batch.ScratchMaxRow {
			batch.Failure = fmt.Errorf("width probe: scratch row %d outside visible region", report.Row)
			return batch.Failure
		}
		batch.ScratchRow = report.Row
	}
	width, err := widthFromCursorReport(report, batch.ScratchRow, candidateWidthBound(batch.Candidates[len(batch.Widths)]))
	if err != nil {
		batch.Failure = err
		return err
	}

	batch.Widths = append(batch.Widths, width)
	return nil
}

func (t CsiToken) String() string {
	chars := make([]string, len(t.Params))
	for i, b := range t.Params {
		chars[i] = fmt.Sprintf("%c", b)
	}

	bytes := make([]string, len(t.Params))
	for i, b := range t.Params {
		bytes[i] = fmt.Sprintf("%d", b)
	}

	return fmt.Sprintf("CsiToken %s %c [%s]", strings.Join(chars, " "), t.FinalChar, strings.Join(bytes, " "))
}

type UnknownToken struct{}

func (t UnknownToken) String() string {
	return "UnknownToken"
}

type SpecialKey int

func (t SpecialKey) String() string {
	return fmt.Sprintf("SpecialKey: %d %s", t, SpecialKeyName[t])
}

var SpecialKeyName = []string{
	"KEY_F1",
	"KEY_F2",
	"KEY_F3",
	"KEY_F4",
	"KEY_F5",
	"KEY_F6",
	"KEY_F7",
	"KEY_F8",
	"KEY_F9",
	"KEY_F10",
	"KEY_F11",
	"KEY_F12",
	"KEY_UP",
	"KEY_DOWN",
	"KEY_LEFT",
	"KEY_RIGHT",
	"KEY_DELETE",
	"KEY_HOME",
	"KEY_END",
	"KEY_ALT_B",
	"KEY_ALT_D",
	"KEY_ALT_F",
	"KEY_ALT_O",
	"KEY_ALT_DOT",
	"KEY_ALT_SHIFT_R",
	"KEY_CTRL_DELETE",
	"KEY_SHIFT_TAB",
}

const (
	KEY_F1 SpecialKey = iota
	KEY_F2
	KEY_F3
	KEY_F4
	KEY_F5
	KEY_F6
	KEY_F7
	KEY_F8
	KEY_F9
	KEY_F10
	KEY_F11
	KEY_F12

	KEY_UP
	KEY_DOWN
	KEY_LEFT
	KEY_RIGHT

	KEY_DELETE

	KEY_HOME
	KEY_END

	KEY_ALT_B
	KEY_ALT_D
	KEY_ALT_F
	KEY_ALT_O
	KEY_ALT_DOT
	KEY_ALT_SHIFT_R

	KEY_CTRL_DELETE
	KEY_SHIFT_TAB
)

type EofTerminalToken struct{}

func (t EofTerminalToken) String() string {
	return "EOF"
}

type StdinReaderState struct {
	array []byte
	i     int
	n     int
	// record, when not nil, gets every byte read (msh keys).
	record *[]byte
	// read, when not nil, fills the buffer in place of standard input.
	read func([]byte) (int, error)
}

// UnreadByte pushes back the byte most recently returned by ReadByte so the
// next ReadByte returns it again. Every returned byte came from the buffer,
// so one step back is always valid; calling this twice in a row is not.
// It has the io.ByteScanner signature; the error is returned only when
// nothing has been read from the buffer.
func (state *StdinReaderState) UnreadByte() error {
	if state.i == 0 {
		return errors.New("UnreadByte: no byte to unread")
	}
	state.i--
	if state.record != nil && len(*state.record) > 0 {
		*state.record = (*state.record)[:len(*state.record)-1]
	}
	return nil
}

func (state *StdinReaderState) ReadByte() (byte, error) {
	if state.i >= state.n {
		var n int
		var err error
		if state.read != nil {
			n, err = state.read(state.array)
		} else {
			if err := processShellInputGate.beginRead(); err != nil {
				return 0, err
			}
			n, err = os.Stdin.Read(state.array)
			processShellInputGate.endRead()
		}
		if err == nil && n == 0 {
			err = io.EOF
		}
		if err != nil {
			return 0, err
		}

		state.n = n
		state.i = 0
	}
	b := state.array[state.i]
	state.i++
	if state.record != nil {
		*state.record = append(*state.record, b)
	}
	return b, nil
}

func (state *TermState) StdinReader(stdInChan chan byte, pauseChan chan bool) {
	readBuffer := make([]byte, 1024)

	for {
		select {
		case shouldPause := <-pauseChan:
			if shouldPause {
				// Pause reading from stdin
				state.Logf("Pausing stdin reader\n")
				for {
					// Wait for unpause
					shouldUnpause := <-pauseChan
					if !shouldUnpause {
						break
					}
				}
				state.Logf("Unpausing stdin reader\n")
			}
		default:
			// Read char
			if err := processShellInputGate.beginRead(); err != nil {
				fmt.Fprintf(os.Stderr, "Error acquiring shell input: %s\n", err)
				return
			}
			n, err := os.Stdin.Read(readBuffer)
			processShellInputGate.endRead()
			if err != nil {
				if err == io.EOF {
					os.Exit(0)
					return
				} else {
					fmt.Fprintf(os.Stderr, "Error reading from stdin: %s\n", err)
					os.Exit(1)
					return
				}
			}

			for i := range n {
				b := readBuffer[i]

				if b > 32 && b < 127 {
					state.Logf("Sending %c..\n", b)
					stdInChan <- readBuffer[i]
					state.Logf("Sent %c..\n", b)
				} else {
					state.Logf("Sending %d..\n", b)
					stdInChan <- readBuffer[i]
					state.Logf("Sent %d..\n", b)
				}
				// fmt.Fprintf(f, "Sending %d..\n", readBuffer[i])
			}
		}
	}
}

func (state *TermState) readInputToken() (TerminalToken, error) {
	if state.queuedInputIndex < len(state.queuedInput) {
		token := state.queuedInput[state.queuedInputIndex]
		state.queuedInputIndex++

		if state.queuedInputIndex == len(state.queuedInput) {
			clear(state.queuedInput)
			state.queuedInput = state.queuedInput[:0]
			state.queuedInputIndex = 0
		}

		return token, nil
	}

	return state.InteractiveLexer(state.stdInState)
}

// Common Pn Values for ESC [ Pn ~:
// Pn Value	Key	Notes
// 1	Home	Sometimes ESC [ H or ESC [ 7 ~
// 2	Insert
// 3	Delete	The key often labeled "Del" or "Delete
// 4	End	Sometimes ESC [ F or ESC [ 8 ~
// 5	Page Up (PgUp)
// 6	Page Down (PgDn)
// 7	Home	Alternative mapping seen on some terminals
// 8	End	Alternative mapping seen on some terminals
// 11	F1	Often ESC O P in application mode
// 12	F2	Often ESC O Q in application mode
// 13	F3	Often ESC O R in application mode
// 14	F4	Often ESC O S in application mode
// 15	F5
// 17	F6	Note the gap (16 is sometimes used, often not)
// 18	F7
// 19	F8
// 20	F9
// 21	F10
// 23	F11	Note the gap (22 is sometimes used, often not)
// 24	F12
// 25	F13 (Shift+F1)	Sometimes, varies
// 26	F14 (Shift+F2)	Sometimes, varies
// 28	F15 (Shift+F3)	Sometimes, varies
// 29	F16 (Shift+F4)	Sometimes, varies
// 31	F17 (Shift+F5)	Sometimes, varies
// 32	F18 (Shift+F6)	Sometimes, varies
// 33	F19 (Shift+F7)	Sometimes, varies
// 34	F20 (Shift+F8)	Sometimes, varies

// The start marker has already been consumed. Read raw bytes until the exact
// end marker, including across input-buffer boundaries. Similar escape
// sequences and nested start markers are ordinary pasted text.
func readBracketedPaste(reader *StdinReaderState) (TerminalToken, error) {
	const end = "\x1b[201~"
	text := make([]byte, 0, 1024)
	for {
		c, err := reader.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, fmt.Errorf("Error reading bracketed paste: %w", err)
		}
		text = append(text, c)
		if len(text) >= len(end) && string(text[len(text)-len(end):]) == end {
			value := string(text[:len(text)-len(end)])
			value = strings.ReplaceAll(value, "\r\n", "\n")
			value = strings.ReplaceAll(value, "\r", "\n")
			return PasteToken{Text: value}, nil
		}
	}
}

// maxCsiParamBytes bounds the parameters of a CSI sequence the lexer
// reads before it gives up on the sequence. Keys and terminal replies are
// far shorter.
const maxCsiParamBytes = 256

// maxControlStringBytes bounds how much of an unterminated control string
// the lexer will swallow before giving up, so a stray ESC ] in pasted text
// cannot eat every following keystroke.
const maxControlStringBytes = 4096

// skipControlString consumes the body of an OSC, DCS, APC, PM, or SOS string
// whose introducer has already been read. The string ends at BEL or at the
// ST sequence ESC \. An ESC followed by anything else also ends it; that
// byte is pushed back so it is lexed normally. Returns the read error, if any.
func skipControlString(reader *StdinReaderState) error {
	for n := 0; n < maxControlStringBytes; n++ {
		c, err := reader.ReadByte()
		if err != nil {
			return err
		}
		if c == 0x07 {
			return nil
		}
		if c == 0x1b {
			next, err := reader.ReadByte()
			if err != nil {
				return err
			}
			if next != '\\' {
				reader.UnreadByte()
			}
			return nil
		}
	}
	return nil
}

// homeEndKey recognizes the Home and End encodings that carry CSI
// parameters. Terminals never agreed on one: the VT220 editing keypad
// numbering gives ESC[1~ and ESC[4~ (Linux console, screen, tmux, PuTTY),
// rxvt uses ESC[7~ and ESC[8~, and xterm sends ESC[1;<mod>H and
// ESC[1;<mod>F when a modifier is held. The plain xterm forms ESC[H,
// ESC[F, ESC O H, and ESC O F are matched before parameters are read.
// Modifiers are ignored: a modified Home is still Home.
func homeEndKey(final byte, params string) (SpecialKey, bool) {
	switch final {
	case '~':
		switch params {
		case "1", "7":
			return KEY_HOME, true
		case "4", "8":
			return KEY_END, true
		}
	case 'H':
		return KEY_HOME, true
	case 'F':
		return KEY_END, true
	}
	return 0, false
}

// This is intended to a be a lexer for the interactive mode.
// It should be operating in a goroutine.
func (state *TermState) InteractiveLexer(stdinReaderState *StdinReaderState) (TerminalToken, error) {
	var c byte
	var err error

	for {
		// Read char
		// c := <-inputChan
		c, err = stdinReaderState.ReadByte()
		if err != nil {
			if err == io.EOF {
				return EofTerminalToken{}, nil
			} else {
				return nil, fmt.Errorf("Error reading from stdin: %w", err)
				// fmt.Fprintf(state.f, "Error reading from stdin: %s\n", err)
			}
		}

		if c < 128 && c != 27 {
			// If the character is a printable ASCII character, send it to the channel.
			return AsciiToken{Char: c}, nil
		} else if c == 27 { // ESC
			// An ESC that ends what one read returned is Escape: a key's
			// bytes arrive in one read. A read that filled the buffer has
			// more bytes waiting (ai/fm-bindings.typ, section 10.2).
			if stdinReaderState.i >= stdinReaderState.n && stdinReaderState.n < len(stdinReaderState.array) {
				return KeyToken{Code: NamedEscape}, nil
			}
			c, err = stdinReaderState.ReadByte()
			if err != nil {
				if err == io.EOF {
					return EofTerminalToken{}, nil
				} else {
					return nil, fmt.Errorf("Error reading from stdin: %w", err)
				}
			}

			if c == 79 { // 79 = O
				// c = <- inputChan
				c, err = stdinReaderState.ReadByte()
				if err != nil {
					if err == io.EOF {
						return EofTerminalToken{}, nil
					} else {
						return nil, fmt.Errorf("Error reading from stdin: %w", err)
					}
				}

				if c == 80 { // F1
					return KEY_F1, nil
				} else if c == 81 { // F2
					return KEY_F2, nil
				} else if c == 82 { // F3
					return KEY_F3, nil
				} else if c == 83 { // F4
					return KEY_F4, nil
				} else if c == 65 { // Up arrow
					return KEY_UP, nil
				} else if c == 66 { // Down arrow
					return KEY_DOWN, nil
				} else if c == 67 { // Right arrow
					return KEY_RIGHT, nil
				} else if c == 68 { // Left arrow
					return KEY_LEFT, nil
				} else if c == 72 { // ESC O H, Home in application cursor-key mode
					return KEY_HOME, nil
				} else if c == 70 { // ESC O F, End in application cursor-key mode
					return KEY_END, nil
				} else {
					// Unknown escape sequence
					state.Logf("Unknown escape sequence: ESC O %d\n", c)
					return UnknownToken{}, nil
				}
			} else if c == 91 { // 91 = [, CSI
				// read until we get a final char, @ to ~, or 0x40 to 0x7E
				// c = <-inputChan
				c, err = stdinReaderState.ReadByte()
				if err != nil {
					if err == io.EOF {
						return EofTerminalToken{}, nil
					} else {
						return nil, fmt.Errorf("Error reading from stdin: %w", err)
					}
				}

			if c >= 64 && c <= 126 {
				if c == 51 {
						// c = <-inputChan
						c, err = stdinReaderState.ReadByte()
						if err != nil {
							if err == io.EOF {
								return EofTerminalToken{}, nil
							} else {
								return nil, fmt.Errorf("Error reading from stdin: %w", err)
							}
						}

						if c == 126 {
							return KEY_DELETE, nil
							// Delete
						}
					} else if c == 65 {
						// Up arrow
						return KEY_UP, nil
					} else if c == 66 {
						// Down arrow
						return KEY_DOWN, nil
					} else if c == 67 {
						// Right arrow
						return KEY_RIGHT, nil
					} else if c == 68 {
						// Left arrow
						return KEY_LEFT, nil
					} else if c == 70 { // ESC [ F, xterm End
						return KEY_END, nil
					} else if c == 72 { // ESC [ H, xterm Home
						return KEY_HOME, nil
					} else if c == 90 {
						return KEY_SHIFT_TAB, nil
					} else if c == 'P' || c == 'Q' || c == 'S' { // F1, F2, F4 (kitty)
						return KeyToken{Code: letterKeys[c]}, nil
					} else {
						// Unknown escape sequence
						state.Logf("Unknown escape sequence: ESC [ %d\n", c)
						return UnknownToken{}, nil
					}
				} else { // else read until we get a final char, @ to ~, or 0x40 to 0x7E
					byteArray := make([]byte, 0)
					byteArray = append(byteArray, c)
					for {
						// c = <-inputChan
						// fmt.Fprintf(f, "Reading byte for CSI...\n")
						c, err = stdinReaderState.ReadByte()
						if err != nil {
							if err == io.EOF {
								return EofTerminalToken{}, nil
							} else {
								return nil, fmt.Errorf("Error reading from stdin: %w", err)
							}
						}

						if c >= 64 && c <= 126 {
							params := string(byteArray)
							if c == '~' && params == "200" {
								return readBracketedPaste(stdinReaderState)
							} else if c == '~' && params == "201" {
								return UnknownToken{}, nil
							} else if c == '~' && params == "3;5" {
								return KEY_CTRL_DELETE, nil
							} else if c == '~' && params == "3" {
								return KEY_DELETE, nil
							} else if key, ok := homeEndKey(c, params); ok && !strings.Contains(params, ";") {
								return key, nil
							} else if key, ok := decodeCsiKey(c, params); ok {
								return KeyToken{Code: key}, nil
							} else {
								// fmt.Fprintf(f, "Sent CSI token: %d %d\n", c, byteArray)
								return CsiToken{FinalChar: c, Params: byteArray}, nil
							}
						}
						if len(byteArray) >= maxCsiParamBytes {
							// No key or reply is this long: stop waiting for
							// its end.
							return UnknownToken{}, nil
						}
						byteArray = append(byteArray, c)
					}
				}
			} else if c == ']' || c == 'P' || c == '_' || c == '^' || c == 'X' {
				// OSC, DCS, APC, PM, SOS: a string the terminal is sending,
				// such as a colour or version reply. Consume it whole and
				// drop it. Typing its body would hand terminal output to
				// the editor as keystrokes. None of these Alt chords are
				// bound, so no key is lost.
				if err = skipControlString(stdinReaderState); err != nil {
					if err == io.EOF {
						return EofTerminalToken{}, nil
					}
					return nil, fmt.Errorf("Error reading from stdin: %w", err)
				}
				return UnknownToken{}, nil
			} else {
				// ESC and a key in one read: Alt and the key, as the legacy
				// encoding sends it. When Alt and the key has no binding, it
				// is Escape and then the key (HandleToken).
				stdinReaderState.UnreadByte()
				inner, err := state.InteractiveLexer(stdinReaderState)
				if err != nil {
					return nil, err
				}
				if k, ok := keyOfToken(inner); ok {
					return KeyToken{Code: altKey(k), EscOf: k}, nil
				}
				return inner, nil
			}
		} else if c >= 192 && c <= 223 { // 192-223 are the first byte of a 2-byte UTF-8 character{
			// Read the next byte
			var b2 byte
			b2, err = stdinReaderState.ReadByte()
			if err != nil {
				if err == io.EOF {
					return EofTerminalToken{}, nil
				} else {
					return nil, fmt.Errorf("Error reading from stdin: %w", err)
				}
			}

			if b2 >= 128 && b2 <= 191 { // 128-191 are the second byte of a 2-byte UTF-8 character
				// Return the 2-byte UTF-8 character as a single token
				// Convert to rune
				r := rune((int32(b2) & 0x3F) | ((int32(c) & 0x1F) << 6))
				return MutliByteToken{Char: r}, nil
			}
		} else if c >= 224 && c <= 239 { // 224-239 are the first byte of a 3-byte UTF-8 character
			// Read the next two bytes
			var b2, b3 byte
			b2, err = stdinReaderState.ReadByte()
			if err != nil {
				if err == io.EOF {
					return EofTerminalToken{}, nil
				} else {
					return nil, fmt.Errorf("Error reading from stdin: %w", err)
				}
			}
			if b2 >= 128 && b2 <= 191 { // 128-191 are the second byte of a 2-byte UTF-8 character
				b3, err = stdinReaderState.ReadByte()
				if err != nil {
					if err == io.EOF {
						return EofTerminalToken{}, nil
					} else {
						return nil, fmt.Errorf("Error reading from stdin: %w", err)
					}
				}

				if b3 >= 128 && b3 <= 191 { // 128-191 are the third byte of a 3-byte UTF-8 character
					// Return the 3-byte UTF-8 character as a single token
					// Convert to rune
					r := rune((int32(c&0x0F) << 12) | (int32(b2&0x3F) << 6) | int32(b3&0x3F))
					return MutliByteToken{Char: r}, nil
				} else {
					state.Logf("Unknown second byte for 3-byte UTF-8 character: %d\n", b2)
					// return AsciiToken{Char: c}
					return UnknownToken{}, nil
				}
			}
		} else if c >= 240 && c <= 247 { // 240-247 are the first byte of a 4-byte UTF-8 character
			// Read the next three bytes
			var b2, b3, b4 byte
			b2, err = stdinReaderState.ReadByte()
			if err != nil {
				if err == io.EOF {
					return EofTerminalToken{}, nil
				} else {
					return nil, fmt.Errorf("Error reading from stdin: %w", err)
				}
			}
			if b2 >= 128 && b2 <= 191 { // 128-191 are the second byte of a 2-byte UTF-8 character
				b3, err = stdinReaderState.ReadByte()
				if err != nil {
					if err == io.EOF {
						return EofTerminalToken{}, nil
					} else {
						return nil, fmt.Errorf("Error reading from stdin: %w", err)
					}
				}

				if b3 >= 128 && b3 <= 191 { // 128-191 are the third byte of a 3-byte UTF-8 character
					b4, err = stdinReaderState.ReadByte()
					if err != nil {
						if err == io.EOF {
							return EofTerminalToken{}, nil
						} else {
							return nil, fmt.Errorf("Error reading from stdin: %w", err)
						}
					}

					if b4 >= 128 && b4 <= 191 { // 128-191 are the fourth byte of a 4-byte UTF-8 character
						// Return the 4-byte UTF-8 character as a single token
						// Convert to rune
						r := rune((int32(c&0x07) << 18) | (int32(b2&0x3F) << 12) | (int32(b3&0x3F) << 6) | int32(b4&0x3F))
						return MutliByteToken{Char: r}, nil
					} else {
						state.Logf("Unknown third byte for 4-byte UTF-8 character: %d\n", b3)
						// return AsciiToken{Char: c}
						return UnknownToken{}, nil
					}
				} else {
					state.Logf("Unknown second byte for 3-byte UTF-8 character: %d\n", b2)
					// return AsciiToken{Char: c}
					return UnknownToken{}, nil
				}
			}

		} else {
			state.Logf("Unknown start byte: %d\n", c)
			// return AsciiToken{Char: c}
			return UnknownToken{}, nil
		}
	}
}

func (state *TermState) InteractiveMode() error {
	// FUTURE: Maybe Check for CSI u?
	stdInState := &StdinReaderState{
		array: make([]byte, 1024),
		i:     0,
		n:     0,
	}

	state.stdInState = stdInState

	// The abbreviations that were built in, until they move to init.msh
	// (abbrAdd, ai/abbr.typ):
	// "s":  "git status -u",
	// "v":  "nvim",
	// "mk": "mkdir",
	// "ls": "eza -l",
	// "gi": "nvim .gitignore",
	// "a":  "git add",
	// "d":  "git diff -w",
	// "dc": "git diff -w --cached",
	// "c":  "git commit",
	// "p":  "git push",
	// "u":  "'..' cd",
	// "gu": "[git add -u]? ([git status -u];) iff",
	// "ga": "[git add -A]? ([git status -u];) iff",
	// "fp": "git fetch --prune",

	// Save the cooked state once, then apply the explicit raw definition.
	if err := state.saveTerminalState(); err != nil {
		return fmt.Errorf("Error reading terminal state at beginning of interactive mode: %s", err)
	}
	if err := state.enterRawMode(); err != nil {
		return fmt.Errorf("Error setting terminal to raw mode at beginning of interactive mode: %s", err)
	}
	state.Logf("Old state: %v\n", state.oldState)

	defer state.leaveRawMode()

	state.l = NewLexer("", &TokenFile{"REPL"})
	state.p = &MShellParser{lexer: state.l}

	state.detectKittyKeys()
	if err := state.setKittyKeys(true); err != nil {
		return fmt.Errorf("Error enabling the kitty keyboard protocol: %s", err)
	}

	stdLibDefs, err := stdLibDefinitions(&state.stack, state.context, &state.evalState)
	if err != nil {
		return fmt.Errorf("Error loading standard library: %s\n", err)
	}

	state.stdLibDefs = stdLibDefs

	// The lines continue the session the startup files' top-level code
	// was checked in.
	state.checker = &replChecker{session: state.evalState.StartupSession}
	startupErrs := state.evalState.StartupBase.StartupErrors()
	topErrs := state.evalState.StartupTypeErrors
	if len(startupErrs) > 0 || len(topErrs) > 0 {
		state.leaveRawMode()
		if len(startupErrs) > 0 {
			fmt.Fprintln(os.Stderr, "Type errors in the startup files; a line that calls a definition with one is refused:")
			for _, e := range startupErrs {
				fmt.Fprintln(os.Stderr, terminalSafeText(e, true))
			}
		}
		if len(topErrs) > 0 {
			fmt.Fprintln(os.Stderr, "Type errors in the startup files' top-level code, which was not run:")
			for _, e := range topErrs {
				fmt.Fprintln(os.Stderr, terminalSafeText(e, true))
			}
		}
		if err := state.enterRawMode(); err != nil {
			return err
		}
	}
	if len(state.evalState.AbbrWarnings) > 0 {
		state.leaveRawMode()
		state.evalState.printAbbrWarnings()
		if err := state.enterRawMode(); err != nil {
			return err
		}
	}

	history = make([]string, 0)
	state.historyIndex = 0

	// Fill history
	historyDir, err := GetHistoryDir()
	if err == nil {
		state.previousHistory, err = ReadHistory(historyDir)
		if err == nil {
			for _, item := range state.previousHistory {
				// Add to history
				history = append(history, item.Command)
			}
		} else {
			if !os.IsNotExist(err) {
				fmt.Fprintf(os.Stderr, "Error reading history: %s\n", err)
			}
		}
		state.Logf("%d items loaded from history file %s\n", len(state.previousHistory), filepath.Join(historyDir, "msh_history"))
	} else {
		fmt.Fprintf(os.Stderr, "Error getting history directory: %s\n", err)
	}

	err = state.printPrompt()
	if err != nil {
		return fmt.Errorf("Error printing prompt: %s\n", err)
	}

	defer state.TrySaveHistory()
	defer state.resetCursorShape()

	// Backstop against a hang during the exit/cleanup sequence. Registered last
	// so it runs first (defers are LIFO): the watchdog timer starts before
	// TrySaveHistory and term.Restore run, and is cancelled by the eventual
	// os.Exit on a clean shutdown.
	defer startShutdownWatchdog(shutdownTimeout())

	var token TerminalToken
	var end bool

	state.widthCache = WidthCache{Entries: make(map[string]Cells)}


	for {
		if state.currentTabComplete == 0 {
			state.tabCompletions0 = state.tabCompletions0[:0]
		} else {
			state.tabCompletions1 = state.tabCompletions1[:0]
		}

		token, err = state.readInputToken()

		if err != nil {
			state.Logf("Got err from interactive lexer: %s\n", err)
			return err
		}

		// state.Logf("Got token: %s\n", token)
		if _, ok := token.(EofTerminalToken); ok {
			return nil
		}


		// A message about an abbreviation's quote lasts until the next key.
		state.abbrMessage = ""
		end, err = state.HandleToken(token)
		if err != nil {
			return err
		}

		if end {
			break
		}
		err = state.refreshInteractiveDisplay(true)
		if err != nil {
			return err
		}

		// Swap tab completions
		state.currentTabComplete = 1 - state.currentTabComplete
	}

	return nil
}

// Default time budgets for the interactive shutdown sequence. These guard
// against hangs on exit (most commonly slow or stuck filesystem I/O when
// writing the history files, e.g. on a WSL /mnt drive or a network mount).
const (
	defaultHistorySaveTimeout = 2 * time.Second
	defaultShutdownTimeout    = 5 * time.Second
)

// shutdownTimeout returns the overall shutdown budget, allowing an override via
// the MSH_SHUTDOWN_TIMEOUT environment variable (a Go duration such as "3s").
func shutdownTimeout() time.Duration {
	if v, ok := os.LookupEnv("MSH_SHUTDOWN_TIMEOUT"); ok {
		if d, err := time.ParseDuration(strings.TrimSpace(v)); err == nil && d > 0 {
			return d
		}
	}
	return defaultShutdownTimeout
}

// startShutdownWatchdog starts a goroutine that kills the process if shutdown
// does not finish within the timeout. On a normal exit, os.Exit ends the whole
// process, this goroutine included, so nothing needs to be cleaned up here.
//
// The warning is printed from a separate goroutine because a write to stdout
// can block forever (on Windows, for example, while text is selected in the
// console window). If the print were inline and blocked, os.Exit would never
// run and the watchdog itself would hang. The 250ms sleep gives the print a
// chance to appear before the process dies; if the print is still blocked
// after that, we exit without it. The message uses \r\n because the terminal
// may still be in raw mode, where \n alone does not return to column 1.
func startShutdownWatchdog(timeout time.Duration) {
	go func() {
		time.Sleep(timeout)
		go fmt.Fprintf(os.Stdout, "\r\nmsh: shutdown timed out after %s; forcing exit.\r\n", timeout)
		time.Sleep(250 * time.Millisecond)
		os.Exit(1)
	}()
}

// TrySaveHistory writes pending history to disk, but never blocks the shutdown
// for more than defaultHistorySaveTimeout. If the write stalls (e.g. a slow
// mount), we report it on stdout and return so the terminal can still be
// restored cleanly; the leaked writer goroutine is reaped by process exit.
func (state *TermState) TrySaveHistory() {
	done := make(chan struct{})
	go func() {
		state.saveHistory()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(defaultHistorySaveTimeout):
		fmt.Fprintf(os.Stdout, "\r\nmsh: timed out saving history after %s; skipping.\r\n", defaultHistorySaveTimeout)
	}
}

func (state *TermState) saveHistory() {
	if len(historyToSave) == 0 {
		state.Logf("No history to save.\n")
		return
	}

	historyDir, err := GetHistoryDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting history directory: %s\n", err)
		return
	}

	if err := prepareHistoryStorage(historyDir); err != nil {
		fmt.Fprintf(os.Stderr, "Error preparing history storage: %s\n", err)
		return
	}

	// We are going to save 3 files.
	// File 1: Main history made up of records of
	//   1. 8 byte unix timestamp in UTC
	//   2. 8 byte xxHash of the command
	//   3. 8 byte xxHash of the directory
	// File 2: Unique Commands, only escape would be '\n'
	// File 3: Unique Directories, only escape would be '\n'
	// We leave it to the user to clean up duplicates in the commands and directories files.
	historyFile := filepath.Join(historyDir, "msh_history")
	commandFile := filepath.Join(historyDir, "msh_commands")
	directoryFile := filepath.Join(historyDir, "msh_dirs")

	// Open history file for appending
	historyF, err := openHistoryFile(historyFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error opening history file %s: %s\n", historyFile, err)
		return
	}
	defer historyF.Close()

	// Open command file for appending
	commandF, err := openHistoryFile(commandFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error opening command file %s: %s\n", commandFile, err)
		return
	}
	defer commandF.Close()

	// Open directory file for appending
	directoryF, err := openHistoryFile(directoryFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error opening directory file %s: %s\n", directoryFile, err)
		return
	}
	defer directoryF.Close()

	for _, item := range historyToSave {
		// Hash command
		commandHash := xxhash.Sum64String(item.Command)
		directoryHash := xxhash.Sum64String(item.Directory)

		// Write to history file, directly as binary.
		bytes := make([]byte, 8+8+8)
		binary.BigEndian.PutUint64(bytes[0:8], uint64(item.UnixTimeUtc))
		binary.BigEndian.PutUint64(bytes[8:16], commandHash)
		binary.BigEndian.PutUint64(bytes[16:24], directoryHash)

		_, err = historyF.Write(bytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing to history file %s: %s\n", historyFile, err)
			return
		}

		// Write command to command file, escape any newlines.
		_, err = commandF.WriteString(strings.ReplaceAll(item.Command, "\n", "\\n") + "\n")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing to command file %s: %s\n", commandFile, err)
			return
		}

		// Write directory to directory file, escape any newlines.
		_, err = directoryF.WriteString(strings.ReplaceAll(item.Directory, "\n", "\\n") + "\n")
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing to directory file %s: %s\n", directoryFile, err)
			return
		}
	}

	state.Logf("Saved %d history items to %s\n", len(historyToSave), historyFile)

	// Clear history to save
	historyToSave = historyToSave[:0]
}

// Returns boolean 'shouldExit' and integer 'exitCode'
func (state *TermState) ExecuteCurrentCommand() (bool, int) {

	// Defer putting the terminal back in raw mode
	defer func() {
		if err := state.enterRawMode(); err != nil {
			fmt.Fprintf(os.Stderr, "Error setting terminal to raw mode: %s\n", err)
		}
	}()

	state.resetTabCycle()
	state.tabCompletions0 = state.tabCompletions0[:0]
	state.tabCompletions1 = state.tabCompletions1[:0]

	// Add command to history. History and the evaluator keep the line, so
	// it is copied out of the editor's arena.
	currentCommandStr := strings.Clone(string(state.currentCommand))

	// Park the cursor after the last byte so the final echo leaves the
	// terminal cursor on the command's last painted row. The newline below
	// moves down from wherever the cursor is; submitting from an earlier row
	// of a wrapped command would otherwise let output overwrite the rows
	// after it.
	state.index = state.commandEnd()

	// This render clears out history completion and tab completion.
	if err := state.refreshInteractiveDisplay(false); err != nil {
		state.Logf("Error painting submitted command: %s\n", err)
	}

	currentCommandStr = strings.TrimSpace(currentCommandStr)
	if len(currentCommandStr) > 0 {
		history = append(history, currentCommandStr)

		currentDir, err := os.Getwd()
		if err == nil {
			historyToSave = append(historyToSave, HistoryItem{
				UnixTimeUtc: time.Now().Unix(),
				Directory:   currentDir,
				Command:     currentCommandStr,
			})
		}
	}

	state.historyIndex = 0

	// Reset current command
	state.currentCommand = ""
	state.index = 0
	state.widthProbesBlocked = false
	state.resetHistorySearch()

	// Always leave the command row, even for an empty command. Otherwise the
	// cursor stays after the prompt and ensurePromptNewline mistakes it for
	// unterminated program output and prints the marker.
	state.leaveRawMode()
	state.resetCursorShape()
	fmt.Fprintln(os.Stdout)
	// An abbreviation's quote that failed on Enter left the word as it was.
	if state.abbrMessage != "" {
		fmt.Fprint(os.Stderr, terminalSafeText(state.abbrMessage, true))
		state.abbrMessage = ""
	}

	p := state.p
	l := state.l

	state.Logf("Executing Command: '%s'\n", currentCommandStr)
	state.l.resetInput(currentCommandStr)

	// An empty line leaves what the prompt is told about the last line.
	state.lineRan = len(currentCommandStr) > 0
	if state.lineRan {
		state.lineStart = time.Now()
		state.lastLineOk = false
		state.evalState.clearLastExitCode()
	}

	var parsed *MShellFile
	var err error

	if err = state.p.PeekFirstToken(); err != nil {
		goto ParseError
	}

	if p.curr.Type == LITERAL {
		// Check for known commands. If so, we'll essentially wrap the entire command in a list to execute
		literalStr := p.curr.Lexeme

		firstToken, firstTokenIsCmd := state.isFirstTokenBinary([]Token{p.curr})
		if firstTokenIsCmd {
			literalStr = firstToken.Lexeme
		}
		if ((strings.Contains(literalStr, string(os.PathSeparator)) && state.context.Pbm.IsExecutableFile(literalStr)) || firstTokenIsCmd) && !IsDefinitionDefined(literalStr, state.stdLibDefs) {
			// Use the simple CLI parser to handle pipes and redirects
			l.resetInput(currentCommandStr)
			simpleCliParser := NewMShellSimpleCliParser(l)
			pipeline, parseErr := simpleCliParser.Parse()
			if parseErr != nil {
				fmt.Fprintf(os.Stderr, "%s\n", parseErr)
				// Goto PromptPrint
				goto PromptPrint

				// // Reset lexer to original input for normal parsing to attempt
				// l.resetInput(currentCommandStr)
				// p.NextToken()
			} else if pipeline != nil {
				// Directly create the AST without re-parsing
				var toMShellErr error
				parsed, toMShellErr = pipeline.ToMShellFile(state.isWord)
				if toMShellErr != nil {
					fmt.Fprintf(os.Stderr, "\r\nError transforming simple CLI: %s\r\n", toMShellErr)
					fmt.Fprintf(os.Stdout, "\033[1G")
					goto PromptPrint
				}
				state.Logf("Command: %s\n", pipeline.ToMShellString(state.isWord))
			} else {
				// Empty pipeline, reset to original
				l.resetInput(currentCommandStr)
				if err = p.PeekFirstToken(); err != nil {
					goto ParseError
				}
			}
		}
	}

	// Only parse normally if we didn't already create the AST from simple CLI
	if parsed == nil {
		parsed, err = p.ParseFile()
	}
ParseError:
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing input: %s\n", terminalSafeText(err.Error(), true))
		state.finishLine()
		// Reset before printPrompt, which can queue keys while querying the terminal.
		state.index = 0
		err = state.printPrompt()
		if err != nil {
			fmt.Fprint(os.Stderr, err.Error())
			return true, 1
		}

		return false, 0
	}

	// During evaluation, normal terminal output can happen, or TUI apps can be run.
	// So want them to see non-raw mode terminal state.
	state.leaveRawMode()

	// An enum declared on this line constructs values on later lines.
	// Definitions first: a failed enum registration then records nothing,
	// so the corrected line can be entered again.
	if err := state.evalState.CheckDefinitionNames(state.stdLibDefs, parsed.Definitions); err != nil {
		fmt.Fprint(os.Stderr, terminalSafeText(err.Error(), true))
		goto PromptPrint
	}
	// The line runs only if it checks (plan stage 9).
	if state.checker != nil {
		msgs, ok := state.checker.check(parsed)
		for _, m := range msgs {
			fmt.Fprintln(os.Stderr, terminalSafeText(m, true))
		}
		if !ok {
			goto PromptPrint
		}
	}
	if err := state.evalState.RegisterDeclarations(parsed.Items, append(slices.Clone(state.stdLibDefs), parsed.Definitions...)); err != nil {
		if state.checker != nil {
			state.checker.abort()
		}
		fmt.Fprint(os.Stderr, terminalSafeText(err.Error(), true))
		goto PromptPrint
	}
	if state.checker != nil {
		state.checker.commit(state.stack)
	}

	if len(parsed.Definitions) > 0 {
		state.stdLibDefs = append(state.stdLibDefs, parsed.Definitions...)
		state.evalState.AddCompletionDefinitions(parsed.Definitions)
	}

	state.lastLineOk = true
	if len(parsed.Items) > 0 {
		state.initCallStackItem.MShellParseItem = parsed.Items[0]
		state.evalState.ReturnedAtTop = false
		result := state.evalState.Evaluate(parsed.Items, &state.stack, state.context, state.stdLibDefs, state.initCallStackItem)
		state.evalState.printAbbrWarnings()

		if result.ExitCalled {
			return true, result.ExitCode
		}
		// A top-level return ends the session, as it ends a script.
		if result.Success && state.evalState.ReturnedAtTop {
			return true, 0
		}

		if !result.Success {
			state.lastLineOk = false
			fmt.Fprintf(os.Stderr, "Error evaluating input.\n")
			if state.checker != nil {
				if dropped := state.checker.failed(&state.stack); dropped > 0 {
					fmt.Fprintln(os.Stderr, droppedNote(dropped))
				}
			}
		}
	}
	// Getting here is a bug, and the checker's picture of the stack cannot
	// be trusted: clear the stack, which the checker can follow, or exit.
	if state.checker != nil && !state.checker.inSync(state.stack) {
		fmt.Fprint(os.Stderr, lostTrackMessage(state.checker.session.Len(), len(state.stack)))
		if !lostTrackClears(readPromptFromTTY) {
			return true, 1
		}
		state.stack = state.stack[:0]
		state.checker.clearStack()
	}

PromptPrint:
	state.finishLine()
	// Reset before printPrompt, which can queue keys while querying the terminal.
	state.index = 0
	err = state.printPrompt()
	if err != nil {
		fmt.Fprint(os.Stderr, err.Error())
		return true, 1
	}


	return false, 0
}

func (state *TermState) ensurePromptNewline() {
	state.UpdateSize()
	fmt.Fprint(os.Stdout, promptNewlineSequence(state.numCols))
}

// Like fish's PROMPT_SP sequence, fill one screen width from the current
// position. At column one this only sets delayed autowrap, cancelled by CR;
// elsewhere it wraps, leaving the omitted-newline marker after the output.
// Then clear the new prompt line. No terminal input or mode change is needed.
func promptNewlineSequence(columns int) string {
	if columns <= 1 || columns > int(maxTerminalCoordinate) {
		// Without a usable width, preserve output by unconditionally advancing.
		return "\r\n"
	}
	// The existing omitted-newline marker occupies one terminal cell.
	return "\033[0m⏎" + strings.Repeat(" ", columns-1) + "\r⏎ \r\033[K"
}

// finishLine records how the line that just ran ended, for the prompt.
func (state *TermState) finishLine() {
	if !state.lineRan {
		return
	}
	state.lineRan = false
	state.lastLineDuration = time.Since(state.lineStart)
	state.lastLineExit, state.lastLineExitSet = state.evalState.lastExitCode, state.evalState.ranProcess
}

func (state *TermState) printPrompt() error {
	// Get out of raw mode
	state.leaveRawMode()
	state.ensurePromptNewline()
	// The prompt quote runs first, so what it prints comes before the
	// prompt, which again starts on a line of its own.
	var render promptRender
	userPrompt := false
	// The quotes render into the memory of the last prompt's styles, which
	// are not painted again.
	state.promptStyles = nil
	if state.evalState.PromptQuote == nil && state.evalState.RightPromptQuote == nil {
		state.rightPrompt = promptRender{}
	} else {
		// A key typed while the quotes run, such as Enter held down, is kept
		// for the editor. With echo on, the terminal would also show it now:
		// an Enter would leave an empty row above the prompt. A failure
		// leaves echo on.
		turnOffTerminalEcho(state.stdInFd)
		// One watcher for Ctrl-C serves both quotes.
		var running atomic.Pointer[evalCancel]
		stopInterrupts := watchInterrupts(&running)
		render, userPrompt = state.userPrompt(&running)
		// userRightPrompt renders into the last right prompt's memory, so
		// state.rightPrompt still holds it here.
		state.rightPrompt = state.userRightPrompt(&running)
		stopInterrupts()
		state.ensurePromptNewline()
	}

	// Print PWD
	cwd, err := os.Getwd()

	// Print out escape sequence for Windows Terminal/others.
	// Check if we are in windows terminal by looking for WT_SESSION env variable.
	// The directory name is filesystem data: any byte but '/' and NUL is
	// legal in it, so it is never written to the terminal raw. Inside an
	// escape sequence a control byte or ESC \ would end the sequence early
	// and emit the rest as terminal commands.
	if wtSession, ok := os.LookupEnv("WT_SESSION"); ok && len(wtSession) > 0 {
		// Windows Terminal takes a plain path; there is no encoding to hide
		// a control byte in, so such a directory is simply not reported.
		if err == nil && !containsTerminalControl(cwd) {
			fmt.Fprintf(os.Stdout, "\033]9;9;%s\033\\", cwd)
		}
	} else if err == nil {
		// Print using OSC 7
		if hostname, hostErr := os.Hostname(); hostErr == nil {
			fmt.Fprintf(os.Stdout, "\033]7;%s\033\\", directoryFileURL(hostname, cwd))
		}
	}

	if !userPrompt {
		if len(state.homeDir) > 0 && strings.HasPrefix(cwd, state.homeDir) {
			cwd = "~" + cwd[len(state.homeDir):]
		}
		render = defaultPrompt(cwd, err == nil, len(state.stack))
	}
	// The prompt's window title is used when both prompts set one.
	if render.HasTitle {
		writeWindowTitle(render.Title)
	} else if state.rightPrompt.HasTitle {
		writeWindowTitle(state.rightPrompt.Title)
	}

	if err = state.enterRawMode(); err != nil {
		return fmt.Errorf("Error setting terminal to raw mode: %s", err)
	}

	state.UpdateSize()
	read := func() (TerminalToken, error) { return state.InteractiveLexer(state.stdInState) }
	state.promptStyles = render.Styles
	if err := state.paintPrompt(os.Stdout, read, render.Text); err != nil {
		return err
	}
	state.applyCursorShape()
	return nil
}

// Returns the current cursor position as (row, col)
// Row and col are 1-based.
// Extra bytes are returned in case the response contains more than just the cursor position escape codes.
// Returns row, col, err, extraBytes
func (state *TermState) getCurrentPos() (int, int, error) {

	// // var f *os.File
	// if runtime.GOOS == "windows" {
	// local_app_data, ok := os.LookupEnv("LOCALAPPDATA")
	// if !ok {
	// return 0, 0, fmt.Errorf("Error getting LOCALAPPDATA environment variable")
	// }

	// // Make dir LOCALAPPDATA/msh if it doesn't exist
	// err := os.MkdirAll(local_app_data + "/msh", 0755)
	// if err != nil {
	// fmt.Fprintf(os.Stderr, "Error creating directory %s/msh: %s\n", local_app_data, err)
	// os.Exit(1)
	// return 0, 0, err
	// }

	// // Open file for writing
	// f, err := os.OpenFile(local_app_data + "/msh/mshell.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	// if err != nil {
	// fmt.Fprintf(os.Stderr, "Error opening file %s/msh/mshell.log: %s\n", local_app_data, err)
	// os.Exit(1)
	// return 0, 0, err
	// }
	// defer f.Close()
	// } else {
	// // Open file for writing
	// f, err := os.OpenFile("/tmp/mshell.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	// if err != nil {
	// fmt.Fprintf(os.Stderr, "Error opening file /tmp/mshell.log: %s\n", err)
	// os.Exit(1)
	// return 0, 0, err
	// }
	// defer f.Close()
	// }

	// for {
	// fmt.Fprintf(os.Stdout, "\033[6n")
	// // TODO: This needs to handle case where terminal doesn't respond.
	// token, err := state.InteractiveLexer(state.stdInState) // token = <- tokenChan
	// if err != nil {
	// return 0, 0, err
	// }

	// switch t := token.(type) {
	// case CsiToken:
	// if t.FinalChar == 'R' {
	// parsedStr := string(t.Params)
	// // Split on semicolon or colon
	// parts := strings.Split(parsedStr, ";")
	// if len(parts) != 2 {
	// return 0, 0, fmt.Errorf("Invalid response for cursor position")
	// }
	// // Parse row
	// row, err := strconv.Atoi(parts[0])
	// if err != nil {
	// return 0, 0, fmt.Errorf("Invalid response for cursor position")
	// }
	// // Parse column
	// col, err := strconv.Atoi(parts[1])
	// if err != nil {
	// return 0, 0, fmt.Errorf("Invalid response for cursor position")
	// }

	// return row, col, nil
	// }
	// default:
	// state.Logf("Got other token: %v\n", t)
	// // Ignore getting a token that ends the program for now.
	// _, err = state.HandleToken(t)
	// if err != nil {
	// return 0, 0, err
	// }
	// }
	// }

	return state.queryCursorPosition(os.Stdout)
}

var errMalformedCursorReport = errors.New("malformed cursor report")

// queryCursorPosition sends one request and blocks until its reply. Keys that
// arrive first are queued for the editor. A garbled reply is reported as
// errMalformedCursorReport; the reply has still been consumed.
func (state *TermState) queryCursorPosition(writer io.Writer) (int, int, error) {
	if _, err := io.WriteString(writer, "\033[6n"); err != nil {
		return 0, 0, err
	}

	for {
		// Read the terminal directly; queued keys belong to the editor.
		token, err := state.InteractiveLexer(state.stdInState)
		if err != nil {
			return 0, 0, err
		}

		if _, ok := token.(EofTerminalToken); ok {
			return 0, 0, io.EOF
		}

		if reportToken, ok := token.(CsiToken); ok &&
			reportToken.FinalChar == 'R' {
			report, err := parseCursorReport(reportToken)
			if err != nil {
				return 0, 0, fmt.Errorf("%w: %w", errMalformedCursorReport, err)
			}

			return int(report.Row), int(report.Column), nil
		}

		state.queuedInput = append(state.queuedInput, token)
	}

}

func stdLibDefinitions(stack *MShellStack, context ExecuteContext, state *EvalState) ([]MShellDefinition, error) {
	return loadStartupDefinitions(startupLoadOptions{
		version:           mshellVersion,
		allowEnvOverrides: true,
		requireInit:       false,
	}, stack, context, state)
}

func registerTempFileForCleanup(tempFileName string) {
	tempFiles = append(tempFiles, tempFileName)
}

func cleanupTempFiles() {
	for _, tempFile := range tempFiles {
		err := os.Remove(tempFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error removing temp file '%s': %s\n", tempFile, err)
		}
	}
}

func (state *TermState) PushChars(chars []rune) {
	state.replaceText(string(chars), state.index, state.index)
}

func (state *TermState) acceptHistoryCompletion() {
	if len(state.historyComplete) < len(state.currentCommand) {
		return
	}
	state.Logf("History complete: %s\n", string(state.historyComplete))
	state.currentCommand = state.historyComplete
	state.index = state.commandEnd()
	state.resetHistorySearch()
}

func WriteToHistory(command string, directory string, historyFilePath string) error {
	// Each entry is fixed width:
	// 256 bit (32 byte) SHA hash of full directory path where command was run
	// 256 bit (32 byte) SHA hash of command
	// 64 bit (8 byte) timestamp

	// File is stored under the platform history directory, such as ~/.local/share/msh/msh_history
	// or $LOCALAPPDATA/msh/msh_history depending on OS.
	// If the file doesn't exist, create it.

	// var path string
	// if runtime.GOOS == "windows" {
	// localAppData, ok := os.LookupEnv("LOCALAPPDATA")
	// if !ok {
	// fmt.Fprintf(os.Stderr, "Error getting LOCALAPPDATA environment variable\n")
	// os.Exit(1)
	// }
	// path = localAppData + "/mshell/.mshell_history"
	// } else {
	// home, ok := os.LookupEnv("HOME")
	// if !ok {
	// fmt.Fprintf(os.Stderr, "Error getting HOME environment variable\n")
	// os.Exit(1)
	// }

	// path = home + "/.local/share/mshell/.mshell_history"
	// }

	// Check if the directory exists, if not, create it.
	dir := filepath.Dir(historyFilePath)
	err := os.MkdirAll(dir, 0755)
	if err != nil {
		return fmt.Errorf("Error creating directory %s: %s\n", dir, err)
	}

	// Open file for appending
	file, err := os.OpenFile(historyFilePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("Error opening file %s: %s\n", historyFilePath, err)
	}
	defer file.Close()

	// Get SHA hash of directory
	dirHash := sha256.Sum256([]byte(directory))

	// Get SHA hash of command
	commandHash := sha256.Sum256([]byte(command))

	// Get current timestamp
	timestamp := time.Now().Unix()

	var recordSlice [72]byte

	// Add directory hash
	copy(recordSlice[0:32], dirHash[:])
	copy(recordSlice[32:64], commandHash[:])
	binary.BigEndian.PutUint64(recordSlice[64:72], uint64(timestamp))

	// Write to file, atomically with entire record
	_, err = file.Write(recordSlice[:])
	if err != nil {
		return fmt.Errorf("Error writing to file %s: %s\n", historyFilePath, err)
	}
	return nil
}

// HandleToken handles one token from the terminal. A paste is inserted as
// it is; a key goes to the key bindings (Bindings.go). It returns whether
// the shell should end.
func (state *TermState) HandleToken(token TerminalToken) (bool, error) {
	if t, ok := token.(PasteToken); ok {
		state.keys.event(time.Now())
		state.resetTabCycle()
		state.resetLastArgCycle()
		if t.Text != "" {
			state.replaceText(t.Text, state.index, state.index)
		}
		return false, nil
	}
	code, ok := keyOfToken(token)
	if !ok {
		return false, nil
	}
	if t, ok := token.(KeyToken); ok && t.EscOf != 0 && !state.keyUsed(code) {
		if end, err := state.resolveKey(NamedEscape, time.Now()); end || err != nil {
			return end, err
		}
		code = t.EscOf
	}
	return state.resolveKey(code, time.Now())
}

// historyPrev puts the previous history entry on the line, skipping ones
// equal to the line.
func (state *TermState) historyPrev() {
	for state.historyIndex >= 0 && state.historyIndex < len(history) {
		state.historyIndex++
		reverseIndex := len(history) - state.historyIndex
		// Compare current command to history, if the same, skip and continue to search
		if string(state.currentCommand) == string(history[reverseIndex]) {
			continue
		}
		state.currentCommand = SourceText(history[reverseIndex])
		state.index = state.commandEnd()
		state.resetHistorySearch()
		break
	}
}

// historyNext puts the next history entry on the line, or an empty line
// after the newest.
func (state *TermState) historyNext() {
	if state.historyIndex <= 0 {
		state.historyIndex = 0
		return
	}
	if state.historyIndex > len(history) {
		state.historyIndex = len(history)
		return
	}
	for state.historyIndex > 0 && state.historyIndex <= len(history)+1 {
		state.historyIndex--
		if state.historyIndex == 0 {
			state.currentCommand = ""
			state.index = 0
			state.resetHistorySearch()
		} else {
			reverseIndex := len(history) - state.historyIndex
			// Compare current command to history, if the same, skip and continue to search
			if string(state.currentCommand) == string(history[reverseIndex]) {
				continue
			}
			state.currentCommand = SourceText(history[reverseIndex])
			state.index = state.commandEnd()
			state.resetHistorySearch()
		}
		break
	}
}

// completeAtCursor completes the token before the cursor: one match
// replaces it, several replace it with their longest common prefix and
// start tab cycling.
func (state *TermState) completeAtCursor() {
	// Get all files in the current directory

	state.l.allowUnterminatedString = true
	defer func() {
		state.l.allowUnterminatedString = false
	}()

	// Short circuit if we are actively in tab completion mode.
	if state.tabCycleActive && len(state.tabCycleMatches) > 0 {
		state.cycleTabCompletion(1)
		return
	}

	state.resetTabCycle()

	// Completion definitions may keep their arguments, so they get
	// a copy of the line rather than the editor's arena.
	state.l.resetInput(strings.Clone(string(state.currentCommand[0:state.index])))
	tokens, err := state.l.Tokenize()
	if err != nil {
		return
	}
	lastToken := tokens[len(tokens)-1] // EOF when the command has no tokens.
	if len(tokens) > 1 {
		lastToken = tokens[len(tokens)-2]
	}
	prefix, replaceStart := completionTokenPrefix(state.currentCommand, state.index, lastToken)

	// Check if we are in binary completion
	binaryToken, binaryCompletion := state.isFirstTokenBinary(tokens)
	// Only a command line's own words are strings without quotes.
	state.tabQuoteAllWords = !binaryCompletion || inOpenBracket(tokens)

	completionSource := state.currentCommand
	replaceEnd := state.index

	state.Logf("Last token: %s %d\n", lastToken, len(tokens))
	state.Logf("Prefix: %s\n", prefix)

	// Binary specific completions decide what the argument offers.
	var spec *CompletionSpec
	if binaryCompletion {
		isCompletingBinary := prefix != "" && lastToken.Start == binaryToken.Start && lastToken.Line == binaryToken.Line
		if !isCompletingBinary {
			defs := state.evalState.CompletionDefinitions[binaryToken.Lexeme]
			if len(defs) > 0 {
				args := state.completionArgsFromTokens(string(state.currentCommand[0:state.index]), tokens, prefix)
				if defSpec, ok := state.runCompletionDefinitions(defs, args); ok {
					spec = &defSpec
				}
			}
		}
	}

	// Build completion dependencies from current state
	variables := make(map[string]struct{}, len(state.context.Variables))
	for v := range state.context.Variables {
		variables[v] = struct{}{}
	}

	definitions := make([]string, len(state.stdLibDefs))
	for i, def := range state.stdLibDefs {
		definitions[i] = def.Name
	}

	deps := CompletionDeps{
		FS:          OSCompletionFS{Listing: &state.completionListing},
		Env:         OSCompletionEnv{},
		Binaries:    state.context.Pbm,
		Variables:   variables,
		BuiltIns:    BuiltInList,
		Definitions: definitions,
		Abbreviations: state.evalState.commandAbbrWords(),
	}

	prevTokenType := EOF
	if len(tokens) > 1 {
		if replaceStart == state.index {
			prevTokenType = lastToken.Type
		} else if len(tokens) >= 3 {
			prevTokenType = tokens[len(tokens)-3].Type
		}
	}

	input := CompletionInput{
		Prefix:        prefix,
		LastTokenType: lastToken.Type,
		PrevTokenType: prevTokenType,
		NumTokens:     len(tokens),
		InBinaryMode:  binaryCompletion,
		Spec:          spec,
	}

	// Generate completions using the extracted function
	matches, rank := generateRankedCompletions(input, deps)
	allFileMatches := allMatchesAreFiles(matches)

	var insertString string
	state.Logf("Len matches: '%d'\n", len(matches))

	if len(matches) < 5 {
		// Print matches
		state.Logf("Matches: %s\n", strings.Join(GetMatchTexts(matches), ", "))
	}

	if len(matches) == 0 {
		fmt.Fprintf(os.Stdout, "\a")
	} else if len(matches) == 1 {
		// Lex the match and check if we have to quote around it
		insertString = state.buildCompletionInsert(matches[0].Match, lastToken.Type, matches[0].TabMatchType == TABMATCHFILE, quotesWords(matches[0].TabMatchType))

		// Replace the prefex
		state.replaceText(insertString, replaceStart, replaceEnd)
	} else {
		// Print out the longest common prefix. When the typed text is in the
		// middle of the matches, a shared start would replace it with
		// something it is not the start of, so nothing is inserted.
		longestCommonPrefix := ""
		if rank <= rankPrefixIgnoreCase {
			longestCommonPrefix = completionGraphemePrefix(GetMatchTexts(matches))
		}
		state.Logf("Longest common prefix: '%s'\n", longestCommonPrefix)

		if len(longestCommonPrefix) <= len(prefix) {
			// Print bell
			fmt.Fprintf(os.Stdout, "\a")
		} else {
			allQuoteWords := true
			for _, m := range matches {
				allQuoteWords = allQuoteWords && quotesWords(m.TabMatchType)
			}
			longestCommonPrefix = state.buildSharedCompletionInsert(longestCommonPrefix, lastToken.Type, allFileMatches, allQuoteWords)

			// Replace the prefix
			state.replaceText(longestCommonPrefix, replaceStart, replaceEnd)
		}

		tabMatchTexts := GetMatchTexts(matches)
		state.tabCycleActive = true
		state.tabCycleIndex = -1
		state.tabCycleSource = completionSource
		state.tabCycleStart = replaceStart
		state.tabCycleEnd = replaceEnd
		state.tabCycleTokenType = lastToken.Type
		state.tabCycleAllFiles = allFileMatches
		state.tabCycleMatches = append(state.tabCycleMatches[:0], tabMatchTexts...)
		state.tabCycleQuoteWords = state.tabCycleQuoteWords[:0]
		for _, m := range matches {
			state.tabCycleQuoteWords = append(state.tabCycleQuoteWords, quotesWords(m.TabMatchType))
		}
		state.setTabCompletions(tabMatchTexts)
	}
}

func UnmodifiedDir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if IsPathSeparator(path[i]) {
			return path[0 : i+1]
		}
	}
	return ""
}

func HtmlFromInput(input string) string {
	l := NewLexer(input, nil)
	l.emitWhitespace = true
	l.emitComments = true

	tokens, _ := l.Tokenize()

	sb := strings.Builder{}
	sb.WriteString("<code>")
	for i, t := range tokens {
		if t.Type == WHITESPACE {
			sb.WriteString(t.Lexeme)
		} else {
			sb.WriteString("<span class=\"mshell")
			if htmlBaseTypeName(tokens, i) {
				sb.WriteString("BASETYPE")
			} else {
				sb.WriteString(t.Type.String())
			}
			sb.WriteString("\">")
			sb.WriteString(html.EscapeString(t.Lexeme))
			sb.WriteString("</span>")
		}
	}
	sb.WriteString("</code>")
	return sb.String()
}

// htmlBaseTypeName reports whether tokens[i] is a base type name that the
// lexer reads as a plain literal. A name followed by ':' is a dictionary key.
func htmlBaseTypeName(tokens []Token, i int) bool {
	if tokens[i].Type != LITERAL {
		return false
	}
	switch tokens[i].Lexeme {
	case "path", "datetime", "rune", "binary", "null":
	default:
		return false
	}
	for _, next := range tokens[i+1:] {
		if next.Type != WHITESPACE {
			return next.Type != COLON
		}
	}
	return true
}

func runBinCommand(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printBinUsage()
		return 0
	}

	switch args[0] {
	case "add":
		if len(args) != 2 && len(args) != 3 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin add <path>")
			fmt.Fprintln(os.Stderr, "Usage: msh bin add <name> <path>")
			return 1
		}
		if len(args) == 2 {
			return binAddCommand("", args[1])
		}
		return binAddCommand(args[1], args[2])
	case "remove":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin remove <name>")
			return 1
		}
		return binRemoveCommand(args[1])
	case "list":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin list")
			return 1
		}
		return binListCommand()
	case "path":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin path")
			return 1
		}
		return binPathCommand()
	case "edit":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin edit")
			return 1
		}
		return binEditCommand()
	case "audit":
		if len(args) != 1 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin audit")
			return 1
		}
		return binAuditCommand()
	case "debug":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "Usage: msh bin debug <name>")
			return 1
		}
		return binDebugCommand(args[1])
	default:
		fmt.Fprintf(os.Stderr, "Unknown bin command: %s\n", args[0])
		printBinUsage()
		return 1
	}
}

func runCompletionsCommand(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: msh completions <shell>")
		fmt.Fprintln(os.Stderr, "Supported shells: bash, fish, nushell, elvish")
		return 1
	}

	script, ok := completionScript(args[0])
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown shell: %s\n", args[0])
		fmt.Fprintln(os.Stderr, "Supported shells: bash, fish, nushell, elvish")
		return 1
	}

	fmt.Fprint(os.Stdout, script)
	return 0
}

// runAgentHelpCommand prints the language reference written for AI agents,
// doc/mshell.md, which is built into the binary.
func runAgentHelpCommand(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "Usage: msh agent-help")
		fmt.Fprintln(os.Stderr, "Prints the language reference written for AI agents.")
		return 2
	}
	if _, err := os.Stdout.WriteString(doc.AgentHelp); err != nil {
		return 1
	}
	return 0
}

func runEditCommand(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printEditUsage()
		return 0
	}

	if len(args) != 1 {
		printEditUsage()
		return 1
	}

	switch args[0] {
	case "init":
		return editInitCommand()
	default:
		fmt.Fprintf(os.Stderr, "Unknown edit target: %s\n", args[0])
		printEditUsage()
		return 1
	}
}

func completionScript(shell string) (string, bool) {
	switch shell {
	case "bash":
		return bashCompletionScript(), true
	case "fish":
		return fishCompletionScript(), true
	case "nushell":
		return nushellCompletionScript(), true
	case "elvish":
		return elvishCompletionScript(), true
	default:
		return "", false
	}
}

func bashCompletionScript() string {
	return `# bash completion for msh/mshell
_msh_completion() {
    local cur prev cmd sub
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"

    if [[ $COMP_CWORD -eq 1 ]]; then
        if [[ "$cur" == -* ]]; then
            COMPREPLY=( $(compgen -W "--html --lex --parse --type-check-only --version --help -h -c" -- "$cur") )
            return 0
        fi
        COMPREPLY=( $(compgen -W "bin edit lsp completions keys fm agent-help" -- "$cur") )
        return 0
    fi

    cmd="${COMP_WORDS[1]}"
    case "$cmd" in
        bin)
            if [[ $COMP_CWORD -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "add remove list path edit audit debug" -- "$cur") )
                return 0
            fi
            sub="${COMP_WORDS[2]}"
            if [[ "$sub" == "add" ]]; then
                COMPREPLY=( $(compgen -f -- "$cur") )
                return 0
            fi
            return 0
            ;;
        edit)
            COMPREPLY=( $(compgen -W "init" -- "$cur") )
            return 0
            ;;
        completions)
            COMPREPLY=( $(compgen -W "bash fish nushell elvish" -- "$cur") )
            return 0
            ;;
    esac

    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "--html --lex --parse --type-check-only --version --help -h -c" -- "$cur") )
        return 0
    fi

    COMPREPLY=( $(compgen -f -- "$cur") )
    return 0
}

complete -F _msh_completion msh mshell
`
}

func fishCompletionScript() string {
	return `# Succeeds when the words between the command name and the cursor match
# the patterns in $argv, one pattern per word.
function __msh_words_match
    set -l words (commandline -opc)
    set -e words[1]
    test (count $words) -eq (count $argv); or return 1
    for i in (seq (count $argv))
        string match -q -- $argv[$i] $words[$i]; or return 1
    end
    return 0
end

# Succeeds when every word in $argv is an option.
function __msh_all_options
    for word in $argv
        switch $word
            case -c -
                return 1
            case '-*'
                continue
            case '*'
                return 1
        end
    end
    return 0
end

# Succeeds while every word after the command name is an option.
# Options must come before the script; later words go to the script.
function __msh_before_script
    set -l words (commandline -opc)
    set -e words[1]
    __msh_all_options $words
end

# Succeeds when the next word cannot be a file.
function __msh_no_files
    set -l words (commandline -opc)
    set -e words[1]
    # The word after -c is the program text.
    if test "$words[-1]" = -c
        set -e words[-1]
        __msh_all_options $words; and return 0
    end
    switch "$words[1]"
        case bin
            # Only 'bin add' takes a path: add <path> or add <name> <path>.
            if test "$words[2]" = add; and test (count $words) -le 3
                return 1
            end
            return 0
        case edit completions lsp keys fm agent-help
            return 0
    end
    return 1
end

function __msh_register_completions --argument-names cmd
    complete -c $cmd -n __msh_before_script -l html -d 'Render the input as HTML'
    complete -c $cmd -n __msh_before_script -l lex -d 'Print tokens from the input'
    complete -c $cmd -n __msh_before_script -l parse -d 'Print the parsed AST as JSON'
    complete -c $cmd -n __msh_before_script -l type-check-only -d 'Type check the input without running it'
    complete -c $cmd -n __msh_before_script -l version -d 'Print version information'
    complete -c $cmd -n __msh_before_script -s c -x -d 'Execute INPUT as the program'
    complete -c $cmd -n __msh_before_script -s h -l help -d 'Show help'

    complete -c $cmd -n __msh_words_match -a bin -d 'Manage msh_bins.txt entries'
    complete -c $cmd -n __msh_words_match -a edit -d 'Edit common msh files'
    complete -c $cmd -n __msh_words_match -a completions -d 'Print shell completion script'
    complete -c $cmd -n __msh_words_match -a lsp -d 'Run the language server'
    complete -c $cmd -n __msh_words_match -a fm -d 'Open the built-in file manager'
    complete -c $cmd -n __msh_words_match -a keys -d 'Show each key pressed as a key binding writes it'
    complete -c $cmd -n __msh_words_match -a agent-help -d 'Print the language reference written for AI agents'

    complete -c $cmd -f -n __msh_no_files

    complete -c $cmd -n '__msh_words_match bin' -a add -d 'Add/replace a bin entry'
    complete -c $cmd -n '__msh_words_match bin' -a remove -d 'Remove a bin entry by binary name'
    complete -c $cmd -n '__msh_words_match bin' -a list -d 'Print the bin map file contents'
    complete -c $cmd -n '__msh_words_match bin' -a path -d 'Print the msh_bins.txt file path'
    complete -c $cmd -n '__msh_words_match bin' -a edit -d 'Edit the bin map file'
    complete -c $cmd -n '__msh_words_match bin' -a audit -d 'Report invalid or missing bin map entries'
    complete -c $cmd -n '__msh_words_match bin' -a debug -d 'Print PATH/bin map lookup details for a binary'
    complete -c $cmd -n '__msh_words_match bin remove' -a "($cmd bin list 2>/dev/null)"
    complete -c $cmd -n '__msh_words_match bin debug' -a "($cmd bin list 2>/dev/null) (__fish_complete_command)"

    complete -c $cmd -n '__msh_words_match edit' -a init -d 'Edit init.msh'
    complete -c $cmd -n '__msh_words_match completions' -a 'bash fish nushell elvish'
    complete -c $cmd -n '__msh_words_match fm' -a '(__fish_complete_directories)'
end

__msh_register_completions msh
__msh_register_completions mshell
`
}

func nushellCompletionScript() string {
	return `def "msh_completion_shells" [] {
  [bash fish nushell elvish]
}

def "msh_commands" [] {
  [bin edit lsp completions keys fm agent-help]
}

def "msh_bin_subcommands" [] {
  [add remove list path edit audit debug]
}

def "msh_edit_targets" [] {
  [init]
}

export extern "msh" [
  --html
  --lex
  --parse
  --type-check-only
  --version
  --help
  -h
  -c: string
  command?: string@"msh_commands"
  ...args
]

export extern "msh bin" [
  subcommand: string@"msh_bin_subcommands"
  name?: string
  path?: string
]

export extern "msh edit" [
  target: string@"msh_edit_targets"
]

export extern "msh completions" [
  shell: string@"msh_completion_shells"
]

export extern "mshell" [
  --html
  --lex
  --parse
  --type-check-only
  --version
  --help
  -h
  -c: string
  command?: string@"msh_commands"
  ...args
]

export extern "mshell bin" [
  subcommand: string@"msh_bin_subcommands"
  name?: string
  path?: string
]

export extern "mshell edit" [
  target: string@"msh_edit_targets"
]

export extern "mshell completions" [
  shell: string@"msh_completion_shells"
]
`
}

func elvishCompletionScript() string {
	return `fn _msh_complete { |@args|
  if (== (count $args) 0) {
    put bin edit lsp completions keys fm agent-help --html --lex --parse --type-check-only --version --help -h -c
    return
  }

  var cmd = $args[0]
  if (== $cmd bin) {
    if (<= (count $args) 2) {
      put add remove list path edit audit debug
    }
    return
  }

  if (== $cmd edit) {
    if (<= (count $args) 2) {
      put init
    }
    return
  }

  if (== $cmd completions) {
    put bash fish nushell elvish
  }
}

set edit:completion:arg-completer[msh] = $_msh_complete
set edit:completion:arg-completer[mshell] = $_msh_complete
`
}

func printBinUsage() {
	fmt.Fprintln(os.Stdout, "Usage: msh bin <command>")
	fmt.Fprintln(os.Stdout, "")
	fmt.Fprintln(os.Stdout, "Commands:")
	fmt.Fprintln(os.Stdout, "  add <path>       Add/replace a bin entry for the binary at <path>")
	fmt.Fprintln(os.Stdout, "  add <name> <path> Add/replace a bin entry named <name> for <path>")
	fmt.Fprintln(os.Stdout, "  remove <name> Remove a bin entry by binary name")
	fmt.Fprintln(os.Stdout, "  list         Print the bin map file contents")
	fmt.Fprintln(os.Stdout, "  path         Print the msh_bins.txt file path")
	fmt.Fprintln(os.Stdout, "  edit         Edit the bin map file in $EDITOR or the platform default opener")
	fmt.Fprintln(os.Stdout, "  audit        Report invalid or missing bin map entries")
	fmt.Fprintln(os.Stdout, "  debug <name> Print PATH/bin map lookup details for a binary")
}

func printEditUsage() {
	fmt.Fprintln(os.Stdout, "Usage: msh edit <init>")
	fmt.Fprintln(os.Stdout, "")
	fmt.Fprintln(os.Stdout, "Targets:")
	fmt.Fprintln(os.Stdout, "  init  Edit the current init.msh file (or MSHINIT when set)")
}

func defaultAppCommand(path string, goos string) (string, []string, error) {
	switch goos {
	case "linux":
		return "xdg-open", []string{path}, nil
	case "windows":
		escapedPath := strings.ReplaceAll(path, "'", "''")
		psCmd := "Start-Process -FilePath '" + escapedPath + "'"
		return "powershell.exe", []string{"-NoProfile", "-Command", psCmd}, nil
	case "darwin":
		return "open", []string{path}, nil
	default:
		return "", nil, fmt.Errorf("No default opener is configured for OS '%s'", goos)
	}
}

// runAttachedCommand runs a program with the terminal attached, as an
// editor needs.
var runAttachedCommand = func(name string, args []string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// defaultOpenerTimeout is how long msh waits for the default opener.
const defaultOpenerTimeout = 10 * time.Second

var errDefaultOpenerTimedOut = errors.New("default opener timed out")

// runDefaultOpener runs the platform's default opener and returns what it
// wrote to stderr. Stderr goes to a temporary file rather than a pipe: a
// program the opener starts in the background keeps the opener's stderr,
// and waiting on a pipe would wait for that program to exit.
var runDefaultOpener = func(name string, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultOpenerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = nil

	stderrFile, tempErr := os.CreateTemp("", "msh-opener-*.txt")
	if tempErr == nil {
		defer os.Remove(stderrFile.Name())
		defer stderrFile.Close()
		cmd.Stderr = stderrFile
	}

	err := cmd.Run()
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		err = errDefaultOpenerTimedOut
	}

	output := ""
	if tempErr == nil {
		if _, seekErr := stderrFile.Seek(0, io.SeekStart); seekErr == nil {
			data, _ := io.ReadAll(io.LimitReader(stderrFile, 8192))
			output = string(data)
		}
	}
	return output, err
}

// openFileError says why a file could not be opened: what msh tried, how
// each attempt went, and what the user can do about it.
type openFileError struct {
	steps []string
	hint  string
}

func (e *openFileError) Error() string {
	text := strings.Join(e.steps, "\n")
	if e.hint != "" {
		text += "\n" + e.hint
	}
	return text
}

// describeStartFailure says why program could not be started. label
// names the program in the message, for example "The editor in EDITOR
// (nvim)".
func describeStartFailure(label string, program string, err error) string {
	// An *exec.Error means the program was not found before starting it.
	// Any other error came from the system when starting it.
	var lookErr *exec.Error
	if errors.As(err, &lookErr) {
		switch {
		case errors.Is(err, exec.ErrNotFound):
			return fmt.Sprintf("%s was not found on PATH.", label)
		case errors.Is(err, os.ErrNotExist):
			return fmt.Sprintf("%s does not exist.", label)
		case errors.Is(err, os.ErrPermission):
			return fmt.Sprintf("%s is not executable.", label)
		default:
			return fmt.Sprintf("%s could not be found: %s", label, lookErr.Err)
		}
	}

	// A program named by a path is not looked up first, so a missing or
	// non-executable file shows up here, when starting it.
	if !strings.ContainsAny(program, `/\`) {
		if resolved, err := exec.LookPath(program); err == nil {
			program = resolved
		}
	}
	info, statErr := os.Stat(program)
	switch {
	case errors.Is(statErr, os.ErrNotExist):
		return fmt.Sprintf("%s does not exist.", label)
	case statErr == nil && info.IsDir():
		return fmt.Sprintf("%s is a directory, not a program.", label)
	case statErr == nil && runtime.GOOS != "windows" && info.Mode()&0111 == 0:
		return fmt.Sprintf("%s is not executable.", label)
	}

	reason := err
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		reason = pathErr.Err
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("%s exists, but could not be started: %s. If it is a script, the interpreter on its #! line may be missing.", label, reason)
	}
	return fmt.Sprintf("%s could not be started: %s.", label, reason)
}

// indentOutput indents each line of a program's output under a step.
func indentOutput(output string) string {
	lines := strings.Split(strings.TrimRight(output, "\r\n \t"), "\n")
	for i, line := range lines {
		lines[i] = "    " + strings.TrimRight(line, "\r")
	}
	return strings.Join(lines, "\n")
}

// xdgOpenExitMeaning says what an xdg-open exit status means, from the
// xdg-open manual.
func xdgOpenExitMeaning(code int) string {
	switch code {
	case 1:
		return "xdg-open rejected its arguments."
	case 2:
		return "xdg-open could not find the file."
	case 3:
		return "xdg-open found no program it could use to open this kind of file."
	case 4:
		return "xdg-open started a program to open the file, and that program failed."
	case 5:
		return "xdg-open does not have permission to read the file."
	default:
		return ""
	}
}

// openPathInEditorOrDefaultApp opens path in EDITOR. When EDITOR is not
// set, or its program cannot be started, it opens path with the
// platform's default opener. An editor that starts and then fails is
// reported as is: the default opener is not tried after it.
func openPathInEditorOrDefaultApp(path string) error {
	failure := &openFileError{}

	editor := strings.TrimSpace(os.Getenv("EDITOR"))
	editorHint := ""
	if editor == "" {
		failure.steps = append(failure.steps, "EDITOR is not set, so msh tried the system's default opener.")
		editorHint = "To fix this, set EDITOR to the editor you use (for example, nvim), or open the file yourself."
	} else {
		err := runAttachedCommand(editor, []string{path})
		if err == nil {
			return nil
		}

		label := fmt.Sprintf("The editor in EDITOR (%s)", editor)
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			failure.steps = append(failure.steps, fmt.Sprintf("%s started, but failed: %s.", label, exitErr))
			failure.hint = "The editor's own messages, if it printed any, are above."
			return failure
		}

		failure.steps = append(failure.steps, describeStartFailure(label, editor, err))
		if fields := strings.Fields(editor); len(fields) > 1 {
			if _, lookErr := exec.LookPath(fields[0]); lookErr == nil {
				failure.steps = append(failure.steps, fmt.Sprintf("msh runs EDITOR as one program name and does not split arguments off it, so it looked for a program named '%s' rather than running %s with arguments.", editor, fields[0]))
			}
		}
		failure.steps = append(failure.steps, "msh then tried the system's default opener.")
		editorHint = "To fix this, set EDITOR to the name of an editor on PATH or to the full path of one, or open the file yourself."
	}

	command, args, err := defaultAppCommand(path, runtime.GOOS)
	if err != nil {
		failure.steps = append(failure.steps, err.Error()+".")
		failure.hint = editorHint
		return failure
	}

	output, err := runDefaultOpener(command, args)
	if err == nil {
		return nil
	}

	var exitErr *exec.ExitError
	switch {
	case errors.Is(err, errDefaultOpenerTimedOut):
		failure.steps = append(failure.steps, fmt.Sprintf("The default opener (%s) did not finish within %s, so msh stopped it.", command, defaultOpenerTimeout))
	case errors.As(err, &exitErr):
		failure.steps = append(failure.steps, fmt.Sprintf("The default opener (%s) failed: %s.", command, exitErr))
		if command == "xdg-open" {
			if meaning := xdgOpenExitMeaning(exitErr.ExitCode()); meaning != "" {
				failure.steps = append(failure.steps, meaning)
			}
		}
	default:
		failure.steps = append(failure.steps, describeStartFailure(fmt.Sprintf("The default opener (%s)", command), command, err))
		if command == "xdg-open" && errors.Is(err, exec.ErrNotFound) {
			failure.steps = append(failure.steps, "xdg-open usually comes in the xdg-utils package.")
		}
	}

	if strings.TrimSpace(output) != "" {
		failure.steps = append(failure.steps, fmt.Sprintf("%s printed:\n%s", command, indentOutput(output)))
	}

	// xdg-open only starts graphical programs when one of these is set.
	ranOpener := exitErr != nil || errors.Is(err, errDefaultOpenerTimedOut)
	if command == "xdg-open" && ranOpener && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		failure.steps = append(failure.steps, "Neither DISPLAY nor WAYLAND_DISPLAY is set, so xdg-open cannot start a graphical program. A shell started outside the desktop session, for example through sudo, su, or ssh, often lacks them. In WSL, WSLg sets them.")
	}

	failure.hint = editorHint
	return failure
}

// printOpenFileError reports that the file at path, described by
// description (for example "user init file for v0.14.0"), could not be
// opened for editing.
func printOpenFileError(description string, path string, err error) {
	fmt.Fprintf(os.Stderr, "Error: could not open the %s: %s\n", description, path)
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		if _, dirErr := os.Stat(filepath.Dir(path)); errors.Is(dirErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "  The file does not exist yet, and neither does its directory %s.\n", filepath.Dir(path))
		} else {
			fmt.Fprintln(os.Stderr, "  The file does not exist yet.")
		}
	}

	var openErr *openFileError
	if !errors.As(err, &openErr) {
		fmt.Fprintf(os.Stderr, "  %s\n", err)
		return
	}
	for _, step := range openErr.steps {
		fmt.Fprintf(os.Stderr, "  %s\n", step)
	}
	if openErr.hint != "" {
		fmt.Fprintln(os.Stderr, openErr.hint)
	}
}

func binAddCommand(nameArg string, pathArg string) int {
	absPath, err := filepath.Abs(pathArg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving path '%s': %s\n", pathArg, err)
		return 1
	}

	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "Error: file does not exist: %s\n", absPath)
			return 1
		}
		fmt.Fprintf(os.Stderr, "Error: cannot stat file %s: %s\n", absPath, err)
		return 1
	}
	if info.IsDir() {
		fmt.Fprintf(os.Stderr, "Error: path is a directory: %s\n", absPath)
		return 1
	}

	name := ""
	if nameArg == "" {
		name = filepath.Base(absPath)
	} else {
		name = strings.TrimSpace(nameArg)
		if name == "" {
			fmt.Fprintln(os.Stderr, "Error: bin name must not be empty")
			return 1
		}
	}
	if hasPathSeparator(name) {
		fmt.Fprintf(os.Stderr, "Error: bin name must not include path separators: %s\n", name)
		return 1
	}

	mapPath, lines, err := readBinMapLines()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading bin map: %s\n", err)
		return 1
	}

	filtered := make([]string, 0, len(lines))
	for _, line := range lines {
		entry, ok := parseBinMapLine(line)
		if ok && binNameMatches(entry.Name, name) {
			continue
		}
		filtered = append(filtered, line)
	}
	filtered = append(filtered, name+"\t"+absPath)

	if err := writeBinMapLines(mapPath, filtered); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing bin map: %s\n", err)
		return 1
	}

	return 0
}

func binRemoveCommand(name string) int {
	name = strings.TrimSpace(name)
	if name == "" {
		fmt.Fprintln(os.Stderr, "Error: bin name must not be empty")
		return 1
	}
	if hasPathSeparator(name) {
		fmt.Fprintf(os.Stderr, "Error: bin name must not include path separators: %s\n", name)
		return 1
	}

	mapPath, lines, err := readBinMapLines()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading bin map: %s\n", err)
		return 1
	}

	filtered := make([]string, 0, len(lines))
	for _, line := range lines {
		entry, ok := parseBinMapLine(line)
		if ok && binNameMatches(entry.Name, name) {
			continue
		}
		filtered = append(filtered, line)
	}

	if err := writeBinMapLines(mapPath, filtered); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing bin map: %s\n", err)
		return 1
	}

	return 0
}

func binPathCommand() int {
	path, err := BinMapPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving bin map path: %s\n", err)
		return 1
	}
	fmt.Fprintln(os.Stdout, path)
	return 0
}

func binListCommand() int {
	_, lines, err := readBinMapLines()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading bin map: %s\n", err)
		return 1
	}

	if len(lines) == 0 {
		return 0
	}

	content := strings.Join(lines, "\n")
	fmt.Fprintln(os.Stdout, content)
	return 0
}

func binEditCommand() int {
	path, err := ensureBinMapFile()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error preparing bin map file: %s\n", err)
		return 1
	}

	if err := openPathInEditorOrDefaultApp(path); err != nil {
		printOpenFileError("bin map file", path, err)
		return 1
	}

	return 0
}

func editInitCommand() int {
	initSpec, err := getInitFileSpec(startupLoadOptions{
		version:           mshellVersion,
		allowEnvOverrides: true,
		requireInit:       false,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving init file: %s\n", err)
		return 1
	}

	if err := openPathInEditorOrDefaultApp(initSpec.path); err != nil {
		printOpenFileError(initSpec.description, initSpec.path, err)
		return 1
	}

	return 0
}

func binAuditCommand() int {
	mapPath, err := BinMapPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving bin map path: %s\n", err)
		return 1
	}

	if _, err := os.Stat(mapPath); err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(os.Stdout, "Bin map file does not exist: %s\n", mapPath)
			return 1
		}
		fmt.Fprintf(os.Stderr, "Error checking bin map file: %s\n", err)
		return 1
	}

	_, lines, err := readBinMapLines()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading bin map: %s\n", err)
		return 1
	}

	issues := make([]string, 0)
	seenNames := make(map[string]bool)
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Split(trimmed, "\t")
		if len(fields) != 2 {
			issues = append(issues, fmt.Sprintf("invalid-format: line %d", idx+1))
			continue
		}
		name := strings.TrimSpace(fields[0])
		path := strings.TrimSpace(fields[1])
		if name == "" || path == "" {
			issues = append(issues, fmt.Sprintf("invalid-format: line %d", idx+1))
			continue
		}

		normalizedName := normalizeBinName(name)
		if seenNames[normalizedName] {
			issues = append(issues, fmt.Sprintf("duplicate-name: %s %s", name, path))
		} else {
			seenNames[normalizedName] = true
		}

		if hasPathSeparator(name) {
			issues = append(issues, fmt.Sprintf("invalid-name: %s %s", name, path))
		}

		if !filepath.IsAbs(path) {
			issues = append(issues, fmt.Sprintf("not-absolute: %s %s", name, path))
		}

		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				issues = append(issues, fmt.Sprintf("missing: %s %s", name, path))
			} else {
				issues = append(issues, fmt.Sprintf("missing: %s %s (%s)", name, path, err))
			}
			continue
		}

		if info.Mode() & os.ModeSymlink != 0 {
			if _, err := os.Stat(path); err != nil {
				issues = append(issues, fmt.Sprintf("bad-symlink: %s %s", name, path))
			}
		}

		if ok, err := isExecutableForAudit(path); err == nil && !ok {
			issues = append(issues, fmt.Sprintf("\033[31mnot-executable: %s %s\033[0m", name, path))
		}
	}

	if len(issues) == 0 {
		fmt.Fprintln(os.Stdout, "No issues found.")
		return 0
	}

	for _, issue := range issues {
		fmt.Fprintln(os.Stdout, issue)
	}

	return 1
}

func binDebugCommand(name string) int {
	mapPath, err := BinMapPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving bin map path: %s\n", err)
		return 1
	}

	fmt.Fprintf(os.Stdout, "Bin map file: %s\n", mapPath)

	entries, err := loadBinMapEntries()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading bin map: %s\n", err)
		return 1
	}

	var binMapPath string
	for _, entry := range entries {
		if binNameMatches(entry.Name, name) {
			binMapPath = entry.Path
		}
	}

	if binMapPath == "" {
		fmt.Fprintln(os.Stdout, "Checked msh_bins.txt: not found")
	} else {
		if _, err := os.Stat(binMapPath); err != nil {
			if os.IsNotExist(err) {
				fmt.Fprintf(os.Stdout, "Checked msh_bins.txt: \033[31mfound at %s (missing)\033[0m\n", binMapPath)
			} else {
				fmt.Fprintf(os.Stdout, "Checked msh_bins.txt: \033[31mfound at %s (error: %s)\033[0m\n", binMapPath, err)
			}
		} else {
			if ok, err := isExecutableForAudit(binMapPath); err == nil && !ok {
				fmt.Fprintf(os.Stdout, "Checked msh_bins.txt: \033[31mfound at %s (not executable)\033[0m\n", binMapPath)
			} else {
				fmt.Fprintf(os.Stdout, "Checked msh_bins.txt: \033[32mfound at %s\033[0m\n", binMapPath)
			}
		}
	}

	pathEnv := os.Getenv("PATH")
	foundPath := ""
	if pathEnv == "" {
		fmt.Fprintln(os.Stdout, "PATH is empty")
	} else {
		pathSep := ":"
		if runtime.GOOS == "windows" {
			pathSep = ";"
		}
		pathItems := strings.Split(pathEnv, pathSep)
		sawNotExecutable := false
		for _, dir := range pathItems {
			if dir == "" {
				continue
			}
			candidate, status := findBinaryInDirDetailed(dir, name)
			switch status {
			case binSearchFound:
				fmt.Fprintf(os.Stdout, "Searched PATH: %s -> \033[32mfound %s\033[0m\n", dir, candidate)
				if foundPath == "" {
					foundPath = candidate
				}
			case binSearchNotExecutable:
				sawNotExecutable = true
				fmt.Fprintf(os.Stdout, "Searched PATH: %s -> \033[31mfound %s (not executable)\033[0m\n", dir, candidate)
			case binSearchDirNotAvailable:
				fmt.Fprintf(os.Stdout, "Searched PATH: %s -> \033[31mdirectory not available\033[0m\n", dir)
			case binSearchPathEntryIsFile:
				fmt.Fprintf(os.Stdout, "Searched PATH: %s -> \033[31mPATH entry is a file, not a directory\033[0m\n", dir)
			default:
				fmt.Fprintf(os.Stdout, "Searched PATH: %s -> not found\n", dir)
			}
		}

		if foundPath == "" {
			if sawNotExecutable {
				fmt.Fprintln(os.Stdout, "PATH lookup result: only non-executable matches")
			} else {
				fmt.Fprintln(os.Stdout, "PATH lookup result: not found")
			}
		} else {
			fmt.Fprintf(os.Stdout, "PATH lookup result: \033[32m%s\033[0m\n", foundPath)
		}
	}

	if binMapPath != "" {
		fmt.Fprintf(os.Stdout, "Resolved by msh_bins.txt: \033[32m%s\033[0m\n", binMapPath)
	} else {
		fmt.Fprintln(os.Stdout, "Resolved by msh_bins.txt: not found")
	}

	success := false
	if binMapPath != "" {
		fmt.Fprintf(os.Stdout, "Final result: \033[32m%s -> %s from msh_bins.txt\033[0m\n", name, binMapPath)
		success = true
	} else if foundPath != "" {
		fmt.Fprintf(os.Stdout, "Final result: \033[32m%s -> %s from PATH\033[0m\n", name, foundPath)
		success = true
	} else {
		fmt.Fprintf(os.Stdout, "Final result: \033[31m%s -> not found\033[0m\n", name)
	}

	if success {
		return 0
	}
	return 1
}

func isExecutableForAudit(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}

	if runtime.GOOS == "windows" {
		ext := strings.ToUpper(filepath.Ext(info.Name()))
		switch ext {
		case ".EXE", ".CMD", ".BAT", ".COM", ".MSH":
			return true, nil
		default:
			return false, nil
		}
	}

	return (info.Mode() & 0111) != 0, nil
}

func hasPathSeparator(name string) bool {
	return strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\\')
}

func normalizeBinName(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

type binSearchStatus int

const (
	binSearchNotFound binSearchStatus = iota
	binSearchFound
	binSearchNotExecutable
	binSearchDirNotAvailable
	binSearchPathEntryIsFile
)

func findBinaryInDirDetailed(dir string, name string) (string, binSearchStatus) {
	// Short-circuit on non-statable directory
	info, err := os.Stat(dir)
	if err != nil {
		return "", binSearchDirNotAvailable
	}
	if !info.IsDir() {
		return "", binSearchPathEntryIsFile
	}

	if runtime.GOOS == "windows" {
		pathExts := []string{".EXE", ".CMD", ".BAT", ".COM", ".MSH"}
		upperName := strings.ToUpper(name)
		hasExt := false
		for _, ext := range pathExts {
			if strings.HasSuffix(upperName, ext) {
				hasExt = true
				break
			}
		}
		if hasExt {
			candidate := filepath.Join(dir, name)
			if _, err := os.Stat(candidate); err == nil {
				return candidate, binSearchFound
			}
			return "", binSearchNotFound
		} else {
			for _, ext := range pathExts {
				candidate := filepath.Join(dir, name+ext)
				if _, err := os.Stat(candidate); err == nil {
					return candidate, binSearchFound
				}
			}
			return "", binSearchNotFound
		}
	} else { // Non-windows
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil {
			return "", binSearchNotFound
		}
		if info.Mode() & 0111 == 0 {
			return candidate, binSearchNotExecutable
		}
		return candidate, binSearchFound
	}
}

func writeBinMapLines(path string, lines []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	content := strings.Join(lines, "\n")
	if len(lines) > 0 {
		content += "\n"
	}

	return os.WriteFile(path, []byte(content), 0644)
}
