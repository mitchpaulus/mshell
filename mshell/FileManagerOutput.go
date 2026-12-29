package main

import (
	"os"
	"sync"
	"time"

	"golang.org/x/term"
)

type fmFrame struct {
	before, image, text []byte
}

func (f fmFrame) write(out *os.File) error {
	for _, part := range [][]byte{f.before, f.image, f.text} {
		if len(part) != 0 {
			if _, err := out.Write(part); err != nil {
				return err
			}
		}
	}
	return nil
}

// There is one writer per period of terminal ownership. Control sequences
// are ordered and never coalesced. Of the complete frames waiting behind a
// slow write only the newest matters. No lock is held during a write.
type fmOutput struct {
	mu      sync.Mutex
	control []byte
	frame   fmFrame
	failed  bool // written by the writer, read only after done
	closing bool
	wake    chan struct{}
	done    chan struct{}
	expire  func()
}

func startFmOutput(tty *os.File) *fmOutput {
	out, release, expire := fmOutputFile(tty)
	w := &fmOutput{wake: make(chan struct{}, 1), done: make(chan struct{}), expire: expire}
	go func() {
		defer close(w.done)
		defer release()
		for range w.wake {
			w.mu.Lock()
			control, frame, closing := w.control, w.frame, w.closing
			w.control, w.frame = nil, fmFrame{}
			w.mu.Unlock()
			if len(control) != 0 {
				if closing && w.failed {
					// Give the reset sequence its own chance after interrupting
					// a partial frame. This deadline is private to the writer.
					w.expire()
				}
				if _, err := out.Write(control); err != nil {
					w.failed = true
				}
			}
			if closing {
				return
			}
			if frame.write(out) != nil {
				w.failed = true
			}
		}
	}()
	return w
}

func (fm *FileManager) writeFrame(frame fmFrame) {
	w := fm.output
	if w == nil {
		// Rendering to a file without a terminal session.
		frame.write(fm.ttyOut)
		return
	}
	w.mu.Lock()
	w.frame = frame
	w.mu.Unlock()
	signalOnce(w.wake)
}

func (fm *FileManager) control(sequence string) {
	w := fm.output
	w.mu.Lock()
	w.control = append(w.control, sequence...)
	w.mu.Unlock()
	signalOnce(w.wake)
}

// finish drops a queued frame. On a stalled terminal, interrupt the current
// write where supported. CAN also ends a partially written sixel string.
func (w *fmOutput) finish() bool {
	w.mu.Lock()
	w.frame = fmFrame{}
	w.closing = true
	w.control = append([]byte{0x18}, w.control...)
	w.control = append(w.control, "\033[0m\033[?25h\033[?1049l"...)
	w.mu.Unlock()
	signalOnce(w.wake)
	select {
	case <-w.done:
		return !w.failed
	case <-time.After(50 * time.Millisecond):
		w.expire()
	}
	select {
	case <-w.done:
		return !w.failed
	case <-time.After(50 * time.Millisecond):
		return false
	}
}

// An undrained terminal can also block the last line after raw mode ends.
// Preserve ordinary synchronous output to scripts capturing the directory.
func fmPrintln(out *os.File, text string) {
	if !term.IsTerminal(int(out.Fd())) {
		out.WriteString(text + "\n")
		return
	}
	tty, release, expire := fmOutputFile(out)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer release()
		tty.WriteString(text + "\n")
	}()
	select {
	case <-done:
	case <-time.After(50 * time.Millisecond):
		expire()
	}
}
