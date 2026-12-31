package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Replace the approved destination before exchange. A different writer
// opens the public destination during the exchange and finishes a save.
func TestReviewRollback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)
	dst := fmTestFile(t, dir, "report", "original")
	d := fmDestination{path: dst, parent: fmTestInfo(t, dir), replace: fmTestInfo(t, dst)}
	const save = "saved while public"
	wrote := false
	ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
		p.before = func(step string) error {
			switch step {
			case "swap":
				if err := os.Rename(dst, dst+".orig"); err != nil {
					t.Fatal(err)
				}
				fmTestFile(t, dir, "report", "other")
			case "swapSrc":
				if fileText(t, dir, "report") != "copy" {
					t.Fatal("exchange did not publish the staged copy")
				}
				if err := os.WriteFile(dst, []byte(save), 0600); err != nil {
					t.Fatal(err)
				}
				wrote = true
			}
			return nil
		}
	}}
	err := d.stage(ctx, 0600, func(f *os.File) error {
		_, e := io.WriteString(f, "copy")
		return e
	})
	t.Log(err)
	if !wrote {
		t.Fatal("did not reach the save")
	}
	found := false
	err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			b, e := os.ReadFile(path)
			t.Log(path, string(b))
			found = found || string(b) == save
			return e
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("lost completed save")
	}
}

func TestReviewCutRetry(t *testing.T) {
	fm := fmTestManager(t, "", "report")
	dir := t.TempDir()
	src := fmTestFile(t, dir, "report", "chosen")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
	fmTestInputChunks(t, fm)
	fm.input.read = func(buf []byte) (int, error) {
		if err := os.Rename(src, src+".away"); err != nil {
			t.Fatal(err)
		}
		fmTestFile(t, dir, "report", "substitute")
		return copy(buf, "o"), nil
	}
	fm.clipboardPaste()
	t.Log(fm.statusMsg, "still cut", fm.share.contents.clipboard.cut.has(src))
	if fileText(t, dir, "report") != "substitute" {
		t.Fatal("first attempt changed replacement")
	}
	dst := filepath.Join(fm.currentDir, "report")
	if err := os.Rename(dst, dst+".previous"); err != nil {
		t.Fatal(err)
	}
	// Dismiss the first failure and retry with the conflict cleared.
	fm.failure = nil
	fm.statusMsg = ""
	fm.clipboardPaste()
	finishTestListing(fm)
	if b, err := os.ReadFile(dst); err == nil && string(b) == "substitute" {
		t.Fatal("moved substitute on retry")
	}
}
