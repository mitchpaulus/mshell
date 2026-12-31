package main
import (
	"errors"
	"os"
	"strings"
	"sort"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"golang.org/x/sys/windows"
	"fmt"
)

// classifyStartError maps a CreateProcess() failure to a negative exit code that
// carries the raw Windows system error verbatim: -(1024 + winErr). The 1024 base
// keeps these clear of the POSIX errno band so the two error spaces never collide
// when codes are compared. No lookup table — the number is the answer.
func classifyStartError(err error) int {
	var errno syscall.Errno
	if errors.As(err, &errno) && errno != 0 {
		return -(1024 + int(errno))
	}
	return ExitStartUnknown
}

// signalExitCode is a no-op on Windows: there are no POSIX signals, so process
// termination always surfaces as a normal exit code.
func signalExitCode(ps *os.ProcessState) (int, bool) {
	return 0, false
}

// Windows CTRL-C handling
// When a subprocess is running, we track its process group ID so we can forward CTRL-C to it.
var (
	foregroundPgidMu    sync.Mutex
	foregroundPgid      uint32 // Process group ID of the current foreground process (0 if none)
	ctrlHandlerInstalled bool
)

const nullDevice = "NUL"

type PathBinManager struct {
	currPath []string
	binaryPaths map[string]WinBinaryPath // Key here is uppercase binary name
	// names holds every OriginalFileName in binaryPaths, sorted.
	names []string
	pathExts []string
}

type WinBinaryPath struct {
	OriginalFileName string
	FullPath string
}

func (pbm *PathBinManager) Matches(search string) ([]string) {
	var matches []string
	for binName, winBinaryPath := range pbm.binaryPaths {
		if strings.HasPrefix(binName, strings.ToUpper(search)) {
			matches = append(matches, winBinaryPath.OriginalFileName)
		}
	}
	sort.Strings(matches)
	return matches
}

func (pbm *PathBinManager) EachName(fn func(name string)) {
	for _, name := range pbm.names {
		fn(name)
	}
}

func (pbm *PathBinManager) Lookup(binName string) (string, bool) {

	// Check if the binary name is already in the map
	if path, exists := pbm.binaryPaths[strings.ToUpper(binName)]; exists {
		return path.FullPath, true
	}

	// Loop through extensions and check if the binary name with each extension exists
	for _, ext := range pbm.pathExts {
		if path, exists := pbm.binaryPaths[strings.ToUpper(binName+ext)]; exists {
			return path.FullPath, true
		}
	}

	return "", false
}

func (pbm *PathBinManager) IsExecutableFile(path string) bool {
	fileInfo, err := os.Stat(path)

	if err != nil || !fileInfo.Mode().IsRegular() {
		return false
	}

	// Check if the file is executable, based on the file extensions
	for _, ext := range pbm.pathExts {
		if strings.HasSuffix(strings.ToUpper(fileInfo.Name()), ext) {
			return true
		}
	}

	return false
}

func (pbm *PathBinManager) ExecuteArgs(execPath string) ([]string, error) {
	// Check extension
	if strings.HasSuffix(strings.ToUpper(execPath), ".EXE") {
		return []string{execPath}, nil
	}

	if strings.HasSuffix(strings.ToUpper(execPath), ".CMD") {
		return []string{"CMD.EXE", "/C", execPath}, nil
	}

	if strings.HasSuffix(strings.ToUpper(execPath), ".BAT") {
		return []string{"CMD.EXE", "/C", execPath}, nil
	}

	if strings.HasSuffix(strings.ToUpper(execPath), ".COM") {
		return []string{execPath}, nil
	}

	if strings.HasSuffix(strings.ToUpper(execPath), ".MSH") {
		// Find the msh.exe executable path
		mshPath, exists := pbm.Lookup("MSH.EXE")
		if !exists {
			return nil, os.ErrNotExist
		}

		return []string{ mshPath, execPath }, nil
	}

	return nil, os.ErrNotExist
}

func NewPathBinManager() IPathBinManager {
	pbm := PathBinManager {}
	pbm.Update()
	return &pbm
}

