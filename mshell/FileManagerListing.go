package main

// The listing of the directory shown, and how it follows changes, modelled
// in formal-ver/file-manager/Listing.tla.
//
// Reading a directory can take long, or hang, on a network drive. So a
// goroutine reads it, and the UI loop takes the result in waitInput. A
// report from the directory's watch asks for one more read.

import (
	"bytes"
	"os"
	"slices"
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
	firstCursor, firstOffset int // resolved position for keys typed while loading
	reloading bool // an explicit reload still needs a read begun after the request
	err     error
	identity os.FileInfo // directory that supplied these entries
	expected os.FileInfo // directory opened by fmCd
	pins fmPins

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

	// A directory that keeps changing, such as one with a growing log, is
	// read again only after a rest that is longer the longer a read takes.
	// asked is set when the user or an operation wants the read: that is
	// never put off.
	asked bool
	after time.Time        // when the next read may start
	rest  <-chan time.Time // that moment, when a read waits for it
}

// A rest is this many times as long as the read before it, so following one
// directory takes at most a fifth of the time, up to maxListingRest.
const (
	listingRest    = 4
	maxListingRest = 5 * time.Second
)

// maxListingReads bounds the reads that hang, each of another directory.
const maxListingReads = 32

// listingRead is one read of a directory.
type listingRead struct {
	dir             string
	entries         []os.DirEntry
	identity        os.FileInfo
	sizes           map[string]int64
	err             error
	inCloudSyncRoot bool
	watch           *dirWatch // started for this read, or nil
	took            time.Duration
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
	l.stale, l.asked = true, true
	fm.readListing()
}

// directoryChanged follows a report of the listing's watch. After writes
// to files the entries are the same, and only sizes are read again.
func (fm *FileManager) directoryChanged() {
	l := &fm.listing
	// During a read, the report can be of the watch that read started.
	if l.watch.live(l.dir) && !l.reading[l.dir] && !l.watch.entries.Swap(false) {
		fm.sizes.generation++
		for name, size := range fm.entrySizes {
			size.old = true
			fm.entrySizes[name] = size
		}
		fm.previewUnsure = true
		if fm.hasTerminal {
			fm.refresh()
		}
		return
	}
	l.stale = l.dir != ""
	fm.followListing()
}

// followListing reads the directory again after a change, now or once the
// rest after the last read ends.
func (fm *FileManager) followListing() {
	l := &fm.listing
	wait := time.Until(l.after)
	if l.asked || wait <= 0 {
		fm.readListing()
	} else if l.stale && l.rest == nil {
		l.rest = time.After(wait)
	}
}

// leaveListing forgets the entries shown, to show something else.
func (fm *FileManager) leaveListing() {
	l := &fm.listing
	l.watch.stop()
	l.pins.close()
	l.expected, l.identity = nil, nil
	l.reloading = false
	l.dir, l.watch, l.err, l.loading, l.stale, l.want = "", nil, nil, false, false, ""
	l.asked, l.after, l.rest = false, time.Time{}, nil
	fm.showingWindowsVolumes = false
	fm.inCloudSyncRoot = false
	fm.entries = nil
	fm.resetEntrySizes()
	fm.sizes.leave()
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
	if len(l.reading) >= maxListingReads {
		// The next read that ends starts this one.
		fm.statusMsg = "Too many other directories are still being read."
		return
	}
	if l.done == nil {
		l.done = make(chan listingRead)
		l.changed = make(chan struct{}, 1)
		l.reading = map[string]bool{}
	}
	l.stale, l.asked, l.rest = false, false, nil
	l.reading[l.dir] = true
	dir, watcher, watched := l.dir, l.watcher, l.watch.live(l.dir)
	done, changed, ended := l.done, l.changed, fm.ended
	readDir := l.readDir
	if readDir == nil {
		readDir = readFmDirectory
	}
	go func() {
		start := time.Now()
		read := listingRead{dir: dir}
		// The watch starts before the read, so no change falls in between.
		if !watched && watcher != nil {
			read.watch = watcher.watchNearest(dir, changed)
		}
		read.identity, _ = fmStat(dir)
		read.entries, read.err = readDir(dir)
		read.inCloudSyncRoot = isCloudSyncRoot(dir)
		read.sizes = listingSizes(dir, read.entries)
		read.took = time.Since(start)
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
	// os.ReadDir would sort by name first.
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	return sortFmEntries(filterIgnoredFileManagerEntries(entries)), nil
}

// sortFmEntries gives entries in the order they are shown. The keys are
// made once and lie in one array, so a comparison follows no pointers.
func sortFmEntries(entries []os.DirEntry) []os.DirEntry {
	type row struct {
		start, end int
		file       bool
		entry      os.DirEntry
	}
	keys := make([]byte, 0, 32*len(entries))
	rows := make([]row, len(entries))
	for i, e := range entries {
		start := len(keys)
		keys = appendVersionKey(keys, e.Name())
		rows[i] = row{start, len(keys), !e.IsDir(), e}
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.file != b.file {
			if b.file {
				return -1
			}
			return 1
		}
		if c := bytes.Compare(keys[a.start:a.end], keys[b.start:b.end]); c != 0 {
			return c
		}
		return strings.Compare(a.entry.Name(), b.entry.Name())
	})
	for i := range rows {
		entries[i] = rows[i].entry
	}
	return entries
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
			// A command waiting on this directory must never resume in
			// the fallback directory. This includes a pending key prefix.
			fm.fail("Cannot read " + fm.currentDir + ": " + read.err.Error())
			fm.failure.discard = true
			fm.cancelled = true
			fm.keys.clear()
			fm.popup = false
			fm.queued = nil
			fm.currentDir = fm.startedIn
			fm.loadDirectory()
			return
		}
	}
	if l.expected != nil && (read.identity == nil || !os.SameFile(read.identity, l.expected)) {
		read.err, read.entries, read.identity = errFmChanged, nil, nil
		fm.fail("Change directory: " + errFmChanged.Error())
		fm.queued, fm.cancelled = nil, true
	}
	if read.watch != nil {
		l.watch.stop()
		l.watch = read.watch
	}
	// If another read was already under way when reload was requested,
	// the one followListing starts below is the one the binding needs.
	if !l.asked {
		l.reloading = false
	}
	name := l.want
	if name == "" {
		name = fm.currentName()
	}
	row := fm.cursor - fm.offset
	if read.inCloudSyncRoot && !l.loading && hasNewFolder(fm.entries, read.entries) {
		fm.folderStatesRequested = false
	}
	first := l.loading
	l.loading, l.err, l.want = false, read.err, ""
	fm.inCloudSyncRoot = read.inCloudSyncRoot
	l.identity = read.identity
	fm.entries = read.entries
	fm.countEntries()
	for name, size := range read.sizes {
		fm.recordSize(name, entrySize{bytes: size})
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
	if first {
		l.firstCursor, l.firstOffset = fm.cursor, fm.offset
	}
	// The watch rests by itself too, which is enough after a quick read.
	l.after = time.Now().Add(min(listingRest*read.took, maxListingRest) - watchPause)
	fm.followListing()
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

// countEntries counts the entries for the directory summary. The sizes known
// are kept until they are read again.
func (fm *FileManager) countEntries() {
	sizes := fm.entrySizes
	fm.resetEntrySizes()
	for _, entry := range fm.entries {
		if entry.IsDir() {
			fm.dirCount++
			continue
		}
		fm.fileCount++
		if len(sizes) > 0 {
			if size, known := sizes[entry.Name()]; known {
				fm.recordSize(entry.Name(), entrySize{size.bytes, true})
			}
		}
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
