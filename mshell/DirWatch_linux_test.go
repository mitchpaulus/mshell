package main

import (
	"os"
	"path/filepath"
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
