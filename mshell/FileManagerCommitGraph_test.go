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
)

// commitWorld runs fmPublication on real files and acts as another program
// between its calls. A state is what formal-ver/file-manager/Commit.tla has
// in vars, read from the disk.
type commitWorld struct {
	t                         *testing.T
	root, away                string
	src, dst                  string
	over, staged, swap, flag  bool
	displaced                 int
	chosen                    os.FileInfo
	states                    []string
	next                      []map[int]bool // by state, those one step later
}

// commitEvents is what another program can do. Each fits the action of the
// model that the comment names.
var commitEvents = []string{
	"-src", "xs", // AtSource
	"-dst", "xd", // AtDestination
	"es", "ed", // Edit
	"src>dst", "dst>src", // Rename
}

func (w *commitWorld) at(path string) string {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "-"
	} else if err != nil {
		w.t.Fatal(err)
	}
	return string(data)
}

func (w *commitWorld) must(err error) {
	if err != nil {
		w.t.Helper()
		w.t.Fatal(err)
	}
}

// names are the paths that hold something: the two names, then those made
// up beside the destination and the source.
func (w *commitWorld) names() [4]string {
	names := [4]string{w.src, w.dst, "", ""}
	for i, path := range []string{w.dst, w.src} {
		random, err := filepath.Glob(path + ".fm-old-*")
		w.must(err)
		if len(random) > 1 {
			w.t.Fatal("more than one random name", random)
		} else if len(random) == 1 {
			names[2+i] = random[0]
		}
	}
	return names
}

// isAway tells whether the other program took this file elsewhere.
func (w *commitWorld) isAway(file os.FileInfo) bool {
	entries, err := os.ReadDir(w.away)
	w.must(err)
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return sameEntry(filepath.Join(w.away, e.Name()), file)
	})
}

func (w *commitWorld) state(pc string, lost bool) string {
	var files [4]string
	for i, name := range w.names() {
		if files[i] = "-"; name != "" {
			files[i] = w.at(name)
		}
	}
	return fmt.Sprintf("<<%s,%s,%s,%s,%q,%q,%q,%q,%s,%s,%q>>", tlaBool(w.over), tlaBool(w.staged), tlaBool(w.swap), tlaBool(w.flag),
		files[0], files[1], files[2], files[3], tlaBool(w.isAway(w.chosen)), tlaBool(lost), pc)
}

// other does an event, or reports false if it cannot happen now. It never
// destroys anything either, so whatever is missing was destroyed by us.
func (w *commitWorld) other(event string) bool {
	displace := func(path string) {
		if w.at(path) != "-" {
			w.displaced++
			w.must(os.Rename(path, filepath.Join(w.away, fmt.Sprint(w.displaced))))
		}
	}
	src, dst := w.at(w.src), w.at(w.dst)
	if w.staged && !strings.Contains("-dst xd ed", event) {
		return false // nobody else uses a random name
	}
	path, there := w.src, src
	if strings.Contains("-dst xd ed dst>src", event) {
		path, there = w.dst, dst
	}
	switch event {
	case "-src", "-dst":
		if there == "-" {
			return false
		}
		displace(path)
	case "xs", "xd":
		if there == event {
			return false
		}
		displace(path)
		w.must(os.WriteFile(path, []byte(event), 0600))
	case "es", "ed":
		if there != "old" {
			return false
		}
		w.must(os.WriteFile(path, []byte(event), 0600)) // the same file
	default:
		if src == dst || there != "chosen" && there != "old" {
			return false
		}
		to := w.src
		if path == w.src {
			to = w.dst
		}
		displace(to)
		w.must(os.Rename(path, to))
	}
	return true
}

