package main

import (
	"encoding/binary"
	"errors"
	"os"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// dirWatcher watches directories with one inotify instance, since a user
// may have only a small number of those.
type dirWatcher struct {
	file *os.File
	mu   sync.Mutex
	// watches are those of each inotify watch: a directory watched twice,
	// such as through a link, has one.
	watches map[int32][]*dirWatch
	// adding is how many calls to watch wait for the system, and gone the
	// inotify watches that ended meanwhile.
	adding int
	gone   map[int32]bool
}

const inotifyMask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO |
	unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF |
	unix.IN_ONLYDIR | unix.IN_EXCL_UNLINK

func newDirWatcher() (*dirWatcher, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, os.NewSyscallError("inotify_init1", err)
	}
	w := &dirWatcher{file: os.NewFile(uintptr(fd), "inotify"), watches: map[int32][]*dirWatch{}, gone: map[int32]bool{}}
	go w.run()
	return w, nil
}

// close ends every watch. The system can take milliseconds for it.
func (w *dirWatcher) close() {
	if w != nil {
		go w.file.Close()
	}
}

// control calls f with the inotify descriptor, unless it is closed.
func (w *dirWatcher) control(f func(fd int) error) error {
	conn, err := w.file.SyscallConn()
	if err != nil {
		return err
	}
	var result error
	if err := conn.Control(func(fd uintptr) { result = f(int(fd)) }); err != nil {
		return err
	}
	return result
}

func (w *dirWatcher) watch(dir string, changed chan<- struct{}) (*dirWatch, error) {
	if w == nil {
		return nil, errors.ErrUnsupported
	}
	w.mu.Lock()
	w.adding++
	w.mu.Unlock()
	wd := -1
	err := w.control(func(fd int) (err error) {
		wd, err = unix.InotifyAddWatch(fd, dir, inotifyMask)
		return err
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	ended := w.gone[int32(wd)]
	if w.adding--; w.adding == 0 {
		clear(w.gone)
	}
	if err != nil {
		return nil, &os.PathError{Op: "watch", Path: dir, Err: err}
	}
	d := &dirWatch{dir: dir, changed: changed}
	d.stopWatch = func() { go w.remove(int32(wd), d) }
	if ended {
		d.ended.Store(true)
		d.report()
	} else {
		w.watches[int32(wd)] = append(w.watches[int32(wd)], d)
	}
	return d, nil
}

func (w *dirWatcher) remove(wd int32, d *dirWatch) {
	w.mu.Lock()
	defer w.mu.Unlock()
	all := w.watches[wd]
	for i := range all {
		if all[i] != d {
			continue
		}
		if len(all) > 1 {
			w.watches[wd] = append(append([]*dirWatch{}, all[:i]...), all[i+1:]...)
			return
		}
		delete(w.watches, wd)
		// If watch is just adding the same directory again, the IN_IGNORED
		// this causes tells it that its watch ended.
		w.control(func(fd int) error {
			_, err := unix.InotifyRmWatch(fd, uint32(wd))
			return err
		})
		return
	}
}

// run passes on what the system reports, until the watcher is closed.
func (w *dirWatcher) run() {
	buf := make([]byte, 1<<16)
	var hit []*dirWatch
	for {
		n, err := w.file.Read(buf)
		if err != nil {
			w.end()
			return
		}
		// Even a full batch can be the last. Report before blocking again.
		hit = w.take(buf[:n], hit[:0])
		if len(hit) == 0 {
			continue
		}
		for _, d := range hit {
			d.send()
		}
		time.Sleep(watchPause)
	}
}

// take handles the events in buf. It adds the watches they are for to hit,
// each once.
func (w *dirWatcher) take(buf []byte, hit []*dirWatch) []*dirWatch {
	w.mu.Lock()
	defer w.mu.Unlock()
	add := func(all []*dirWatch) {
		for _, d := range all {
			if !slices.Contains(hit, d) {
				hit = append(hit, d)
			}
		}
	}
	for len(buf) >= unix.SizeofInotifyEvent {
		wd := int32(binary.NativeEndian.Uint32(buf))
		mask := binary.NativeEndian.Uint32(buf[4:])
		size := unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(buf[12:]))
		buf = buf[min(size, len(buf)):]
		if mask&unix.IN_Q_OVERFLOW != 0 {
			// Events were lost, of any directory.
			for _, all := range w.watches {
				for _, d := range all {
					d.entries.Store(true)
				}
				add(all)
			}
			continue
		}
		if mask&(unix.IN_IGNORED|unix.IN_MOVE_SELF) != 0 {
			for _, d := range w.watches[wd] {
				d.ended.Store(true)
			}
		}
		if mask&(unix.IN_MODIFY|unix.IN_CLOSE_WRITE) == 0 {
			for _, d := range w.watches[wd] {
				d.entries.Store(true)
			}
		}
		add(w.watches[wd])
		if mask&unix.IN_IGNORED != 0 {
			delete(w.watches, wd)
			if w.adding > 0 {
				w.gone[wd] = true
			}
		}
	}
	return hit
}

// end reports the end of every watch.
func (w *dirWatcher) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, all := range w.watches {
		for _, d := range all {
			d.ended.Store(true)
			d.report()
		}
	}
	clear(w.watches)
}
