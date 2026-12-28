package main

// The listing of the directory shown, and how it follows changes, modelled
// in formal-ver/file-manager/Listing.tla.
//
// Reading a directory can take long, or hang, on a network drive. So a
// goroutine reads it, and the UI loop takes the result in waitInput. A
// report from the directory's watch asks for one more read.

import (
	"io/fs"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// listingGrace is how long the UI loop waits for a directory it was told to
// read. Most are read well within it, so a key typed ahead finds the new
// listing. After it the screen says that the directory is loading.
const listingGrace = 250 * time.Millisecond

// fmListing is what the file manager knows about the directory shown.
type fmListing struct {
	dir string // the directory entries is for
	// loading is set until the first read of dir ends, and err is why the
	// last one failed.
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
		fm.leaveListing()
		l.dir, l.loading = fm.currentDir, true
	}
	fm.dropPreviews()
	fm.folderStatesRequested = false
	fm.takeHeldListing()
	l.stale = true
	fm.readListing()
	var timeout <-chan time.Time
	for l.stale || l.reading[l.dir] {
		if timeout == nil {
			timeout = time.After(listingGrace)
		}
		select {
		case read := <-l.done:
			fm.takeListing(read)
		case <-timeout:
			return
		}
	}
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
	if !l.stale || l.reading[l.dir] {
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
	if fm.keys.n > 0 {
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
		return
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
		// On Windows a file's size comes with the directory listing, so the
		// total costs nothing. A symbolic link shows its target's size, which
		// needs a stat call, so links wait until they are drawn.
		if runtime.GOOS == "windows" && entry.Type()&fs.ModeSymlink == 0 {
			fm.entryBytes(entry)
		}
	}
}

// isDirectory reports whether path is a directory. If the system takes long
// to say, it is taken to be one, and showing it tells the rest.
func isDirectory(path string) bool {
	answer := make(chan bool, 1)
	go func() {
		info, err := os.Stat(path)
		answer <- err == nil && info.IsDir()
	}()
	select {
	case is := <-answer:
		return is
	case <-time.After(listingGrace):
		return true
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
func answerPreview(req previewRequest) previewResult {
	result := previewResult{path: req.path, gen: req.gen}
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
	result.lines, result.image = makePreview(req)
	return result
}

// releasePreviewWatch stops the watch of the previewed folder before the
// file manager renames or removes entries. Windows can refuse to while the
// folder is open.
func (fm *FileManager) releasePreviewWatch() {
	watch := fm.previewWatch
	fm.previewWatch = nil
	fm.previewFor = ""
	watch.stop()
	if watch != nil && watch.released != nil {
		select {
		case <-watch.released:
		case <-time.After(listingGrace):
		}
	}
}

// followPreview forgets the preview asked for last if it is not that of
// path.
func (fm *FileManager) followPreview(path string) {
	if fm.previewFor != path {
		fm.previewWatch.stop()
		fm.previewWatch, fm.previewFor = nil, ""
	}
}
