//go:build darwin || windows

package main

import (
	"context"
	"os"
)

// The system's trash takes a path. It keeps that to restore the entry, so
// give it the real one. If another program replaces the entry after the
// look here, that one goes to the trash, where it can be restored too.
func fmTrash(ctx context.Context, path string, expected os.FileInfo) error {
	if err := fmStartMutation(ctx); err != nil {
		return err
	}
	if !sameEntry(path, expected) {
		return errFmChanged
	}
	return TrashFile(path)
}

// The old entry of an overwrite. Its name in the trash is the random one.
func fmTrashOld(ctx context.Context, path, _ string, expected os.FileInfo) error {
	return fmTrash(ctx, path, expected)
}
