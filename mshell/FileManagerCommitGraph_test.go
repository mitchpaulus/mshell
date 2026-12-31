package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// commitWorld runs fmPublication on real files and acts as another program
// between its calls. A state is what formal-ver/file-manager/Commit.tla has
// in vars. It comes from the disk, and from an account of which files were
// there before a call and are not after it. The code under test only gives
// the name of the call that is next, and what it says became of the entry.
type commitWorld struct {
	t                                  *testing.T
	dir, bin, away                     string // bin stands in for the trash
	src, dst                           string
	over, staged, discard, swap, flag  bool
	step                               string // the call that is next
	// ontoLink is set where an exclusive rename to a name that is a hard link
	// to the same entry succeeds, and only the old name goes, as on NTFS.
	ontoLink                           bool
	states                             []string
	next                               []map[int]bool // by state, those one step later
}

// commitEvents is what another program can do. It never keeps a copy of
// what it replaces. Each fits the action of the model that the comment
// names.
var commitEvents = []string{
	"-src", "xs", // AtSource
	"-dst", "xd", // AtDestination
	"es", "ed", "eb", "eh", "hid", // Write
	"src>dst", "dst>src", // Rename
	"src=dst", "dst=src", // Link
	"src>away", "away>src", // Stash
	"fail", // Fail: the call that is next returns an error
	"late", "gone", // Late: it does its work first. gone is the error for a missing file
}

var errCommitTest = errors.New("the test let this call fail")

// commitDisk is what has a name: at the source, the destination, under the
// random names beside the destination and the source, where the other program
// keeps something for a while, and in the trash.
type commitDisk [6]commitFile

type commitFile struct {
	path, text string // text is "-" without a file
	info       os.FileInfo
}

func (disk *commitDisk) has(file os.FileInfo) bool {
	for _, f := range disk {
		if f.info != nil && os.SameFile(f.info, file) {
			return true
		}
	}
	return false
}

func (disk *commitDisk) same(i, j int) bool {
	return disk[i].info != nil && disk[j].info != nil && os.SameFile(disk[i].info, disk[j].info)
}

func (w *commitWorld) must(err error) {
	if err != nil {
		w.t.Helper()
		w.t.Fatal(err)
	}
}

func (w *commitWorld) read() (disk commitDisk) {
	for i := range disk {
		disk[i].text = "-"
	}
	put := func(i int, path string) {
		info, err := fmLstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		w.must(err)
		if disk[i].info != nil {
			w.t.Fatal("two entries with the same role", disk[i].path, path)
		}
		text, err := os.ReadFile(path)
		w.must(err)
		disk[i] = commitFile{path, string(text), info}
	}
	put(4, filepath.Join(w.away, "kept"))
	put(5, filepath.Join(w.bin, "trashed"))
	for i, public := range []string{w.src, w.dst} {
		entries, err := os.ReadDir(filepath.Dir(public))
		w.must(err)
		for _, e := range entries {
			role := i
			if e.Name() != filepath.Base(public) {
				role = 3 - i // the random names are beside them
			}
			put(role, filepath.Join(filepath.Dir(public), e.Name()))
		}
	}
	return disk
}

// commitGhost is what the disk alone does not show.
type commitGhost struct {
	theirs, lost bool
	// Our calls put this there, and it still is: another file at the source,
	// the chosen one at the destination.
	atSrc, atDst bool
	did          bool // we gave it its new name, or another program took its old one
}

// others tells that another program changed a name.
func (g *commitGhost) others(event string, before, now *commitDisk) {
	_, to, _ := strings.Cut(event, ">")
	from := strings.TrimSuffix(event, ">"+to)
	if slices.Contains([]string{"-src", "xs", "dst=src"}, event) || from == "src" || to == "src" {
		g.atSrc = false
	}
	if slices.Contains([]string{"-dst", "xd", "src=dst"}, event) || from == "dst" || to == "dst" {
		g.atDst = false
	}
	if before[0].text == "chosen" && now[0].text != "chosen" {
		g.did = true
	}
}

