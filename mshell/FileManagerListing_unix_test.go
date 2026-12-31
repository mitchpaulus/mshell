//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func (x *fmTerminal) path(name string) string { return filepath.Join(x.fm.startedIn, name) }

func (x *fmTerminal) must(err error) {
	x.t.Helper()
	if err != nil {
		x.t.Fatal(err)
	}
}

// cursorOn accepts a frame with the cursor on an entry.
func cursorOn(name string) func(string) bool {
	return func(frame string) bool {
		for _, line := range strings.Split(frame, "\r\n")[1:] {
			if strings.HasPrefix(line, "\x1b[7m") && strings.Contains(strings.SplitN(line, "│", 2)[0], name) {
				return true
			}
		}
		return false
	}
}

func all(accept ...func(string) bool) func(string) bool {
	return func(frame string) bool {
		for _, ok := range accept {
			if !ok(frame) {
				return false
			}
		}
		return true
	}
}

func not(accept func(string) bool) func(string) bool {
	return func(frame string) bool { return !accept(frame) }
}

// The listing follows what other programs do, and the cursor stays on its
// entry and the entry on its row.
func TestFmFollowsDirectory(t *testing.T) {
	x := startFmTerminal(t, 10, 80, manyFiles(30)...)
	x.send(strings.Repeat("j", 20) + "kk")
	x.waitFrame("the cursor on file18", cursorOn("file18"))
	sameRows := all(has("file13", "file20"), not(has("file12")), cursorOn("file18"))
	x.must(os.WriteFile(x.path("aaa"), nil, 0644))
	x.waitFrame("31 files on the same rows", all(has("31 files"), sameRows))
	x.must(os.Rename(x.path("file19"), x.path("file19b")))
	x.waitFrame("the new name", all(has("file19b"), sameRows))
	x.must(os.Remove(x.path("file18")))
	x.waitFrame("the entry after file18", all(not(has("file18")), cursorOn("file19b")))
	x.quit()
}

// The preview follows the file, and the folder, under the cursor.
func TestFmPreviewFollows(t *testing.T) {
	x := startFmTerminal(t, 20, 80, "dir/", "file")
	x.waitFrame("the cursor on dir", cursorOn("dir"))
	time.Sleep(20 * time.Millisecond)
	x.must(os.WriteFile(filepath.Join(x.path("dir"), "inside"), nil, 0644))
	x.waitFrame("the new entry of dir", has("inside"))
	if runtime.GOOS == "linux" {
		x.send("j")
		x.waitFrame("the file", has("  file"))
		x.must(os.WriteFile(x.path("file"), []byte("rewritten"), 0644))
		x.waitFrame("the new content", has("rewritten"))
		// The preview made before is shown again only if it is still right.
		x.must(os.WriteFile(filepath.Join(x.path("dir"), "later"), nil, 0644))
		x.send("k")
		x.waitFrame("both entries of dir", has("inside", "later"))
	}
	x.quit()
}

// The directory shown can go away and come back.
func TestFmDirectoryComesBack(t *testing.T) {
	x := startFmTerminal(t, 20, 80, "dir/", "file")
	x.must(os.WriteFile(filepath.Join(x.path("dir"), "old"), nil, 0644))
	dir := x.path("dir")
	x.send("l")
	x.waitFrame("old", has("old", "1 file"))
	x.must(os.RemoveAll(dir))
	x.waitFrame("that it is gone", has("does not exist"))
	x.must(os.Mkdir(dir, 0755))
	x.waitFrame("the empty directory", has("empty directory"))
	x.must(os.WriteFile(filepath.Join(dir, "new"), nil, 0644))
	x.waitFrame("new", has("new", "1 file"))
	x.quit()
}

// A rename renames the entry it was asked for, though another one is under
// the cursor by the time it is accepted.
func TestFmRenameKeepsEntry(t *testing.T) {
	x := startFmTerminal(t, 20, 80, "a", "b")
	dir := x.fm.startedIn
	x.send("r")
	x.waitFrame("the prompt", has("rename: a"))
	x.must(os.Remove(x.path("a")))
	x.waitFrame("a gone", all(has(" b "), not(has(" a      ")), cursorOn("b")))
	x.send("z\r")
	x.waitFrame("the failure", has("Rename: "))
	if _, err := os.Stat(filepath.Join(dir, "b")); err != nil {
		t.Fatal("renamed another entry:", err)
	}
	x.quit()
}

