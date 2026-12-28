package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestReadPromptLine(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "newline terminated", input: "hello\n", want: "hello"},
		{name: "crlf terminated", input: "hello\r\n", want: "hello"},
		{name: "eof without newline", input: "hello", want: "hello"},
		{name: "empty eof", input: "", want: "", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readPromptLine(strings.NewReader(tc.input))
			if (err != nil) != tc.wantErr {
				t.Fatalf("error mismatch: got %v wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("line mismatch: got %q want %q", got, tc.want)
			}
		})
	}
}

func TestReadPromptFromTTY(t *testing.T) {
	inputReader, inputWriter, err := os.Pipe()
	if err != nil { t.Fatal(err) }
	defer inputReader.Close()
	outputReader, outputWriter, err := os.Pipe()
	if err != nil { t.Fatal(err) }
	defer outputReader.Close()
	if _, err := inputWriter.WriteString("typed response\n"); err != nil { t.Fatal(err) }
	inputWriter.Close()

	originalOpenPromptTTY := openPromptTTYFunc
	defer func() { openPromptTTYFunc = originalOpenPromptTTY }()
	openPromptTTYFunc = func() (*promptTTYIO, error) { return nil, errors.New("no tty") }
	if _, err := readPromptFromTTY("Enter value: "); err == nil { t.Error("no error without a terminal") }

	openPromptTTYFunc = func() (*promptTTYIO, error) { return &promptTTYIO{input: inputReader, output: outputWriter}, nil }
	line, err := readPromptFromTTY("Enter value: ")
	if err != nil || line != "typed response" { t.Fatalf("line %q, error %v", line, err) }
	prompt, err := io.ReadAll(outputReader)
	if err != nil || string(prompt) != "Enter value: " { t.Fatalf("prompt %q, error %v", prompt, err) }
}

func TestStreamIsTerminal(t *testing.T) {
	if streamIsTerminal(&bytes.Buffer{}, os.Stdout) { t.Error("a buffer is reported as a terminal") }
	reader, writer, err := os.Pipe()
	if err != nil { t.Fatal(err) }
	defer reader.Close()
	defer writer.Close()
	if streamIsTerminal(reader, os.Stdin) || streamIsTerminal(writer, os.Stdout) { t.Error("a pipe is reported as a terminal") }
	if runtime.GOOS != "linux" { return }
	terminal, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil { t.Fatal(err) }
	defer terminal.Close()
	if !streamIsTerminal(terminal, os.Stdout) { t.Error("a PTY is not reported as a terminal") }
}

func TestPromptNewlineScreen(t *testing.T) {
	for _, columns := range []int{2, 4, 8, 80} {
		for _, startRow := range []int{1, 4} {
			for count := 0; count <= columns; count++ {
				t.Run(fmt.Sprintf("width%d/row%d/output%d", columns, startRow, count), func(t *testing.T) {
					screen := newCommandScreen(t, 5, columns)
					screen.row = startRow
					io.WriteString(screen, strings.Repeat("x", count))
					// Model the existing one-cell marker as ASCII so the screen's
					// Unicode width-probe safety checks don't forbid margin placement.
					sequence := strings.ReplaceAll(promptNewlineSequence(columns), "⏎", "%")
					io.WriteString(screen, sequence)
					wantRow, wantScrolls := startRow, 0
					if count > 0 {
						wantRow++
						if wantRow == 5 { wantRow--; wantScrolls++ }
						wantOutput := strings.Repeat("x", count)
						if count < columns { wantOutput += "%" }
						wantOutput += strings.Repeat(" ", columns-len(wantOutput))
						if got := screen.line(wantRow-1); got != wantOutput {
							t.Fatalf("output %q, want %q", got, wantOutput)
						}
					}
					if screen.row != wantRow || screen.col != 0 || screen.pending || screen.scrolls != wantScrolls {
						t.Fatalf("cursor (%d,%d), pending %v, scrolls %d; want (%d,0), no pending wrap, scrolls %d", screen.row, screen.col, screen.pending, screen.scrolls, wantRow, wantScrolls)
					}
					if got := screen.line(wantRow); got != strings.Repeat(" ", columns) {
						t.Fatalf("prompt line not cleared: %q", got)
					}
					if len(screen.replies) != 0 { t.Fatal("newline handling requested terminal input") }
					// A second prompt preparation at column one must not add a line.
					io.WriteString(screen, sequence)
					if screen.row != wantRow || screen.col != 0 || screen.pending || screen.scrolls != wantScrolls {
						t.Fatal("repeated preparation moved the prompt")
					}
				})
			}
		}
	}
}

