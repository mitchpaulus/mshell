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

// Block the worker immediately after the final rename, before it can
// return. The UI consumes Escape while publication is already effective.
type fmPublishBarrier struct {
	ready chan struct{}
	release chan struct{}
}

func (b fmPublishBarrier) observed(step fmCommitStep, _ string, err error) {
	if step == fmPublish && err == nil {
		b.ready <- struct{}{}
		<-b.release
	}
}

func TestFmEscapeAfterMove(t *testing.T) {
	fm := fmTestManager(t, "")
	dir := t.TempDir()
	src := fmTestFile(t, dir, "report", "chosen")
	next := fmTestFile(t, dir, "later", "queued")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src, next}})
	first, chosen := fm.share.contents.cutIDs[src], fmTestInfo(t, src)
	fmTestInputChunks(t, fm)
	barrier := fmPublishBarrier{fm.reader.ready, make(chan struct{})}
	fm.commitObserver = barrier
	fm.reader.read = func(buf []byte) (int, error) {
		<-fm.reader.ask
		close(barrier.release)
		return copy(buf, "\x1b"), nil
	}
	fm.clipboardPaste()
	finishTestListing(fm)
	if !fm.cancelled || fileText(t, fm.currentDir, "report") != "chosen" {
		t.Fatal("did not deliver Escape during the completed move")
	}
	writeCutSample(t, "EscapeCut", fm, src, filepath.Join(fm.currentDir, "report"), chosen, first, "first", false)
	cut, _ := fm.share.contents.clipboard.lists()
	if len(cut) != 1 || cut[0] != next || fileText(t, dir, "later") != "queued" {
		t.Fatalf("wrong cut list after Escape: %v, status=%q", cut, fm.statusMsg)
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

// Fail both restores as in TestFmCaptureRecovery, then use the actual
// frame writer to see what the user gets at 80 columns.
func TestFmRecoveryReceipt(t *testing.T) {
	fm := fmTestManager(t, "")
	dir := filepath.Join(fm.currentDir, strings.Repeat("d", 85))
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	src := fmTestFile(t, dir, "src", "chosen")
	dst := fmTestFile(t, dir, "dst", "original")
	d := fmDestination{dst, fmTestInfo(t, dir), fmTestInfo(t, dst)}
	checks := 0
	ctx := fmLateCreate{context.Background(), func() {
		checks++
		if checks == 3 {
			fmTestFile(t, dir, "src", "other source")
			fmTestFile(t, dir, "dst", "other destination")
		}
	}}
	err := d.install(ctx, src, fmTestInfo(t, src))
	if err == nil || !strings.Contains(err.Error(), string(os.PathSeparator)+"incoming") || !strings.Contains(err.Error(), string(os.PathSeparator)+"original") {
		t.Fatalf("expected two recovery paths, got %v", err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, ".fm-backup-*"))
	if len(files) != 1 || !strings.Contains(fileText(t, files[0], "RECOVERY.txt"), err.Error()) {
		t.Fatal("no persistent record for the two entries")
	}
	fm.fail("Paste: " + err.Error())
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.render()
	out, err := os.CreateTemp(t.TempDir(), "frame")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := fm.output.frame.write(out); err != nil {
		t.Fatal(err)
	}
	text := fileText(t, filepath.Dir(out.Name()), filepath.Base(out.Name()))
	if !fm.failure.written.Load() || len(fm.reports) != 1 || (!strings.Contains(text, string(os.PathSeparator)+"incoming") || !strings.Contains(text, string(os.PathSeparator)+"original")) {
		t.Fatalf("receipt acknowledged without both recovery paths, visible status=%q", text)
	}
}

// Roll back after saving the incumbent even when capture never starts.
func TestFmCancelBeforeCapture(t *testing.T) {
	dir := t.TempDir()
	src := fmTestFile(t, dir, "src", "chosen")
	dst := fmTestFile(t, dir, "dst", "original")
	d := fmDestination{dst, fmTestInfo(t, dir), fmTestInfo(t, dst)}
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	checks := 0
	ctx := fmLateCreate{parent, func() {
		checks++
		if checks == 2 {
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatal("expected the old destination to be held")
			}
			cancel()
		}
	}}
	err := d.install(ctx, src, fmTestInfo(t, src))
	if checks != 2 || err == nil || fileText(t, dir, "src") != "chosen" {
		t.Fatalf("unexpected cancellation: checks=%d, result=%v", checks, err)
	}
	if data, readErr := os.ReadFile(dst); readErr != nil || string(data) != "original" {
		t.Fatalf("original not restored on cancellation: %v, contents %q", readErr, data)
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
		err := d.install(ctx, src, info)
		result <- err
		return err
	}, true, nil)
	close(release)
	err := <-result
	if ok || err != context.Canceled || fileText(t, dir, "src") != "chosen" {
		t.Fatalf("publication resumed after Escape: ok=%v, err=%v", ok, err)
	}
}
