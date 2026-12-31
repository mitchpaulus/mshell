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
// The entry at its path is the one that was cut, or another one, or nobody
// knows. Another program replaces the source or the destination, the entry is
// cut again, Escape comes, and the calls end in each way of Outcomes.tla, in
// every order there is. A row has what happened in which phase of
// formal-ver/file-manager/Cut.tla, and the disk, the clipboard and the message
// at the end. check.sh compares the rows with the model.
func TestFmCutGraph(t *testing.T) {
	phases := []string{"no", "prompt", "ready", "call", "result"}
	rows := map[string]bool{}
	add := func(c cutCase) {
		if row := cutRow(t, c); row != "" {
			rows[row] = true
		}
	}
	for _, start := range []string{"other", "unknown"} {
		add(cutCase{start: start, sub: "no", recut: "no", escape: "no"})
	}
	orders := [][]string{{"sub", "recut", "escape"}, {"recut", "sub", "escape"}, {"escape", "sub", "recut"}, {"sub", "escape", "recut"}, {"recut", "escape", "sub"}}
	for i := range 2 * len(phases) * len(phases) {
		c := cutCase{start: "same", replaced: i&1 != 0, sub: "no", recut: phases[i/2%len(phases)], escape: phases[i/2/len(phases)]}
		for _, c.order = range orders[1:3] {
			for _, c.fails = range []string{"", "swap", "swap wrong", "swap and drive", "drive", "wrong", "retire", "trash"} {
				add(c)
			}
		}
		c.fails = "" // no call is made
		for _, c.sub = range []string{"prompt", "ready"} {
			for _, c.order = range orders {
				add(c)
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

type cutCase struct {
	start              string   // whether the entry at the path is the one that was cut: same, other or unknown
	replaced           bool     // another program replaces the destination
	sub, recut, escape string   // when it replaces the source, and when the user does that
	order              []string // of these, if they come in one phase
	// fails is the call that does. The drive is gone before the entry moves,
	// or after that but before anyone has seen it. With wrong, another program
	// replaces the old entry when only a look after the swap can tell.
	fails string
}

// cutRow is one such paste, or "" if it ended before all of that happened.
func cutRow(t *testing.T, c cutCase) string {
	fails := c.fails
	fm := fmTestManager(t, "", "report")
	dir := t.TempDir()
	src, later := fmTestFile(t, dir, "report", "chosen"), fmTestFile(t, dir, "later", "queued")
	chosen, dst := fmTestInfo(t, src), filepath.Join(fm.currentDir, "report")
	fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src, later}})
	if c.start == "unknown" { // from an older msh
		edit, _, _ := strings.Cut(fm.share.contents.cutIDs[src], ".")
		fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}, ids: []string{edit}})
	}
	id := fm.share.contents.cutIDs[src]
	substitute := func() {
		if err := os.Rename(src, src+".away"); err != nil {
			t.Fatal(err)
		}
		fmTestFile(t, dir, "report", "another")
	}
	if c.start == "other" {
		substitute()
	}
	fmTestInputChunks(t, fm)

	happened, first := map[string]string{"sub": "no", "recut": "no", "escape": "no"}, "no"
	// events are those of a phase, each on the UI goroutine. One that types
	// something returns that.
	events := func(phase string) (list []func() string) {
		for _, event := range c.order {
			if map[string]string{"sub": c.sub, "recut": c.recut, "escape": c.escape}[event] != phase {
				continue
			}
			list = append(list, func() string {
				happened[event] = phase
				if event == "escape" {
					return "\x1b"
				}
				if first == "no" {
					first = event
				}
				if event == "sub" {
					substitute()
				} else {
					fm.share.edit(shareEdit{kind: shareEditCut, paths: []string{src}})
				}
				return ""
			})
		}
		return list
	}
	fm.input.read = func(buf []byte) (int, error) {
		if fm.question == nil {
			t.Fatal("read without a question")
		}
		if c.replaced {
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
	var pub *fmPublication
	settled, failed := false, fails == ""
	fm.publishing = func(p *fmPublication) {
		if p.src != src {
			return
		}
		pub = p
		hold("ready")
		gone := false
		p.before = func(step string) error {
			if step == "src1" && c.sub == "no" { // else this look refuses
				hold("call")
			}
			if strings.HasSuffix(fails, "wrong") && step == "swap" {
				if err := os.Rename(dst, dst+".away"); err != nil {
					t.Fatal(err)
				}
				fmTestFile(t, fm.currentDir, "report", "newcomer")
				failed = true
			}
			looks := step == "swapSrc" || step == "moveSrc" || step == "linkedSrc"
			fail := gone || fails == "drive" && looks || strings.HasPrefix(fails, "swap") && step == "swap" ||
				fails == "retire" && step == "retire" || fails == "trash" && strings.HasPrefix(step, "trash")
			failed = failed || fail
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
	if happened["sub"] != c.sub || happened["recut"] != c.recut || happened["escape"] != c.escape || !failed {
		return ""
	}
	call, end := "no", "no"
	if settled {
		// Take both from the code under test. The model says which go together.
		call, end = fmFates[pub.outcome], "ok"
		if strings.Contains(fm.statusMsg, "No trash could take") {
			end = "kept"
		} else if fm.failure != nil && !strings.Contains(fm.statusMsg, "finished before cancellation") {
			end = commitEnd(fm.statusMsg)
		}
	}

	committed := sameEntry(dst, chosen)
	if committed == (sameEntry(src, chosen) || sameEntry(src+".away", chosen)) {
		t.Fatal("lost or duplicated the chosen entry")
	}
	contents := &fm.share.contents
	clip, rest, told, next := "empty", "left", "nothing", "none"
	if contents.clipboard.cut.has(src) {
		clip = "first"
		if contents.cutIDs[src] != id {
			clip = "new"
		}
		// This is all that the next paste starts with.
		entry, _ := cutEntry(src)
		switch _, cut, known := strings.Cut(contents.cutIDs[src], "."); {
		case !known:
			next = "unknown"
		case cut == entry:
			next = "same"
		default:
			next = "other"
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
	row := fmt.Sprintf("<<%q, %s, %q, %q, %q, %q, %q, %q, %s, %q, %q, %q, %q>>", c.start, tlaBool(c.replaced),
		c.sub, c.recut, first, c.escape, call, end, tlaBool(committed), clip, next, rest, told)
	// The main promises, for systems and test runs without the model.
	if c.start != "same" && call != "no" || c.sub != "no" && call == "moved" || fileText(t, fm.currentDir, "report") == "another" {
		t.Fatal("moved an entry that was not cut", row)
	} else if clip == "empty" && !committed && call != "unsure" || clip == "first" && (committed || call == "unsure") {
		t.Fatal("wrong cut list", row)
	} else if (clip == "new") != (c.recut != "no") {
		t.Fatal("retired a newer cut", row)
	} else if (rest == "moved" || told == "nothing") && (!committed || c.escape != "no" || end == "report") {
		t.Fatal("did not stop, or did not say so", row)
	}
	return row
}