func TestPromptNewlineUnusableWidth(t *testing.T) {
	for _, columns := range []int{-1, 0, 1, int(maxTerminalCoordinate)+1} {
		if got := promptNewlineSequence(columns); got != "\r\n" {
			t.Fatalf("width %d: got %q, want unconditional newline", columns, got)
		}
	}
}

func TestPromptLayoutWithoutCursorQuery(t *testing.T) {
	for _, columns := range []int{4, 8, 20} {
		for _, startRow := range []int{0, 2, 4} {
			for _, prompt := range []SourceText{"~ (0)> \n:: ", "/a/very/long/path (3)> \n:: ", "世/é (0)> \n:: ", "??? >", "abcd"} {
				t.Run(fmt.Sprintf("%dx5/row%d/%s", columns, startRow, prompt), func(t *testing.T) {
					screen := newCommandScreen(t, 5, columns)
					screen.row = startRow
					state := TermState{numRows: 5, numCols: columns, currentCommand: "abc", index: 3}
					state.widthCache.remember("世", 2)
					state.widthCache.remember("é", 1)
					read := func() (TerminalToken, error) { t.Fatal("known prompt requested input"); return nil, io.EOF }
					if err := state.paintPrompt(screen, read, prompt); err != nil { t.Fatal(err) }
					if len(screen.replies) != 0 || !state.commandRegion.RelativeOrigin || state.commandRegion.OriginRow != 0 {
						t.Fatal("prompt obtained an absolute row")
					}
					if screen.pending || int(state.commandRegion.OriginCol) != screen.col+1 {
						t.Fatalf("incorrect origin: region %+v, screen column %d", state.commandRegion, screen.col)
					}
					if state.numPromptLines != screen.row+screen.scrolls-startRow+1 {
						t.Fatalf("prompt height %d does not match rendered rows", state.numPromptLines)
					}
					if state.currentCommand != "abc" || state.index != 3 { t.Fatal("prompt changed editor text") }
					// Repainting and scrolling work without an absolute origin.
					for _, command := range []SourceText{"abc", SourceText(strings.Repeat("x", columns*6)), "a"} {
						state.currentCommand, state.index = command, ByteOffset(len(command))
						ready, err := state.refreshCommandDisplay(screen, read, &state.commandRegion)
						if !ready || err != nil { t.Fatalf("repaint: ready %v, error %v", ready, err) }
						view := commandViewportFor(state.displayLayout, state.commandRegion)
						if screen.col != int(view.CursorCol) || screen.pending { t.Fatal("repaint misplaced cursor") }
					}
				})
			}
		}
	}
}

func TestPromptMeasuresUnknownWidths(t *testing.T) {
	for _, startRow := range []int{0, 4} {
		screen := newCommandScreen(t, 5, 20)
		screen.row = startRow
		state := TermState{numRows: 5, numCols: 20}
		if err := state.paintPrompt(screen, screen.read, "~/世 (0)> \n:: "); err != nil { t.Fatal(err) }
		if state.widthCache.Entries["世"] != 2 || state.widthBatch.RepliesReceived != 1 {
			t.Fatal("prompt did not use the width measurement pipeline")
		}
		if state.commandRegion.RelativeOrigin || int(state.commandRegion.OriginRow) != screen.row+1 || state.commandRegion.OriginCol != 4 {
			t.Fatalf("measured prompt origin does not match screen: %+v", state.commandRegion)
		}
		// A later command can use the measured width without another query.
		state.currentCommand, state.index = "世", ByteOffset(len("世"))
		read := func() (TerminalToken, error) { t.Fatal("cached command requested input"); return nil, io.EOF }
		if ready, err := state.refreshCommandDisplay(screen, read, &state.commandRegion); !ready || err != nil { t.Fatalf("repaint: %v", err) }
		if screen.col != 5 { t.Fatalf("command cursor column %d, want 5", screen.col) }
	}
}

