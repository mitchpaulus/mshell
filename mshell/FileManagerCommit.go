package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The only decisions that can publish a staged file or move an entry.
// formal-ver/file-manager checks every input to this function.
type fmDecision uint8

const (
	fmStopCommit fmDecision = iota
	fmWrongTarget
	fmConflict
	fmCreate
	fmReplace
)

func decideCommit(cancelled, sameTarget, exists, authorized bool) fmDecision {
	switch {
	case cancelled:
		return fmStopCommit
	case !sameTarget:
		return fmWrongTarget
	case !exists:
		return fmCreate
	case !authorized:
		return fmConflict
	default:
		return fmReplace
	}
}

var errFmChanged = errors.New("entry or directory changed, try again")

// A stat result alone can compare equal to a later, unrelated entry
// after unlink. Hold the handle from the first observation through use.
type fmPins []*os.File

func (pins *fmPins) entry(path string) (os.FileInfo, error) {
	f, err := fmOpenEntry(path)
	if err != nil {
		return nil, err
	}
	*pins = append(*pins, f)
	return f.Stat()
}

func (pins *fmPins) close() {
	for _, f := range *pins {
		f.Close()
	}
	*pins = nil
}

// A nil replace means no permission to overwrite, including when the user
// chose a version number. Any permission belongs to one particular entry.
type fmDestination struct {
	path    string
	parent  os.FileInfo
	replace os.FileInfo
}

func sameEntry(path string, expected os.FileInfo) bool {
	actual, err := fmLstat(path)
	return err == nil && expected != nil && os.SameFile(actual, expected)
}

func (d fmDestination) checkParent() error {
	info, err := fmStat(filepath.Dir(d.path))
	if err != nil {
		return err
	}
	if d.parent == nil || !os.SameFile(info, d.parent) {
		return errFmChanged
	}
	return nil
}