func (w *commitWorld) state(disk *commitDisk, seen bool, g commitGhost, fate fmOutcome, pc string) string {
	return fmt.Sprintf("<<%s,%s,%s,%s,%s,%q,%q,%q,%q,%q,%q,%s,%s,%s,%s,%s,%s,%q,%q>>",
		tlaBool(w.over), tlaBool(w.staged), tlaBool(w.discard), tlaBool(w.swap), tlaBool(w.flag),
		disk[0].text, disk[1].text, disk[2].text, disk[3].text, disk[4].text, disk[5].text,
		tlaBool(seen), tlaBool(g.theirs), tlaBool(g.lost), tlaBool(g.atSrc), tlaBool(g.atDst), tlaBool(g.did), fmFates[fate], pc)
}

// other gives what does an event, or nil if it cannot happen now.
func (w *commitWorld) other(event string, disk *commitDisk) func() {
	old := func(i int) bool { return disk[i].text == "old" || disk[i].text == "hid" }
	if w.staged && (event == "es" || event == "xs" || strings.Contains(event, "src")) {
		return nil // nobody else uses a random name
	}
	random := old(2) || old(3) || w.staged && old(0)
	when := func(can bool, do func() error) func() {
		if !can {
			return nil
		}
		return func() { w.must(do()) }
	}
	put := func(i, held int) func() {
		text := event
		if disk[held].text == text {
			text = "x2" // another file than the one we hold
		}
		return when(disk[i].text != text, func() error {
			path := []string{w.src, w.dst}[i]
			if disk[i].info != nil {
				w.must(os.Remove(path))
			}
			return os.WriteFile(path, []byte(text), 0600)
		})
	}
	write := func(can bool) func() {
		return when(can, func() error {
			at := 0
			for !old(at) {
				at++
			}
			f := disk[at]
			w.must(os.WriteFile(f.path, []byte(event), 0600)) // the same file
			if event != "hid" {
				return nil
			}
			w.must(os.Chtimes(f.path, time.Time{}, f.info.ModTime()))
			if now := fmTestInfo(w.t, f.path); now.Size() != f.info.Size() || !now.ModTime().Equal(f.info.ModTime()) {
				return errors.New("a look can tell this write")
			}
			return nil
		})
	}
	// give moves or links an entry to another name, in place of what is there.
	give := func(do func(string, string) error, from, to int) func() {
		can := disk[from].text != disk[to].text && (disk[from].text == "chosen" || old(from))
		if from == 4 || to == 4 { // Stash
			can = disk[from].text == "chosen" && disk[to].text != "chosen"
		}
		return when(can, func() error {
			// Windows does not rename over a file that we have open.
			if disk[to].info != nil {
				w.must(os.Remove(disk[to].path))
			}
			return do(disk[from].path, []string{0: w.src, 1: w.dst, 4: filepath.Join(w.away, "kept")}[to])
		})
	}
	switch event {
	case "-src":
		return when(disk[0].info != nil, func() error { return os.Remove(w.src) })
	case "-dst":
		return when(disk[1].info != nil, func() error { return os.Remove(w.dst) })
	case "xs":
		return put(0, 3)
	case "xd":
		return put(1, 2)
	case "es":
		return write(!random && old(0) && !old(1))
	case "ed":
		return write(!random && !old(0) && old(1))
	case "eb":
		return write(!random && old(0) && old(1))
	case "eh":
		return write(random)
	case "hid":
		return write(slices.ContainsFunc(disk[:4], func(f commitFile) bool { return f.text == "old" }))
	case "src>dst":
		return give(os.Rename, 0, 1)
	case "dst>src":
		return give(os.Rename, 1, 0)
	case "src=dst":
		return give(os.Link, 0, 1)
	case "dst=src":
		return give(os.Link, 1, 0)
	case "src>away":
		return give(os.Rename, 0, 4)
	case "away>src":
		return give(os.Rename, 4, 0)
	case "gone":
		return when(w.step == "retire", func() error { return nil })
	case "fail", "late":
		return func() {} // see run
	}
	panic(event)
}

var fmFates = map[fmOutcome]string{fmUnsure: "unsure", fmStayed: "stayed", fmMoved: "moved"}

// commitScript has the events before each call, and what the disk does not
// show when it comes to the last of those calls.
type commitScript struct {
	events [][]string
	ghost  commitGhost
}

