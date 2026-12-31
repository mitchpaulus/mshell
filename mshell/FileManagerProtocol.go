package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
)

// A cut belongs to one edit. A later cut at the same name is independent.
func retireCut(current, completed string) bool {
	return current == completed
}

// newCutIDs makes the IDs of a cut: a random part for the edit, a dot, and
// which entry has the path now (see fmEntryID). A path alone does not tell
// what was cut, since any program can give it to another entry before the
// cut is pasted, or between two tries.
func newCutIDs(ctx context.Context, paths []string) ([]string, error) {
	var nonce [16]byte
	rand.Read(nonce[:])
	edit := hex.EncodeToString(nonce[:])
	ids := make([]string, len(paths))
	var failed error
	for i, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ids[i] = edit
		entry, err := cutEntry(path)
		if err != nil {
			failed = err
			continue
		}
		ids[i] += "." + entry
	}
	return ids, failed
}

func cutEntry(path string) (string, error) {
	f, err := fmOpenEntry(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return fmEntryID(f)
}

func validCutID(id string) bool {
	edit, entry, _ := strings.Cut(id, ".")
	_, err := hex.DecodeString(edit)
	return err == nil && len(edit) == 32 && len(entry) <= 128 && strings.Trim(entry, "0123456789abcdef.") == ""
}

// checkCut returns nil if entry is the one that was cut. Only then may a
// paste move it.
func checkCut(id, entry string) error {
	_, cut, _ := strings.Cut(id, ".")
	if cut == "" {
		return errors.New("it is not known which entry was cut, as after a cut by an older msh. Cut it again")
	}
	if cut != entry {
		return errors.New("another entry has this name since the cut. Cut it again to move that one")
	}
	return nil
}

// fmBatchStep accounts for one entry of a paste. A cut leaves the clipboard
// unless its entry is known to have stayed. Otherwise the next paste could
// only say that another entry has that name. Only an entry that is known to have
// moved counts as pasted, also if it did so during Escape or left something
// behind. No later entry may start after a failure or cancellation.
func fmBatchStep(outcome fmOutcome, failed, cancelled bool) (retire, count, more bool) {
	count = outcome == fmMoved
	return outcome != fmStayed, count, count && !failed && !cancelled
}
