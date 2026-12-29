//go:build linux || darwin

package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// fmTerminal is a pseudo terminal with a file manager on it, and holds what
// that has drawn.
type fmTerminal struct {
	t        *testing.T
	fm       *FileManager // nil if it is another process
	terminal *os.File     // the terminal program's side
	ended    chan struct{}
	mu       sync.Mutex
	drawn    []byte
}

// collect keeps what is drawn, until the terminal closes.
func (x *fmTerminal) collect() {
	buf := make([]byte, 65536)
	for {
		n, err := x.terminal.Read(buf)
		if err != nil {
			return
		}
		x.mu.Lock()
		x.drawn = append(x.drawn, buf[:n]...)
		x.mu.Unlock()
	}
}

// startFmTerminal runs a file manager's loop in this process.
func startFmTerminal(t *testing.T, rows, cols uint16, files ...string) *fmTerminal {
	t.Helper()
	return startFmTerminalWith(t, nil, "", rows, cols, files...)
}

// startFmTerminalWith is startFmTerminal with another way to read
// directories, or sharing with the hub for the files in shareDir.
func startFmTerminalWith(t *testing.T, readDir func(string) ([]os.DirEntry, error), shareDir string, rows, cols uint16, files ...string) *fmTerminal {
	t.Helper()
	return startFmTerminalSession(t, readDir, shareDir, "", rows, cols, files...)
}

func startFmTerminalSession(t *testing.T, readDir func(string) ([]os.DirEntry, error), shareDir, bindings string, rows, cols uint16, files ...string) *fmTerminal {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	terminal, tty, err := pty.Open()
	if err != nil {
		t.Skip("cannot open a pseudo terminal:", err)
	}
	if err := pty.Setsize(terminal, &pty.Winsize{Rows: rows, Cols: cols}); err != nil {
		t.Fatal(err)
	}
	fm := fmTestManager(t, bindings, files...)
	fm.ttyOut, fm.stdInFd = tty, int(tty.Fd())
	fm.rows, fm.cols = int(rows), int(cols)
	fm.resized = newResizeReports()
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: fm.waitInput}
	fm.reader, err = watchTerminal(fm.stdInFd, fm.resized)
	if err != nil {
		t.Fatal(err)
	}
	fm.ended = make(chan struct{})
	fm.previewChanged = make(chan struct{}, 1)
	watcher, err := newDirWatcher()
	if err != nil {
		t.Fatal(err)
	}
	fm.listing.watcher = watcher
	fm.listing.readDir = readDir
	loadTestListing(fm)
	if shareDir != "" {
		fm.share.link = startShareLink(func() (net.Conn, error) { return joinHub(shareDir) })
	}
	x := &fmTerminal{t: t, fm: fm, terminal: terminal, ended: make(chan struct{})}
	go x.collect()
	go func() {
		defer close(x.ended)
		defer func() {
			if !fm.share.close() {
				t.Error("edits were not saved")
			}
		}()
		defer close(fm.ended)
		defer fm.stopWatching()
		defer fm.reader.stop()
		if err := fm.takeTerminal(); err != nil {
			t.Error(err)
			return
		}
		defer fm.releaseTerminal()
		fm.startPreviewLoop()
		defer fm.stopPreviewLoop()
		fm.loop()
	}()
	t.Cleanup(func() {
		terminal.Close()
		tty.Close()
	})
	return x
}

func (x *fmTerminal) send(keys string) {
	x.t.Helper()
	if _, err := x.terminal.WriteString(keys); err != nil {
		x.t.Fatal(err)
	}
}

// resize changes the terminal's size. The system sends SIGWINCH to another
// process only: this one's controlling terminal is not the pseudo terminal.
func (x *fmTerminal) resize(rows, cols uint16) {
	x.t.Helper()
	if err := pty.Setsize(x.terminal, &pty.Winsize{Rows: rows, Cols: cols}); err != nil {
		x.t.Fatal(err)
	}
	if x.fm != nil {
		select {
		case x.fm.resized <- syscall.SIGWINCH:
		default:
		}
	}
}

// forget drops what was drawn so far.
func (x *fmTerminal) forget() {
	x.mu.Lock()
	x.drawn = nil
	x.mu.Unlock()
}

// waitDrawn waits until ok accepts what was drawn.
func (x *fmTerminal) waitDrawn(what string, ok func(drawn string) bool) {
	x.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		x.mu.Lock()
		drawn := string(x.drawn)
		x.mu.Unlock()
		if ok(drawn) {
			return
		}
		if time.Now().After(deadline) {
			x.t.Fatalf("no %s; drawn: %q", what, drawn[max(0, len(drawn)-4000):])
		}
		time.Sleep(time.Millisecond)
	}
}