// commitKnown ends a run that comes to a state that another run already had.
// See TestFmCommitState for why it cannot go on in another way.
type commitKnown struct{}

// run follows a script. From its last call it gives each state to visit, which
// tells whether it is new.
func (w *commitWorld) run(script commitScript, visit func(call int, ghost commitGhost, from, to string) (fresh bool)) {
	defer func() {
		if stop := recover(); stop != nil && stop != any(commitKnown{}) {
			panic(stop)
		}
	}()
	for _, dir := range []string{filepath.Dir(w.src), filepath.Dir(w.dst), w.bin, w.away} {
		entries, err := os.ReadDir(dir)
		w.must(err)
		for _, e := range entries {
			w.must(os.Remove(filepath.Join(dir, e.Name())))
		}
	}
	chosen := fmTestInfo(w.t, fmTestFile(w.t, filepath.Dir(w.src), "src", "chosen"))
	var kept []string
	d := fmDestination{path: w.dst, parent: fmTestInfo(w.t, filepath.Dir(w.dst)), discard: w.discard, kept: &kept}
	if w.over {
		d.replace = fmTestInfo(w.t, fmTestFile(w.t, filepath.Dir(w.dst), "dst", "old"))
	}

	call, known := 0, max(0, len(script.events)-1)
	last, seen, g := "", false, script.ghost
	var pub *fmPublication
	var before commitDisk
	enter := func(pc string, fate fmOutcome) {
		now := w.read()
		did := g.did // before the call: a copy of ours that nobody else ever saw
		if last != "" {
			moved := func(i int) bool {
				return (before[i].info == nil) != (now[i].info == nil) || now[i].info != nil && !os.SameFile(before[i].info, now[i].info)
			}
			if moved(0) {
				g.atSrc = now[0].info != nil && now[0].text != "chosen"
			}
			if moved(1) {
				g.atDst = now[1].text == "chosen" && before[2].text != "chosen" // else it is put back
				g.did = g.did || g.atDst
			}
			// The system can count this as a move, see ontoLink. It is not one if
			// we take the old name away in a call of its own.
			if w.ontoLink && strings.HasSuffix(last, `"move">>`) && before[0].text == "chosen" && now[0].text != "chosen" && now[1].text == "chosen" {
				g.did = true
			}
		}
		// Everything that had a name has to have one still.
		for _, f := range before {
			if f.info == nil || now.has(f.info) || f.text == "chosen" && w.staged && !did ||
				w.discard && slices.Contains([]string{"old", "hid", "eh"}, f.text) {
				continue
			}
			if !seen {
				g.lost = true
			} else if f.text == "chosen" {
				g.theirs = true
			}
		}
		switch pc {
		case "dropSpare":
			seen = now.same(1, 3)
		case "unlinkS":
			seen = now.same(0, 1)
		case "putSUnlink", "backSUnlink":
			seen = now.same(0, 3)
		case "putDUnlink":
			seen = now.same(1, 2)
		default:
			seen = false
		}
		state := w.state(&now, seen, g, fate, pc)
		at := g
		if !visit(call, at, last, state) && call >= len(script.events) {
			panic(commitKnown{})
		}
		last, before = state, now
		if call >= len(script.events) {
			return
		}
		for i, event := range script.events[call] {
			w.other(event, &now)()
			now = w.read()
			if before.has(chosen) && !now.has(chosen) {
				g.theirs = true
			}
			g.others(event, &before, &now)
			state = w.state(&now, seen, g, fate, pc)
			fresh := visit(call, at, last, state)
			if !fresh && state != last && call == len(script.events)-1 && i == len(script.events[call])-1 {
				panic(commitKnown{})
			}
			last, before = state, now
		}
	}
	ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
		pub = p
		p.noSwap, p.noFlag = !w.swap, !w.flag
		p.trash = func(_ context.Context, path, original string, expected os.FileInfo) (fmOutcome, error) {
			if original != w.dst || !sameEntry(path, expected) {
				w.t.Fatal("wrong entry for the trash", path, original)
			}
			return fmMoved, os.Rename(path, filepath.Join(w.bin, "trashed"))
		}
		p.before = func(step string) error {
			w.step = step
			if call >= known {
				enter(step, pub.outcome)
			} else {
				for _, event := range script.events[call] {
					now := w.read()
					w.other(event, &now)()
				}
			}
			call++
			if call <= len(script.events) && slices.Contains(script.events[call-1], "fail") {
				return errCommitTest
			}
			return nil
		}
		p.after = func(_ string, err error) error {
			if err != nil || call > len(script.events) {
				return err
			} else if slices.Contains(script.events[call-1], "gone") {
				return os.ErrNotExist
			} else if slices.Contains(script.events[call-1], "late") {
				return errCommitTest
			}
			return nil
		}
	}}
	outcome, err := d.publish(ctx, w.src, chosen, w.staged)
	end := "ok"
	if err != nil {
		end = commitEnd(err.Error())
	} else if len(kept) > 0 {
		end = "kept"
	}
	enter(end, outcome)
	// Whatever is under a random name now has to be in the message.
	random := []string{before[2].path, before[3].path}
	if left := before[0].text; left == "xd" || left == "ed" || left == "eh" && g.atSrc && before[5].info == nil && len(kept) == 0 || w.staged && left != "-" {
		random = append(random, w.src)
	}
	for _, name := range random {
		if name != "" && !strings.Contains(fmt.Sprint(err, kept), name) {
			w.t.Fatalf("not told of %s: %v", name, err)
		}
	}
}

