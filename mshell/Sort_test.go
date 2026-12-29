package main

import (
	"bytes"
	"cmp"
	"math/rand"
	"strings"
	"testing"
)

func TestVersionSort(t *testing.T) {
	cmp := VersionSortComparer("1.20", "1.7")

	if cmp != 1 {
		t.Errorf("Expected 1, got %d", cmp)
	}

	cmp = VersionSortComparer("1.7", "1.20")
	if cmp != -1 {
		t.Errorf("Expected -1, got %d", cmp)
	}

	cmp = VersionSortComparer("1.20", "abc")
	if cmp != -1 {
		t.Errorf("Expected -1, got %d", cmp)
	}

	cmp = VersionSortComparer("-1", "2")
	if cmp != -1 {
		t.Errorf("Expected -1, got %d", cmp)
	}
}

// The keys the file manager sorts by order names as VersionSortComparer
// orders them in lower case.
func TestVersionKeyOrder(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	parts := []string{"0", "1", "9", "00", "a", "B", "-", "/", ".", ":", " ", "é", "٣", "５", "\xff", "\x01", "K", "İ", "99999999999999999999", "z"}
	name := func() string {
		var s string
		for range r.Intn(6) {
			s += parts[r.Intn(len(parts))]
		}
		return s
	}
	for range 50_000 {
		a, b := name(), name()
		want := VersionSortComparer(strings.ToLower(a), strings.ToLower(b))
		if got := cmp.Compare(bytes.Compare(appendVersionKey(nil, a), appendVersionKey(nil, b)), 0); got != want {
			t.Fatalf("%q and %q: %d, want %d", a, b, got, want)
		}
	}
}
