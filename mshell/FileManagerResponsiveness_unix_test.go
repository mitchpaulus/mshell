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
	fm := fmTestManager(t, "", manyFiles(9)...)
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
	// Each move draws, so that frames also wait behind the stalled one.
	for _, key := range []string{"j", "j", "j", "q"} {
		if _, err := master.WriteString(key); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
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
	if err := copyForPaste(context.Background(), src, dest); !os.IsExist(err) || fileText(t, dir, "dest") != dest {
		t.Fatal("unconfirmed overwrite", err)
	}
	parent, _ := os.Stat(dir)
	old, _ := os.Stat(dest)
	target := fmDestination{path: dest, parent: parent, replace: old}
	if err := target.copyFrom(context.Background(), src); err != nil || fileText(t, dir, "dest") != src {
		t.Fatal("copy failed", err)
	}
	if err := copyForPaste(context.Background(), dir, filepath.Join(dir, "nested")); err == nil || !strings.Contains(err.Error(), "into itself") {
		t.Fatal("recursive copy into itself", err)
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
	x.send("\x1b")
	x.waitFrame("the second stop", has("Stopped waiting"))
	x.quit()
}

// Quitting or going to the parent does not drop what was asked for before,
// and a failure keeps the file manager open to show it.
func TestFmLeavingFinishesWork(t *testing.T) {
	for _, keys := range []string{"pq", "phq", "xyq", "jxyq"} {
		t.Run(keys, func(t *testing.T) {
			src, shared := t.TempDir(), t.TempDir()
			var clipboard strings.Builder
			for _, name := range manyFiles(50) {
				path := filepath.Join(src, name)
				if err := os.WriteFile(path, make([]byte, 20000), 0644); err != nil {
					t.Fatal(err)
				}
				clipboard.WriteString("copy\t" + path + "\n")
			}
			os.WriteFile(filepath.Join(shared, clipboardFileName), []byte(clipboard.String()), 0644)
			read, release := slowReads(t, func(dir string) bool { return filepath.Base(dir) == "slow" })
			x := startFmTerminalWith(t, read, shared, 12, 80, "slow/", "victim")
			x.must(os.WriteFile(filepath.Join(x.path("slow"), "a"), nil, 0644))
			x.must(os.WriteFile(filepath.Join(x.path("slow"), "b"), nil, 0644))
			x.waitFrame("the clipboard", has("COPY 50 files", "victim"))
			gone := ""
			switch keys {
			case "xyq":
				gone = x.path("victim")
				x.send("j")
				x.waitFrame("the cursor on victim", cursorOn("victim"))
			case "jxyq": // while the directory loads
				gone = filepath.Join(x.path("slow"), "b")
				x.send("l")
				x.waitFrame("that it is loading", has("loading..."))
			}
			x.send(keys)
			if keys == "jxyq" {
				time.Sleep(100 * time.Millisecond)
				release()
			}
			select {
			case <-x.ended:
			case <-time.After(5 * time.Second):
				t.Fatal("the file manager did not end")
			}
			if gone != "" {
				if _, err := os.Lstat(gone); err == nil {
					t.Error("the confirmed delete was dropped")
				}
				return
			}
			for _, name := range manyFiles(50) {
				if info, err := os.Stat(x.path(name)); err != nil || info.Size() != 20000 {
					t.Fatalf("the paste was cut short: %v", err)
				}
			}
		})
	}
	for _, keys := range []string{"pq", "pqq"} {
		t.Run("missing-"+keys, func(t *testing.T) {
			shared := t.TempDir()
			fmTestFile(t, shared, clipboardFileName, "copy\t"+filepath.Join(t.TempDir(), "missing")+"\n")
			x := startFmTerminalWith(t, nil, shared, 12, 80, "a")
			x.waitFrame("the clipboard", has("COPY 1 file"))
			x.send(keys)
			x.waitFrame("the failure", has("Paste: "))
			x.quit()
		})
	}
}

// Size calls that hang in one directory leave another its sizes.
func TestFmStuckSizesElsewhere(t *testing.T) {
	fm := fmTestManager(t, "", manyFiles(maxSizeReads)...)
	release := make(chan struct{})
	defer close(release)
	for i, e := range fm.entries {
		fm.entries[i] = &slowSizeEntry{DirEntry: e, started: make(chan struct{}), release: release}
	}
	fm.scheduleSizes()
	fm.currentDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(fm.currentDir, "a"), []byte("12345"), 0644); err != nil {
		t.Fatal(err)
	}
	loadTestListing(fm)
	fm.scheduleSizes()
	select {
	case size := <-fm.sizes.done:
		fm.takeSizes(size)
	case <-time.After(2 * time.Second):
	}
	if fm.totalFileSize != 5 {
		t.Fatalf("%d bytes, want 5", fm.totalFileSize)
	}
}

func TestFmCopyLink(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	if err := os.Symlink("missing", src); err != nil {
		t.Fatal(err)
	}
	if err := copyForPaste(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(dst); err != nil || target != "missing" {
		t.Fatalf("link target %q: %v", target, err)
	}
}
