package main

import (
	"unicode/utf16"
	"unicode/utf8"
)

// The Windows console gives input as records: keys, and changes of the
// window's size among others. An ordinary read gives only the characters of
// the keys and drops the rest, so the file manager reads the records. This
// file holds the part that needs no Windows, so its tests run anywhere.

// consoleInputRecord is INPUT_RECORD with its KEY_EVENT_RECORD part. Other
// event types use the same 20 bytes differently.
type consoleInputRecord struct {
	eventType       uint16
	_               uint16
	keyDown         int32
	repeatCount     uint16
	virtualKeyCode  uint16
	virtualScanCode uint16
	unicodeChar     uint16
	controlKeyState uint32
}

const (
	consoleKeyEvent    = 0x0001 // KEY_EVENT
	consoleResizeEvent = 0x0004 // WINDOW_BUFFER_SIZE_EVENT
	consoleKeyAlt      = 0x12   // VK_MENU
	consoleCtrlPressed = 0x000C // RIGHT_CTRL_PRESSED | LEFT_CTRL_PRESSED
)

// consoleDecoder turns console records into the bytes an ordinary read of
// the terminal gives.
type consoleDecoder struct {
	// nulKey is the key that types NUL with Ctrl. Its records have no
	// character, like those of keys that type nothing.
	nulKey uint16
	// high is the first half of a character whose second half is in the
	// next record.
	high rune
	// out holds the bytes not taken yet.
	out []byte
}

// add decodes records, and reports whether the window changed size.
func (d *consoleDecoder) add(records []consoleInputRecord) (resized bool) {
	for i := range records {
		r := &records[i]
		if r.eventType == consoleResizeEvent {
			resized = true
			continue
		}
		if r.eventType != consoleKeyEvent {
			continue
		}
		// A character typed as Alt and digits comes when Alt is let go.
		if r.keyDown == 0 && !(r.virtualKeyCode == consoleKeyAlt && r.unicodeChar != 0) {
			continue
		}
		if r.unicodeChar == 0 && !(r.virtualKeyCode == d.nulKey && r.controlKeyState&consoleCtrlPressed != 0) {
			continue
		}
		c := rune(r.unicodeChar)
		if c >= 0xD800 && c < 0xDC00 {
			d.high = c
			continue
		}
		if d.high != 0 {
			c = utf16.DecodeRune(d.high, c)
			d.high = 0
		}
		for range max(r.repeatCount, 1) {
			d.out = utf8.AppendRune(d.out, c)
		}
	}
	return resized
}

// take moves decoded bytes to buf. more says that further records are
// waiting. Then an ESC at the end is kept for the next read, since the lexer
// takes an ESC that ends a read for the Escape key.
func (d *consoleDecoder) take(buf []byte, more bool) int {
	n := copy(buf, d.out)
	if n > 0 && buf[n-1] == 0x1b && (more || n < len(d.out)) {
		n--
	}
	d.out = d.out[:copy(d.out, d.out[n:])]
	return n
}
