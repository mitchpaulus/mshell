package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// watchTest is a directory with a watch on it.
type watchTest struct {
	t       *testing.T
	dir     string
	watcher *dirWatcher
	changed chan struct{}
}

func newWatchTest(t *testing.T) *watchTest {
	t.Helper()
	t.Parallel() // these tests mostly wait
	watcher, err := newDirWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watcher.close)
	return &watchTest{t: t, dir: t.TempDir(), watcher: watcher, changed: make(chan struct{}, 1)}
}

func (w *watchTest) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// reported waits for a report after do, and then until none follow.
func (w *watchTest) reported(what string, do func() error) {
	w.t.Helper()
	w.must(do())
	select {
	case <-w.changed:
	case <-time.After(5 * time.Second):
		w.t.Fatalf("no report of %s", what)
	}
	w.settle()
}

func (w *watchTest) settle() {
	for {
		select {
		case <-w.changed:
		case <-time.After(3 * watchPause):
			return
		}
	}
}

func TestDirWatch(t *testing.T) {
	w := newWatchTest(t)
	watch, err := w.watcher.watch(w.dir, w.changed)
	w.must(err)
	defer func() { watch.stop() }()
	file, other := filepath.Join(w.dir, "file"), filepath.Join(w.dir, "other")
	w.reported("a new file", func() error { return os.WriteFile(file, nil, 0644) })
	w.reported("a rename", func() error { return os.Rename(file, other) })
	w.reported("a removal", func() error { return os.Remove(other) })
	w.reported("a new directory", func() error { return os.Mkdir(file, 0755) })
	if !watch.live(w.dir) {
		t.Fatal("the watch ended")
	}

	// Reading a directory is no change, or reading would never stop.
	if _, err := os.ReadDir(w.dir); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.changed:
		t.Fatal("a read was reported")
	case <-time.After(2 * watchPause):
	}

	// A second watch of the same directory works on its own.
	second := make(chan struct{}, 1)
	twin, err := w.watcher.watch(w.dir, second)
	w.must(err)
	watch.stop()
	watch.stop()
	w.must(os.WriteFile(other, nil, 0644))
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("stopping one watch stopped the other")
	}
	select {
	case <-w.changed:
		t.Fatal("a stopped watch reported")
	default:
	}
	twin.stop()
}

func TestDirWatchEnds(t *testing.T) {
	w := newWatchTest(t)
	dir := filepath.Join(w.dir, "a", "b")
	w.must(os.MkdirAll(dir, 0755))
	watch := w.watcher.watchNearest(dir, w.changed)
	if !watch.live(dir) {
		t.Fatal("not watching")
	}
	w.reported("the end of the directory", func() error { return os.RemoveAll(filepath.Join(w.dir, "a")) })
	if watch.live(dir) {
		t.Fatal("the watch of a removed directory did not end")
	}
	watch.stop()
	if _, err := w.watcher.watch(dir, w.changed); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("watching a directory that is not there: %v", err)
	}

	// The nearest directory above is watched, down to the directory itself.
	for _, step := range []string{"a", filepath.Join("a", "b")} {
		watch = w.watcher.watchNearest(dir, w.changed)
		if watch == nil || watch.live(dir) {
			t.Fatalf("before %s: watch %+v", step, watch)
		}
		w.reported(step, func() error { return os.Mkdir(filepath.Join(w.dir, step), 0755) })
		watch.stop()
	}
	watch = w.watcher.watchNearest(dir, w.changed)
	if !watch.live(dir) {
		t.Fatal("not watching the directory that came back")
	}
	watch.stop()
}

// A directory that keeps changing gives few reports, and one after the last
// change.
func TestDirWatchPauses(t *testing.T) {
	w := newWatchTest(t)
	watch, err := w.watcher.watch(w.dir, w.changed)
	w.must(err)
	defer watch.stop()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				os.WriteFile(filepath.Join(w.dir, "busy"), []byte("x"), 0644)
				os.Remove(filepath.Join(w.dir, "busy"))
			}
		}
	}()
	reports := 0
	for end := time.After(10 * watchPause); end != nil; {
		select {
		case <-w.changed:
			reports++
		case <-end:
			end = nil
		}
	}
	close(stop)
	<-stopped
	if reports < 2 || reports > 12 {
		t.Errorf("%d reports in %v", reports, 10*watchPause)
	}
	w.settle()
	w.reported("the last change", func() error { return os.WriteFile(filepath.Join(w.dir, "last"), nil, 0644) })
}
