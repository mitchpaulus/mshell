//go:build linux || darwin

package main

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Exercise a real terminal whose owner stops reading after entering raw
// mode. Enough output for several PTY buffers must not prevent a quit.
func TestFmUndrainedTerminal(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Skip(err)
	}
	defer master.Close()
	defer tty.Close()
	if err := pty.Setsize(master, &pty.Winsize{Rows: 4000, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	fm := fmTestManager(t, "")
	fm.ttyOut, fm.stdInFd, fm.resized = tty, int(tty.Fd()), newResizeReports()
	fm.reader, err = watchTerminal(fm.stdInFd, fm.resized)
	if err != nil {
		t.Fatal(err)
	}
	defer fm.reader.stop()
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: fm.waitInput}
	if err := fm.takeTerminal(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer fm.releaseTerminal()
		fm.loop()
	}()
	// Wait for part of the large frame, then stop draining.
	if _, err := io.ReadFull(master, make([]byte, 512)); err != nil {
		t.Fatal(err)
	}
	if _, err := master.WriteString("q"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if !fm.quit {
			t.Fatal("quit key was not dispatched")
		}
	case <-time.After(time.Second):
		go io.Copy(io.Discard, master)
		t.Fatal("quit blocked on an undrained terminal")
	}
}

type slowSizeEntry struct {
	os.DirEntry
	started, release chan struct{}
	once sync.Once
}

func (e *slowSizeEntry) Info() (os.FileInfo, error) {
	e.once.Do(func() { close(e.started) })
	<-e.release
	return e.DirEntry.Info()
}

func TestFmSizeDoesNotBlockDrawing(t *testing.T) {
	entry := &slowSizeEntry{started: make(chan struct{}), release: make(chan struct{})}
	defer close(entry.release)
	read := func(dir string) ([]os.DirEntry, error) {
		entries, err := readFmDirectory(dir)
		if err == nil {
			entry.DirEntry = entries[0]
			entries[0] = entry
		}
		return entries, err
	}
	x := startFmTerminalWith(t, read, "", 12, 80, "a-long-name.txt", "b.txt")
	select {
	case <-entry.started:
	case <-time.After(2 * time.Second):
		t.Fatal("missing size request")
	}
	x.send("j")
	x.waitFrame("cursor while a size is pending", cursorOn("b.txt"))
	x.quit()
}

func TestFmStalledPreviewDoesNotBlockNewSelection(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	orig := makePreview
	makePreview = func(req previewRequest) ([]string, imagePreview) {
		if req.entry.Name() == "a" {
			once.Do(func() { close(started) })
			<-release
		}
		return []string{"preview of " + req.entry.Name()}, imagePreview{}
	}
	defer func() { makePreview = orig }()
	defer close(release)
	x := startFmTerminal(t, 12, 80, "a", "b")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first preview did not start")
	}
	x.resize(14, 80)
	x.waitFrame("frame after resize", has("2 files"))
	x.send("j")
	x.waitFrame("second preview", has("preview of b"))
	x.quit()
}

func TestFmReloadAndQuitWhileReadStuck(t *testing.T) {
	read, _ := slowReads(t, func(string) bool { return true })
	x := startFmTerminalWith(t, read, "", 12, 80, "a")
	x.waitFrame("listing", has("1 file"))
	start := time.Now()
	x.send(strings.Repeat("\x1b[15~", 8))
	x.quit()
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("reloads delayed quit by %v", elapsed)
	}
}

func TestFmSilentUnixHub(t *testing.T) {
	dir := t.TempDir()
	socket, err := hubSocketPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	x := startFmTerminalWith(t, nil, dir, 12, 80, "a")
	listener.(*net.UnixListener).SetDeadline(time.Now().Add(3 * time.Second))
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	start := time.Now()
	x.send("pp;")
	x.waitFrame("bookmark dialog", has("Go to bookmark"))
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("silent socket delayed input by %v", elapsed)
	}
	x.send("a")
	x.quit()
}

