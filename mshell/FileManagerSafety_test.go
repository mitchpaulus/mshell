package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Use TMPDIR on a filesystem that reuses recently unlinked inodes.
// The existing replacement test deliberately keeps the old inode alive.
func TestFmReusedID(t *testing.T) {
	for _, op := range []string{"copy", "cut"} {
		t.Run(op, func(t *testing.T) {
			fm := fmTestManager(t, "", "report")
			dst := filepath.Join(fm.currentDir, "report")
			old := fmTestInfo(t, dst)
			src := fmTestFile(t, t.TempDir(), "report", "incoming")
			edit := copies(src)
			if op == "cut" {
				edit.kind = shareEditCut
			}
			fm.share.edit(edit)
			fm.output = &fmOutput{wake: make(chan struct{}, 1)}
			asked := false
			fm.input = &StdinReaderState{array: make([]byte, 1024), read: func(buf []byte) (int, error) {
				if asked || fm.question == nil {
					t.Fatal("expected one conflict question")
				}
				asked = true
				if err := os.Remove(dst); err != nil {
					t.Skip("platform prevents unlink of a held entry", err)
				}
				if err := os.WriteFile(dst, []byte("new occupant"), 0600); err != nil {
					t.Skip("platform prevents reuse of a held name", err)
				}
				t.Logf("old and new compare equal: %v", sameEntry(dst, old))
				return copy(buf, "o"), nil
			}}
			fm.clipboardPaste()
			finishTestListing(fm)
			if !asked || fileText(t, fm.currentDir, "report") != "new occupant" || fm.failure == nil {
				t.Fatalf("asked=%t, destination=%q, status=%q", asked, fileText(t, fm.currentDir, "report"), fm.statusMsg)
			}
		})
	}
}

