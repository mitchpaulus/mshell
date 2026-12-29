package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// Stat calls are independent of both directory reads and previews. A link
// to a dead mount must not stop either of those, or hold up the other rows.
type fmSizes struct {
	generation uint64
	pending    map[string]bool
	active     int
	done       chan fmSize
}

type fmSize struct {
	generation uint64
	path       string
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

func (fm *FileManager) recordSize(path string, size int64) {
	fm.entrySizes[path] = size
	fm.knownSizes++
	if size > 0 {
		fm.totalFileSize += size
	}
}

const maxSizeReads = 8

func (fm *FileManager) scheduleSizes() {
	if fm.showingWindowsVolumes || fm.mode == fmModeHelp {
		return
	}
	s := &fm.sizes
	if s.done == nil {
		s.done = make(chan fmSize, maxSizeReads)
		s.pending = make(map[string]bool)
	}
	end := min(len(fm.entries), fm.offset+fm.visibleRows())
	for i := fm.offset; i < end && s.active < maxSizeReads; i++ {
		entry := fm.entries[i]
		if entry.IsDir() {
			continue
		}
		path := fm.selectedEntryPath(entry)
		if _, known := fm.entrySizes[path]; known || s.pending[path] {
			continue
		}
		s.pending[path] = true
		s.active++
		gen, done := s.generation, s.done
		go func() {
			done <- fmSize{gen, path, readEntryBytes(entry, path)}
		}()
	}
}

func (fm *FileManager) takeSizes(result fmSize) {
	s := &fm.sizes
	changed := false
	for {
		s.active--
		// A reload invalidates the answer, but keep the slot for this path
		// until the old call ends so one stuck link cannot use every slot.
		delete(s.pending, result.path)
		if result.generation == s.generation {
			fm.recordSize(result.path, result.bytes)
			changed = true
		}
		select {
		case result = <-s.done:
		default:
			fm.scheduleSizes()
			if changed && fm.hasTerminal {
				fm.render()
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
			path := filepath.Join(dir, e.Name())
			sizes[path] = readEntryBytes(e, path)
		}
	}
	return sizes
}
