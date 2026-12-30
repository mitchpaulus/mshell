package main

import (
	"context"
	"os"
	"path/filepath"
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
		err := fmTrash(context.Background(), src, fmTestInfo(t, src))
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
