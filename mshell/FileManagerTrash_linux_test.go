package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestFmTrashCapture(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		dir := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dir)
		src := fmTestFile(t, dir, "example", "chosen")
		files := filepath.Join(dir, "Trash", "files")
		if err := os.MkdirAll(files, 0700); err != nil {
			t.Fatal(err)
		}
		if conflict {
			fmTestFile(t, files, "example", "unrelated")
		}
		_, err := fmTrash(context.Background(), src, fmTestInfo(t, src))
		meta := filepath.Join(dir, "Trash", "info", "example.trashinfo")
		if conflict {
			if err == nil || fileText(t, files, "example") != "unrelated" || fileText(t, dir, "example") != "chosen" {
				t.Fatal("trash collision lost an entry")
			}
			if _, statErr := os.Stat(meta); !os.IsNotExist(statErr) {
				t.Fatal("failed trash left metadata", statErr)
			}
			continue
		}
		if err != nil || fileText(t, files, "example") != "chosen" ||
			!strings.Contains(fileText(t, filepath.Dir(meta), filepath.Base(meta)), "Path="+encodeTrashPath(src)+"\n") {
			t.Fatal("incorrect trash entry", err)
		}
	}
}

// What an overwrite replaced can be restored to where it was. It includes
// what a program that has the file open writes at the last moment.
func TestFmTrashReplaced(t *testing.T) {
	defer func(trash fmTrashFunc) { fmTestTrash = trash }(fmTestTrash)
	fmTestTrash = nil
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dir)
	src, dst := fmTestFile(t, dir, "src", "chosen"), fmTestFile(t, dir, "a file", "old")
	handle, err := os.OpenFile(dst, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	d := fmDestination{path: dst, parent: fmTestInfo(t, dir), replace: fmTestInfo(t, dst)}
	ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
		p.before = func(step string) error {
			if step == "trashSpare" || step == "trashHeld" {
				handle.WriteString(" and new")
			}
			return nil
		}
	}}
	if _, err := d.install(ctx, src, fmTestInfo(t, src)); err != nil {
		t.Fatal(err)
	}
	info := fileText(t, filepath.Join(dir, "Trash", "info"), "a file.trashinfo")
	if fileText(t, dir, "a file") != "chosen" || fileText(t, filepath.Join(dir, "Trash", "files"), "a file") != "old and new" ||
		!strings.Contains(info, "Path="+encodeTrashPath(dst)+"\n") {
		t.Fatal(info)
	}
}

