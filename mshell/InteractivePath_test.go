package main

import (
	"os"
	"runtime"
	"testing"
)

func TestInteractiveExecutablePath(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("my tool.exe", nil, 0755); err != nil { t.Fatal(err) }
	if err := os.Mkdir("dir.exe", 0755); err != nil { t.Fatal(err) }
	state := TermState{}
	state.context.Pbm = NewPathBinManager()
	for _, tc := range []struct {
		typ TokenType
		word string
		want bool
	}{
		{PATH, "`./my tool.exe`", true},
		{PATH, "`my tool.exe`", false},
		{PATH, "`./dir.exe`", false},
		{PATH, "`./missing.exe`", false},
		{PATH, "`.\\my tool.exe`", runtime.GOOS == "windows"},
		{UNFINISHEDPATH, "`./my tool.exe", false},
		{STRING, "\"./my tool.exe\"", false},
		{LITERAL, "./dir.exe", false},
	} {
		if got := state.isSimpleCliCommand(tc.typ, tc.word); got != tc.want {
			t.Errorf("%s classified as command = %v, want %v", tc.word, got, tc.want)
		}
	}

	const word = "`./my tool.exe`"
	const line = "  " + word + " arg"
	spans := state.commandStyleSpansInto(nil, line)
	if len(spans) == 0 || spans[0] != (styleSpan{Start: 2, End: ByteOffset(2+len(word)), SGR: "\033[4;34m"}) {
		t.Fatalf("command styles: %+v", spans)
	}
	site, ok := findAbbrSite(&state.lineTokens, line, ByteOffset(len(line)-3), ByteOffset(len(line)), state.isSimpleCliCommand)
	if !ok || !site.HasCommand || site.Command != "./my tool.exe" {
		t.Fatalf("argument site: %+v", site)
	}

	if runtime.GOOS == "windows" {
		if err := os.WriteFile("notes.txt", nil, 0755); err != nil { t.Fatal(err) }
		if state.isSimpleCliCommand(PATH, "`./notes.txt`") { t.Fatal("accepted unsupported extension") }
		return
	}
	if err := os.Symlink("my tool.exe", "link"); err != nil { t.Fatal(err) }
	if !state.isSimpleCliCommand(PATH, "`./link`") || !state.isSimpleCliCommand(LITERAL, "./link") {
		t.Fatal("executable symlink should run quoted or bare")
	}
	if err := os.Chmod("my tool.exe", 0644); err != nil { t.Fatal(err) }
	if state.isSimpleCliCommand(PATH, word) || state.isSimpleCliCommand(PATH, "`./link`") {
		t.Fatal("path still classified as executable after chmod")
	}
}
