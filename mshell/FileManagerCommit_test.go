package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fmTestFile(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fmTestInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := fmLstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestFmBindingWrite(t *testing.T) {
	dir := t.TempDir()
	path := fmTestFile(t, dir, "file", "before")
	for _, appendMode := range []bool{false, true} {
		c := newEvalCancel()
		c.interruptIO = true
		c.request()
		if _, err := evalWriteFile(c, path, []byte("lost"), appendMode); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if got := fileText(t, dir, "file"); got != "before" {
			t.Fatalf("already cancelled, got %q", got)
		}
	}
	c := newEvalCancel()
	c.interruptIO = true
	for _, appendMode := range []bool{false, true} {
		if _, err := evalWriteFile(c, path, []byte("new"), appendMode); err != nil {
			t.Fatal(err)
		}
	}
	if got := fileText(t, dir, "file"); got != "newnew" {
		t.Fatal(got)
	}
}

func TestFmBindingWriteSymlinkParent(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "target", "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("target", "sub"), filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	// Do not Join the last components: that would erase link/..
	path := filepath.Join(dir, "link") + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "file"
	fmTestFile(t, dir, "file", "unrelated")
	target := filepath.Join(dir, "target")
	fmTestFile(t, target, "file", "original")
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Skip("this platform resolves .. before following the link")
	}
	c := newEvalCancel()
	c.interruptIO = true
	for _, appendMode := range []bool{false, true} {
		if _, err := evalWriteFile(c, path, []byte("new"), appendMode); err != nil {
			t.Fatal(err)
		}
	}
	if fileText(t, dir, "file") != "unrelated" || fileText(t, target, "file") != "newnew" {
		t.Fatal("binding followed a different path from ReadFile")
	}
	if err := os.Remove(filepath.Join(target, "file")); err != nil {
		t.Fatal(err)
	}
	if err := bindingWrite(c, path, []byte("created"), false); err != nil || fileText(t, target, "file") != "created" {
		t.Fatal("new file created under the wrong parent", err)
	}
}

func TestFmCommitBoundary(t *testing.T) {
	for _, point := range []string{"cancel", "error", "replace", "complete"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			path := fmTestFile(t, dir, "file", "old")
			target := fmDestination{path: path, parent: fmTestInfo(t, dir), replace: fmTestInfo(t, path)}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := "old"
			err := target.stage(ctx, 0600, func(out *os.File) error {
				if _, err := out.WriteString("new"); err != nil {
					return err
				}
				switch point {
				case "cancel":
					cancel()
				case "error":
					return os.ErrPermission
				case "replace":
					if err := os.Rename(path, path+".saved"); err != nil {
						t.Fatal(err)
					}
					want = "someone else"
					fmTestFile(t, dir, "file", want)
				case "complete":
					want = "new"
				}
				return nil
			})
			cancel() // cancellation after commit cannot undo it
			if (err == nil) != (point == "complete") || fileText(t, dir, "file") != want {
				t.Fatalf("commit %v, wanted %q", err, want)
			}
			if files, _ := filepath.Glob(filepath.Join(dir, "*.fm-*")); len(files) != 0 {
				t.Fatalf("staging files left: %v", files)
			}
		})
	}
}

// As in the trace fixture, deliver input in chunks and let the UI take
// completed reads only at its actual waits or at a specified event.
func fmTestInputChunks(t *testing.T, fm *FileManager, chunks ...string) {
	t.Helper()
	fm.ended = make(chan struct{})
	t.Cleanup(func() { close(fm.ended) })
	fm.reader = &terminalReader{ask: make(chan struct{}, 1), ready: make(chan struct{})}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads(chunks...)}
}

func TestFmFailedCdStopsPaste(t *testing.T) {
	fm := fmTestManager(t, "{keys: [r'Z'], action: ['missing' fmCd fmPaste fmQuit] fmOps} fmBindingAdd")
	src := fmTestFile(t, t.TempDir(), "report", "payload")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
	fmTestInputChunks(t, fm, "Zqq")
	end := fm.handleNextInput()
	_, sourceErr := os.Stat(src)
	_, destErr := os.Stat(filepath.Join(fm.startedIn, "report"))
	if !fm.share.contents.clipboard.cut.has(src) || sourceErr != nil || !os.IsNotExist(destErr) || end || fm.failure == nil {
		t.Fatalf("source stat %v, destination stat %v, quit %v, failure %v, status %q",
			sourceErr, destErr, end, fm.failure, fm.statusMsg)
	}
}

