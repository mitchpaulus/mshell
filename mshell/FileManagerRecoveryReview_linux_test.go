package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestReviewRecoveryPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_DATA_HOME", root)
	dir := filepath.Join(root, "original")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dst := fmTestFile(t, dir, "report", "original")
	var kept []string
	d := fmDestination{path: dst, parent: fmTestInfo(t, dir), replace: fmTestInfo(t, dst), kept: &kept}
	ctx := &fmMutationContext{Context: context.Background(), publishing: func(p *fmPublication) {
		p.trash = fmTrashOld
		p.before = func(step string) error {
			if step == "trashS" {
				if err := os.Rename(dir, dir+".renamed"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			return nil
		}
	}}
	err := d.stage(ctx, 0600, func(f *os.File) error {
		_, e := io.WriteString(f, "copy")
		return e
	})
	t.Log(err, kept)
	for _, path := range kept {
		if _, e := os.Lstat(path); os.IsNotExist(e) && fileText(t, dir+".renamed", filepath.Base(path)) == "original" {
			t.Fatal("recovery path does not exist")
		}
	}
}