// waitFrame waits for a frame that ok accepts: what was drawn since the
// screen was last cleared.
func (x *fmTerminal) waitFrame(what string, ok func(frame string) bool) {
	x.t.Helper()
	x.waitDrawn("frame with "+what, func(drawn string) bool {
		i := strings.LastIndex(drawn, "\x1b[2J")
		return i >= 0 && ok(drawn[i:])
	})
}

func (x *fmTerminal) quit() {
	x.t.Helper()
	x.send("q")
	select {
	case <-x.ended:
	case <-time.After(5 * time.Second):
		x.t.Fatal("the file manager did not end")
	}
}

func has(parts ...string) func(string) bool {
	return func(frame string) bool {
		for _, p := range parts {
			if !strings.Contains(frame, p) {
				return false
			}
		}
		return true
	}
}

func manyFiles(n int) []string {
	files := make([]string, n)
	for i := range files {
		files[i] = fmt.Sprintf("file%02d", i)
	}
	return files
}

// A resize redraws without a key: a taller window shows more entries, a
// shorter one keeps the cursor on screen, and one that ends at the same size
// is drawn again too.
func TestFmResizeRedraws(t *testing.T) {
	x := startFmTerminal(t, 10, 80, manyFiles(30)...)
	x.waitFrame("the first entries", func(f string) bool { return has("file07")(f) && !has("file08")(f) })
	x.resize(20, 80)
	x.waitFrame("more entries", func(f string) bool { return has("file17")(f) && !has("file18")(f) })
	x.send("G")
	x.waitFrame("the last entries", func(f string) bool { return has("file29", "file12")(f) && !has("file11")(f) })
	x.resize(6, 80)
	x.waitFrame("the cursor in a short window", func(f string) bool { return has("file29", "file26")(f) && !has("file25")(f) })
	x.resize(40, 80)
	x.waitFrame("every entry in a tall window", has("file00", "file29"))
	x.forget()
	x.resize(40, 80)
	x.waitFrame("a redraw at the same size", has("file00", "file29"))
	x.quit()
}

// A preview made for a short window is made again for a taller one.
func TestFmResizeRemakesPreview(t *testing.T) {
	x := startFmTerminal(t, 10, 80, "a")
	var text strings.Builder
	for i := range 50 {
		fmt.Fprintf(&text, "line%02d\n", i)
	}
	if err := os.WriteFile(filepath.Join(x.fm.startedIn, "a"), []byte(text.String()), 0644); err != nil {
		t.Fatal(err)
	}
	x.send("\x1b[15~") // F5 reloads
	x.waitFrame("a short preview", func(f string) bool { return has("line07")(f) && !has("line08")(f) })
	x.resize(30, 80)
	x.waitFrame("a taller preview", func(f string) bool { return has("line27")(f) && !has("line28")(f) })
	x.quit()
}

// A preview asked for before a resize and made after it is not shown.
func TestFmResizeDropsLatePreview(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	orig := makePreview
	makePreview = func(req previewRequest) ([]string, imagePreview) {
		once.Do(func() {
			close(started)
			<-release
		})
		time.Sleep(50 * time.Millisecond) // long enough to draw the one before
		return []string{fmt.Sprintf("for %d columns", req.maxCols)}, imagePreview{}
	}
	defer func() { makePreview = orig }()
	x := startFmTerminal(t, 12, 80, "a")
	<-started
	x.forget()
	x.resize(12, 100)
	x.waitFrame("the new size", has("1 file"))
	close(release)
	x.waitDrawn("the new preview", has("for 100 columns"))
	x.waitDrawn("only the new preview", not(has("for 80 columns")))
	x.quit()
}

// A program given the terminal can take the input that was reported. The UI
// loop must then not wait in a read.
func TestTerminalReadAfterChild(t *testing.T) {
	terminal, tty, err := pty.Open()
	if err != nil {
		t.Skip("cannot open a pseudo terminal:", err)
	}
	defer terminal.Close()
	defer tty.Close()
	r, err := watchTerminal(int(tty.Fd()), newResizeReports())
	if err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	r.ask <- struct{}{}
	terminal.WriteString("x\n")
	<-r.ready
	tty.Read(make([]byte, 16))
	back := make(chan struct{})
	go func() {
		r.read(make([]byte, 16))
		close(back)
	}()
	select {
	case <-back:
	case <-time.After(time.Second):
		terminal.WriteString("\n")
		t.Fatal("the read waits for input")
	}
}

