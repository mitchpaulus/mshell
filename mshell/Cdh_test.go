package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCdhSelectionToIndex(t *testing.T) {
	tests := []struct {
		name      string
		selection string
		maxIndex  int
		want      int
		ok        bool
	}{
		{name: "number", selection: "2", maxIndex: 3, want: 2, ok: true},
		{name: "lower letter", selection: "a", maxIndex: 3, want: 1, ok: true},
		{name: "upper letter", selection: "B", maxIndex: 3, want: 2, ok: true},
		{name: "out of range number", selection: "4", maxIndex: 3, ok: false},
		{name: "out of range letter", selection: "d", maxIndex: 3, ok: false},
		{name: "empty", selection: "", maxIndex: 3, ok: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cdhSelectionToIndex(tc.selection, tc.maxIndex)
			if ok != tc.ok {
				t.Fatalf("ok mismatch: got %v want %v", ok, tc.ok)
			}
			if got != tc.want {
				t.Fatalf("index mismatch: got %d want %d", got, tc.want)
			}
		})
	}
}

func TestAddPreviousDirectoryDedupesAndMovesToEnd(t *testing.T) {
	state := &EvalState{PreviousDirectories: []string{"/a", "/b", "/c"}}
	state.AddPreviousDirectory("/b")

	got := strings.Join(state.PreviousDirectories, ",")
	want := "/a,/c,/b"
	if got != want {
		t.Fatalf("history mismatch: got %s want %s", got, want)
	}
}

// cdhTestDirs makes the directories current, dir1 and dir2, and changes to
// current for the test.
func cdhTestDirs(t *testing.T) (current, dir1, dir2 string) {
	t.Helper()
	base := t.TempDir()
	current, dir1, dir2 = filepath.Join(base, "current"), filepath.Join(base, "dir1"), filepath.Join(base, "dir2")
	for _, d := range []string{current, dir1, dir2} {
		if err := os.Mkdir(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(current)
	return current, dir1, dir2
}

func expectCwd(t *testing.T, want string) {
	t.Helper()
	if got, err := os.Getwd(); err != nil || got != want {
		t.Fatalf("cwd: got %s, %v, want %s", got, err, want)
	}
}

func TestRunCdh(t *testing.T) {
	current, dir1, dir2 := cdhTestDirs(t)
	run := func(input string) string {
		t.Helper()
		state := &EvalState{PreviousDirectories: []string{dir1, current, dir2}}
		var output bytes.Buffer
		result, err := state.RunCdh(ExecuteContext{StandardInput: strings.NewReader(input), StandardOutput: &output})
		if err != nil || !result.Success {
			t.Fatalf("RunCdh on %q: success %v, error %v", input, result.Success, err)
		}
		return output.String()
	}

	run("\x03")
	expectCwd(t, current)

	// The newest directory is the first choice, and the current one is none.
	menu := run("a\n")
	expectCwd(t, dir2)
	if !strings.Contains(menu, " b  2)  "+dir1) || !strings.Contains(menu, " a  1)  "+dir2) || strings.Contains(menu, current) {
		t.Fatalf("menu: %q", menu)
	}
}

func TestRunCdp(t *testing.T) {
	current, dir1, dir2 := cdhTestDirs(t)
	for _, tc := range []struct {
		previous []string
		want     string
	}{
		{nil, current},
		{[]string{dir1, dir2}, dir2},
	} {
		state := &EvalState{PreviousDirectories: tc.previous}
		if result, err := state.RunCdp(); err != nil || !result.Success {
			t.Fatalf("RunCdp with %v: success %v, error %v", tc.previous, result.Success, err)
		}
		expectCwd(t, tc.want)
	}
}
