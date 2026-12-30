package main

import (
	"context"
	"os"
	"path/filepath"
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