// New entries wait for a key sequence to end, since it can put the cursor
// back by its position.
func TestFmListingWaitsForKeys(t *testing.T) {
	fm := fmTestManager(t, "", "b", "c", "d")
	fm.listing.done = make(chan listingRead)
	fm.hasTerminal = false
	feedInput(fm, "j", "g")
	if fm.keys.n == 0 {
		t.Fatal("g is not pending")
	}
	entries, err := readFmDirectory(fm.currentDir)
	if err != nil {
		t.Fatal(err)
	}
	fm.arriveListing(listingRead{dir: fm.currentDir, entries: entries[1:]})
	if len(fm.entries) != 3 || fm.listing.held == nil {
		t.Fatal("the listing changed in the middle of a sequence")
	}
	fm.keys.clear()
	fm.takeHeldListing()
	if len(fm.entries) != 2 || fm.currentName() != "c" {
		t.Fatalf("%v, cursor on %q", names(fm), fm.currentName())
	}
}

// A read of the directory we left can end between the two keys of yy,
// after a read of this directory has already been held.
func TestFmLateReadDuringCopy(t *testing.T) {
	fm := fmTestManager(t, "", "a", "b", "c")
	feedInput(fm, "j", "y")
	old := t.TempDir()
	fm.listing.reading[old], fm.listing.reading[fm.currentDir] = true, true
	fm.arriveListing(listingRead{dir: fm.currentDir, entries: fm.entries[1:]})
	stopped := false
	fm.arriveListing(listingRead{dir: old, watch: &dirWatch{stopWatch: func() { stopped = true }}})
	if !stopped || fm.listing.reading[old] {
		t.Fatal("the old read was not retired")
	}
	feedInput(fm, "y")
	fm.takeHeldListing()
	if !holds(filepath.Join(fm.currentDir, "b"))(&fm.share.contents) || fm.currentName() != "b" || len(fm.entries) != 2 {
		t.Fatalf("copied %q, listing %v, cursor on %q", clipboardText(&fm.share.contents), names(fm), fm.currentName())
	}
}

// slowReads reads directories as a file manager does, but the reads of those
// that slow accepts wait until release is called.
func slowReads(t *testing.T, slow func(dir string) bool) (read func(string) ([]os.DirEntry, error), release func()) {
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return func(dir string) ([]os.DirEntry, error) {
		if slow(dir) {
			<-gate
		}
		return readFmDirectory(dir)
	}, release
}

// A read that ends after the user left does not replace what is shown, and
// a change reported during a read causes one more.
func TestFmLateReads(t *testing.T) {
	fm := fmTestManager(t, "", "slow/", "there")
	top := fm.currentDir
	read, release := slowReads(t, func(dir string) bool { return dir != top })
	fm.listing.readDir = read
	feedInput(fm, "l")
	if !fm.listing.loading || len(fm.entries) != 0 {
		t.Fatalf("not loading: %v", names(fm))
	}
	feedInput(fm, "h")
	fm.takeListing(<-fm.listing.done)
	if fm.currentName() != "slow" {
		t.Fatalf("back on %q", fm.currentName())
	}
	release()
	fm.arriveListing(<-fm.listing.done)
	if len(fm.entries) != 2 || fm.currentDir != top {
		t.Fatalf("a late read replaced the listing: %v", names(fm))
	}

	read, release = slowReads(t, func(string) bool { return true })
	fm.listing.readDir = read
	fm.loadDirectory()
	fm.listing.stale = true // two reports
	fm.readListing()
	fm.listing.stale = true
	fm.readListing()
	release()
	fm.arriveListing(<-fm.listing.done)
	if !fm.listing.reading[top] {
		t.Fatal("the change during the read was forgotten")
	}
	fm.arriveListing(<-fm.listing.done)
	if fm.listing.reading[top] || fm.listing.stale {
		t.Fatal("more than one more read")
	}
}

