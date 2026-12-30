package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestFmRetireCut(t *testing.T) {
	// The old and new cuts have the same path but different owners.
	// A replayed retirement must also be harmless after a hub restart.
	fm := fmTestManager(t, "", "report")
	src := fmTestFile(t, t.TempDir(), "report", "chosen")
	edit := shareEdit{kind: shareEditCut, paths: []string{src}}
	fm.share.edit(edit)
	old := fm.share.contents.cutIDs[src]
	chosen := fmTestInfo(t, src)
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: func(buf []byte) (int, error) {
		fm.share.edit(edit)
		return copy(buf, "o"), nil
	}}
	fm.clipboardPaste()
	finishTestListing(fm)
	writeCutSample(t, "NewCut", fm, src, filepath.Join(fm.currentDir, "report"), chosen, old, "new", false)
	id := fm.share.contents.cutIDs[src]
	if id == "" || old == id || !fm.share.contents.clipboard.cut.has(src) || fileText(t, fm.currentDir, "report") != "chosen" {
		t.Fatal("retired a newer cut or did not move the original")
	}
	reloaded := &fmContents{}
	parseClipboard(reloaded, clipboardText(&fm.share.contents))
	wire := shareReader{b: encodeContents(reloaded)}
	state := wire.contents()
	retire, err := decodeEdit(encodeEdit(shareEdit{kind: shareEditUncut, paths: edit.paths, ids: []string{old}}))
	if err != nil || wire.bad {
		t.Fatal("invalid reply or edit", err)
	}
	state.apply(retire)
	if state.cutIDs[src] != id || !state.clipboard.cut.has(src) {
		t.Fatal("replay removed a later cut")
	}
	retire.ids[0] = id
	state.apply(retire)
	if state.clipboard.cut.has(src) {
		t.Fatal("matching cut survived retirement")
	}
}

// The two ends of Cut.Account come from different sources. The worker's
// effect is determined by file identity. The clipboard is read after the
// batch has settled, independently of its reported completion count.
func writeCutSample(t *testing.T, module string, fm *FileManager, src, dst string, chosen os.FileInfo, first, before string, replaced bool) {
	t.Helper()
	clip := "empty"
	if fm.share.contents.clipboard.cut.has(src) {
		clip = "first"
		if fm.share.contents.cutIDs[src] != first {
			clip = "new"
		}
	}
	installed := sameEntry(dst, chosen)
	if installed == sameEntry(src, chosen) {
		t.Fatal("move lost or duplicated the chosen entry")
	}
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		data := fmt.Sprintf("---- MODULE %s ----\n%sSample == <<%s, %s, %s, %q, %q>>\n====\n",
			module, module, tlaBool(replaced), tlaBool(fm.cancelled), tlaBool(installed), before, clip)
		if err := os.WriteFile(filepath.Join(dir, module+".tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFmCutSwap(t *testing.T) {
	fm := fmTestManager(t, "", "report")
	src := fmTestFile(t, t.TempDir(), "report", "chosen")
	chosen := fmTestInfo(t, src)
	dst := filepath.Join(fm.currentDir, "report")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
	first := fm.share.contents.cutIDs[src]
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: func(buf []byte) (int, error) {
		if err := os.Rename(dst, dst+".away"); err != nil {
			t.Fatal(err)
		}
		fmTestFile(t, fm.currentDir, "report", "substitute")
		return copy(buf, "o"), nil
	}}
	fm.clipboardPaste()
	if fm.failure == nil || fileText(t, fm.currentDir, "report") != "substitute" || !fm.share.contents.clipboard.cut.has(src) {
		t.Fatal("changed target was accepted or cut retired")
	}
	writeCutSample(t, "SwapCut", fm, src, dst, chosen, first, "first", true)
}