// TestFmRecoveryGraph moves the directory of an old entry before any of the
// steps that take the entry to the trash, puts another directory in its place,
// and lets the trash refuse. A path in the message or in the trash then has to
// be where the entry is or belongs, or the message has to say that this is not
// certain. check.sh compares the rows with formal-ver/file-manager/Recovery.tla.
func TestFmRecoveryGraph(t *testing.T) {
	steps := []string{"find", "open", "move", "check"}
	rows := map[string]bool{}
	for i := range 4 << len(steps) {
		can, fails := i&1 != 0, i&2 != 0
		var during []string
		for j, step := range steps {
			if i>>(2+j)&1 != 0 {
				during = append(during, step)
			}
		}
		if row := recoveryRow(t, can, fails, during); row != "" {
			rows[row] = true
		}
	}
	t.Logf("%d rows", len(rows))
	if dir := os.Getenv("FM_MODEL_DIR"); dir != "" {
		data := "---- MODULE RecoveryRows ----\nRows == {\n" + strings.Join(slices.Sorted(maps.Keys(rows)), ",\n") + "}\n====\n"
		if err := os.WriteFile(filepath.Join(dir, "RecoveryRows.tla"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// recoveryRow is one such overwrite, or "" if it did not come to all steps.
func recoveryRow(t *testing.T, can, fails bool, during []string) string {
	root := t.TempDir()
	t.Setenv("XDG_DATA_HOME", root)
	places := map[string]string{"first": filepath.Join(root, "first"), "second": filepath.Join(root, "second")}
	for _, dir := range places {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	dst := fmTestFile(t, places["first"], "report", "old")
	held := fmTestInfo(t, places["first"])
	left := slices.Clone(during)
	enter := func(step string) {
		if i := slices.Index(left, step); i >= 0 {
			left = slices.Delete(left, i, i+1)
			d, err := os.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if err := fmExchange(d, places["first"], d, places["second"]); err != nil {
				t.Skip(err)
			}
		}
	}
	var kept []string
	d := fmDestination{path: dst, parent: held, replace: fmTestInfo(t, dst), kept: &kept}
	ctx := &fmMutationContext{Context: context.Background()}
	ctx.publishing = func(p *fmPublication) {
		inTrash := strings.HasPrefix(p.dst, filepath.Join(root, "Trash"))
		p.noPath = !can
		p.trash = func(ctx context.Context, path, original string, expected os.FileInfo) (fmOutcome, error) {
			enter("open")
			return fmTrashOld(ctx, path, original, expected)
		}
		p.before = func(step string) error {
			switch {
			case !inTrash && step == "trashS":
				enter("find")
			case inTrash && step == "move":
				enter("move")
				if fails {
					return errCommitTest
				}
			case inTrash && step == "moveSrc" && !fails:
				enter("check")
			}
			return nil
		}
	}
	err := d.stage(ctx, 0600, func(f *os.File) error {
		_, err := f.WriteString("new")
		return err
	})
	if len(left) > 0 {
		return ""
	}

	entry, info, at := "dir", "none", "first"
	if !sameEntry(places[at], held) {
		at = "second"
	}
	if text, _ := os.ReadFile(filepath.Join(root, "Trash", "files", "report")); string(text) == "old" {
		entry = "trash"
	}
	if data, e := os.ReadFile(filepath.Join(root, "Trash", "info", "report.trashinfo")); e == nil {
		for name, dir := range places {
			if strings.Contains(string(data), "Path="+encodeTrashPath(filepath.Join(dir, "report"))+"\n") {
				info = name
			}
		}
	}
	message, told := strings.Join(kept, " "), "nothing"
	if err != nil {
		message = err.Error()
	}
	switch {
	case strings.Contains(message, "if it was moved"):
		told = "unsure"
	case strings.Contains(message, "in the trash"):
		told = "trash"
	case message != "":
		told = "second"
		if strings.HasPrefix(message, places["first"]) {
			told = "first"
		}
		if text, err := os.ReadFile(message); err != nil || string(text) != "old" {
			t.Fatal("the old entry is not where the message says", message, err)
		}
	}
	if fileText(t, places[at], "report") != "new" || entry == "trash" && info == "none" || message == "" && (entry != "trash" || info != at) {
		t.Fatalf("not told: directory at %s, entry in %s, restored to %s, message %q", at, entry, info, message)
	}
	var set []string
	for _, step := range during {
		set = append(set, strconv.Quote(step))
	}
	return fmt.Sprintf("<<%s, %s, {%s}, %q, %q, %q>>", tlaBool(can), tlaBool(fails), strings.Join(set, ","), entry, info, told)
}

// A file system other than that of the home directory has its own trash.
func TestFmTrashElsewhere(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	home := os.Getenv("XDG_DATA_HOME")
	dir, err := os.MkdirTemp("/dev/shm", "fm-test-*")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(dir)
	src := fmTestFile(t, dir, "a file", "chosen")
	if err := os.Rename(src, filepath.Join(home, "a file")); err == nil {
		t.Skip("/dev/shm and the temporary directory are on one file system")
	}
	top := filepath.Join("/dev/shm", ".Trash-"+strconv.Itoa(os.Getuid()))
	if _, err := os.Lstat(top); err == nil {
		t.Skip("this user has a trash in /dev/shm")
	}
	defer os.RemoveAll(top)
	if _, err := fmTrash(context.Background(), src, fmTestInfo(t, src)); err != nil {
		t.Fatal(err)
	}
	info := fileText(t, filepath.Join(top, "info"), "a file.trashinfo")
	if fileText(t, filepath.Join(top, "files"), "a file") != "chosen" ||
		!strings.Contains(info, "\nPath="+filepath.Base(dir)+"/a%20file\n") {
		t.Fatal(info)
	}
	if left, _ := os.ReadDir(filepath.Join(home, "Trash", "info")); len(left) != 0 {
		t.Fatal("left metadata in the home trash", left)
	}
}

func TestFmTopTrash(t *testing.T) {
	uid := os.Getuid()
	for _, tc := range []struct {
		name   string
		make   func(shared string) error
		shared bool
	}{
		{"none", func(string) error { return nil }, false},
		{"sticky", func(s string) error { os.Mkdir(s, 0700); return os.Chmod(s, 0777|os.ModeSticky) }, true},
		{"not sticky", func(s string) error { return os.Mkdir(s, 0777) }, false},
		{"link", func(s string) error { return os.Symlink("/tmp", s) }, false},
	} {
		top := t.TempDir()
		if err := tc.make(filepath.Join(top, ".Trash")); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(top, ".Trash-"+strconv.Itoa(uid))
		if tc.shared {
			want = filepath.Join(top, ".Trash", strconv.Itoa(uid))
		}
		if got, err := topTrash(top, uid); err != nil || got != want {
			t.Errorf("%s: %s %v", tc.name, got, err)
		}
	}
	// Anyone could have made it to get at the files.
	if _, err := topTrash(t.TempDir(), uid+1); err == nil {
		t.Error("used a trash of another user")
	}
}
