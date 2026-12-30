package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Record the four names independently of the controller's interpretation.
// The observer is called synchronously by install on this test goroutine.
type fmEffectRun struct {
	context.Context
	cancel context.CancelFunc
	t *testing.T
	scenario, src, dst string
	identities map[string]os.FileInfo
	trace []string
}

func (r *fmEffectRun) label(path string) string {
	info, err := fmLstat(path)
	if os.IsNotExist(err) {
		return "empty"
	}
	if err != nil {
		r.t.Fatal(err)
	}
	for label, known := range r.identities {
		if os.SameFile(info, known) {
			if fileText(r.t, filepath.Dir(path), filepath.Base(path)) != label {
				r.t.Fatal("contents changed at", path)
			}
			return label
		}
	}
	r.t.Fatal("unexpected entry", path)
	return ""
}

func (r *fmEffectRun) observed(step fmCommitStep, dir string, err error) {
	sample := func(name string, ok bool) {
		r.trace = append(r.trace, fmt.Sprintf("<<%q, %s, %q, %q, %q, %q, %s>>",
			name, tlaBool(ok), r.label(r.src), r.label(r.dst),
			r.label(filepath.Join(dir, "incoming")), r.label(filepath.Join(dir, "original")),
			tlaBool(r.Err() != nil)))
	}
	sample(fmStepNames[step], err == nil)
	insert := func(path, label string) {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			r.t.Fatal("expected vacant name", path)
		}
		fmTestFile(r.t, filepath.Dir(path), filepath.Base(path), label)
		r.identities[label] = fmTestInfo(r.t, path)
		sample(label, true)
	}
	switch {
	case step == fmStart && r.scenario == "substitute":
		if err := os.Rename(r.src, r.src+".away"); err != nil {
			r.t.Fatal(err)
		}
		insert(r.src, "substitute")
	case step == fmSave && r.scenario == "cancel saved",
		step == fmCapture && r.scenario == "cancel captured":
		r.cancel()
		sample("cancel", true)
	case step == fmCapture && r.scenario == "both":
		insert(r.src, "refill")
		insert(r.dst, "late")
	case step == fmCapture && r.scenario == "late":
		insert(r.dst, "late")
	}
}

func TestFmProtocolEffects(t *testing.T) {
	var traces []string
	for _, replace := range []bool{false, true} {
		for _, scenario := range []string{"success", "cancel saved", "cancel captured", "substitute", "late", "both"} {
			if !replace && scenario == "cancel saved" {
				continue
			}
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			src := fmTestFile(t, dir, "src", "chosen")
			dst := filepath.Join(dir, "dst")
			d := fmDestination{path: dst, parent: fmTestInfo(t, dir)}
			chosen := fmTestInfo(t, src)
			r := &fmEffectRun{ctx, cancel, t, scenario, src, dst, map[string]os.FileInfo{"chosen": chosen}, nil}
			if replace {
				d.replace = fmTestInfo(t, fmTestFile(t, dir, "dst", "old"))
				r.identities["old"] = d.replace
			}
			err := d.install(r, src, chosen)
			cancel()
			if (err == nil) != (scenario == "success") || len(r.trace) == 0 {
				t.Fatalf("%s replace=%v: %v, trace %v", scenario, replace, err, r.trace)
			}
			traces = append(traces, "<<"+strings.Join(r.trace, ",\n")+" >>")
		}
	}
	if len(traces) != 11 {
		t.Fatal("incomplete commit schedules")
	}
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		data := "---- MODULE Effects ----\nRuns == <<\n"+strings.Join(traces, ",\n")+" >>\n====\n"
		if err := os.WriteFile(filepath.Join(dir, "Effects.tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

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
