//go:build linux || darwin

package main

import (
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/creack/pty"
	"golang.org/x/term"
)

// A garbled cursor report is consumed, the prompt moves to a fresh line, and
// one further request anchors there. Keys typed meanwhile stay queued in order.
func TestAnchorPromptRetriesAfterMalformedReportPTY(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil { t.Fatal(err) }
	defer master.Close()
	defer slave.Close()
	oldMode, err := term.MakeRaw(int(slave.Fd()))
	if err != nil { t.Fatal(err) }
	defer term.Restore(int(slave.Fd()), oldMode)
	oldStdin := os.Stdin
	os.Stdin = slave
	defer func() { os.Stdin = oldStdin }()

	done := make(chan error, 1)
	go func() {
		check := func(want string) error {
			buf := make([]byte, len(want))
			if _, err := io.ReadFull(master, buf); err != nil { return err }
			if string(buf) != want { return fmt.Errorf("PTY output %q, want %q", buf, want) }
			return nil
		}
		if err := check("\x1b[6n"); err != nil { done <- err; return }
		if _, err := io.WriteString(master, "k\x1b[7;R"); err != nil { done <- err; return }
		if err := check("\r\n\x1b[6n"); err != nil { done <- err; return }
		if _, err := io.WriteString(master, "\x1b[8;1R"); err != nil { done <- err; return }
		done <- nil
	}()

	state := TermState{stdInState: &StdinReaderState{array: make([]byte, 1)}, numRows: 24, numCols: 80}
	if err := state.anchorPrompt(slave); err != nil { t.Fatalf("anchor: %v", err) }
	if err := <-done; err != nil { t.Fatal(err) }
	if state.promptRow != 8 || state.commandRegion.OriginRow != 8 || state.commandRegion.OriginCol != 1 { t.Fatalf("anchor state: row %d region %+v", state.promptRow, state.commandRegion) }
	token, err := state.readInputToken()
	if err != nil || token != (AsciiToken{Char: 'k'}) { t.Fatalf("queued key: %v, %v", token, err) }
}