func TestFmRenameThenCut(t *testing.T) {
	for _, tc := range []struct{ name, binding, keys string }{
		{"typeahead", "", "rb\rd"},
		{"binding", "{keys: [r'Z'], action: [fmPromptRename fmPrompt 'b' editInsert fmLineAccept fmCut] fmOps} fmBindingAdd", "Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fm := fmTestManager(t, tc.binding, "a", "aa")
			fmTestInputChunks(t, fm, tc.keys)
			fm.handleNextInput()
			finishTestListing(fm)
			cut, _ := fm.share.contents.clipboard.lists()
			if fm.currentName() != "ab" || len(cut) != 1 || cut[0] != filepath.Join(fm.startedIn, "ab") {
				t.Fatalf("after rename listing %v, cut %v, status %q", names(fm), cut, fm.statusMsg)
			}
		})
	}
}

func TestFmPendingParent(t *testing.T) {
	fm := fmTestManager(t, "", "a/", "z/")
	dir := fm.currentDir
	fm.currentDir = filepath.Join(dir, "z")
	loadTestListing(fm)
	fmTestInputChunks(t, fm, "hy", "y")
	fm.handleNextInput()
	// The first parent listing arrives between the two keys of yy.
	fm.arriveListing(<-fm.listing.done)
	if fm.currentName() != "z" {
		t.Fatalf("expected the parent cursor on z, got %q", fm.currentName())
	}
	fm.handleNextInput()
	_, copied := fm.share.contents.clipboard.lists()
	if len(copied) != 1 || copied[0] != filepath.Join(dir, "z") {
		t.Fatalf("cursor was on z when second y arrived, copied %v", copied)
	}
}

func TestFmCutHardLink(t *testing.T) {
	fm := fmTestManager(t, "", "a")
	src := filepath.Join(t.TempDir(), "a")
	if err := os.Link(filepath.Join(fm.currentDir, "a"), src); err != nil {
		t.Skip(err)
	}
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("o")}
	fm.clipboardPaste()
	if fm.failure == nil || !fm.share.contents.clipboard.cut.has(src) ||
		!sameEntry(src, fmTestInfo(t, filepath.Join(fm.currentDir, "a"))) {
		t.Fatal("a hard-link alias was counted as a completed cut")
	}
}

// Pasting a cut where it already is has nothing to move. But that it is there
// has to be seen, or the cut is lost without a word.
func TestFmCutInPlace(t *testing.T) {
	for _, change := range []string{"none", "entry", "directory"} {
		fm := fmTestManager(t, "", "a")
		dir := fm.currentDir
		src := filepath.Join(dir, "a")
		fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
		if change == "entry" {
			if err := os.Remove(src); err != nil {
				t.Fatal(err)
			}
		} else if change == "directory" {
			if err := os.Rename(dir, dir+".old"); err != nil {
				t.Skip(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir + ".old") })
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			fmTestFile(t, dir, "a", "another")
		}
		fm.clipboardPaste()
		finishTestListing(fm)
		if done := change == "none"; done != (fm.failure == nil) || done == fm.share.contents.clipboard.cut.has(src) {
			t.Errorf("changed %s: status %q, still cut %t", change, fm.statusMsg, fm.share.contents.clipboard.cut.has(src))
		}
	}
}

