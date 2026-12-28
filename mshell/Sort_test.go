package main

import "testing"

func TestVersionSort(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.20", "1.7", 1},
		{"1.7", "1.20", -1},
		{"1.20", "abc", -1},
		{"-1", "2", -1},
	} {
		if got := VersionSortComparer(tc.a, tc.b); got != tc.want {
			t.Errorf("%q and %q: got %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