// A directory that is slow to read, or hangs, leaves the file manager
// working. Its entries show when they come.
func TestFmSlowDirectory(t *testing.T) {
	var slow atomic.Bool
	read, release := slowReads(t, func(dir string) bool { return slow.Load() && filepath.Base(dir) == "slow" })
	x := startFmTerminalWith(t, read, "", 20, 80, "other/", "slow/", "z")
	x.must(os.WriteFile(filepath.Join(x.path("slow"), "inside"), nil, 0644))
	x.must(os.WriteFile(filepath.Join(x.path("other"), "there"), nil, 0644))
	slow.Store(true)
	x.send("jl")
	x.waitFrame("that it is loading", has("loading..."))
	x.send("h")
	x.waitFrame("the parent, on slow", all(has("other", "slow", " z "), cursorOn("slow")))
	x.send("kl")
	x.waitFrame("another directory", has("there"))
	x.send("hjl")
	x.waitFrame("that it is loading again", has("loading..."))
	release()
	x.waitFrame("the entries", has("inside", "1 file"))
	x.quit()
}

// A change right after a read, or during the rest after a slow one, shows.
func TestFmChangesAroundRead(t *testing.T) {
	var reads atomic.Int32
	x := startFmTerminalWith(t, func(dir string) ([]os.DirEntry, error) {
		entries, err := readFmDirectory(dir)
		if filepath.Base(dir) == "dir" {
			switch reads.Add(1) {
			case 1:
				os.WriteFile(filepath.Join(dir, "between"), nil, 0644)
			case 2:
				time.Sleep(400 * time.Millisecond)
			}
		}
		return entries, err
	}, "", 12, 80, "dir/")
	x.waitFrame("dir", has("dir"))
	x.send("l")
	x.waitFrame("the file made after the read", has("between"))
	time.Sleep(50 * time.Millisecond)
	x.must(os.WriteFile(filepath.Join(x.path("dir"), "resting"), nil, 0644))
	x.waitFrame("the file made during the rest", has("resting"))
	x.quit()
}

// Leaving does not wait for a read that hangs.
func TestFmQuitDuringSlowRead(t *testing.T) {
	var slow atomic.Bool
	read, _ := slowReads(t, func(string) bool { return slow.Load() })
	x := startFmTerminalWith(t, read, "", 20, 80, "dir/")
	x.waitFrame("dir", has("dir"))
	slow.Store(true)
	x.send("l")
	x.waitFrame("that it is loading", has("loading..."))
	x.send("j") // a move that waits for the entries is no reason to stay
	x.quit()
}

// What is cut in one file manager shows in another at once, and can be
// pasted there. The other's directory shows that the entry left.
func TestFmSharesClipboard(t *testing.T) {
	shared := t.TempDir()
	os.WriteFile(filepath.Join(shared, bookmarksFileName), []byte("b /before\n"), 0644)
	a := startFmTerminalWith(t, nil, shared, 20, 80, "moved", "stays")
	b := startFmTerminalWith(t, nil, shared, 20, 80, "other")
	a.send("d")
	b.waitFrame("the cut", has("CUT 1 file"))
	b.send("p")
	b.waitFrame("the pasted entry", all(has("moved", "other"), not(has("CUT"))))
	a.waitFrame("the entry gone", all(has("stays", "1 file"), not(has("moved")), not(has("CUT"))))

	// A bookmark set in one, while the other shows the list.
	b.send(";")
	b.waitFrame("the question", has("  b  /before"))
	a.send("mx")
	b.waitFrame("the bookmark", has("  x  "+a.fm.startedIn))
	b.send("x")
	b.waitFrame("the bookmarked directory", has("stays"))

	// Quitting right after an edit saves it.
	a.send("yyq")
	<-a.ended
	b.waitFrame("the copy", has("COPY 1 file"))
	b.quit()
	waitHubEnd(t, shared)
	dir := a.fm.startedIn
	if got := fileText(t, shared, clipboardFileName); got != "copy\t"+dir+"/stays\n" {
		t.Errorf("clipboard file %q", got)
	}
	if got := fileText(t, shared, bookmarksFileName); got != "b /before\nx "+dir+"\n" {
		t.Errorf("bookmarks file %q", got)
	}
	socket, err := hubSocketPath(shared)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socket); err == nil {
		t.Error("the socket is left")
	}
}
