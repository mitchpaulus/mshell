//go:build darwin || windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// The native trash service takes a path. Hand it only a captured entry
// whose identity has been checked, keeping its original base name.
func fmTrash(ctx context.Context, path string, expected os.FileInfo) error {
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".fm-trash-*")
	if err != nil {
		return err
	}
	info, err := fmLstat(tmp)
	if err != nil || !info.IsDir() {
		return errFmChanged
	}
	defer func() {
		if sameEntry(tmp, info) {
			os.Remove(tmp)
		}
	}()
	parent, err := fmStat(filepath.Dir(path))
	if err != nil {
		return err
	}
	dest := fmDestination{path: filepath.Join(tmp, filepath.Base(path)), parent: info}
	if err := dest.install(ctx, path, expected); err != nil {
		return err
	}
	if err = ctx.Err(); err == nil {
		err = TrashFile(dest.path)
	}
	if err != nil {
		original := fmDestination{path: path, parent: parent}
		if restore := original.install(context.Background(), dest.path, expected); restore != nil {
			return fmt.Errorf("recovery file at %s (restore failed: %w, trash: %v)", dest.path, restore, err)
		}
	}
	return err
}