// commitEnd tells which of Ends in the model a message is. A report asks the
// user to look somewhere.
func commitEnd(message string) string {
	for _, look := range []string{"Check ", "Look for ", "left at ", "in the trash"} {
		if strings.Contains(message, look) {
			return "report"
		}
	}
	return "retry"
}

// explore finds all states of one kind of operation. The first is the start.
// Each of the workers has a directory of its own, so that they can run the
// scripts of one length at the same time.
func (w *commitWorld) explore() {
	workers := make([]*commitWorld, runtime.GOMAXPROCS(0))
	for i := range workers {
		dir := filepath.Join(w.dir, fmt.Sprint(i))
		workers[i] = &commitWorld{t: w.t, over: w.over, staged: w.staged, discard: w.discard, swap: w.swap, flag: w.flag,
			ontoLink: w.ontoLink, src: filepath.Join(dir, "from", "src"), dst: filepath.Join(dir, "to", "dst"), bin: filepath.Join(dir, "bin"), away: filepath.Join(dir, "away")}
		for _, path := range []string{dir, filepath.Join(dir, "from"), filepath.Join(dir, "to"), workers[i].bin, workers[i].away} {
			w.must(os.Mkdir(path, 0700))
		}
	}
	events := commitEvents
	if os.Getenv("FM_MODEL_DIR") == "" {
		// These make it take three times as long.
		events = slices.DeleteFunc(slices.Clone(events), func(event string) bool { return strings.Contains(event, "away") })
	}
	index := map[string]int{}
	id := func(state string) (int, bool) {
		i, seen := index[state]
		if !seen {
			i = len(w.states)
			index[state], w.states, w.next = i, append(w.states, state), append(w.next, map[int]bool{})
		}
		return i, !seen
	}
	for scripts := []commitScript{{}}; len(scripts) > 0 && !w.t.Failed(); {
		var lock sync.Mutex // for the graph, at and longer
		at, longer := 0, []commitScript(nil)
		var wait sync.WaitGroup
		for _, worker := range workers {
			wait.Go(func() {
				for {
					lock.Lock()
					i := at
					at++
					lock.Unlock()
					if i >= len(scripts) {
						return
					}
					script := scripts[i]
					worker.run(script, func(call int, ghost commitGhost, from, to string) bool {
						lock.Lock()
						i, fresh := id(to)
						if from != "" && from != to {
							j, _ := id(from)
							w.next[j][i] = true
						}
						lock.Unlock()
						if !fresh {
							return false
						}
						checkCommitState(w.t, to)
						if slices.Contains([]string{`"ok">>`, `"retry">>`, `"kept">>`, `"report">>`}, to[strings.LastIndex(to, ",")+1:]) {
							return true
						}
						// Get here again, and then have each event happen.
						disk := worker.read()
						for _, event := range events {
							if worker.other(event, &disk) == nil {
								continue
							}
							then := make([][]string, max(call+1, len(script.events)))
							copy(then, script.events)
							then[call] = append(slices.Clone(then[call]), event)
							lock.Lock()
							longer = append(longer, commitScript{then, ghost})
							lock.Unlock()
						}
						return true
					})
				}
			})
		}
		wait.Wait()
		scripts = longer
	}
}

