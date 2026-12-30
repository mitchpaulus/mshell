package main

import (
	"bytes"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// All frames carrying the same failure share a receipt. Coalescing or
// abandoning a frame cannot acknowledge it. Only a complete write can.
type fmReceipt struct {
	written, failed atomic.Bool
	message string
	reported bool // retained for stderr after terminal release
	discard bool // on directory fallback, even queued navigation is invalid
}

// fmFrame is one whole screen: text, with the image, which never changes
// once made, drawn at split.
type fmFrame struct {
	text  []byte
	split int
	image []byte
	receipt *fmReceipt
}

func (f fmFrame) write(out *os.File) error {
	for _, part := range [...][]byte{f.text[:f.split], f.image, f.text[f.split:]} {
		if len(part) != 0 {
			if _, err := out.Write(part); err != nil {
				if f.receipt != nil {
					f.receipt.failed.Store(true)
				}
				return err
			}
		}
	}
	if f.receipt != nil {
		f.receipt.written.Store(true)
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
	// free are the text buffers of frames written or dropped. There are at
	// most three: being drawn, waiting, and being written.
	free [][]byte

	// shown is a copy of the last frame handed over, to leave out one that
	// is the same. Only the UI loop uses it.
	shown fmFrame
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
			if frame.text != nil {
				w.mu.Lock()
				w.free = append(w.free, frame.text)
				w.mu.Unlock()
			}
		}
	}()
	return w
}

// writeFrame hands a frame to the writer, unless it is the one shown. The
// frame's text is fm.screen, which gets another buffer.
func (fm *FileManager) writeFrame(frame fmFrame) {
	w := fm.output
	if w == nil {
		// Rendering to a file without a terminal session.
		frame.write(fm.ttyOut)
		return
	}
	if w.shown.same(frame) {
		return
	}
	w.shown.text = append(w.shown.text[:0], frame.text...)
	w.shown.split, w.shown.image, w.shown.receipt = frame.split, frame.image, frame.receipt
	w.mu.Lock()
	next := w.frame.text // never written, as this frame replaces it
	if n := len(w.free); next == nil && n > 0 {
		next, w.free = w.free[n-1], w.free[:n-1]
	}
	w.frame = frame
	w.mu.Unlock()
	fm.screen = *bytes.NewBuffer(next)
	signalOnce(w.wake)
}

func (f fmFrame) same(g fmFrame) bool {
	return f.receipt == g.receipt && f.split == g.split && len(f.image) == len(g.image) &&
		(len(f.image) == 0 || &f.image[0] == &g.image[0]) && bytes.Equal(f.text, g.text)
}

// redrawAll makes the next frame drawn even if it is the one shown.
func (w *fmOutput) redrawAll() {
	if w != nil {
		w.shown = fmFrame{}
	}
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