// The last cancellation check is the boundary after which the OS call
// may complete. In particular, absence observed here is never permission
// to use a replacing rename.
func (d fmDestination) install(ctx interface{ Err() error }, src string, source os.FileInfo) error {
	dir, err := os.OpenFile(filepath.Dir(d.path), fmDirectoryFlags, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	parent, err := dir.Stat()
	if err != nil {
		return err
	}
	// Hold both identities until the entries taken from the public
	// names have been checked. An unlink cannot then free either ID
	// for reuse between the check and the move.
	from, err := os.OpenFile(filepath.Dir(src), fmDirectoryFlags, 0)
	if err != nil {
		return err
	}
	defer from.Close()
	incoming, err := fmOpenEntry(src)
	if err != nil {
		return err
	}
	defer incoming.Close()
	actual, err := incoming.Stat()
	if err != nil {
		return err
	}
	var dst os.FileInfo
	var pin *os.File
	if d.replace != nil {
		pin, err = fmOpenEntry(d.path)
		if err == nil {
			defer pin.Close()
			dst, err = pin.Stat()
		}
	} else {
		dst, err = fmLstat(d.path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	same := d.parent != nil && os.SameFile(parent, d.parent) && source != nil && os.SameFile(actual, source) &&
		(d.replace == nil || dst != nil && os.SameFile(dst, d.replace))
	action := decideCommit(ctx.Err() != nil, same, dst != nil, d.replace != nil)
	switch action {
	case fmStopCommit:
		return context.Canceled
	case fmWrongTarget:
		return errFmChanged
	case fmConflict:
		return &os.PathError{Op: "install", Path: d.path, Err: os.ErrExist}
	case fmCreate:
		return d.publish(ctx, from, dir, nil, src, source)
	case fmReplace:
		if os.SameFile(source, dst) {
			return errors.New("source and destination are the same file. Choose a numbered name")
		}
		if dst.IsDir() || source.IsDir() {
			return errors.New("cannot replace a directory or replace a file with a directory. Choose a numbered name")
		}
		return d.publish(ctx, from, dir, pin, src, source)
	default:
		panic("unknown commit decision")
	}
}

// The incoming entry is in place even if removing the backup failed.
// A completed cut must still leave the clipboard.
type fmBackupLeft struct{ path string }

func (e *fmBackupLeft) Error() string {
	return "installed new entry. Previous entry left at " + e.path
}

// Tests can sample the real filesystem after every attempted action.
type fmCommitObserver interface {
	observed(fmCommitStep, string, error)
}

// Rename cannot condition the move on the identity at either name.
// Capture each entry privately and verify the entry actually moved.
// Publish only from there. Never replace a new arrival during recovery.
func (d fmDestination) publish(ctx interface{ Err() error }, from, dir, pin *os.File, src string, source os.FileInfo) error {
	tmp, err := os.MkdirTemp(filepath.Dir(d.path), ".fm-backup-*")
	if err != nil {
		return err
	}
	info, err := fmLstat(tmp)
	if err != nil || !info.IsDir() {
		return errFmChanged
	}
	defer func() {
		if sameEntry(tmp, info) {
			os.Remove(tmp) // only if empty, never remove a recovery copy
		}
	}()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer root.Close()
	backup, err := root.Open(".")
	if err != nil {
		return err
	}
	defer backup.Close()
	if actual, err := backup.Stat(); err != nil || !os.SameFile(actual, info) {
		return errFmChanged
	}
	if err := d.checkParent(); err != nil {
		return err
	}
	saved, incoming := filepath.Join(tmp, "original"), filepath.Join(tmp, "incoming")
	matches := func(path string, want os.FileInfo) bool {
		info, err := root.Lstat(filepath.Base(path))
		return err == nil && os.SameFile(info, want)
	}
	// Keep a recovery record beside any entries that could not be put
	// back. Never truncate an existing file or hide the original error.
	record := func(cause error) error {
		file, err := root.OpenFile("RECOVERY.txt", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, err = fmt.Fprintf(file, "Source %q\nDestination %q\n%v\n", src, d.path, cause)
			if err == nil {
				err = file.Sync()
			}
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			return fmt.Errorf("%w (cannot write recovery record: %v)", cause, err)
		}
		return cause
	}
	replace := pin != nil
	var cause error
	var recovery bool
	observer, _ := ctx.(fmCommitObserver)
	if job, ok := ctx.(*fmMutationContext); ok {
		job.started.Store(true)
		if err := job.Err(); err != nil {
			return err
		}
		observer = job.observer
	}
	for step := fmStart; ; {
		var actionErr error
		switch step {
		case fmStart:
		case fmSave:
			if err := fmMoveExclusive(dir, d.path, backup, saved); err != nil {
				actionErr = &os.LinkError{Op: "save", Old: d.path, New: saved, Err: err}
			}
		case fmCheckSaved:
			if !matches(saved, d.replace) {
				actionErr = errFmChanged
			} else {
				actionErr = ctx.Err()
			}
		case fmCapture:
			if err := fmMoveExclusive(from, src, backup, incoming); err != nil {
				actionErr = &os.LinkError{Op: "capture", Old: src, New: incoming, Err: err}
			}
		case fmCheckIncoming:
			if !matches(incoming, source) {
				actionErr = errFmChanged
			} else if err := d.checkParent(); err != nil {
				actionErr = err
			} else {
				actionErr = ctx.Err()
			}
		case fmPublish:
			if err := fmMoveExclusive(backup, incoming, dir, d.path); err != nil {
				actionErr = &os.LinkError{Op: "rename", Old: src, New: d.path, Err: err}
			}
		case fmRestoreSource, fmRestoreDestination:
			path, parent, name := incoming, from, src
			if step == fmRestoreDestination {
				path, parent, name = saved, dir, d.path
			}
			if err := fmMoveExclusive(backup, path, parent, name); err != nil {
				recovery = true
				actionErr = fmt.Errorf("recovery file at %s (restore failed: %w, original error: %v)", path, err, cause)
			}
		case fmCleanup:
			pin.Close()
			if !matches(saved, d.replace) || root.Remove("original") != nil {
				recovery = true
				actionErr = &fmBackupLeft{saved}
			}
		case fmInstalled, fmRejected:
			if recovery {
				return record(cause)
			}
			return cause
		}
		if observer != nil {
			observer.observed(step, tmp, actionErr)
		}
		if actionErr != nil {
			cause = actionErr
		}
		step = step.next(replace, actionErr == nil)
	}
}

// Never truncate the old file while preparing its replacement. Clean up
// only our own temporary entry, even if the directory was replaced.
func (d fmDestination) stage(ctx interface{ Err() error }, mode os.FileMode, write func(*os.File) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.checkParent(); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(d.path), ".fm-copy-*")
	if err != nil {
		return err
	}
	info, err := out.Stat()
	if err != nil {
		out.Close()
		os.Remove(out.Name())
		return err
	}
	if err = write(out); err == nil {
		err = out.Chmod(mode.Perm())
	}
	// Keep the staged ID live through the close (which can still report
	// a write failure) and the subsequent exclusive capture.
	var pins fmPins
	defer pins.close()
	if err == nil {
		var staged os.FileInfo
		staged, err = pins.entry(out.Name())
		if err == nil && !os.SameFile(staged, info) {
			err = errFmChanged
		}
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = d.install(ctx, out.Name(), info)
	}
	if err != nil && sameEntry(out.Name(), info) {
		os.Remove(out.Name())
	}
	return err
}