func (pbm *PathBinManager) Update() {
	// Get the current path from the environment
	currPath, exists := os.LookupEnv("PATH")
	var currPathSlice []string
	if !exists {
		currPathSlice = make([]string, 0)
	} else {
		currPathSlice = strings.Split(currPath, ";")
	}


	// We don't really use the PATHEXT as intended by Windows.
	// So going to hardcode in the extensions we handle above.
	// The other reason to not rely on PATHEXT is that will usually require administrator privelages,
	// and there is some part of mshell existenance that is because I needed programming power
	// without having to call my IT department.
	pathExtsSlice := []string{".EXE", ".CMD", ".BAT", ".COM", ".MSH"}

	// pathExts, exists := os.LookupEnv("PATHEXT")
	// var pathExtsSlice []string
	// if !exists {
		// pathExtsSlice = []string{".EXE", ".CMD", ".BAT", ".COM"}
	// } else {
		// rawExts := strings.Split(pathExts, ";")
		// pathExtsSlice = make([]string, 0, len(rawExts))
		// for _, ext := range rawExts {
			// // Check that the extension starts with a dot and has a minimum length of 2
			// if len(ext) < 2 || ext[0] != '.' {
				// continue
			// }
			// // Convert to uppercase and add to the slice
			// pathExtsSlice = append(pathExtsSlice, strings.ToUpper(ext))
		// }
	// }

	binaryPaths := make(map[string]WinBinaryPath)

	for _, path := range currPathSlice {
		// Look for executables in the current path
		files, err := os.ReadDir(path)
		if err != nil {
			continue
		}

		for _, file := range files {
			if file.IsDir() {
				continue
			}
			fileName := file.Name()

			// Check if already exists
			if _, exists := binaryPaths[strings.ToUpper(fileName)]; exists {
				continue
			}

			// Check if the file has a valid extension
			for _, ext := range pathExtsSlice {
				if strings.HasSuffix(strings.ToUpper(fileName), ext) {
					// Add the file to the binary paths map
					binaryPaths[strings.ToUpper(fileName)] = WinBinaryPath{ FullPath: path + "\\" + fileName, OriginalFileName: fileName }
					break
				}
			}
		}
	}

	binMap, err := loadBinMap()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading bin map: %s\n", err)
	} else {
		for name, path := range binMap {
			binaryPaths[strings.ToUpper(name)] = WinBinaryPath{ FullPath: path, OriginalFileName: name }
		}
	}

	names := make([]string, 0, len(binaryPaths))
	for _, binaryPath := range binaryPaths {
		names = append(names, binaryPath.OriginalFileName)
	}
	sort.Strings(names)

	pbm.currPath = currPathSlice
	pbm.binaryPaths = binaryPaths
	pbm.names = names
	pbm.pathExts = pathExtsSlice
}

func (pbm *PathBinManager) DebugList() *MShellList {

	keys := make([]string, 0, len(pbm.binaryPaths))
	for key := range pbm.binaryPaths {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	l := NewList(len(keys))

	for i, key := range keys {
		innerList := NewList(2)
		innerList.Items[0] = MShellString{key}
		innerList.Items[1] = MShellString{pbm.binaryPaths[key].FullPath}
		l.Items[i] = innerList
	}

	return l
}

func EscapeArgForCmd(arg string) string {
	// For simplicity, just wrap anything that isn't alphanumeric in quotes.
	needsQuotes := false
	for _, r := range arg {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			needsQuotes = true
			break
		}
	}

	if needsQuotes {
		return "\"" + strings.ReplaceAll(arg, "\"", "\"\"") + "\""
	}

	return arg
}

func EscapeForCmd(allArgs []string) string {
	if len(allArgs) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(EscapeArgForCmd(allArgs[0]))
	for _, arg := range allArgs[1:] {
		sb.WriteString(" ")
		sb.WriteString(EscapeArgForCmd(arg))
	}
	return sb.String()
}