// Check a binding that relies on a path with a symlink followed by '..'.
// Both possible destinations exist. Only one is reached by the OS.
func TestFmCdParent(t *testing.T) {
	fm := fmTestManager(t, "{keys: [r'Z'], action: ['link/../out' fmCd fmPaste fmQuit] fmOps} fmBindingAdd", "out/", "target/")
	for _, name := range []string{"sub", "out"} {
		if err := os.Mkdir(filepath.Join(fm.startedIn, "target", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("target/sub", filepath.Join(fm.startedIn, "link")); err != nil {
		t.Skip(err)
	}
	want := filepath.Join(fm.startedIn, "target", "out")
	if !sameEntry(fm.startedIn+"/link/../out", fmTestInfo(t, want)) {
		t.Skip("different OS path semantics")
	}
	src := fmTestFile(t, t.TempDir(), "report", "payload")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
	fmTestInputChunks(t, fm, "Z")
	quit := fm.handleNextInput()
	finishTestListing(fm)
	if !quit || fm.failure != nil || fileText(t, want, "report") != "payload" {
		t.Fatalf("cd/paste failed, status=%q", fm.statusMsg)
	}
	if _, err := os.Stat(filepath.Join(fm.startedIn, "out", "report")); !os.IsNotExist(err) {
		t.Fatalf("moved to out instead of target/out, quit=%t, status=%q", quit, fm.statusMsg)
	}
}

// Stop before publication without waiting for a blocked read. A worker
// that later resumes must not rename anything, even after inspection.
func TestFmEscapeBeforeMutation(t *testing.T) {
	fm := fmTestManager(t, "")
	dir := t.TempDir()
	src := fmTestFile(t, dir, "src", "chosen")
	dst := filepath.Join(dir, "dst")
	d := fmDestination{path: dst, parent: fmTestInfo(t, dir)}
	info := fmTestInfo(t, src)
	fmTestInputChunks(t, fm)
	fm.reader.ready = make(chan struct{}, 1)
	fm.reader.ready <- struct{}{}
	fm.reader.read = chunkReads("\x1b")
	release, result := make(chan struct{}), make(chan error, 1)
	_, ok := fmRunJob(fm, func(ctx context.Context) error {
		<-release
		_, err := d.install(ctx, src, info)
		result <- err
		return err
	}, true, nil)
	close(release)
	err := <-result
	if ok || err != context.Canceled || fileText(t, dir, "src") != "chosen" {
		t.Fatalf("publication resumed after Escape: ok=%v, err=%v", ok, err)
	}
	// Escape can also come right after the worker looked for it. The UI
	// does not wait for a worker that has not started, so it looks again.
	late, cancel := context.WithCancel(context.Background())
	cancel()
	job := &fmMutationContext{Context: late}
	if err := fmStartMutation(job); err == nil || !job.started.Load() {
		t.Fatal("started after Escape", err)
	}
}

// Other programs take both names of an overwrite, so the old entry has to
// stay under its random name. The cut is done, and the user is told where
// to look, also on a narrow screen.
func TestFmLeftoverReceipt(t *testing.T) {
	fm := fmTestManager(t, "", "report")
	dir := t.TempDir()
	src := fmTestFile(t, dir, "report", "chosen")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
	fm.publishing = func(p *fmPublication) {
		p.noSwap, p.noFlag = true, true
		p.before = func(step string) error {
			switch step {
			case "retire":
				os.Rename(src, src+".away")
				fmTestFile(t, dir, "report", "first newcomer")
			case "putS":
				fmTestFile(t, dir, "report", "second newcomer")
			}
			return nil
		}
	}
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("o")}
	fm.clipboardPaste()
	finishTestListing(fm)
	fm.render()
	out, err := os.CreateTemp(t.TempDir(), "frame")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := fm.output.frame.write(out); err != nil {
		t.Fatal(err)
	}
	screen := fileText(t, filepath.Dir(out.Name()), filepath.Base(out.Name()))
	spare, _ := filepath.Glob(src + ".fm-old-*")
	held, _ := filepath.Glob(filepath.Join(fm.currentDir, "report.fm-old-*"))
	if len(spare) != 1 || len(held) != 1 || fileText(t, dir, filepath.Base(spare[0])) != "first newcomer" ||
		fileText(t, dir, "report") != "second newcomer" || fileText(t, fm.currentDir, "report") != "chosen" {
		t.Fatal("lost an entry", spare, held)
	}
	for _, path := range []string{spare[0], held[0]} {
		if !strings.Contains(fm.statusMsg, path) || !strings.Contains(screen, filepath.Base(path)[len("report"):]) {
			t.Errorf("%s is not in the message %q", path, fm.statusMsg)
		}
	}
	if fm.failure == nil || fm.share.contents.clipboard.cut.has(src) {
		t.Fatal("the cut was done, with a warning")
	}
}

// Some file systems have no trash. An overwrite then leaves the old entry
// beside the new one. That must not stop a batch, which would start over
// from its first entry, and the user has to hear of every one at the end.
func TestFmNoTrash(t *testing.T) {
	defer func(trash fmTrashFunc) { fmTestTrash = trash }(fmTestTrash)
	fmTestTrash = func(context.Context, string, string, os.FileInfo) (fmOutcome, error) { return fmStayed, os.ErrPermission }
	fm := fmTestManager(t, "", "a", "b", "tree/")
	fmTestFile(t, filepath.Join(fm.currentDir, "tree"), "inner", "tree/inner")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tree"), 0700); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, name := range []string{"a", "tree/inner", "b"} {
		fmTestFile(t, dir, name, "new")
		paths = append(paths, filepath.Join(dir, strings.TrimSuffix(name, "/inner")))
	}
	fm.share.edit(shareEdit{kind: shareEditCut, paths: paths[:1]})
	fm.share.edit(copies(paths[1:]...))
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("o", "o", "o")}
	fm.clipboardPaste()
	finishTestListing(fm)
	for _, name := range []string{"a", "tree/inner", "b"} {
		beside, _ := filepath.Glob(filepath.Join(fm.currentDir, name+".fm-old-*"))
		if name == "a" { // a move swaps the two, so the old one is where the new one was
			beside, _ = filepath.Glob(filepath.Join(dir, name+".fm-old-*"))
			if len(beside) == 0 {
				beside, _ = filepath.Glob(filepath.Join(fm.currentDir, name+".fm-old-*"))
			}
		}
		if len(beside) != 1 || fileText(t, filepath.Dir(beside[0]), filepath.Base(beside[0])) != name ||
			fileText(t, fm.currentDir, name) != "new" || fm.failure == nil || !strings.Contains(fm.statusMsg, beside[0]) {
			t.Errorf("%s: old entry at %v, status %q", name, beside, fm.statusMsg)
		}
	}
	if fm.share.contents.clipboard.cut.has(paths[0]) {
		t.Error("the move was done")
	}
}
