package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"context"
	"time"
)

func fmTrash(ctx context.Context, absPath string, expected os.FileInfo) error {
	// Determine trash directory per FreeDesktop.org Trash spec
	trashDir := os.Getenv("XDG_DATA_HOME")
	if trashDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		trashDir = filepath.Join(home, ".local", "share")
	}
	trashDir = filepath.Join(trashDir, "Trash")

	filesDir := filepath.Join(trashDir, "files")
	infoDir := filepath.Join(trashDir, "info")

	if err := os.MkdirAll(filesDir, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(infoDir, 0700); err != nil {
		return err
	}

	baseName := filepath.Base(absPath)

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
			return err
		}
		ext := filepath.Ext(baseName)
		stem := baseName[:len(baseName)-len(ext)]
		trashName = fmt.Sprintf("%s.%d%s", stem, i, ext)
	}

	// Write .trashinfo content
	encodedPath := encodeTrashPath(absPath)

	deletionDate := time.Now().Format("2006-01-02T15:04:05")
	content := fmt.Sprintf("[Trash Info]\nPath=%s\nDeletionDate=%s\n", encodedPath, deletionDate)
	_, err := infoFile.WriteString(content)
	if closeErr := infoFile.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		var parent os.FileInfo
		parent, err = fmStat(filesDir)
		if err == nil {
			// Capture and verify before publication. Never copy and then
			// recursively remove a public path on another filesystem.
			dest := fmDestination{path: filepath.Join(filesDir, trashName), parent: parent}
			err = dest.install(ctx, absPath, expected)
		}
	}
	if err != nil {
		os.Remove(infoFile.Name())
	}
	return err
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