func TestFmReloadBeforeCut(t *testing.T) {
	for _, present := range []bool{false, true} {
		fm := fmTestManager(t, "{keys: [r'Z'], action: [fmReload 'b' fmCursorTo fmCut] fmOps} fmBindingAdd", "a")
		fm.ended = make(chan struct{})
		defer close(fm.ended)
		// An older read, already in flight at reload, cannot satisfy it.
		fm.listing.reading[fm.currentDir] = true
		fm.listing.done = make(chan listingRead, 1)
		fm.listing.done <- listingRead{dir: fm.currentDir, entries: fm.entries, identity: fm.listing.identity}
		if present {
			fmTestFile(t, fm.startedIn, "b", "new")
		}
		fm.reader = &terminalReader{ask: make(chan struct{}, 1), ready: make(chan struct{})}
		fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("Z")}
		fm.handleNextInput()
		cut, _ := fm.share.contents.clipboard.lists()
		if present {
			if fm.currentName() != "b" || len(cut) != 1 || cut[0] != filepath.Join(fm.startedIn, "b") {
				t.Fatalf("cursor on %q, cut %v", fm.currentName(), cut)
			}
		} else if fm.failure == nil || len(cut) != 0 {
			t.Fatalf("acted on the old cursor after a failed lookup: %v", cut)
		}
	}
}

func TestFmFallbackDropsTrash(t *testing.T) {
	fm := fmTestManager(t, "", "keep")
	fm.leaveListing()
	fm.currentDir = filepath.Join(t.TempDir(), "missing")
	fm.listing.initial = true
	fm.ended = make(chan struct{})
	defer close(fm.ended)
	fm.reader = &terminalReader{ask: make(chan struct{}, 1), ready: make(chan struct{})}
	fm.loadDirectory()
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("xyq")}
	if fm.handleNextInput() || fm.failure == nil || fm.currentDir != fm.startedIn || len(fm.queued) != 0 {
		t.Fatalf("retargeted command after fallback: %q, queue %v", fm.statusMsg, fm.queued)
	}
	if got := fileText(t, fm.startedIn, "keep"); got != "keep" {
		t.Fatal(got)
	}
}

// Hold the confirmation open and replace the entry or its directory.
// Keep the old inode alive so the OS cannot reuse its number.
// The source and the destination directory are those that the user saw, or
// nothing happens.
func TestFmWrongEntry(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	src := fmTestFile(t, other, "src", "chosen")
	source, wrong := fmTestInfo(t, src), fmTestInfo(t, fmTestFile(t, other, "wrong", ""))
	for _, tc := range []struct{ parent, source os.FileInfo }{
		{fmTestInfo(t, other), source}, {fmTestInfo(t, dir), wrong},
	} {
		d := fmDestination{path: filepath.Join(dir, "dst"), parent: tc.parent}
		ctx := context.Background()
		_, moved := d.install(ctx, src, tc.source)
		for _, err := range []error{moved, d.copyEntry(ctx, src, tc.source)} {
			if left, _ := os.ReadDir(dir); !errors.Is(err, errFmChanged) || len(left) != 0 || fileText(t, other, "src") != "chosen" {
				t.Fatal(err, left)
			}
		}
	}
}

func TestFmReplacedDuringQuestion(t *testing.T) {
	for _, op := range []string{"trash", "rename", "paste", "directory"} {
		t.Run(op, func(t *testing.T) {
			fm := fmTestManager(t, "", "a")
			out, err := os.CreateTemp(t.TempDir(), "screen")
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			fm.ttyOut = out
			dir := fm.currentDir
			fm.share.edit(copies(fmTestFile(t, t.TempDir(), "a", "ours")))
			change := func() {
				name := filepath.Join(dir, "a")
				if op == "directory" {
					name = dir
				}
				if err := os.Rename(name, name+".old"); err != nil {
					if op == "directory" && runtime.GOOS == "windows" {
						t.Skip("Windows keeps a directory with open entries in place", err)
					}
					t.Fatal(err)
				}
				if name == dir {
					t.Cleanup(func() { os.RemoveAll(name + ".old") })
					if err := os.Mkdir(name, 0700); err != nil {
						t.Fatal(err)
					}
				}
				fmTestFile(t, dir, "a", "replacement")
			}
			if op == "rename" {
				feedInput(fm, "r")
				change()
				feedInput(fm, "z\r")
			} else {
				fm.input = &StdinReaderState{array: make([]byte, 1024), read: func(buf []byte) (int, error) {
					change()
					if op == "trash" {
						return copy(buf, "y"), nil
					}
					return copy(buf, "o"), nil
				}}
				if op == "trash" {
					fm.deleteEntry()
				} else {
					fm.clipboardPaste()
				}
			}
			if fm.failure == nil || fileText(t, dir, "a") != "replacement" {
				t.Fatalf("changed the replacement, status %q", fm.statusMsg)
			}
		})
	}
}