func TestCommandMeasuresAfterRelativePrompt(t *testing.T) {
	for _, startRow := range []int{0, 4} {
		screen := newCommandScreen(t, 5, 20)
		screen.row = startRow
		state := TermState{numRows: 5, numCols: 20}
		if err := state.paintPrompt(screen, screen.read, "~ (0)> \n:: "); err != nil { t.Fatal(err) }
		// Grow the command before the first probe so scratch is relative to a
		// multi-row region, including when growth has already scrolled it.
		state.currentCommand = SourceText(strings.Repeat("a", 30))
		state.index = state.commandEnd()
		if ready, err := state.refreshCommandDisplay(screen, screen.read, &state.commandRegion); !ready || err != nil { t.Fatalf("ASCII repaint: %v", err) }
		state.currentCommand += "世é"
		state.index = state.commandEnd()
		keySent := false
		read := func() (TerminalToken, error) {
			if !keySent { keySent = true; return AsciiToken{Char: 'k'}, nil }
			return screen.read()
		}
		if ready, err := state.refreshCommandDisplay(screen, read, &state.commandRegion); ready || err != nil { t.Fatalf("queued frame: ready %v, error %v", ready, err) }
		if state.commandRegion.RelativeOrigin || int(state.commandRegion.OriginRow) != screen.row+1 || state.widthCache.Entries["世"] != 2 || state.widthCache.Entries["é"] != 1 {
			t.Fatalf("relative probe did not learn screen geometry and widths: %+v", state.commandRegion)
		}
		if token, err := state.readInputToken(); err != nil || token != (AsciiToken{Char: 'k'}) { t.Fatalf("queued key: %v, %v", token, err) }
		if ready, err := state.refreshCommandDisplay(screen, screen.read, &state.commandRegion); !ready || err != nil { t.Fatalf("measured repaint: %v", err) }
		if int(state.commandRegion.OriginRow)+int(state.commandRegion.CursorRow) != screen.row+1 { t.Fatal("cursor row lost after measuring") }
	}
}

func TestPromptUnknownWidthOnOneRow(t *testing.T) {
	screen := newCommandScreen(t, 1, 20)
	state := TermState{numRows: 1, numCols: 20}
	read := func() (TerminalToken, error) { t.Fatal("one-row prompt attempted a probe"); return nil, io.EOF }
	if err := state.paintPrompt(screen, read, "世\n:: "); err != nil { t.Fatal(err) }
	if !state.commandRegion.RelativeOrigin || screen.col != 3 || screen.line(0) != "::                  " { t.Fatal("one-row prompt misplaced") }
}

// A resize never prints another prompt. The same prompt is redrawn in place
// after moving up to its first row and clearing from there down.
func TestResizeRedrawsPromptInPlace(t *testing.T) {
	read := func() (TerminalToken, error) { t.Fatal("unexpected read"); return nil, io.EOF }
	prompt := SourceText("~ (0)> \n:: ")

	// The reported case: a new pane shrinks from its parent's size before the
	// first key. Earlier output above the prompt must survive.
	screen := newCommandScreen(t, 5, 312)
	screen.Write([]byte("earlier output\r\n"))
	state := &TermState{numRows: 5, numCols: 312, resizeReflow: true}
	if err := state.paintPrompt(screen, read, prompt); err != nil { t.Fatal(err) }
	state.currentCommand, state.index = "a", 1
	narrow := newCommandScreen(t, 5, 155)
	for row := 0; row < 3; row++ { copy(narrow.cells[row], screen.cells[row][:155]) }
	narrow.row, narrow.col = screen.row, screen.col
	if err := state.redrawPromptAfterResize(narrow, read, 155, 5); err != nil { t.Fatal(err) }
	if ready, err := state.refreshCommandDisplay(narrow, read, &state.commandRegion); !ready || err != nil { t.Fatalf("repaint: %v", err) }
	want := []string{"earlier output", "~ (0)>", ":: a", "", ""}
	for row, text := range want {
		if got := strings.TrimRight(narrow.line(row), " "); got != text { t.Fatalf("row %d after resize: %q, want %q", row, got, text) }
	}
	if narrow.row != 2 || narrow.col != 4 || state.commandRegion.Columns != 155 { t.Fatalf("cursor %d,%d region %+v", narrow.row, narrow.col, state.commandRegion) }

	// A path wider than the terminal autowrapped, and the two models count
	// the rows above the cursor differently after the width changes.
	long := SourceText("/" + strings.Repeat("d", 50) + " (0)> \n:: ")
	screen = newCommandScreen(t, 6, 40)
	state = &TermState{numRows: 6, numCols: 40, resizeReflow: true}
	if err := state.paintPrompt(screen, read, long); err != nil { t.Fatal(err) }
	if state.numPromptLines != 3 { t.Fatalf("long prompt rows: %d", state.numPromptLines) }
	if up := state.rowsToPromptTop(80); up != 1 { t.Fatalf("reflow model rows above cursor: %d", up) }
	state.resizeReflow = false
	if up := state.rowsToPromptTop(80); up != 2 { t.Fatalf("no-reflow model rows above cursor: %d", up) }
}
