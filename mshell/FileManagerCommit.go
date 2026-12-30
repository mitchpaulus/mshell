package main

import (
	"context"
	"errors"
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
	dst, err := fmLstat(d.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	same := d.parent != nil && os.SameFile(parent, d.parent) && sameEntry(src, source) &&
		(d.replace == nil || dst != nil && os.SameFile(dst, d.replace))
	action := decideCommit(ctx.Err() != nil, same, dst != nil, d.replace != nil)
	switch action {
	case fmStopCommit:
		return context.Canceled
	case fmWrongTarget:
		return errFmChanged
	case fmConflict:
		return &os.PathError{Op: "install", Path: d.path, Err: os.ErrExist}
	case fmCreate, fmReplace:
		if err := d.publish(dir, src, action == fmReplace); err != nil {
			return &os.LinkError{Op: "rename", Old: src, New: d.path, Err: err}
		}
		return nil
	default:
		panic("unknown commit decision")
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