// While a question waits for its answer the screen still follows the
// window, with the question over it, and the answer is still taken.
func TestFmResizeDuringQuestion(t *testing.T) {
	x := startFmTerminal(t, 10, 80, manyFiles(30)...)
	x.waitFrame("the entries", has("file00"))
	x.send("x")
	x.waitFrame("the question", has(`Delete "file00"?`, "y  Confirm"))
	x.resize(20, 60)
	x.waitFrame("the question in the new size", has("file17", `Delete "file00"?`, "y  Confirm"))
	x.send("\x1b")
	x.waitFrame("no question", func(f string) bool { return has("file17")(f) && !has("Confirm")(f) })
	x.quit()
	if _, err := os.Stat(filepath.Join(x.fm.startedIn, "file00")); err != nil {
		t.Fatalf("Escape did not keep the file: %v", err)
	}
}

const fmHelperEnv = "MSHELL_FM_HELPER_DIR"

func TestFmProcessHelper(t *testing.T) {
	if dir := os.Getenv(fmHelperEnv); dir != "" {
		os.Exit(RunFileManager(dir))
	}
}

// The whole program, with the system's own resize signals: it redraws after
// one, an editor gets all of what is typed while it runs, and a resize during
// the editor shows after it.
func TestFmProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("PTY integration test")
	}
	dir, home := t.TempDir(), t.TempDir()
	for _, name := range manyFiles(30) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	editor, typed := filepath.Join(home, "editor"), filepath.Join(home, "typed")
	script := "#!/bin/sh\nprintf EDITOR_READY >/dev/tty\nIFS= read -r line\nprintf %s \"$line\" >" + typed + "\n"
	if err := os.WriteFile(editor, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run", "^TestFmProcessHelper$")
	init := filepath.Join(home, "init.msh")
	if err := os.WriteFile(init, nil, 0644); err != nil {
		t.Fatal(err)
	}
	// None of the user's own startup files, which could set EDITOR.
	command.Env = append(os.Environ(), fmHelperEnv+"="+dir, "EDITOR="+editor, "HOME="+home,
		"XDG_DATA_HOME="+home, "XDG_CONFIG_HOME="+home, "MSHINIT="+init)
	terminal, err := pty.StartWithSize(command, &pty.Winsize{Rows: 10, Cols: 80})
	if err != nil {
		t.Skip("cannot start on a pseudo terminal:", err)
	}
	x := &fmTerminal{t: t, terminal: terminal, ended: make(chan struct{})}
	go x.collect()
	go func() {
		command.Wait()
		close(x.ended)
	}()
	t.Cleanup(func() {
		command.Process.Kill()
		<-x.ended
		terminal.Close()
	})

	x.waitDrawn("startup query", has("\x1b[c"))
	x.send("j\x1b[?62c")
	x.waitFrame("the key before DA1", cursorOn("file01"))
	x.waitFrame("the first entries", func(f string) bool { return has("file07")(f) && !has("file08")(f) })
	x.resize(20, 80)
	x.waitFrame("more entries", func(f string) bool { return has("file17")(f) && !has("file18")(f) })

	x.send("e")
	x.waitDrawn("editor", has("EDITOR_READY"))
	x.resize(15, 80)
	x.send("all of this line\n")
	x.waitFrame("the size changed during the editor", func(f string) bool { return has("file12")(f) && !has("file13")(f) })
	if got, err := os.ReadFile(typed); err != nil || string(got) != "all of this line" {
		t.Fatalf("the editor read %q, %v", got, err)
	}
	x.quit()
}

// No size makes drawing panic, with and without the help, a question or a
// prompt open.
func TestFmRenderAnySize(t *testing.T) {
	fm := fmTestManager(t, "", manyFiles(5)...)
	out, err := os.Create(filepath.Join(t.TempDir(), "screen"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	fm.ttyOut = out
	fm.hostname = "a-long-host-name"
	states := map[string]func(){
		"listing":  func() {},
		"question": func() { fm.question = func() []string { return fm.deleteLines([]string{"/a", "/b", "/c"}, 0) } },
		"help":     func() { fm.mode = fmModeHelp },
		"prompt": func() {
			fm.openPrompt(fmPrompt{kind: fmLineRename})
			fm.statusMsg = "a message"
		},
		"selected": func() { fm.selected.add(filepath.Join(fm.currentDir, "file00")) },
	}
	for name, set := range states {
		fm.mode, fm.question, fm.statusMsg = fmModeNormal, nil, ""
		set()
		for rows := 1; rows < 14; rows++ {
			for cols := 1; cols < 50; cols++ {
				fm.rows, fm.cols = rows, cols
				func() {
					defer func() {
						if p := recover(); p != nil {
							t.Fatalf("%s at %d rows, %d columns: %v", name, rows, cols, p)
						}
					}()
					fm.render()
				}()
			}
		}
	}
}
