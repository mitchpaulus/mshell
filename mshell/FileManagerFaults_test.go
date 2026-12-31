package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestFmFaults uses the file manager as a user does, on real files and with
// the real trash on Linux, and lets each call of fmPublication fail in turn,
// also those that put something in the trash. A call fails before or after it
// did its work, and then the drive works again or is gone for good.
//
// The graph tests have every order of events, but each has a part of this
// only. Here is what has to be true at the end of all of it: what is on the
// disk, in the trash, on the clipboard and in the message fit together.
func TestFmFaults(t *testing.T) {
	defer func(trash fmTrashFunc) { fmTestTrash = trash }(fmTestTrash)
	if runtime.GOOS == "linux" {
		fmTestTrash = nil
	}
	runs := 0
	for system := range 3 { // has a swap, only the exclusive rename, neither
		for _, op := range []string{"move", "move over", "copy", "copy over", "trash", "rename", "rename case"} {
			if op == "trash" && runtime.GOOS != "linux" {
				continue // one call of the system, to the trash of whoever runs this
			}
			for _, late := range []bool{false, true} {
				for _, dead := range []bool{false, true} {
					for at := 1; ; at++ {
						name := fmt.Sprintf("%s, system %d, call %d, late %t, dead %t", op, system, at, late, dead)
						step, problem := faultRun(t, op, system, at, late, dead)
						if problem != "" {
							t.Errorf("%s (%s): %s", name, step, problem)
						}
						if step == "" {
							break
						}
						runs++
					}
				}
			}
		}
	}
	t.Logf("%d runs", runs)
}

// faultRun lets call number at fail. It returns the name of that call, or ""
// if there are not that many, and what is wrong at the end.
func faultRun(t *testing.T, op string, system, at int, late, dead bool) (failed, problem string) {
	fm := fmTestManager(t, "")
	from, to := fm.currentDir, fm.currentDir
	paste, move, over := !strings.HasPrefix(op, "rename") && op != "trash", strings.HasPrefix(op, "move"), strings.HasSuffix(op, "over")
	if paste {
		from = t.TempDir()
	}
	src, later := fmTestFile(t, from, "report", "chosen"), fmTestFile(t, from, "z later", "queued")
	dst := filepath.Join(to, "report")
	want := []string{"chosen", "queued"}
	switch {
	case over:
		fmTestFile(t, to, "report", "old")
		want = append(want, "old")
	case op == "rename":
		dst = filepath.Join(to, "renamed")
	case op == "rename case":
		dst = filepath.Join(to, "Report")
		if err := os.Link(src, dst); err != nil && !sameEntry(dst, fmTestInfo(t, src)) {
			t.Skip(err)
		}
	}
	chosen, queued := fmTestInfo(t, src), fmTestInfo(t, later)

	calls := 0
	fm.publishing = func(p *fmPublication) {
		p.noSwap, p.noFlag = system > 0, system > 1 && runtime.GOOS != "windows"
		p.before = func(step string) error {
			calls++
			if calls == at {
				failed = step
			}
			if calls == at && !late || calls > at && dead {
				return errCommitTest
			}
			return nil
		}
		p.after = func(_ string, err error) error {
			if calls == at && late && err == nil {
				return errCommitTest
			}
			return err
		}
	}
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	if paste {
		edit := copies(src, later)
		if move {
			edit.kind = shareEditCut
		}
		fm.share.edit(edit)
		fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("o", "o")}
		fm.clipboardPaste()
	} else {
		loadTestListing(fm)
		fm.selectName("report")
		if op == "trash" {
			fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads("y")}
			fm.deleteEntry()
		} else {
			feedInput(fm, "r\x15"+filepath.Base(dst)+"\r")
		}
	}
	finishTestListing(fm)
	told := ""
	if fm.failure != nil {
		told = fm.statusMsg
	}

	// Everything is still there, and the user knows of all that is not where
	// it should be.
	var texts []string
	trash := filepath.Join(os.Getenv("XDG_DATA_HOME"), "Trash")
	for _, dir := range slices.Compact([]string{from, to}) {
		err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			text := fileText(t, filepath.Dir(path), e.Name())
			texts = append(texts, text)
			if (strings.Contains(e.Name(), ".fm-") || path == src && text == "old") && !strings.Contains(told, path) {
				problem = fmt.Sprintf("not told of %q at %s: %q", text, path, told)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	trashed, _ := os.ReadDir(filepath.Join(trash, "files"))
	for _, e := range trashed {
		texts = append(texts, fileText(t, filepath.Join(trash, "files"), e.Name()))
		if _, err := os.Stat(filepath.Join(trash, "info", e.Name()+".trashinfo")); err != nil {
			return failed, fmt.Sprintf("cannot be restored from the trash: %v", err)
		}
	}
	if infos, _ := os.ReadDir(filepath.Join(trash, "info")); len(infos) > len(trashed) && told == "" {
		return failed, "left metadata in the trash without a word"
	}
	for _, text := range want {
		if !slices.Contains(texts, text) && (fmTestTrash == nil || text != "old") {
			return failed, fmt.Sprintf("%q is gone, left %q", text, texts)
		}
	}

	cut := &fm.share.contents.clipboard.cut
	arrived := sameEntry(dst, chosen)
	for _, e := range []struct {
		src, dst string
		info     os.FileInfo
	}{{src, dst, chosen}, {later, filepath.Join(to, "z later"), queued}} {
		if cut.has(e.src) && !sameEntry(e.src, e.info) {
			data, err := os.ReadFile(e.src)
			return failed, fmt.Sprintf("the next paste moves %q %v, status %s", data, err, told)
		}
		// Once the drive is gone nobody can know. Then it may not be cut.
		if move && !dead && cut.has(e.src) == sameEntry(e.dst, e.info) {
			return failed, fmt.Sprintf("%s: cut %t, but moved %t, status %s", e.src, cut.has(e.src), !cut.has(e.src), told)
		}
	}
	if told == "" {
		done := arrived
		if strings.HasPrefix(op, "copy") {
			data, _ := os.ReadFile(dst)
			done = string(data) == "chosen" && sameEntry(src, chosen)
		} else if op == "trash" {
			done = len(trashed) == 1
		}
		if !done || op != "copy" && op != "copy over" && op != "rename case" && sameEntry(src, chosen) {
			return failed, "was not done, and nothing says so"
		}
	}
	return failed, problem
}
