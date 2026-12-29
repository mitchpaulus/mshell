package main

import (
	"errors"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// dirWatcher watches directories with one kqueue. It reports entries that
// appear, go away or get another name, but not a file that is written to.
type dirWatcher struct {
	kq      int
	mu      sync.Mutex
	watches map[int]*dirWatch // by the descriptor of the directory
	closed  bool
}

const kqueueEnd = unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE

func newDirWatcher() (*dirWatcher, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, os.NewSyscallError("kqueue", err)
	}
	unix.CloseOnExec(kq)
	// The event that close triggers, to wake run.
	wake := []unix.Kevent_t{{Ident: 0, Filter: unix.EVFILT_USER, Flags: unix.EV_ADD | unix.EV_CLEAR}}
	if _, err := unix.Kevent(kq, wake, nil, nil); err != nil {
		unix.Close(kq)
		return nil, os.NewSyscallError("kevent", err)
	}
	w := &dirWatcher{kq: kq, watches: map[int]*dirWatch{}}
	go w.run()
	return w, nil
}

// close ends every watch.
func (w *dirWatcher) close() {
	if w == nil {
		return
	}
	go w.signalClose()
}

func (w *dirWatcher) signalClose() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		wake := []unix.Kevent_t{{Ident: 0, Filter: unix.EVFILT_USER, Fflags: unix.NOTE_TRIGGER}}
		unix.Kevent(w.kq, wake, nil, nil)
	}
}

func (w *dirWatcher) watch(dir string, changed chan<- struct{}) (*dirWatch, error) {
	if w == nil {
		return nil, errors.ErrUnsupported
	}
	fd, err := unix.Open(dir, unix.O_EVTONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "watch", Path: dir, Err: err}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		unix.Close(fd)
		return nil, os.ErrClosed
	}
	add := make([]unix.Kevent_t, 1)
	unix.SetKevent(&add[0], fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
	add[0].Fflags = unix.NOTE_WRITE | kqueueEnd
	if _, err := unix.Kevent(w.kq, add, nil, nil); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "watch", Path: dir, Err: err}
	}
	d := &dirWatch{dir: dir, changed: changed}
	d.stopWatch = func() { go w.remove(fd, d) }
	w.watches[fd] = d
	return d, nil
}

func (w *dirWatcher) remove(fd int, d *dirWatch) {
	w.mu.Lock()
	if w.watches[fd] != d {
		w.mu.Unlock()
		return
	}
	delete(w.watches, fd)
	w.mu.Unlock()
	unix.Close(fd)
}

// run passes on what the system reports, until the watcher is closed.
func (w *dirWatcher) run() {
	events := make([]unix.Kevent_t, 16)
	for {
		n, err := unix.Kevent(w.kq, nil, events, nil)
		if err == unix.EINTR {
			continue
		}
		reported := false
		w.mu.Lock()
		if err != nil || w.closed {
			w.closed = true
			for fd, d := range w.watches {
				d.ended.Store(true)
				d.report()
				unix.Close(fd)
			}
			clear(w.watches)
			unix.Close(w.kq)
			w.mu.Unlock()
			return
		}
		for _, e := range events[:n] {
			// An event of a watch that was stopped can reach a new one with
			// the same descriptor, which then reads its directory once more.
			if d := w.watches[int(e.Ident)]; d != nil && e.Filter == unix.EVFILT_VNODE {
				if e.Fflags&kqueueEnd != 0 {
					d.ended.Store(true)
				}
				d.report()
				reported = true
			}
		}
		w.mu.Unlock()
		if reported {
			time.Sleep(watchPause)
		}
	}
}
