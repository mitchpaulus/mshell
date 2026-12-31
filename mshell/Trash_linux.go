package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// fmTrash moves an entry to a trash of the FreeDesktop.org Trash spec. That is
// always one on the same file system, so nothing is copied and then deleted.
func fmTrash(ctx context.Context, absPath string, expected os.FileInfo) (fmOutcome, error) {
	return fmTrashOld(ctx, absPath, absPath, expected)
}

// fmTrashOld moves the entry at absPath to the trash, to be restored to
// original, which is on the same file system.
func fmTrashOld(ctx context.Context, absPath, original string, expected os.FileInfo) (fmOutcome, error) {
	dir, err := os.OpenFile(filepath.Dir(original), fmDirectoryFlags, 0)
	if err != nil {
		return fmStayed, err
	}
	defer dir.Close()
	outcome, err := trashAnywhere(ctx, absPath, original, expected)
	if outcome != fmMoved || err != nil {
		return outcome, err
	}
	// The trash has the path from before the entry moved.
	parent, err := dir.Stat()
	if err != nil || !sameDirectory(filepath.Dir(original), parent) {
		return outcome, fmt.Errorf("it is in the trash, but its directory was moved at the same moment, so check where it belongs before you restore it to %s", original)
	}
	return outcome, nil
}

// trashAnywhere uses the trash of the home directory, or else that of the file
// system of the entry.
func trashAnywhere(ctx context.Context, absPath, original string, expected os.FileInfo) (fmOutcome, error) {
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return fmStayed, err
		}
		home = filepath.Join(dir, ".local", "share")
	}
	outcome, err := trashInto(ctx, filepath.Join(home, "Trash"), absPath, original, original, expected)
	if outcome != fmStayed || !errors.Is(err, unix.EXDEV) {
		return outcome, err
	}
	// Only the kernel knows whether a rename between two directories works.
	parent, err := filepath.EvalSymlinks(filepath.Dir(absPath))
	if err != nil {
		return fmStayed, err
	}
	top := fmTopDir(parent)
	trash, err := topTrash(top, os.Getuid())
	if err != nil {
		return fmStayed, fmt.Errorf("no trash can be made on the file system at %s: %w", top, err)
	}
	// The drive can be mounted elsewhere when the entry is restored.
	dir, err := filepath.EvalSymlinks(filepath.Dir(original))
	if err != nil {
		return fmStayed, err
	}
	relative, err := filepath.Rel(top, filepath.Join(dir, filepath.Base(original)))
	if err != nil {
		return fmStayed, err
	}
	return trashInto(ctx, trash, absPath, original, relative, expected)
}

// fmTopDir returns the directory where the file system of dir is mounted.
// Two mounts can be of one device, so compare the mounts if possible.
func fmTopDir(dir string) string {
	mount := func(path string) (uint64, uint64) {
		var s unix.Statx_t
		if unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_MNT_ID, &s) == nil && s.Mask&unix.STATX_MNT_ID != 0 {
			return s.Mnt_id, 0
		}
		var old unix.Stat_t
		unix.Stat(path, &old)
		return 0, uint64(old.Dev)
	}
	id, device := mount(dir)
	for {
		parent := filepath.Dir(dir)
		if i, d := mount(parent); parent == dir || i != id || d != device {
			return dir
		}
		dir = parent
	}
}

// topTrash returns the user's trash at the top of a file system: the one in
// .Trash if an administrator made that, or else one of the user's own.
func topTrash(top string, uid int) (string, error) {
	own := func(path string) error {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || !info.IsDir() || int(stat.Uid) != uid {
			return fmt.Errorf("%s is not a directory of yours", path)
		}
		return nil
	}
	shared := filepath.Join(top, ".Trash")
	if info, err := os.Lstat(shared); err == nil && info.IsDir() && info.Mode()&os.ModeSticky != 0 {
		path := filepath.Join(shared, strconv.Itoa(uid))
		if own(path) == nil {
			return path, nil
		}
	}
	path := filepath.Join(top, ".Trash-"+strconv.Itoa(uid))
	return path, own(path)
}

// trashInto moves an entry to the trash in trashDir. original is the path
// to restore it to, and restore is how the trash writes that.
func trashInto(ctx context.Context, trashDir, absPath, original, restore string, expected os.FileInfo) (fmOutcome, error) {
	filesDir := filepath.Join(trashDir, "files")
	infoDir := filepath.Join(trashDir, "info")

	if err := os.MkdirAll(filesDir, 0700); err != nil {
		return fmStayed, err
	}
	if err := os.MkdirAll(infoDir, 0700); err != nil {
		return fmStayed, err
	}

	baseName := filepath.Base(original)

	// Find a unique trash name using O_CREATE|O_EXCL for atomicity
	trashName := baseName
	var infoFile *os.File
	for i := 2; ; i++ {
		infoPath := filepath.Join(infoDir, trashName+".trashinfo")
		f, err := os.OpenFile(infoPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			infoFile = f
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return fmStayed, err
		}
		ext := filepath.Ext(baseName)
		stem := baseName[:len(baseName)-len(ext)]
		trashName = fmt.Sprintf("%s.%d%s", stem, i, ext)
	}

	// Write .trashinfo content
	encodedPath := encodeTrashPath(restore)

	deletionDate := time.Now().Format("2006-01-02T15:04:05")
	content := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", encodedPath, deletionDate)
	_, err := infoFile.WriteString(content)
	if closeErr := infoFile.Close(); err == nil {
		err = closeErr
	}
	outcome := fmStayed
	if err == nil {
		var parent os.FileInfo
		parent, err = fmStat(filesDir)
		if err == nil {
			dest := fmDestination{path: filepath.Join(filesDir, trashName), parent: parent}
			outcome, err = dest.install(ctx, absPath, expected)
		}
	}
	// Without this an entry in the trash cannot be restored.
	if err != nil && outcome == fmStayed {
		os.Remove(infoFile.Name())
	}
	return outcome, err
}

// encodeTrashPath percent-encodes a path per the FreeDesktop trash spec.
// Slashes are preserved; other non-unreserved characters are encoded.
func encodeTrashPath(path string) string {
	var buf []byte
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c == '/' ||
			(c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			buf = append(buf, c)
		} else {
			buf = append(buf, fmt.Sprintf("%%%02X", c)...)
		}
	}
	return string(buf)
}
