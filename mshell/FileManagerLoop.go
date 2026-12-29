package main

// The file manager's event loop, modelled in
// formal-ver/file-manager/FileManager.tla.
//
// Only the UI loop, the goroutine that runs the file manager, changes its
// state and draws. Other goroutines send it what they have, and it takes
// that in event, while waiting for input or a command.

import (
	"bytes"
	"os"
	"slices"

	"golang.org/x/term"
)

// The worker waits for readiness only. The UI authorizes each actual read.
// Idle waits are interruptible, including when a job finishes before a key.
type terminalReader struct {
	ask     chan struct{}
	ready   chan struct{}
	waiting bool
	read    func([]byte) (int, error)
	stop    func()
}

func startTerminalReader(wait func() bool, read func([]byte) (int, error), stop, cleanup func()) *terminalReader {
	r := &terminalReader{ask: make(chan struct{}, 1), ready: make(chan struct{}, 1), read: read}
	go func() {
		defer cleanup()
		for range r.ask {
			if !wait() {
				return
			}
			r.ready <- struct{}{}
		}
	}()
	r.stop = func() {
		stop()
		close(r.ask)
	}
	return r
}

func (fm *FileManager) waitInput(buf []byte) (int, error) {
	for {
		if fm.event(nil) {
			if n, err := fm.reader.read(buf); n != 0 || err != nil {
				return n, err
			}
		}
	}
}

// event handles one notification and reports whether the terminal is ready.
// A key already waiting takes precedence over another redraw.
func (fm *FileManager) event(done <-chan struct{}) bool {
	r := fm.reader
	if !r.waiting {
		r.waiting = true
		r.ask <- struct{}{}
	}
	select {
	case <-r.ready:
		r.waiting = false
		return true
	default:
	}
	select {
	case <-r.ready:
		r.waiting = false
		return true
	case <-done:
	case <-fm.quoteLimit:
		fm.quoteLimit = nil
		fm.cancelled = true
	case <-fm.jobNotice:
		fm.jobNotice, fm.busy = nil, true
		fm.refresh()
	case name := <-fm.userNameReady:
		fm.userNameReady = nil
		if name != "" && name != fm.username {
			fm.username = name
			fm.render()
		}
	case <-fm.resized:
		fm.takeResize()
	case result := <-fm.previewChan:
		fm.takePreview(result)
	case sizes := <-fm.sizes.done:
		fm.takeSizes(sizes)
	case <-fm.sizes.draw:
		fm.sizes.draw = nil
		if fm.sizes.undrawn && fm.hasTerminal {
			fm.render()
		}
	case states := <-fm.folderStateChan:
		fm.takeFolderStates(states)
	case read := <-fm.listing.done:
		fm.arriveListing(read)
	case <-fm.listing.changed:
		fm.directoryChanged()
	case <-fm.listing.rest:
		fm.listing.rest = nil
		fm.readListing()
	case <-fm.share.newsChan():
		fm.takeShare()
		if fm.hasTerminal {
			fm.refresh()
		}
	case <-fm.previewChanged:
		fm.previewUnsure = true
		fm.schedulePreview()
	}
	return false
}

// refresh draws the screen, and asks for what it is missing.
func (fm *FileManager) refresh() {
	fm.schedulePreview()
	fm.scheduleFolderStates()
	fm.scheduleSizes()
	fm.render()
}

// takeResize follows a report that the terminal changed size. It draws even
// if the size is the same: the terminal may have shrunk and grown back,
// which damages what was drawn.
func (fm *FileManager) takeResize() {
	if !fm.hasTerminal {
		return // takeTerminal asks for the size
	}
	fm.updateSize()
	fm.output.redrawAll()
	fm.refresh()
}

// updateSize asks for the terminal's size, and fits the screen to it. When
// there is no answer the last size is kept.
func (fm *FileManager) updateSize() {
	cols, rows, err := term.GetSize(int(fm.ttyOut.Fd()))
	if err != nil || cols <= 0 || rows <= 0 || (cols == fm.cols && rows == fm.rows) {
		return
	}
	fm.cols, fm.rows = cols, rows
	fm.sixel.followWindow(windowPixelCellSize(fm.stdInFd, cols, rows))
	fm.dropPreviews()
	fm.clampCursor()
	// A taller window shows more entries, not empty rows below the last.
	fm.offset = min(fm.offset, max(0, len(fm.entries)-fm.visibleRows()))
	fm.adjustScroll()
}

// takePreview keeps a preview, unless the directory or the size changed
// since it was asked for.
func (fm *FileManager) takePreview(result previewResult) {
	path := result.path
	current := result.gen == fm.previewGen && path == fm.previewFor && result.serial >= fm.previewShown
	if current {
		fm.previewShown = result.serial
	}
	if current && result.watch != nil {
		fm.previewWatch.stop()
		fm.previewWatch = result.watch
	} else {
		result.watch.stop()
	}
	if !current || result.same {
		return
	}
	lines, shown := fm.previewCache[path]
	unchanged := shown && slices.Equal(lines, result.lines) && bytes.Equal(fm.previewImages[path].sixel, result.image.sixel)
	fm.dropImagePreview(path)
	fm.previewCache[path] = result.lines
	fm.previewStamps[path] = result.stamp
	if result.image.sixel != nil {
		fm.cacheImagePreview(path, result.image)
	}
	if fm.hasTerminal && !unchanged {
		fm.render()
	}
}

// takeFolderStates keeps the sync status of folders.
func (fm *FileManager) takeFolderStates(states []folderState) {
	changed := false
	for _, s := range states {
		if old, seen := fm.folderCloudStates[s.path]; !seen || old != s.state {
			fm.folderCloudStates[s.path] = s.state
			changed = true
		}
	}
	if changed && fm.hasTerminal {
		fm.render()
	}
}

// newResizeReports makes the channel for reports that the terminal changed
// size. It holds one: any number of resizes need one redraw.
func newResizeReports() chan os.Signal { return make(chan os.Signal, 1) }