func BuildCmdExeLine(allArgs []string) string {
	if len(allArgs) == 0 {
		return ""
	}
	if len(allArgs) == 1 {
		return allArgs[0]
	}

	// From `help cmd`
	// If /C or /K is specified, then the remainder of the command line after
	// the switch is processed as a command line, where the following logic is
	// used to process quote (") characters:

		// 1.  If all of the following conditions are met, then quote characters
			// on the command line are preserved:

			// - no /S switch
			// - exactly two quote characters
			// - no special characters between the two quote characters,
			// where special is one of: &<>()@^|
			// - there are one or more whitespace characters between the
			// two quote characters
			// - the string between the two quote characters is the name
			// of an executable file.

		// 2.  Otherwise, old behavior is to see if the first character is
			// a quote character and if so, strip the leading character and
			// remove the last quote character on the command line, preserving
			// any text after the last quote character.

	if strings.EqualFold(allArgs[1], "/C") || strings.EqualFold(allArgs[1], "/K") {
		cmdStr := EscapeForCmd(allArgs[2:])
		if len(allArgs) > 3 && strings.HasPrefix(cmdStr, "\"") {
			// CMD.EXE needs an extra quote pair when the command starts with quotes and has extra args.
			cmdStr = "\"" + cmdStr + "\""
		}
		if cmdStr == "" {
			return allArgs[0] + " " + allArgs[1]
		}
		return allArgs[0] + " " + allArgs[1] + " " + cmdStr
	}

	return EscapeForCmd(allArgs)
}

func (pbm *PathBinManager) SetupCommand(allArgs []string) (*exec.Cmd) {
	// Get basename of the command
	if len(allArgs) == 0 {
		return nil
	}

	execName := filepath.Base(allArgs[0])
	if strings.ToUpper(execName) == "CMD.EXE" {
		// If the command is CMD.EXE, we need to escape the arguments properly
		cmdStr := BuildCmdExeLine(allArgs)

		cmd := exec.Command("CMD.EXE")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CmdLine: cmdStr,
		}
		return cmd
	} else {
		return exec.Command(allArgs[0], allArgs[1:]...)
	}
}

// SetCommandPgid is a no-op on Windows. Console processes share the console and
// there is no POSIX process-group/foreground gating that would stop a "background"
// pipeline stage from reading the terminal, so an interactive stage in a pipeline
// works without any group juggling. Pipeline CTRL-C handling is done via the
// console control handler and foregroundPgid bookkeeping instead.
func SetCommandPgid(cmd *exec.Cmd, pgid int) {}

func IsPathSeparator(c uint8) bool {
	// Windows uses backslash as path separator
	return c == '\\' || c == '/'
}


func (s *TermState) UpdateSize() {
	stdout := windows.Handle(os.Stdout.Fd())
	var info windows.ConsoleScreenBufferInfo
	var err error
	err = windows.GetConsoleScreenBufferInfo(stdout, &info)
	if err != nil {
		s.Logf("Error getting console screen buffer info for FD %d: %s\n", stdout, err)
	}
	s.numCols = int(info.Window.Right - info.Window.Left + 1)
	s.numRows = int(info.Window.Bottom - info.Window.Top + 1)
}

// Windows API constants
const (
	CTRL_C_EVENT     = 0
	CTRL_BREAK_EVENT = 1
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleCtrlHandler = kernel32.NewProc("SetConsoleCtrlHandler")
	consoleCtrlCallback       = syscall.NewCallback(consoleCtrlHandler)
)

// consoleCtrlHandler handles console control events (CTRL-C, CTRL-BREAK, etc.)
// When a child process is running (foregroundPgid != 0), the shell ignores CTRL-C
// so only the child is terminated. The child receives CTRL-C directly from the console.
func consoleCtrlHandler(ctrlType uint32) uintptr {
	if ctrlType == CTRL_C_EVENT || ctrlType == CTRL_BREAK_EVENT {
		foregroundPgidMu.Lock()
		hasChild := foregroundPgid != 0
		foregroundPgidMu.Unlock()

		if hasChild {
			// A child process is running. Return TRUE to indicate we handled the event,
			// which prevents the shell from being terminated. The child process will
			// receive the CTRL-C directly from the console and handle it.
			return 1
		}
	}
	// Return FALSE to let the default handler process the event (terminates the shell)
	return 0
}

// installCtrlHandler installs the console control handler if not already installed.
// Installation failure is part of the foreground transaction and must not be hidden.
func installCtrlHandler() error {
	foregroundPgidMu.Lock()
	defer foregroundPgidMu.Unlock()

	if !ctrlHandlerInstalled {
		// SetConsoleCtrlHandler with add=true (1) adds the handler to the list
		result, _, callErr := procSetConsoleCtrlHandler.Call(consoleCtrlCallback, 1)
		if result == 0 {
			if callErr != nil && callErr != syscall.Errno(0) {
				return callErr
			}
			return fmt.Errorf("SetConsoleCtrlHandler returned failure")
		}
		ctrlHandlerInstalled = true
	}
	return nil
}

