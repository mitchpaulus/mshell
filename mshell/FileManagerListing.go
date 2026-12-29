package main

// The listing of the directory shown, and how it follows changes, modelled
// in formal-ver/file-manager/Listing.tla.
//
// Reading a directory can take long, or hang, on a network drive. So a
// goroutine reads it, and the UI loop takes the result in waitInput. A
// report from the directory's watch asks for one more read.

import (
	"os"
	"slices"
	"sort"
	"strings"
	"time"
)

// fmListing is what the file manager knows about the directory shown.
type fmListing struct {
	dir string // the directory entries is for
	// loading is set until the first read of dir ends, and err is why the
	// last one failed.
	initial bool // starting directory still needs validation
	loading bool
	err     error

	stale   bool            // the directory has to be read
	reading map[string]bool // the directories being read
	done    chan listingRead
	// held is a read that ended while keys were pending. A key sequence can
	// put the cursor back where it was, so the entries stay until it ends.
	held *listingRead
	// want is the entry to put the cursor on after the read, or "".
	want string

	// readDir reads a directory, or is nil for readFmDirectory. Tests set it
	// to simulate slow directories.
	readDir func(dir string) ([]os.DirEntry, error)

	watcher *dirWatcher // nil when nothing is watched
	watch   *dirWatch   // of dir, or of a directory above it
	changed chan struct{}
}

// listingRead is one read of a directory.
type listingRead struct {
	dir             string
	entries         []os.DirEntry
	sizes           map[string]int64
	err             error
	inCloudSyncRoot bool
	watch           *dirWatch // started for this read, or nil
}

// stopWatching stops watching the directories shown.
func (fm *FileManager) stopWatching() {
	if held := fm.listing.held; held != nil {
		held.watch.stop()
	}
	fm.listing.watch.stop()
	fm.previewWatch.stop()
	fm.listing.watcher.close()
	fm.listing.watcher = nil
}

// loadDirectory reads currentDir and shows it. If it is slow, that happens
// later: a directory just gone to is empty until then, and the one shown
// already keeps its entries.
func (fm *FileManager) loadDirectory() {
	l := &fm.listing
	if l.dir != fm.currentDir || fm.showingWindowsVolumes {
		if l.dir != "" {
			l.initial = false
		}
		fm.leaveListing()
		l.dir, l.loading = fm.currentDir, true
	}
	fm.dropPreviews()
	fm.folderStatesRequested = false
	fm.takeHeldListing()
	l.stale = true
	fm.readListing()
}

// leaveListing forgets the entries shown, to show something else.
func (fm *FileManager) leaveListing() {
	l := &fm.listing
	l.watch.stop()
	l.dir, l.watch, l.err, l.loading, l.stale, l.want = "", nil, nil, false, false, ""
	fm.showingWindowsVolumes = false
	fm.inCloudSyncRoot = false
	fm.entries = nil
	fm.resetEntrySizes()
	fm.searchActive = false
	fm.searchMatches = fm.searchMatches[:0]
}

// readListing starts a read of the directory shown if it needs one, unless
// one is going on. When that ends, takeListing starts the next.
func (fm *FileManager) readListing() {
	l := &fm.listing
	if !l.stale || l.reading[l.dir] || len(l.reading) >= 32 {
		return
	}
	if l.done == nil {
		l.done = make(chan listingRead)
		l.changed = make(chan struct{}, 1)
		l.reading = map[string]bool{}
	}
	l.stale = false
	l.reading[l.dir] = true
	dir, watcher, watched := l.dir, l.watcher, l.watch.live(l.dir)
	done, changed, ended := l.done, l.changed, fm.ended
	readDir := l.readDir
	if readDir == nil {
		readDir = readFmDirectory
	}
	go func() {
		read := listingRead{dir: dir}
		// The watch starts before the read, so no change falls in between.
		if !watched && watcher != nil {
			read.watch = watcher.watchNearest(dir, changed)
		}
		read.entries, read.err = readDir(dir)
		read.inCloudSyncRoot = isCloudSyncRoot(dir)
		read.sizes = listingSizes(dir, read.entries)
		select {
		case done <- read:
		case <-ended:
			read.watch.stop()
		}
	}()
}

// readFmDirectory reads the entries of a directory in the order they are
// shown: directories first.
func readFmDirectory(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	entries = filterIgnoredFileManagerEntries(entries)
	sort.SliceStable(entries, func(i, j int) bool {
		iDir := entries[i].IsDir()
		jDir := entries[j].IsDir()
		if iDir != jDir {
			return iDir
		}
		return VersionSortComparer(strings.ToLower(entries[i].Name()), strings.ToLower(entries[j].Name())) < 0
	})
	return entries, nil
}

