package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tlaBool(b bool) string {
	if b {
		return "TRUE"
	}
	return "FALSE"
}

// Capture FileOps.vars at the real listing wait, queue insertions, worker
// boundaries, token dispatch and terminal writes. Count actual files,
// independent of UI bookkeeping.
func pasteTrace(t *testing.T, available int, keys string, fallback, conflict bool) string {
	t.Helper()
	fm := fmTestManager(t, "")
	src := t.TempDir()
	names := []string{"first", "second"}
	var paths []string
	for i, name := range names {
		path := filepath.Join(src, name)
		paths = append(paths, path)
		if i < available {
			if err := os.WriteFile(path, []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	fm.share.edit(copies(paths...))
	if conflict {
		fmTestFile(t, fm.startedIn, "first", "incumbent")
		// Neither the question nor the cancellation can be seen yet.
		fm.output = &fmOutput{wake: make(chan struct{}, 1)}
	}
	fm.leaveListing()
	if fallback {
		fm.currentDir = filepath.Join(t.TempDir(), "missing")
		fm.listing.initial = true
	}
	intended := fm.currentDir
	fm.ended = make(chan struct{})
	defer close(fm.ended)
	// The unbuffered listing result is only taken after the first input
	// chunk has been queued. No timer or scheduling luck is involved.
	fm.reader = &terminalReader{ask: make(chan struct{}, 1), ready: make(chan struct{})}
	fm.input = &StdinReaderState{array: make([]byte, 1024), read: chunkReads(keys, "q", "q")}
	fm.loadDirectory()
	out, err := os.CreateTemp(t.TempDir(), "frames")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	fm.ttyOut = out

	var states []string
	var failure *fmReceipt
	stopped := false
	completed := 0
	fm.pasteProgress = func(done int) {
		completed = done
		for i, name := range names {
			data, err := os.ReadFile(filepath.Join(fm.startedIn, name))
			if (err == nil && string(data) == name) != (i < done) {
				t.Fatalf("published entries disagree with completed prefix %d at %s", done, name)
			}
		}
	}
	observe := func() {
		left := len(names)
		for _, name := range names {
			data, err := os.ReadFile(filepath.Join(fm.startedIn, name))
			if conflict && name == "first" {
				if err != nil || string(data) != "incumbent" {
					t.Fatalf("unconfirmed overwrite: %q %v", data, err)
				}
				continue
			}
			if err == nil && string(data) == name {
				left--
			} else if !os.IsNotExist(err) {
				t.Fatalf("unexpected destination %q: %q %v", name, data, err)
			}
		}
		if fm.failure != nil {
			failure = fm.failure
			stopped = fm.cancelled && fm.currentDir == intended
		}
		op, message := "running", "none"
		switch {
		case len(states) == 0:
			op = "none"
		case failure != nil:
			op, message = "failed", "undrawn"
			if stopped {
				op = "stopped"
			}
			if failure.written.Load() {
				message = "seen"
			}
		case fm.listing.loading:
			op = "waiting"
		case completed == len(names):
			op = "done"
		}
		var queue []string
		for _, token := range fm.queued {
			key, ok := keyOfToken(token)
			if !ok || key.baseRune() != 'q' {
				t.Fatalf("unmapped token %v", token)
			}
			queue = append(queue, `"quit"`)
		}
		states = append(states, fmt.Sprintf("<<%q, %d, <<%s>>, %q, %s, %s>>",
			op, left, strings.Join(queue, ", "), message, tlaBool(!fm.quit), tlaBool(fm.currentDir == intended)))
	}
	observe()
	fm.observe = observe
	end := fm.handleNextInput()
	if available < len(names) || fallback || conflict || strings.Contains(keys, "\x1b") {
		if end || failure == nil {
			t.Fatalf("failure lost: %v", states)
		}
		// Hold back the writer. A new quit arriving after submission
		// but before a completed write must not dismiss the failure.
		fm.output = &fmOutput{wake: make(chan struct{}, 1)}
		fm.render()
		observe()
		if fm.handleNextInput() {
			t.Fatal("quit before error reached the terminal")
		}
		fm.render()
		if err := fm.output.frame.write(out); err != nil {
			t.Fatal(err)
		}
		observe()
		want := "Paste: "
		switch {
		case conflict:
			want = "Paste cancelled."
		case fallback:
			want = "Cannot read "
		case strings.Contains(keys, "\x1b"):
			want = "Stopped waiting."
		case available == 1:
			want = "Pasted 1 of 2."
		}
		if !strings.Contains(fileText(t, filepath.Dir(out.Name()), filepath.Base(out.Name())), want) {
			t.Fatal("receipt without an error in the frame")
		}
		end = fm.handleNextInput()
	}
	if !end || !fm.quit {
		t.Fatalf("quit lost: %v", states)
	}
	return "<<\n    " + strings.Join(states, ",\n    ") + ">>"
}

func TestFmFileOpsTraces(t *testing.T) {
	traces := []string{
		pasteTrace(t, 2, "pq", false, false),
		pasteTrace(t, 0, "pq", false, false),
		pasteTrace(t, 0, "pqq", false, false),
		pasteTrace(t, 1, "pqq", false, false),
		pasteTrace(t, 2, "pqq", true, false),
		pasteTrace(t, 2, "pq\x1b", false, false),
		pasteTrace(t, 2, "pqq", false, true),
	}
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		data := "---- MODULE Observations ----\nTraces == <<\n" + strings.Join(traces, ",\n") + ">>\n====\n"
		if err := os.WriteFile(filepath.Join(dir, "Observations.tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// These names are also the constructors in Commit.v. Exhaust the closed
// domain of the production controller, including error and terminal cases.
var fmStepNames = [...]string{
	fmStart: "Start", fmSave: "Save", fmCheckSaved: "CheckSaved",
	fmCapture: "Capture", fmCheckIncoming: "CheckIncoming", fmPublish: "Publish",
	fmRestoreSource: "RestoreSource", fmRestoreDestination: "RestoreDestination",
	fmCleanup: "Cleanup", fmInstalled: "Installed", fmRejected: "Rejected",
}

func fmProtocolTable() string {
	var proof strings.Builder
	proof.WriteString("Definition go_next (s : action) (replace ok : bool) : action :=\nmatch s,replace,ok with\n")
	for i, name := range fmStepNames {
		for j := range 4 {
			r, ok := j&2 != 0, j&1 != 0
			next := fmCommitStep(i).next(r, ok)
			fmt.Fprintf(&proof, "| %s, %t, %t => %s\n", name, r, ok, fmStepNames[next])
		}
	}
	proof.WriteString("end.\nDefinition go_batch (i f c : bool) : bool * bool :=\nmatch i,f,c with\n")
	for j := range 8 {
		i, f, c := j&4 != 0, j&2 != 0, j&1 != 0
		count, more := fmBatchStep(i, f, c)
		fmt.Fprintf(&proof, "| %t, %t, %t => (%t, %t)\n", i, f, c, count, more)
	}
	proof.WriteString("end.\n")
	return proof.String()
}

// Export the complete domain of the production decision function. Both
// checkers consume the same results. No generated table lives in git.
func TestFmCommitTable(t *testing.T) {
	var tla, proof []string
	for i := range 16 {
		c, s, e, a := i&8 != 0, i&4 != 0, i&2 != 0, i&1 != 0
		d := decideCommit(c, s, e, a)
		name := map[fmDecision]string{
			fmStopCommit: "Cancel", fmWrongTarget: "Changed", fmConflict: "Conflict",
			fmCreate: "Create", fmReplace: "Replace",
		}[d]
		if name == "" {
			t.Fatalf("unknown decision %d", d)
		}
		proof = append(proof, fmt.Sprintf("| %t, %t, %t, %t => %s", c, s, e, a, name))
		tla = append(tla, fmt.Sprintf("<<c,s,e,a>> = <<%s,%s,%s,%s>> -> %q",
			tlaBool(c), tlaBool(s), tlaBool(e), tlaBool(a), name))
	}
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		data := "---- MODULE DecisionTable ----\nGo(c,s,e,a) == CASE " + strings.Join(tla, "\n                 [] ") + "\n====\n"
		if err := os.WriteFile(filepath.Join(dir, "DecisionTable.tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		data = "Definition go_decide (c s e a : bool) : decision :=\nmatch c,s,e,a with\n" + strings.Join(proof, "\n") + "\nend.\n"
		data += fmProtocolTable()
		if err := os.WriteFile(filepath.Join(dir, "DecisionTable.v"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
