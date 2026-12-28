package main

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeTerminalControlBackend struct {
	mu           sync.Mutex
	operations   []string
	previousPgid int
	captureErr    error
	setErr       error
	continueErr    error
	restoreErrs    []error // popped once per restoreForeground call; nil entries succeed
	restoreTargets []int
	modeRestoreErr error
	notOwner       bool
	shellPgid      int
}

type fakeTerminalModeSnapshot struct {
	backend *fakeTerminalControlBackend
	err     error
}

func (snapshot *fakeTerminalModeSnapshot) Restore() error {
	snapshot.backend.record("restoreMode")
	return snapshot.err
}

func (backend *fakeTerminalControlBackend) captureMode(terminalFd int) (TerminalModeSnapshot, error) {
	backend.record("capture")
	if backend.captureErr != nil {
		return nil, backend.captureErr
	}
	return &fakeTerminalModeSnapshot{backend: backend, err: backend.modeRestoreErr}, nil
}

func (backend *fakeTerminalControlBackend) record(operation string) {
	backend.mu.Lock()
	backend.operations = append(backend.operations, operation)
	backend.mu.Unlock()
}

func (backend *fakeTerminalControlBackend) setForeground(terminalFd, pgid int) (int, error) {
	backend.record("set")
	return backend.previousPgid, backend.setErr
}

func (backend *fakeTerminalControlBackend) restoreForeground(terminalFd, pgid int) error {
	backend.record("restore")
	backend.mu.Lock()
	defer backend.mu.Unlock()
	backend.restoreTargets = append(backend.restoreTargets, pgid)
	if len(backend.restoreErrs) == 0 {
		return nil
	}
	err := backend.restoreErrs[0]
	backend.restoreErrs = backend.restoreErrs[1:]
	return err
}

func (backend *fakeTerminalControlBackend) shellOwnsTerminal(terminalFd int) bool {
	return !backend.notOwner
}

func (backend *fakeTerminalControlBackend) shellProcessGroup() int {
	return backend.shellPgid
}

func (backend *fakeTerminalControlBackend) recordedRestoreTargets() []int {
	backend.mu.Lock()
	defer backend.mu.Unlock()
	return append([]int(nil), backend.restoreTargets...)
}

func (backend *fakeTerminalControlBackend) continueProcessGroup(pgid int) error {
	backend.record("continue")
	return backend.continueErr
}

func (backend *fakeTerminalControlBackend) recordedOperations() []string {
	backend.mu.Lock()
	defer backend.mu.Unlock()
	return append([]string(nil), backend.operations...)
}

func TestResolvedProcessStdioPrefersInputTerminal(t *testing.T) {
	stdin := &TerminalEndpoint{fd: 1, controlsForeground: true}
	stdout := &TerminalEndpoint{fd: 2, controlsForeground: true}
	stderr := &TerminalEndpoint{fd: 3, controlsForeground: true}
	stdio := ResolvedProcessStdio{
		StdinTerminal:  stdin,
		StdoutTerminal: stdout,
		StderrTerminal: stderr,
	}

	if got := stdio.ControlTerminal(); got != stdin {
		t.Fatalf("ControlTerminal() = %v, want stdin terminal", got)
	}
	stdio.StdinTerminal = nil
	if got := stdio.ControlTerminal(); got != stdout {
		t.Fatalf("ControlTerminal() = %v, want stdout terminal fallback", got)
	}
	stdio.StdoutTerminal = nil
	if got := stdio.ControlTerminal(); got != stderr {
		t.Fatalf("ControlTerminal() = %v, want stderr terminal fallback", got)
	}
	stderr.controlsForeground = false
	if got := stdio.ControlTerminal(); got != nil {
		t.Fatalf("ControlTerminal() = %v, want nil for a non-controlling TTY", got)
	}
}

