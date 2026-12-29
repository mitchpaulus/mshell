package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Stat calls are independent of both directory reads and previews. A link
// to a dead mount must not stop either of those, or hold up the other rows.
type fmSizes struct {
	generation uint64
	pending    map[string]bool
	active     int // calls for the directory shown
	// visit counts the directories shown, and left the calls that are still
	// out for earlier ones: those that hang must not use up this one's.
	visit uint64
	left  int
	done       chan fmSize
	// undrawn is set when a size changed since the last frame, and draw
	// ends the wait for more sizes to draw with it.
	undrawn bool
	draw    <-chan time.Time
}

// sizeRenderInterval is how long arriving sizes wait to be drawn together.
const sizeRenderInterval = 30 * time.Millisecond

// entrySize is the size of a file in bytes, or -1 when it cannot be read.
// One from before the directory was last read is shown until it is read
// again, so a directory that keeps changing does not flicker.
type entrySize struct {
	bytes int64
	old   bool
}

type fmSize struct {
	generation, visit uint64
	name, path string
	bytes      int64
}

func readEntryBytes(entry os.DirEntry, path string) int64 {
	var info fs.FileInfo
	var err error
	if entry.Type()&fs.ModeSymlink != 0 {
		info, err = os.Stat(path)
	} else {
		info, err = entry.Info()
	}
	if err == nil && info != nil && !info.IsDir() {
		return info.Size()
	}
	return -1
}

// recordSize keeps the size of a file, and reports whether it is news.
func (fm *FileManager) recordSize(name string, size entrySize) bool {
	last, known := fm.entrySizes[name]
	fm.entrySizes[name] = size
	if !known {
		fm.knownSizes++
	}
	fm.totalFileSize += max(size.bytes, 0) - max(last.bytes, 0)
	return !known || last.bytes != size.bytes
}

const (
	maxSizeReads = 8  // at a time for one directory
	maxSizeCalls = 64 // at a time in all, with those that hang
)

// leave is for when another directory will be shown.
func (s *fmSizes) leave() {
	s.visit++
	s.left += s.active
	s.active = 0
}

func (fm *FileManager) scheduleSizes() {
	if fm.showingWindowsVolumes || fm.mode == fmModeHelp {
		return
	}
	s := &fm.sizes
	if s.done == nil {
		s.done = make(chan fmSize, maxSizeCalls)
		s.pending = make(map[string]bool)
	}
	end := min(len(fm.entries), fm.offset+fm.visibleRows())
	for i := fm.offset; i < end && s.active < maxSizeReads && s.active+s.left < maxSizeCalls; i++ {
		entry := fm.entries[i]
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if size, known := fm.entrySizes[name]; known && !size.old {
			continue
		}
		if s.pending[string(fm.entryPath(name))] {
			continue
		}
		path := fm.selectedEntryPath(entry)
		s.pending[path] = true
		s.active++
		gen, visit, done := s.generation, s.visit, s.done
		go func() {
			done <- fmSize{gen, visit, name, path, readEntryBytes(entry, path)}
		}()
	}
}

func (fm *FileManager) takeSizes(result fmSize) {
	s := &fm.sizes
	for {
		if result.visit == s.visit {
			s.active--
		} else {
			s.left--
		}
		// A reload invalidates the answer, but keep the slot for this path
		// until the old call ends so one stuck link cannot use every slot.
		delete(s.pending, result.path)
		if result.generation == s.generation && fm.recordSize(result.name, entrySize{bytes: result.bytes}) {
			s.undrawn = true
		}
		select {
		case result = <-s.done:
		default:
			fm.scheduleSizes()
			switch {
			case !s.undrawn || !fm.hasTerminal:
			case s.active == 0:
				fm.render()
			case s.draw == nil:
				s.draw = time.After(sizeRenderInterval)
			}
			return
		}
	}
}

// Windows directory records already carry file sizes. Read those records
// in the listing worker so even the first summary has the total.
func listingSizes(dir string, entries []os.DirEntry) map[string]int64 {
	if runtime.GOOS != "windows" {
		return nil
	}
	sizes := make(map[string]int64)
	for _, e := range entries {
		if !e.IsDir() && e.Type()&fs.ModeSymlink == 0 {
			sizes[e.Name()] = readEntryBytes(e, filepath.Join(dir, e.Name()))
		}
	}
	return sizes
}