// IgnoreSignalsForJobControl is a no-op on Windows.
// On Windows, we use a console control handler instead.
func IgnoreSignalsForJobControl() func() {
	return func() {}
}

// SetForegroundProcessGroup marks that a child process is running.
// On Windows, this causes the console control handler to ignore CTRL-C for the shell,
// allowing only the child to be terminated.
func SetForegroundProcessGroup(ttyFd int, pgid int) (int, error) {
	if err := installCtrlHandler(); err != nil {
		return 0, err
	}

	foregroundPgidMu.Lock()
	oldPgid := foregroundPgid
	foregroundPgid = uint32(pgid)
	foregroundPgidMu.Unlock()

	return int(oldPgid), nil
}

// RestoreForegroundProcessGroup restores the prior in-memory foreground marker.
func RestoreForegroundProcessGroup(ttyFd int, pgid int) error {
	foregroundPgidMu.Lock()
	foregroundPgid = uint32(pgid)
	foregroundPgidMu.Unlock()
	return nil
}

// ContinueProcessGroup is a no-op for the direct-console compatibility backend.
func ContinueProcessGroup(pgid int) error {
	return nil
}

// KillProcessGroup cannot terminate a Windows process tree without a Job Object.
// Callers still kill the immediate os.Process while the isolated backend is built.
func KillProcessGroup(pgid int) error {
	return nil
}

// IsTerminal returns true if the file descriptor is connected to a terminal
func IsTerminal(fd int) bool {
	// Check if it's a console handle
	handle := windows.Handle(fd)
	var mode uint32
	err := windows.GetConsoleMode(handle, &mode)
	return err == nil
}

// CanControlTerminal is equivalent to console membership for the direct-console
// backend.  Windows has no kernel foreground process-group gate.
func CanControlTerminal(fd int) bool {
	return IsTerminal(fd)
}

// ShellOwnsTerminal is always true on Windows: the foreground state is an
// in-process Ctrl-C routing marker, not shared kernel terminal ownership, so
// there is no cross-process foreground owner to defer to.
func ShellOwnsTerminal(ttyFd int) bool {
	return true
}

// ShellProcessGroup returns the marker's idle value.  Restoring the in-memory
// marker never fails, so the fallback hand-back path is unreachable on Windows.
func ShellProcessGroup() int {
	return 0
}

func DuplicateTerminalHandle(fd int) (int, error) {
	process := windows.CurrentProcess()
	var duplicate windows.Handle
	err := windows.DuplicateHandle(
		process,
		windows.Handle(fd),
		process,
		&duplicate,
		0,
		false,
		windows.DUPLICATE_SAME_ACCESS,
	)
	return int(duplicate), err
}

func CloseTerminalHandle(fd int) error {
	return windows.CloseHandle(windows.Handle(fd))
}

type windowsConsoleMode struct {
	handle windows.Handle
	mode   uint32
}

type windowsTerminalModeSnapshot struct {
	modes []windowsConsoleMode
}

func CaptureTerminalMode(fd int) (TerminalModeSnapshot, error) {
	handles := []windows.Handle{
		windows.Handle(fd),
		windows.Handle(os.Stdin.Fd()),
		windows.Handle(os.Stdout.Fd()),
		windows.Handle(os.Stderr.Fd()),
	}
	seen := make(map[windows.Handle]struct{})
	snapshot := &windowsTerminalModeSnapshot{}
	for _, handle := range handles {
		if _, exists := seen[handle]; exists {
			continue
		}
		seen[handle] = struct{}{}
		var mode uint32
		if err := windows.GetConsoleMode(handle, &mode); err == nil {
			snapshot.modes = append(snapshot.modes, windowsConsoleMode{handle: handle, mode: mode})
		}
	}
	if len(snapshot.modes) == 0 {
		return nil, fmt.Errorf("no console mode available for handle %d", fd)
	}
	return snapshot, nil
}

func (snapshot *windowsTerminalModeSnapshot) Restore() error {
	var firstErr error
	for _, consoleMode := range snapshot.modes {
		if err := windows.SetConsoleMode(consoleMode.handle, consoleMode.mode); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
