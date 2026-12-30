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
	dir, bin                           string // bin stands in for the trash
	src, dst                           string
	over, staged, discard, swap, flag  bool
	step                               string // the call that is next
	states                             []string
	next                               []map[int]bool // by state, those one step later
}

// commitEvents is what another program can do. It never keeps a copy of
// what it replaces. Each fits the action of the model that the comment
// names.
var commitEvents = []string{
	"-src", "xs", // AtSource
	"-dst", "xd", // AtDestination
	"es", "ed", "eh", "hid", // Write
	"src>dst", "dst>src", // Rename
	"fail", // Fail: the call that is next returns an error
	"late", "gone", // Late: it does its work first. gone is the error for a missing file
}

var errCommitTest = errors.New("the test let this call fail")

// commitDisk is what has a name: at the source, the destination, under the
// random names beside the destination and the source, and in the trash.
type commitDisk [5]commitFile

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
	for _, dir := range []string{filepath.Dir(w.src), filepath.Dir(w.dst), w.bin} {
		entries, err := os.ReadDir(dir)
		w.must(err)
		for _, e := range entries {
			path, i := filepath.Join(dir, e.Name()), 4
			switch {
			case path == w.src:
				i = 0
			case path == w.dst:
				i = 1
			case strings.HasPrefix(path, w.dst+".fm-old-"):
				i = 2
			case strings.HasPrefix(path, w.src+".fm-old-"):
				i = 3
			}
			if disk[i].info != nil {
				w.t.Fatal("two entries with the same role", disk[i].path, path)
			}
			text, err := os.ReadFile(path)
			w.must(err)
			disk[i].path, disk[i].text, disk[i].info = path, string(text), fmTestInfo(w.t, path)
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
}

// others tells that another program changed a name.
func (g *commitGhost) others(event string) {
	if slices.Contains([]string{"-src", "xs", "src>dst", "dst>src"}, event) {
		g.atSrc = false
	}
	if slices.Contains([]string{"-dst", "xd", "src>dst", "dst>src"}, event) {
		g.atDst = false
	}
}

func (w *commitWorld) state(disk *commitDisk, seen bool, g commitGhost, fate fmOutcome, pc string) string {
	return fmt.Sprintf("<<%s,%s,%s,%s,%s,%q,%q,%q,%q,%q,%s,%s,%s,%s,%s,%q,%q>>",
		tlaBool(w.over), tlaBool(w.staged), tlaBool(w.discard), tlaBool(w.swap), tlaBool(w.flag),
		disk[0].text, disk[1].text, disk[2].text, disk[3].text, disk[4].text,
		tlaBool(seen), tlaBool(g.theirs), tlaBool(g.lost), tlaBool(g.atSrc), tlaBool(g.atDst), fmFates[fate], pc)
}

// other gives what does an event, or nil if it cannot happen now.
func (w *commitWorld) other(event string, disk *commitDisk) func() {
	old := func(i int) bool { return disk[i].text == "old" || disk[i].text == "hid" }
	if w.staged && slices.Contains([]string{"-src", "xs", "es", "src>dst", "dst>src"}, event) {
		return nil // nobody else uses a random name
	}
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
	move := func(from, to int) func() {
		return when(disk[0].text != disk[1].text && (disk[from].text == "chosen" || old(from)), func() error {
			// Windows does not rename over a file that we have open.
			if disk[to].info != nil {
				w.must(os.Remove(disk[to].path))
			}
			return os.Rename(disk[from].path, []string{w.src, w.dst}[to])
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
		return write(old(0))
	case "ed":
		return write(old(1))
	case "eh":
		return write((old(0) || old(2) || old(3)) && !old(1) && (w.staged || !old(0)))
	case "hid":
		return write(slices.ContainsFunc(disk[:4], func(f commitFile) bool { return f.text == "old" }))
	case "src>dst":
		return move(0, 1)
	case "dst>src":
		return move(1, 0)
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

// run follows a script. From its last call it gives each state to visit,
// with the one before it.
func (w *commitWorld) run(script commitScript, visit func(call int, ghost commitGhost, from, to string)) {
	for _, dir := range []string{filepath.Dir(w.src), filepath.Dir(w.dst), w.bin} {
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
		if last != "" {
			moved := func(i int) bool {
				return (before[i].info == nil) != (now[i].info == nil) || now[i].info != nil && !os.SameFile(before[i].info, now[i].info)
			}
			if moved(0) {
				g.atSrc = now[0].info != nil && now[0].text != "chosen"
			}
			if moved(1) {
				g.atDst = now[1].text == "chosen" && before[2].text != "chosen" // else it is put back
			}
		}
		// Everything that had a name has to have one still.
		for _, f := range before {
			if f.info == nil || now.has(f.info) || f.text == "chosen" && w.staged ||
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
		case "putSUnlink", "backSUnlink":
			seen = now.same(0, 3)
		case "putDUnlink":
			seen = now.same(1, 2)
		default:
			seen = false
		}
		state := w.state(&now, seen, g, fate, pc)
		at := g
		visit(call, at, last, state)
		last, before = state, now
		if call >= len(script.events) {
			return
		}
		for _, event := range script.events[call] {
			w.other(event, &now)()
			now = w.read()
			if before.has(chosen) && !now.has(chosen) {
				g.theirs = true
			}
			g.others(event)
			state = w.state(&now, seen, g, fate, pc)
			visit(call, at, last, state)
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
		p.after = func(string) error {
			if call <= len(script.events) && slices.Contains(script.events[call-1], "gone") {
				return os.ErrNotExist
			} else if call <= len(script.events) && slices.Contains(script.events[call-1], "late") {
				return errCommitTest
			}
			return nil
		}
	}}
	// report is what asks the user to look somewhere.
	end := "ok"
	outcome, err := d.publish(ctx, w.src, chosen, w.staged)
	if text := fmt.Sprint(err); len(kept) > 0 || err != nil && (outcome == fmMoved || strings.Contains(text, "Check ") || strings.Contains(text, "Look for ")) {
		end = "report"
	} else if err != nil {
		end = "retry"
	}
	enter(end, outcome)
	// Whatever is under a random name now has to be in the message.
	random := []string{before[2].path, before[3].path}
	if left := before[0].text; slices.Contains([]string{"xd", "ed", "eh"}, left) || w.staged && left != "-" && left != "chosen" {
		random = append(random, w.src)
	}
	for _, name := range random {
		if name != "" && !strings.Contains(fmt.Sprint(err, kept), name) {
			w.t.Fatalf("not told of %s: %v", name, err)
		}
	}
}

// explore finds all states of one kind of operation. The first is the start.
func (w *commitWorld) explore() {
	index := map[string]int{}
	id := func(state string) (int, bool) {
		i, seen := index[state]
		if !seen {
			i = len(w.states)
			index[state], w.states, w.next = i, append(w.states, state), append(w.next, map[int]bool{})
		}
		return i, !seen
	}
	for queue := []commitScript{{}}; len(queue) > 0; {
		script := queue[0]
		queue = queue[1:]
		w.run(script, func(call int, ghost commitGhost, from, to string) {
			i, fresh := id(to)
			if from != "" && from != to {
				j, _ := id(from)
				w.next[j][i] = true
			}
			if !fresh {
				return
			}
			checkCommitState(w.t, to)
			if slices.Contains([]string{`"ok">>`, `"retry">>`, `"report">>`}, to[strings.LastIndex(to, ",")+1:]) {
				return
			}
			// Get here again, and then have each event happen.
			disk := w.read()
			for _, event := range commitEvents {
				if w.other(event, &disk) == nil {
					continue
				}
				longer := make([][]string, max(call+1, len(script.events)))
				copy(longer, script.events)
				longer[call] = append(slices.Clone(longer[call]), event)
				queue = append(queue, commitScript{longer, ghost})
			}
		})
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
	d.Close()

	// The states of different file systems and operations never meet.
	var worlds [20]*commitWorld
	t.Run("worlds", func(t *testing.T) {
		for i := range worlds {
			kind := i / 4 // create, overwrite, both with our own copy, writeFile
			w := &commitWorld{over: kind%2 == 1 || kind == 4, staged: kind >= 2, discard: kind == 4, swap: i&2 != 0, flag: i&1 != 0}
			t.Run(fmt.Sprintf("over=%t,staged=%t,discard=%t,swap=%t,flag=%t", w.over, w.staged, w.discard, w.swap, w.flag), func(t *testing.T) {
				t.Parallel()
				w.t = t
				w.dir = t.TempDir()
				w.src, w.dst, w.bin = filepath.Join(w.dir, "from", "src"), filepath.Join(w.dir, "to", "dst"), filepath.Join(w.dir, "bin")
				for _, dir := range []string{filepath.Dir(w.src), filepath.Dir(w.dst), w.bin} {
					w.must(os.Mkdir(dir, 0700))
				}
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
	t.Logf("%d states", len(states))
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

// checkCommitState has the main promises of the model, for systems and test
// runs without it.
func checkCommitState(t *testing.T, state string) {
	t.Helper()
	f := strings.Split(strings.NewReplacer("<", "", ">", "", `"`, "").Replace(state), ",")
	staged, src, dst, held, spare, trash, fate, pc := f[1] == "TRUE", f[5], f[6], f[7], f[8], f[9], f[15], f[16]
	if f[12] == "TRUE" {
		t.Fatal("destroyed a file that nobody gave up", state)
	}
	if !staged && f[11] == "FALSE" && !slices.Contains(f[5:9], "chosen") {
		t.Fatal("the chosen file is gone", state)
	}
	if (pc == "ok" || pc == "retry") && (held != "-" || spare != "-" || slices.Contains([]string{"xd", "ed", "eh"}, src) ||
		slices.Contains([]string{"xs", "es"}, dst) || !slices.Contains([]string{"-", "old", "hid", "eh"}, trash)) {
		t.Fatal("moved a file of another program without a word", state)
	}
	ends := slices.Contains([]string{"ok", "retry", "report"}, pc)
	if ends && fate == "stayed" && (f[13] == "TRUE" || f[14] == "TRUE") || pc == "retry" && fate != "stayed" || pc == "ok" && fate != "moved" {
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
						t.Cleanup(func() { removeStagedTree(dir) })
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
