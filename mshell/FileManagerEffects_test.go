package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFmRetireCut(t *testing.T) {
	// The old and new cuts have the same path but different owners.
	// A replayed retirement must also be harmless after a hub restart.
	fm := fmTestManager(t, "", "report")
	src := fmTestFile(t, t.TempDir(), "report", "chosen")
	edit := shareEdit{kind: shareEditCut, paths: []string{src}}
	fm.share.edit(edit)
	old := fm.share.contents.cutIDs[src]
	fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: func(buf []byte) (int, error) {
		fm.share.edit(edit)
		return copy(buf, "o"), nil
	}}
	fm.clipboardPaste()
	finishTestListing(fm)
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

// TestFmCutGraph pastes a cut of two entries, the first over an existing one.
// Another program replaces that one, the entry is cut again, Escape comes, and
// the calls end in each way of Outcomes.tla, in every order there is. A row has
// what happened in which phase of formal-ver/file-manager/Cut.tla, and the
// disk, the clipboard and the message at the end. check.sh compares the rows
// with the model.
func TestFmCutGraph(t *testing.T) {
	phases := []string{"no", "prompt", "ready", "call", "result"}
	rows := map[string]bool{}
	for i := range 2 * 2 * len(phases) * len(phases) {
		replaced, escapeFirst := i&1 != 0, i&2 != 0
		recut, escape := phases[i/4%len(phases)], phases[i/4/len(phases)]
		for _, fails := range []string{"", "swap", "swap and drive", "drive", "wrong", "retire", "trash"} {
			if row := cutRow(t, replaced, escapeFirst, fails, recut, escape); row != "" {
				rows[row] = true
			}
		}
	}
	list := slices.Sorted(maps.Keys(rows))
	t.Logf("%d rows", len(list))
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		data := "---- MODULE CutRows ----\nRows == {\n" + strings.Join(list, ",\n") + "}\n====\n"
		if err := os.WriteFile(filepath.Join(dir, "CutRows.tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// cutRow is one such paste, or "" if it ended before all of that happened.
// fails is the call that does. The drive is gone before the entry moves, or
// after that but before anyone has seen it. With wrong, another program
// replaces the old entry when nothing but the swap itself can tell.
func cutRow(t *testing.T, replaced, escapeFirst bool, fails, recut, escape string) string {
	fm := fmTestManager(t, "", "report")
	dir := t.TempDir()
	src, later := fmTestFile(t, dir, "report", "chosen"), fmTestFile(t, dir, "later", "queued")
	chosen, dst := fmTestInfo(t, src), filepath.Join(fm.currentDir, "report")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src, later}})
	id := fm.share.contents.cutIDs[src]
	fmTestInputChunks(t, fm)

	happened := map[string]string{"recut": "no", "escape": "no"}
	// events are those of a phase, each on the UI goroutine. One that types
	// something returns that.
	events := func(phase string) (list []func() string) {
		if recut == phase {
			list = append(list, func() string {
				happened["recut"] = phase
				fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
				return ""
			})
		}
		if escape == phase {
			list = append(list, func() string {
				happened["escape"] = phase
				return "\x1b"
			})
		}
		if escapeFirst {
			slices.Reverse(list)
		}
		return list
	}
	fm.input.read = func(buf []byte) (int, error) {
		if fm.question == nil {
			t.Fatal("read without a question")
		}
		if replaced {
			if err := os.Rename(dst, dst+".away"); err != nil {
				t.Fatal(err)
			}
			fmTestFile(t, fm.currentDir, "report", "substitute")
		}
		for _, event := range events("prompt") {
			if text := event(); text != "" {
				return copy(buf, text), nil
			}
		}
		return copy(buf, "o"), nil
	}
	var event func() string
	ran, left := make(chan struct{}), make(chan struct{})
	fm.reader.read = func(buf []byte) (int, error) {
		<-fm.reader.ask
		defer func() { ran <- struct{}{} }()
		return copy(buf, event()), nil
	}
	// hold keeps the worker until the UI has handled the events. Only when
	// the UI takes the next one is it done with an Escape.
	hold := func(phase string) {
		for _, e := range append(events(phase), func() string { return "" }) {
			event = e
			fm.reader.ready <- struct{}{}
			<-ran
			if phase == "ready" && happened["escape"] == phase {
				<-left // the UI does not wait for a worker that has not started
				return
			}
		}
	}
	var first *fmPublication
	settled, failed := false, fails == ""
	fm.publishing = func(p *fmPublication) {
		if p.src != src {
			return
		}
		first = p
		hold("ready")
		gone := false
		p.before = func(step string) error {
			if step == "src1" {
				hold("call")
			}
			if fails == "wrong" && step == "swap" {
				if err := os.Rename(dst, dst+".away"); err != nil {
					t.Fatal(err)
				}
				fmTestFile(t, fm.currentDir, "report", "newcomer")
			}
			looks := step == "swapSrc" || step == "moveSrc" || step == "linkedSrc"
			fail := gone || fails == "drive" && looks || strings.HasPrefix(fails, "swap") && step == "swap" ||
				fails == "retire" && step == "retire" || fails == "trash" && strings.HasPrefix(step, "trash")
			failed = failed || fail || step == "unswap"
			if !settled && (looks || fail) { // the call has done what it does
				settled = true
				hold("result")
			}
			if fail {
				gone = strings.HasSuffix(fails, "drive")
				return os.ErrPermission
			}
			return nil
		}
	}
	fm.clipboardPaste()
	close(left)
	for len(fmJobSlots) > 0 {
		time.Sleep(100 * time.Microsecond) // a worker that was left behind
	}
	finishTestListing(fm)
	if happened["recut"] != recut || happened["escape"] != escape || !failed {
		return ""
	}
	call, end := "no", "no"
	if settled {
		// Take both from the code under test. The model says which go together.
		call, end = fmFates[first.outcome], "ok"
		if strings.Contains(fm.statusMsg, "No trash could take") {
			end = "kept"
		} else if fm.failure != nil && !strings.Contains(fm.statusMsg, "finished before cancellation") {
			end = commitEnd(fm.statusMsg)
		}
	}

	committed := sameEntry(dst, chosen)
	if committed == sameEntry(src, chosen) {
		t.Fatal("lost or duplicated the chosen entry")
	}
	contents := &fm.share.contents
	clip, rest, told := "empty", "left", "nothing"
	if contents.clipboard.cut.has(src) {
		clip = "first"
		if contents.cutIDs[src] != id {
			clip = "new"
		}
	}
	if _, err := os.Lstat(later); err != nil {
		rest = "moved"
	}
	if contents.clipboard.cut.has(later) != (rest == "left") {
		t.Fatal("the second entry is not where the clipboard has it")
	}
	if fm.failure != nil {
		told = "failure"
	}
	row := fmt.Sprintf("<<%s, %q, %q, %q, %q, %s, %q, %q, %q>>", tlaBool(replaced),
		recut, escape, call, end, tlaBool(committed), clip, rest, told)
	// The main promises, for systems and test runs without the model.
	if clip == "empty" && !committed && call != "unsure" || clip == "first" && (committed || call == "unsure") {
		t.Fatal("wrong cut list", row)
	} else if (clip == "new") != (recut != "no") {
		t.Fatal("retired a newer cut", row)
	} else if (rest == "moved" || told == "nothing") && (!committed || escape != "no" || end == "report") {
		t.Fatal("did not stop, or did not say so", row)
	}
	return row
}