// run does the events of script[i] before call i, and gives each state to
// visit with the one before it.
func (w *commitWorld) run(script [][]string, visit func(call int, from, to string)) {
	root, err := os.MkdirTemp(w.root, "")
	w.must(err)
	defer os.RemoveAll(root)
	w.away = filepath.Join(root, "away")
	w.src, w.dst = filepath.Join(root, "from", "src"), filepath.Join(root, "to", "dst")
	for _, dir := range []string{w.away, filepath.Dir(w.src), filepath.Dir(w.dst)} {
		w.must(os.Mkdir(dir, 0700))
	}
	w.chosen = fmTestInfo(w.t, fmTestFile(w.t, filepath.Dir(w.src), "src", "chosen"))
	d := fmDestination{path: w.dst, parent: fmTestInfo(w.t, filepath.Dir(w.dst))}
	if w.over {
		d.replace = fmTestInfo(w.t, fmTestFile(w.t, filepath.Dir(w.dst), "dst", "old"))
	}

	call, last := 0, ""
	type entry struct {
		info os.FileInfo
		text string
	}
	var before []entry
	lost := false
	enter := func(pc string) {
		// Compare files, not contents: every one that was there has to be
		// somewhere, except the old one that nobody wrote to.
		var now []os.FileInfo
		var entries []entry
		for _, name := range w.names() {
			if name == "" || w.at(name) == "-" {
				continue
			}
			info := fmTestInfo(w.t, name)
			now, entries = append(now, info), append(entries, entry{info, w.at(name)})
		}
		for _, e := range before {
			same := func(info os.FileInfo) bool { return os.SameFile(info, e.info) }
			if e.text != "old" && !slices.ContainsFunc(now, same) && !w.isAway(e.info) {
				lost = true
			}
		}
		state := w.state(pc, lost)
		visit(call, last, state)
		last, before = state, entries
	}
	w.displaced = 0
	ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
		p.noSwap, p.noFlag = !w.swap, !w.flag
		p.before = func(step string) {
			enter(step)
			if call < len(script) {
				for _, event := range script[call] {
					before = nil // what it changes is not our doing
					w.other(event)
					enter(step)
				}
			}
			call++
		}
	}}
	end := "ok"
	err = d.publish(ctx, w.src, w.chosen, w.staged)
	var installed *fmInstalled
	var misplaced *fmMisplaced
	if errors.As(err, &installed) || errors.As(err, &misplaced) {
		end = "report"
	} else if err != nil {
		end = "retry"
	}
	enter(end)
	// Whatever is under a random name now has to be in the message.
	names := w.names()
	random := names[2:]
	if left := w.at(w.src); left == "xd" || left == "ed" || w.staged && left != "-" && left != "chosen" {
		random = append(random, w.src)
	}
	for _, name := range random {
		if name != "" && (err == nil || !strings.Contains(err.Error(), name)) {
			w.t.Fatalf("not told that %s is at %s: %v", w.at(name), name, err)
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
	for queue := [][][]string{nil}; len(queue) > 0; {
		script := queue[0]
		queue = queue[1:]
		w.run(script, func(call int, from, to string) {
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
			for _, event := range commitEvents {
				longer := make([][]string, max(call+1, len(script)))
				copy(longer, script)
				longer[call] = append(slices.Clone(longer[call]), event)
				queue = append(queue, longer)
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
	var worlds [16]*commitWorld
	t.Run("worlds", func(t *testing.T) {
		for i := range worlds {
			t.Run(fmt.Sprintf("%04b", i), func(t *testing.T) {
				t.Parallel()
				w := &commitWorld{t: t, root: t.TempDir(), over: i&8 != 0, staged: i&4 != 0, swap: i&2 != 0, flag: i&1 != 0}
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
	f := strings.Split(strings.Trim(state, "<>"), ",")
	src, dst, held, spare := f[4], f[5], f[6], f[7]
	if f[9] == "TRUE" {
		t.Fatal("destroyed a file of another program", state)
	}
	if f[8] == "FALSE" && !slices.Contains(f[4:8], `"chosen"`) {
		t.Fatal("the chosen file is gone", state)
	}
	if (f[10] == `"ok"` || f[10] == `"retry"`) && (held != `"-"` || spare != `"-"` || src == `"xd"` || src == `"ed"` || dst == `"xs"` || dst == `"es"`) {
		t.Fatal("moved a file of another program without a word", state)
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
							err = d.install(ctx, src, info)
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
