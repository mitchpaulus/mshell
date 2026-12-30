package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

func TestFmCommitBoundary(t *testing.T) {
	for _, point := range []string{"cancel", "error", "replace", "complete"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			path := fmTestFile(t, dir, "file", "old")
			target := fmDestination{path, fmTestInfo(t, dir), fmTestInfo(t, path)}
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
			if files, _ := filepath.Glob(filepath.Join(dir, ".fm-*")); len(files) != 0 {
				t.Fatalf("staging files left: %v", files)
			}
		})
	}
}

// install samples cancellation after inspecting the destination and before
// the system call. Use this boundary to deterministically lose the race.
type fmLateCreate struct {
	context.Context
	create func()
}

func (c fmLateCreate) Err() error {
	c.create()
	return nil
}

func TestFmExclusiveInstall(t *testing.T) {
	for _, directory := range []bool{false, true} {
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		dst := filepath.Join(dir, "dst")
		if directory {
			if err := os.Mkdir(src, 0700); err != nil {
				t.Fatal(err)
			}
		} else {
			fmTestFile(t, dir, "src", "ours")
		}
		d := fmDestination{path: dst, parent: fmTestInfo(t, dir)}
		ctx := fmLateCreate{context.Background(), func() {
			if directory {
				if err := os.Mkdir(dst, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				fmTestFile(t, dir, "dst", "theirs")
			}
		}}
		if err := d.install(ctx, src, fmTestInfo(t, src)); err == nil {
			t.Fatal("overwrote a concurrently created name")
		}
		fmTestInfo(t, src)
		if !directory && fileText(t, dir, "dst") != "theirs" {
			t.Fatal("changed the concurrent writer's file")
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
		snapshot.apply(shareEdit{kind: shareEditCut, paths: []string{first, second}})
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
	target := fmDestination{dest, fmTestInfo(t, dir), fmTestInfo(t, dest)}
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
