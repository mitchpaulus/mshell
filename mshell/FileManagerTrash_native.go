//go:build darwin || windows

package main

import (
	"context"
	"fmt"
	"os"
)

// The system's trash takes a path. It keeps that to restore the entry, so
// give it the real one. If another program replaces the entry after the
// look here, that one goes to the trash, where it can be restored too.
func fmTrash(ctx context.Context, path string, expected os.FileInfo) (fmOutcome, error) {
	if err := fmStartMutation(ctx); err != nil {
		return fmStayed, err
	}
	if !sameEntry(path, expected) {
		return fmStayed, errFmChanged
	}
	if err := TrashFile(path); err == nil {
		return fmMoved, nil
	} else if sameEntry(path, expected) {
		return fmStayed, err
	} else {
		return fmUnsure, fmt.Errorf("%w. Look for it at %s and in the trash", err, path)
	}
}

// The old entry of an overwrite. Its name in the trash is the random one.
func fmTrashOld(ctx context.Context, path, _ string, expected os.FileInfo) (fmOutcome, error) {
	return fmTrash(ctx, path, expected)
}