// TestFmCommitGraph visits every state that the code can get to on disk
// while another program does anything in commitEvents, any number of times,
// between any two of its calls. A kill leaves one of these states.
//
// check.sh compares them, and the steps between them, with Commit.tla.
func TestFmCommitGraph(t *testing.T) {
	probe := t.TempDir()
	a, b := fmTestFile(t, probe, "a", ""), fmTestFile(t, probe, "b", "")
	d, err := os.Open(probe)
	if err != nil {
		t.Fatal(err)
	}
	canSwap := !fmUnsupported(fmExchange(d, a, d, b))
	link := filepath.Join(probe, "link")
	ontoLink := os.Link(a, link) == nil && fmMoveExclusive(d, a, d, link) == nil
	d.Close()

	// The states of different file systems and operations never meet.
	var worlds [20]*commitWorld
	t.Run("worlds", func(t *testing.T) {
		for i := range worlds {
			kind := i / 4 // create, overwrite, both with our own copy, writeFile
			w := &commitWorld{ontoLink: ontoLink, over: kind%2 == 1 || kind == 4, staged: kind >= 2, discard: kind == 4, swap: i&2 != 0, flag: i&1 != 0}
			t.Run(fmt.Sprintf("over=%t,staged=%t,discard=%t,swap=%t,flag=%t", w.over, w.staged, w.discard, w.swap, w.flag), func(t *testing.T) {
				t.Parallel()
				w.t = t
				w.dir = t.TempDir()
				if !w.swap || canSwap {
					w.explore()
					worlds[i] = w
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	var starts, states, steps []string
	for _, w := range worlds {
		if w == nil {
			continue
		}
		offset := len(states) + 1
		starts = append(starts, fmt.Sprint(offset))
		states = append(states, w.states...)
		for _, to := range w.next {
			var list []string
			for j := range to {
				list = append(list, fmt.Sprint(j+offset))
			}
			slices.Sort(list)
			steps = append(steps, "{"+strings.Join(list, ",")+"}")
		}
	}
	t.Logf("%d states, rename onto a link %t", len(states), ontoLink)
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		if !canSwap {
			t.Fatal("the model needs a file system that can swap two files")
		}
		data := "---- MODULE CommitStates ----\nStarts == {" + strings.Join(starts, ",") + "}\nStates == <<\n" + strings.Join(states, ",\n") +
			">>\nSteps == <<\n" + strings.Join(steps, ",\n") + ">>\n====\n"
		if err := os.WriteFile(filepath.Join(dir, "CommitStates.tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFmCommitState checks what TestFmCommitGraph relies on. A state there has
// the disk, the next call and what we would say of the entry, but not the
// variables of the code. Two runs that come to one state could then still go on
// in different ways, and the second is not followed.
//
// The code has no input but the kind of operation and what its calls answer.
// So this gives it every answer to every call, in every order, also those that
// no disk could give. What comes next may only depend on what the state has.
func TestFmCommitState(t *testing.T) {
	for kind := range 5 { // as in TestFmCommitGraph
		over, staged, discard := kind%2 == 1 || kind == 4, kind >= 2, kind == 4
		t.Run(fmt.Sprintf("over=%t,staged=%t,discard=%t", over, staged, discard), func(t *testing.T) {
			t.Parallel()
			commitOrders(t, over, staged, discard)
		})
	}
}

func commitOrders(t *testing.T, over, staged, discard bool) {
	dir := t.TempDir()
	src, dst := fmTestFile(t, dir, "src", "chosen"), fmTestFile(t, dir, "dst", "old")
	chosen, old := fmTestInfo(t, src), fmTestInfo(t, dst)
	// The same entry with other contents. SameFile looks at the identity only.
	if err := os.Link(dst, dst+".written"); err != nil {
		t.Skip(err)
	}
	fmTestFile(t, dir, "dst", "written to")
	written, other := fmTestInfo(t, dst), fmTestInfo(t, fmTestFile(t, dir, "other", "other"))
	if !os.SameFile(old, written) || old.Size() == written.Size() {
		t.Fatal("not the same entry with other contents")
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		name string
		info os.FileInfo
		err  error
	}
	calls := []answer{{"ok", nil, nil}, {"failed", nil, errCommitTest}, {"gone", nil, os.ErrNotExist}, {"unsupported", nil, errors.ErrUnsupported}}
	looks := []answer{{"nothing", nil, os.ErrNotExist}, {"failed", nil, errCommitTest}, {"chosen", chosen, nil}, {"old", old, nil}, {"written", written, nil}, {"other", other, nil}}
	total := 0
	next := map[string]string{} // from a state and an answer to a state
	after := map[string]string{}
	for scripts := [][]answer{{}}; len(scripts) > 0; {
		script := scripts[len(scripts)-1]
		scripts = scripts[:len(scripts)-1]
		call, last, history := 0, "", ""
		var pub *fmPublication
		reach := func(state string) {
			if was, seen := next[last]; seen && was != state {
				t.Fatalf("from %q to %q after%s, but to %q after%s", last, was, after[last], state, history)
			}
			next[last], after[last] = state, history
		}
		var kept []string
		d := fmDestination{path: dst, parent: fmTestInfo(t, dir), discard: discard, kept: &kept}
		ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
			pub = p
			p.answer = func(step string, look bool) (os.FileInfo, error) {
				state := step + " " + fmFates[p.outcome]
				if call > 0 {
					reach(state)
				}
				if call == len(script) {
					answers := calls
					if look {
						answers = looks
					} else if step == "clean" || step == "cleanUp" || strings.HasPrefix(step, "trash") || strings.HasSuffix(step, "Look") {
						answers = append(slices.Clone(calls), answer{"changed", nil, errFmChanged}) // these look too
					}
					for _, a := range answers {
						scripts = append(scripts, append(slices.Clone(script), a))
					}
					panic(commitKnown{})
				}
				a := script[call]
				call++
				last = state + ", " + a.name
				history += " " + step + ": " + a.name
				return a.info, a.err
			}
		}}
		func() {
			defer func() {
				if stop := recover(); stop != nil && stop != any(commitKnown{}) {
					panic(stop)
				}
			}()
			if over {
				// Only publish looks at the disk, and it has to be there.
				if err := os.Link(dst+".written", dst); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(dst)
				d.replace = old
			}
			outcome, err := d.publish(ctx, src, chosen, staged)
			end := "ok"
			if err != nil {
				end = commitEnd(err.Error())
			} else if len(kept) > 0 {
				end = "kept"
			}
			if pub == nil || outcome != pub.outcome {
				t.Fatal("did not start")
			}
			reach(end + " " + fmFates[outcome])
			total++
		}()
	}
	t.Logf("%d orders of answers", total)
}

// checkCommitState has the main promises of the model, for systems and test
// runs without it.
func checkCommitState(t *testing.T, state string) {
	t.Helper()
	f := strings.Split(strings.NewReplacer("<", "", ">", "", `"`, "").Replace(state), ",")
	staged, src, dst, held, spare, trash, fate, pc := f[1] == "TRUE", f[5], f[6], f[7], f[8], f[10], f[17], f[18]
	if f[13] == "TRUE" {
		t.Fatal("destroyed a file that nobody gave up", state)
	}
	if (!staged || f[16] == "TRUE") && f[12] == "FALSE" && !slices.Contains(f[5:10], "chosen") {
		t.Fatal("the chosen file is gone", state)
	}
	if (pc == "ok" || pc == "retry") && (held != "-" || spare != "-" || src == "xd" || src == "ed" || src == "eh" && f[14] == "TRUE" && trash == "-" ||
		slices.Contains([]string{"xs", "es"}, dst) || !slices.Contains([]string{"-", "old", "hid", "eh"}, trash)) {
		t.Fatal("moved a file of another program without a word", state)
	}
	if staged && src != "-" && (pc == "ok" || pc == "retry") {
		t.Fatal("left our own copy without a word", state)
	}
	ends := slices.Contains([]string{"ok", "retry", "kept", "report"}, pc)
	if ends && (fate == "stayed" && (f[14] == "TRUE" || f[15] == "TRUE") || fate == "moved" && f[16] == "FALSE") ||
		pc == "retry" && fate != "stayed" || (pc == "ok" || pc == "kept") && fate != "moved" {
		t.Fatal("wrong about what became of the entry", state)
	}
}

// What an entry is, its permissions and what the file system can do make a
// difference that the states above do not have.
func TestFmEntryKinds(t *testing.T) {
	type kind struct {
		name string
		make func(t *testing.T, path string)
	}
	file := func(text string, mode os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			fmTestFile(t, filepath.Dir(path), filepath.Base(path), text)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	tree := func(mode os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			inner := filepath.Join(path, "inner")
			if err := os.MkdirAll(inner, 0700); err != nil {
				t.Fatal(err)
			}
			fmTestFile(t, inner, "file", "deep")
			for _, dir := range []string{inner, path} {
				if err := os.Chmod(dir, mode); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	link := func(t *testing.T, path string) {
		if err := os.Symlink("nowhere", path); err != nil {
			t.Skip(err)
		}
	}
	kinds := []kind{
		{"file", file("new", 0640)}, {"read-only file", file("new", 0400)}, {"link", link},
		{"directory", tree(0750)}, {"read-only directory", tree(0550)},
	}
	// describe lists everything under a path, with its mode and contents.
	describe := func(t *testing.T, path string) string {
		var all []string
		err := filepath.WalkDir(path, func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			text := ""
			if info.Mode().IsRegular() {
				text = fileText(t, filepath.Dir(p), filepath.Base(p))
			} else if info.Mode()&os.ModeSymlink != 0 {
				text, err = os.Readlink(p)
			}
			all = append(all, fmt.Sprint(strings.TrimPrefix(p, path), info.Mode(), text))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(all, "\n")
	}
	for _, k := range kinds {
		for _, old := range []string{"", "file", "link"} {
			for _, move := range []bool{false, true} {
				for _, plain := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s over %q, move %v, plain %v", k.name, old, move, plain), func(t *testing.T) {
						dir := t.TempDir()
						t.Cleanup(func() { fmRemoveCopy(dir, fmTestInfo(t, dir)) })
						src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
						k.make(t, src)
						want := describe(t, src)
						d := fmDestination{path: dst, parent: fmTestInfo(t, dir)}
						switch old {
						case "file":
							file("old", 0600)(t, dst)
						case "link":
							link(t, dst)
						}
						refuse := old != "" && strings.Contains(k.name, "directory")
						if old != "" {
							d.replace = fmTestInfo(t, dst)
							if refuse {
								want = describe(t, dst)
							}
						}
						ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
							// Windows always has the exclusive rename.
							p.noSwap, p.noFlag = plain, plain && runtime.GOOS != "windows"
						}}
						info, err := fmTestInfo(t, src), error(nil)
						if move {
							_, err = d.install(ctx, src, info)
						} else {
							err = d.copyEntry(ctx, src, info)
						}
						if (err != nil) != refuse {
							t.Fatal(err)
						}
						if got := describe(t, dst); got != want {
							t.Errorf("got\n%s\nwant\n%s", got, want)
						}
						count := 2
						if move && !refuse {
							count = 1
						}
						if entries, _ := os.ReadDir(dir); len(entries) != count {
							t.Errorf("left %v", entries)
						}
					})
				}
			}
		}
	}
}

// Foo and foo are one name to some file systems. To others they can be two
// links to one file, and then neither may go.
func TestFmRenameCase(t *testing.T) {
	fm := fmTestManager(t, "", "report")
	two := os.Link(filepath.Join(fm.currentDir, "report"), filepath.Join(fm.currentDir, "Report")) == nil
	loadTestListing(fm)
	fm.selectName("report")
	feedInput(fm, "r\x15Report\r")
	finishTestListing(fm)
	entries, err := os.ReadDir(fm.currentDir)
	if err != nil {
		t.Fatal(err)
	}
	if two && (len(entries) != 2 || fm.failure == nil) || !two && (len(entries) != 1 || entries[0].Name() != "Report") {
		t.Fatalf("two links %v, now %v, status %q", two, entries, fm.statusMsg)
	}
}
