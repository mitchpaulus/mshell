package main

// Directory watches: the system reports when something in a directory
// changes. Each system has its own dirWatcher (DirWatch_linux.go,
// DirWatch_darwin.go, DirWatch_windows.go), with the same methods:
//
//	newDirWatcher() (*dirWatcher, error)
//	watch(dir string, changed chan<- struct{}) (*dirWatch, error)
//	close()
//
// watch can take long, or hang, on a network drive. stop and close do not
// wait for the system.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// watchPause is how long a watch rests after a report. The system keeps
// what happens meanwhile for the next report, so a directory that keeps
// changing is read a few times a second, and nothing is missed.
const watchPause = 100 * time.Millisecond

// dirWatch is a watch of one directory.
type dirWatch struct {
	dir     string
	changed chan<- struct{} // holds one report
	// ended is set, before the report that says so, when the watch reports
	// nothing more, such as after the directory was removed.
	ended atomic.Bool
	stopped atomic.Bool
	// entries is set, before the report, when entries came, went or changed
	// name, or when the system does not say. Otherwise files were written.
	entries atomic.Bool
	// stopWatch ends the watch. released is closed once the system holds
	// nothing open for it, or is nil when that is at once.
	stopWatch func()
	released  <-chan struct{}
}

// report says that the directory changed.
func (w *dirWatch) report() {
	w.entries.Store(true)
	w.send()
}

// send makes a report. One not yet taken covers it.
func (w *dirWatch) send() {
	if w.stopped.Load() {
		return
	}
	select {
	case w.changed <- struct{}{}:
	default:
	}
}

// stop ends the watch, if there is one.
func (w *dirWatch) stop() {
	if w != nil && !w.stopped.Swap(true) {
		w.stopWatch()
	}
}

// live reports whether this is a working watch of dir.
func (w *dirWatch) live(dir string) bool {
	return w != nil && w.dir == dir && !w.stopped.Load() && !w.ended.Load()
}

// watchNearest watches dir or, while it does not exist, the nearest
// directory above it that does, to see dir appear. It gives nil when the
// system cannot watch it.
func (w *dirWatcher) watchNearest(dir string, changed chan<- struct{}) *dirWatch {
	for {
		child, at := "", dir
		found, err := w.watch(at, changed)
		for errors.Is(err, fs.ErrNotExist) && filepath.Dir(at) != at {
			child, at = at, filepath.Dir(at)
			found, err = w.watch(at, changed)
		}
		if err != nil {
			return nil
		}
		if child == "" {
			return found
		}
		if _, err := os.Stat(child); err != nil {
			return found
		}
		// It appeared before the watch above it started.
		found.stop()
	}
}
