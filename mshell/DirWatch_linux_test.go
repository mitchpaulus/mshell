package main

import (
	"sync/atomic"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDirWatchLastLargeBatch(t *testing.T) {
	// Queue the entire burst before the reader starts. Each empty file
	// contributes two 32-byte events, so one read fills over half of 64 KiB.
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	w := &dirWatcher{file: os.NewFile(uintptr(fd), "inotify"), watches: map[int32][]*dirWatch{}}
	defer w.close()
	dir := t.TempDir()
	changed := make(chan struct{}, 1)
	watch, err := w.watch(dir, changed)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.stop()
	for i := range 600 {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	go w.run()
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("the last batch was never reported")
	}
}

// A file that grows gets its new size without reading the directory again.
func TestFmGrowingFile(t *testing.T) {
	var reads atomic.Int32
	x := startFmTerminalWith(t, func(dir string) ([]os.DirEntry, error) {
		reads.Add(1)
		entries, err := readFmDirectory(dir)
		return slices.DeleteFunc(entries, func(e os.DirEntry) bool { return e.Name() == "unwatched" }), err
	}, "", 12, 80, "a.log", "b", "unwatched")
	// The first frame can show the listing from before the watch, which has
	// three files. A write before the watched one is in is read again.
	x.waitFrame("the watched listing", has("2 files, 6 B"))
	before := reads.Load()
	x.must(os.WriteFile(x.path("a.log"), make([]byte, 3000), 0644))
	x.waitFrame("the new size", has("2.9 KiB"))
	x.quit()
	if n := reads.Load(); n != before {
		t.Errorf("the directory was read %d more times", n-before)
	}
}