func TestFmFifoPasteAndQuote(t *testing.T) {
	src := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(src, 0600); err != nil {
		t.Fatal(err)
	}
	fm := fmTestManager(t, "{keys: [r'B'], action: (drop '"+src+"' readFile drop [fmBottom] just) fmFunc} fmBindingAdd", "a", "b")
	fm.share.edit(copies(src))
	done := make(chan struct{})
	go func() {
		defer close(done)
		feedInput(fm, "pB")
	}()
	defer func() {
		// Release the OS read if it is still waiting for a writer.
		if f, err := os.OpenFile(src, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	}()
	select {
	case <-done:
		if fm.statusMsg == "" || fm.cursor != 0 {
			t.Fatalf("a blocked quotation returned a program: %q, row %d", fm.statusMsg, fm.cursor)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FIFO blocked a paste or outlived the binding timeout")
	}
}

func TestFmCopyCancellation(t *testing.T) {
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "dest")
	for _, path := range []string{src, dest} {
		if err := os.WriteFile(path, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if copyForPaste(ctx, src, dest) == nil || fileText(t, dir, "dest") != dest {
		t.Fatal("cancelled copy changed destination")
	}
	if err := copyForPaste(context.Background(), src, dest); err != nil || fileText(t, dir, "dest") != src {
		t.Fatal("copy failed", err)
	}
	if copyForPaste(context.Background(), dir, filepath.Join(dir, "nested")) == nil {
		t.Fatal("recursive copy into itself")
	}
}

// An uninterruptible native call retains the evaluator until it returns.
// Escape must still resume browsing and discard any queued commands.
func TestFmCancelStalledBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	binding := "{keys: [r'B'], action: (drop '"+path+"' sha256sum drop [fmBottom] just) fmFunc} fmBindingAdd"
	x := startFmTerminalSession(t, nil, "", binding, 12, 80, "a", "b", "c")
	defer func() {
		if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	}()
	x.waitFrame("initial listing", has("3 files"))
	x.send("B")
	x.waitFrame("busy indication", has("Working..."))
	x.send("G\x1b")
	x.waitFrame("cancellation", has("Stopped waiting"))
	x.send("j")
	x.waitFrame("navigation", cursorOn("b"))
	x.send("B")
	x.waitFrame("evaluator still held", has("still stopping"))
	x.quit()
	select {
	case <-x.fm.quoteReturning:
		t.Fatal("expected the native call to be blocked")
	default:
	}
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	select {
	case <-x.fm.quoteReturning:
	case <-time.After(2 * time.Second):
		t.Fatal("evaluator did not return after the native call ended")
	}
}

func TestFmSizeReloadKeepsOneCallPerPath(t *testing.T) {
	fm := fmTestManager(t, "", "a")
	entry := &slowSizeEntry{DirEntry: fm.entries[0], started: make(chan struct{}), release: make(chan struct{})}
	fm.entries[0] = entry
	fm.scheduleSizes()
	<-entry.started
	for range maxSizeReads {
		fm.countEntries()
		fm.scheduleSizes()
	}
	close(entry.release)
	if fm.sizes.active != 1 {
		t.Fatalf("a stuck path used %d slots", fm.sizes.active)
	}
	old := <-fm.sizes.done
	old.bytes = 999
	fm.takeSizes(old)
	finishTestSizes(fm)
	if fm.knownSizes != 1 || fm.totalFileSize != 1 {
		t.Fatalf("stale size applied: %d files, %d bytes", fm.knownSizes, fm.totalFileSize)
	}
}

func TestFmNavigateWhileClipboardToolStalls(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "never-written")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	// Only the helper itself blocks. No grandchild inherits its pipes.
	script := "#!/bin/sh\nread line < \"$BLOCKED_CLIPBOARD\"\n"
	if err := os.WriteFile(filepath.Join(dir, systemClipboardCommands()[0].cmd), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("BLOCKED_CLIPBOARD", fifo)
	x := startFmTerminal(t, 12, 80, "a", "b")
	x.waitFrame("listing", has("2 files"))
	x.send("yf")
	x.waitFrame("busy indication", has("Working..."))
	x.send("j")
	x.waitFrame("move while waiting", all(cursorOn("b"), has("Working...")))
	x.send("r\x1b")
	x.waitFrame("stopped with rename discarded", all(cursorOn("b"), has("Stopped waiting")))
	x.forget()
	x.send("yf")
	x.waitFrame("second wait", has("Working..."))
	x.quit()
}
