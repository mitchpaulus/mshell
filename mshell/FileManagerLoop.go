package main

// The file manager's event loop, modelled in
// formal-ver/file-manager/FileManager.tla.
//
// Only the UI loop, the goroutine that runs the file manager, changes its
// state and draws. Other goroutines send it what they have, and it takes
// that in waitInput, the one place where it waits.

import (
	"bytes"
	"os"
	"slices"

	"golang.org/x/term"
)

type terminalRead struct {
	n   int
	err error
}

// terminalReader reads the terminal in a goroutine, so the UI loop can wait
// for other things meanwhile. It reads only when asked, once for each time,
// and the UI loop asks only in waitInput. So nothing is reading while the UI
// loop does anything else, such as giving the terminal to an editor.
type terminalReader struct {
	ask  chan []byte // the buffer to read into; closed at the end
	done chan terminalRead
}

func startTerminalReader(read func([]byte) (int, error)) *terminalReader {
	r := &terminalReader{ask: make(chan []byte), done: make(chan terminalRead, 1)}
	go func() {
		for buf := range r.ask {
			n, err := read(buf)
			r.done <- terminalRead{n, err}
		}
	}()
	return r
}

// waitInput waits for input from the terminal and reads it into buf. It
// handles everything else that happens until then. The lexer reads through
// it, so that includes the wait for the answer to a question, and for the
// rest of a key's sequence.
func (fm *FileManager) waitInput(buf []byte) (int, error) {
	fm.reader.ask <- buf
	for {
		select {
		case r := <-fm.reader.done:
			return r.n, r.err
		case <-fm.resized:
			fm.takeResize()
		case result := <-fm.previewChan:
			fm.takePreview(result)
		case states := <-fm.folderStateChan:
			fm.takeFolderStates(states)
		case read := <-fm.listing.done:
			fm.arriveListing(read)
		case <-fm.listing.changed:
			fm.listing.stale = fm.listing.dir != ""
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
	}
}

// refresh draws the screen, and asks for what it is missing.
func (fm *FileManager) refresh() {
	fm.schedulePreview()
	fm.scheduleFolderStates()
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
	current := result.gen == fm.previewGen
	if current && path == fm.previewFor && result.watch != nil {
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