func TestFmPartialCutAndOtherPane(t *testing.T) {
	fm := fmTestManager(t, "", "a")
	src := t.TempDir()
	first := fmTestFile(t, src, "a", "new")
	second := filepath.Join(src, "missing")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{first, second}})
	out, err := os.CreateTemp(t.TempDir(), "screen")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	fm.ttyOut = out
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: func(buf []byte) (int, error) {
		// Another pane copies a file while this one answers the question.
		newer := fmTestFile(t, src, "other", "other")
		snapshot := &fmContents{}
		snapshot.apply(shareEdit{kind: shareEditCut, paths: []string{first, second}, ids: fm.share.contents.idsFor([]string{first, second})})
		snapshot.apply(copies(newer))
		fm.share.link = &shareLink{latest: snapshot, wake: make(chan struct{}, 1)}
		fm.takeShare()
		return copy(buf, "o"), nil
	}}
	fm.clipboardPaste()
	finishTestListing(fm)
	cut, copied := fm.share.contents.clipboard.lists()
	if len(cut) != 1 || cut[0] != second || len(copied) != 1 || copied[0] != filepath.Join(src, "other") {
		t.Fatalf("cut %v, copied %v", cut, copied)
	}
	if fileText(t, fm.currentDir, "a") != "new" || !strings.Contains(fm.statusMsg, "1 of 2") {
		t.Fatalf("missing partial completion: %q", fm.statusMsg)
	}
	if _, err := os.Stat(filepath.Join(fm.currentDir, "other")); !os.IsNotExist(err) {
		t.Fatal("pasted from a newer snapshot")
	}
}

func TestFmRenameConflict(t *testing.T) {
	fm := fmTestManager(t, "", "a", "ab")
	feedInput(fm, "rb\r")
	if fm.failure == nil || fileText(t, fm.currentDir, "a") != "a" || fileText(t, fm.currentDir, "ab") != "ab" {
		t.Fatal("rename overwrote an occupied name")
	}
	feedInput(fm, "r\x15.."+string(os.PathSeparator)+"elsewhere\r")
	if fm.failure == nil || fileText(t, fm.currentDir, "a") != "a" {
		t.Fatal("rename moved the entry to another directory")
	}
}

func TestFmCopyTree(t *testing.T) {
	src, dir := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join("nested", "file")
	fmTestFile(t, src, name, "first")
	dest := filepath.Join(dir, "copy")
	ctx := context.Background()
	if err := copyForPaste(ctx, src, dest); err != nil {
		t.Fatal(err)
	}
	fmTestFile(t, src, name, "second")
	fmTestFile(t, dest, "keep", "existing")
	if err := copyForPaste(ctx, src, dest); !os.IsExist(err) || fileText(t, dest, name) != "first" {
		t.Fatal("unconfirmed directory merge", err)
	}
	target := fmDestination{path: dest, parent: fmTestInfo(t, dir), replace: fmTestInfo(t, dest)}
	if err := target.copyFrom(ctx, src); err != nil {
		t.Fatal(err)
	}
	if fileText(t, dest, name) != "second" || fileText(t, dest, "keep") != "existing" {
		t.Fatal("confirmed merge changed the wrong entries")
	}
}

func TestFmFrameReceipt(t *testing.T) {
	fm := fmTestManager(t, "")
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.fail("Paste failed")
	fm.render()
	first := fm.failure
	fm.fail("Rename failed")
	fm.statusMsg = "a later notice"
	fm.render()
	frame := fm.output.frame
	if first.written.Load() || !strings.Contains(string(frame.text), "Rename failed") {
		t.Fatal("coalescing lost the pending failure")
	}
	out, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	out.Close()
	if frame.write(out) == nil || fm.failure.written.Load() || !fm.failure.failed.Load() {
		t.Fatal("a failed terminal write acknowledged an error")
	}
}