// arriveListing takes a read that ended while the UI loop waited.
func (fm *FileManager) arriveListing(read listingRead) {
	// A held read stays in reading, so only another directory can finish
	// meanwhile. Retire that read without disturbing the saved cursor.
	if read.dir != fm.listing.dir {
		fm.takeListing(read)
		return
	}
	if (fm.keys.n > 0 || fm.quoteLimit != nil) && !fm.listing.loading {
		fm.listing.held = &read
		return
	}
	fm.takeListing(read)
	if fm.hasTerminal {
		fm.refresh()
	}
}

// takeHeldListing takes the read that waited for a key sequence to end.
func (fm *FileManager) takeHeldListing() {
	if held := fm.listing.held; held != nil {
		fm.listing.held = nil
		fm.takeListing(*held)
	}
}

// takeListing shows what a read found, if its directory is still shown. The
// cursor stays on its entry, and on its row if it can.
func (fm *FileManager) takeListing(read listingRead) {
	l := &fm.listing
	delete(l.reading, read.dir)
	if read.dir != l.dir {
		read.watch.stop()
		fm.readListing()
		return
	}
	if l.initial {
		l.initial = false
		if read.err != nil && fm.currentDir != fm.startedIn {
			read.watch.stop()
			fm.statusMsg = "Cannot read " + fm.currentDir + ": " + read.err.Error()
			fm.currentDir = fm.startedIn
			fm.loadDirectory()
			return
		}
	}
	if read.watch != nil {
		l.watch.stop()
		l.watch = read.watch
	}
	name := l.want
	if name == "" {
		name = fm.currentName()
	}
	row := fm.cursor - fm.offset
	if read.inCloudSyncRoot && !l.loading && hasNewFolder(fm.entries, read.entries) {
		fm.folderStatesRequested = false
	}
	l.loading, l.err, l.want = false, read.err, ""
	fm.inCloudSyncRoot = read.inCloudSyncRoot
	fm.entries = read.entries
	fm.countEntries()
	for path, size := range read.sizes {
		fm.recordSize(path, size)
	}
	fm.previewUnsure = true
	if fm.searchActive {
		fm.buildSearchMatches()
	}
	for i, e := range fm.entries {
		if name != "" && e.Name() == name {
			fm.cursor, fm.offset = i, max(0, i-row)
			break
		}
	}
	fm.clampCursor()
	fm.offset = min(fm.offset, max(0, len(fm.entries)-fm.visibleRows()))
	fm.adjustScroll()
	fm.readListing()
}

// hasNewFolder reports whether entries has a folder that old does not.
func hasNewFolder(old, entries []os.DirEntry) bool {
	known := map[string]bool{}
	for _, e := range old {
		if e.IsDir() {
			known[e.Name()] = true
		}
	}
	return slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.IsDir() && !known[e.Name()] })
}

// countEntries counts the entries for the directory summary.
func (fm *FileManager) countEntries() {
	fm.resetEntrySizes()
	for _, entry := range fm.entries {
		if entry.IsDir() {
			fm.dirCount++
			continue
		}
		fm.fileCount++
	}
}

// ----- Keeping the preview up to date -----

// previewStamp tells whether an entry changed since its preview was made.
// The zero stamp never matches.
type previewStamp struct {
	modified time.Time
	size     int64
}

func newPreviewStamp(path string) previewStamp {
	info, err := os.Stat(path)
	// Something that just changed can change again within the same tick of
	// the file system's clock.
	if err != nil || time.Since(info.ModTime()) < 2*time.Second {
		return previewStamp{}
	}
	return previewStamp{info.ModTime(), info.Size()}
}

// answerPreview makes the preview a request asks for, unless the one shown
// is still right. For a folder it also starts the watch, before reading it.
func answerPreview(req previewRequest, preview func(previewRequest) ([]string, imagePreview)) previewResult {
	result := previewResult{path: req.path, gen: req.gen, serial: req.serial}
	if req.watcher != nil {
		// A folder that cannot be watched is checked when it is next
		// selected.
		result.watch, _ = req.watcher.watch(req.path, req.changed)
	}
	result.stamp = newPreviewStamp(req.path)
	if req.known != (previewStamp{}) && result.stamp == req.known {
		result.same = true
		return result
	}
	result.lines, result.image = preview(req)
	return result
}

// releasePreviewWatch stops the watch of the previewed folder before the
// file manager renames or removes entries. Windows can refuse to while the
// folder is open.
func (fm *FileManager) releasePreviewWatch() bool {
	fm.previewPaused = true
	watch := fm.previewWatch
	fm.previewWatch = nil
	fm.previewFor = ""
	watch.stop()
	if watch != nil && watch.released != nil {
		return fm.waitJob(watch.released, nil)
	}
	return true
}

// followPreview forgets the preview asked for last if it is not that of
// path.
func (fm *FileManager) followPreview(path string) {
	if fm.previewFor != path {
		fm.previewWatch.stop()
		fm.previewWatch, fm.previewFor = nil, ""
	}
}
