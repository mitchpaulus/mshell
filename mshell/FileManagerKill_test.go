package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fmKillChild is the process that TestFmKill starts. It does one operation
// in dir, and kills itself at a call. Before that or an earlier call,
// another program saves a file at each name that the operation uses.
func fmKillChild(plan, dir string) {
	check := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
	}
	var op string
	var system, meddle, kill, calls int
	_, err := fmt.Sscan(plan, &op, &system, &meddle, &kill)
	check(err)
	src, dst := filepath.Join(dir, "from", "name"), filepath.Join(dir, "to", "name")
	save := func(path, text string) {
		os.Rename(path, filepath.Join(dir, "away", text)) // if there is one
		check(os.WriteFile(path, []byte(text), 0600))
		check(os.Mkdir(filepath.Join(dir, "log", text), 0700))
	}
	ctx := &fmMutationContext{Context: context.Background()}
	ctx.publishing = func(p *fmPublication) {
		p.noSwap, p.noFlag = system > 0, system > 1 && runtime.GOOS != "windows"
		p.before = func(string) error {
			calls++
			// Nobody else uses the names in the trash or in an unfinished copy.
			if calls == meddle && !strings.HasPrefix(p.dst, filepath.Join(dir, "data")) && !strings.Contains(p.dst, ".fm-stage-") {
				save(p.dst, "saved at the destination")
				if !p.staged {
					save(p.src, "saved at the source")
				}
			}
			if calls == kill {
				self, err := os.FindProcess(os.Getpid())
				check(err)
				check(self.Kill())
				select {}
			}
			return nil
		}
	}
	info := func(path string) os.FileInfo {
		i, err := fmLstat(path)
		if err != nil {
			return nil
		}
		return i
	}
	d := fmDestination{path: dst, parent: info(filepath.Dir(dst)), replace: info(dst), kept: new([]string)}
	switch op {
	case "move":
		_, err = d.install(ctx, src, info(src))
	case "copy":
		err = d.copyEntry(ctx, src, info(src))
	case "trash":
		_, err = fmTrashOld(ctx, src, src, info(src))
	}
	if err != nil && meddle == 0 {
		check(err)
	}
	if calls < kill {
		os.Exit(2)
	}
}

// TestFmKill kills the file manager at each of its calls, and then looks at
// the disk from here. It does what doc/getting-started.inc.html says to do
// after that: delete .fm-copy-* and .fm-stage-*. Everything that anyone
// saved still has to be somewhere.
func TestFmKill(t *testing.T) {
	type world struct {
		op     string
		old    bool // there is something to overwrite
		tree   bool // the names are directories, each with such a file
		system int  // has a swap, only the exclusive rename, neither
	}
	run := func(t *testing.T, w world, meddle, kill int) (done bool) {
		dir := t.TempDir()
		for _, sub := range []string{"from", "to", "away", "data", "log"} {
			if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
				t.Fatal(err)
			}
		}
		put := func(sub, text string) {
			path := filepath.Join(dir, sub)
			if w.tree {
				path = filepath.Join(path, "name")
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			fmTestFile(t, path, "name", text)
		}
		want := []string{"chosen"}
		put("from", "chosen")
		if w.old {
			want = append(want, "old")
			put("to", "old")
		}
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+filepath.Join(dir, "data"),
			"FM_TEST_KILL="+fmt.Sprint(w.op, " ", w.system, " ", meddle, " ", kill), "FM_TEST_DIR="+dir)
		out, err := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code == 2 {
			done = true
		} else if err == nil || code == 3 {
			t.Fatalf("was not killed: %v %s", err, out)
		}
		there := map[string]string{}
		err = filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			for _, unfinished := range []string{".fm-copy-", ".fm-stage-"} {
				if strings.HasPrefix(e.Name(), unfinished) {
					if e.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
			}
			if !e.IsDir() {
				data, err := os.ReadFile(path)
				there[string(data)] = path
				return err
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadDir(filepath.Join(dir, "log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range saved {
			want = append(want, e.Name())
		}
		for _, text := range want {
			if there[text] == "" {
				t.Errorf("%+v, saved before call %d, killed at call %d: %q is gone, left %v", w, meddle, kill, text, there)
			}
		}
		return done
	}
	for system := range 3 {
		for _, w := range []world{
			{op: "move"}, {op: "move", old: true}, {op: "copy"}, {op: "copy", old: true},
			{op: "copy", tree: true}, {op: "copy", old: true, tree: true}, {op: "trash"},
		} {
			if w.op == "trash" && runtime.GOOS != "linux" {
				continue // one call of the system, to a trash that is not in dir
			}
			w.system = system
			t.Run(fmt.Sprintf("%+v", w), func(t *testing.T) {
				t.Parallel()
				for kill := 1; !run(t, w, 0, kill); kill++ {
					for meddle := 1; meddle <= kill && w.op != "trash"; meddle++ {
						run(t, w, meddle, kill)
					}
				}
			})
		}
	}
}