func TestForegroundControllerSerializesTransactions(t *testing.T) {
	backend := &fakeTerminalControlBackend{previousPgid: 1}
	controller := foregroundController{backend: backend, inputGate: &shellInputGate{}}
	first, err := controller.acquire(&TerminalEndpoint{fd: 3}, 10)
	if err != nil {
		t.Fatalf("first acquire returned error: %v", err)
	}

	type acquireResult struct {
		lease *ForegroundLease
		err   error
	}
	result := make(chan acquireResult, 1)
	go func() {
		lease, acquireErr := controller.acquire(&TerminalEndpoint{fd: 3}, 11)
		result <- acquireResult{lease: lease, err: acquireErr}
	}()

	select {
	case second := <-result:
		if second.lease != nil {
			second.lease.Release()
		}
		t.Fatal("second foreground transaction acquired before the first released")
	case <-time.After(50 * time.Millisecond):
	}

	if err := first.Release(); err != nil {
		t.Fatalf("first release returned error: %v", err)
	}

	select {
	case second := <-result:
		if second.err != nil {
			t.Fatalf("second acquire returned error: %v", second.err)
		}
		if err := second.lease.Release(); err != nil {
			t.Fatalf("second release returned error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second foreground transaction did not acquire after release")
	}
}

func TestForegroundControllerRejectsOutstandingShellRead(t *testing.T) {
	backend := &fakeTerminalControlBackend{}
	gate := &shellInputGate{}
	controller := foregroundController{backend: backend, inputGate: gate}
	if err := gate.beginRead(); err != nil {
		t.Fatalf("begin shell read: %v", err)
	}

	lease, err := controller.acquire(&TerminalEndpoint{fd: 3}, 12)
	if lease != nil {
		t.Fatal("acquire with an outstanding read returned a lease")
	}
	if err == nil || !strings.Contains(err.Error(), "outstanding") {
		t.Fatalf("acquire error = %v, want outstanding-read error", err)
	}
	if got := backend.recordedOperations(); len(got) != 0 {
		t.Fatalf("backend operations = %v, want none before input quiescence", got)
	}

	gate.endRead()
	lease, err = controller.acquire(&TerminalEndpoint{fd: 3}, 12)
	if err != nil {
		t.Fatalf("acquire after read quiesced: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// An acquisition that fails, or that has nothing to hand over, gives no lease,
// puts back what it changed, and leaves shell input and the controller usable.
func TestForegroundAcquireWithoutLease(t *testing.T) {
	rollback := []string{"capture", "set", "continue", "restore", "restoreMode"}
	for _, tc := range []struct {
		name    string
		backend *fakeTerminalControlBackend
		wantErr string
		want    []string
		targets []int
	}{
		{"the shell does not own the terminal", &fakeTerminalControlBackend{notOwner: true}, "", nil, nil},
		{"mode capture fails", &fakeTerminalControlBackend{captureErr: errors.New("capture failed")}, "capture failed", []string{"capture"}, nil},
		{"child group reaped before the handover", &fakeTerminalControlBackend{setErr: syscall.ESRCH}, "", []string{"capture", "set"}, nil},
		{"continue fails", &fakeTerminalControlBackend{continueErr: errors.New("continue failed")}, "continue failed", rollback, []int{7}},
		{"child group reaped before the continue", &fakeTerminalControlBackend{continueErr: syscall.ESRCH}, "", rollback, []int{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := tc.backend
			backend.previousPgid = 7
			gate := &shellInputGate{}
			controller := foregroundController{backend: backend, inputGate: gate}

			lease, err := controller.acquire(&TerminalEndpoint{fd: 3}, 13)
			if lease != nil {
				t.Fatal("got a lease")
			}
			checkErrorContains(t, err, tc.wantErr)
			if got := backend.recordedOperations(); !slices.Equal(got, tc.want) {
				t.Fatalf("operations = %v, want %v", got, tc.want)
			}
			if got := backend.recordedRestoreTargets(); !slices.Equal(got, tc.targets) {
				t.Fatalf("restore targets = %v, want %v", got, tc.targets)
			}
			if err := gate.beginRead(); err != nil {
				t.Fatalf("shell input blocked: %v", err)
			}
			gate.endRead()

			backend.notOwner, backend.captureErr, backend.setErr, backend.continueErr = false, nil, nil, nil
			lease, err = controller.acquire(&TerminalEndpoint{fd: 3}, 14)
			if err != nil || lease == nil {
				t.Fatalf("second acquire: %v, %v", lease, err)
			}
			if err := lease.Release(); err != nil {
				t.Fatalf("second release: %v", err)
			}
		})
	}
}

func TestForegroundRelease(t *testing.T) {
	restored := []string{"capture", "set", "continue", "restore", "restoreMode"}
	for _, tc := range []struct {
		name    string
		backend *fakeTerminalControlBackend
		wantErr string
		want    []string
		targets []int
		blocked bool
	}{
		{"restores the previous group, then the mode", &fakeTerminalControlBackend{}, "", restored, []int{41}, false},
		{"previous group gone: restores the shell's own", &fakeTerminalControlBackend{restoreErrs: []error{errors.New("no such process")}}, "",
			[]string{"capture", "set", "continue", "restore", "restore", "restoreMode"}, []int{41, 77}, false},
		// The terminal itself is unusable, so shell input must not stay wedged behind it.
		{"neither group can be restored", &fakeTerminalControlBackend{restoreErrs: []error{errors.New("restore failed"), errors.New("terminal gone")}},
			"own process group also failed", []string{"capture", "set", "continue", "restore", "restore"}, []int{41, 77}, false},
		{"mode restore fails: shell input stays blocked", &fakeTerminalControlBackend{modeRestoreErr: errors.New("mode restore failed")}, "mode restore failed", restored, []int{41}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := tc.backend
			backend.previousPgid, backend.shellPgid = 41, 77
			gate := &shellInputGate{}
			controller := foregroundController{backend: backend, inputGate: gate}
			lease, err := controller.acquire(&TerminalEndpoint{fd: 3}, 13)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			err = lease.Release()
			checkErrorContains(t, err, tc.wantErr)
			if again := lease.Release(); again != err {
				t.Fatalf("a repeated release gave %v, not %v", again, err)
			}
			if got := backend.recordedOperations(); !slices.Equal(got, tc.want) {
				t.Fatalf("operations = %v, want %v", got, tc.want)
			}
			if got := backend.recordedRestoreTargets(); !slices.Equal(got, tc.targets) {
				t.Fatalf("restore targets = %v, want %v", got, tc.targets)
			}
			if err := gate.beginRead(); (err != nil) != tc.blocked {
				t.Fatalf("shell input: %v, want blocked %v", err, tc.blocked)
			}
		})
	}
}

// checkErrorContains fails unless err contains want, or is nil when want is "".
func checkErrorContains(t *testing.T, err error, want string) {
	t.Helper()
	if (err != nil) != (want != "") || err != nil && !strings.Contains(err.Error(), want) {
		t.Fatalf("error %v, want %q", err, want)
	}
}
