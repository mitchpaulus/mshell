package main

import (
	"strings"
	"testing"
)

func consoleKey(c uint16) consoleInputRecord {
	return consoleInputRecord{eventType: consoleKeyEvent, keyDown: 1, repeatCount: 1, unicodeChar: c}
}

func consoleKeys(chars ...uint16) []consoleInputRecord {
	var records []consoleInputRecord
	for _, c := range chars {
		up := consoleKey(c)
		up.keyDown = 0
		records = append(records, consoleKey(c), up)
	}
	return records
}

func TestConsoleDecoder(t *testing.T) {
	const nulKey = 0x32
	held := consoleKey('j')
	held.repeatCount = 3
	altDigits := consoleInputRecord{eventType: consoleKeyEvent, virtualKeyCode: consoleKeyAlt, repeatCount: 1, unicodeChar: 'é'}
	nul := consoleInputRecord{eventType: consoleKeyEvent, keyDown: 1, repeatCount: 1, virtualKeyCode: nulKey, controlKeyState: 0x0008}
	ctrl := consoleInputRecord{eventType: consoleKeyEvent, keyDown: 1, repeatCount: 1, virtualKeyCode: 0x11, controlKeyState: 0x0008}
	focus := consoleInputRecord{eventType: 0x0010, keyDown: 1, unicodeChar: 'x'}
	resize := consoleInputRecord{eventType: consoleResizeEvent, keyDown: 80 | 24<<16, unicodeChar: 'x'}
	for _, test := range []struct {
		name    string
		records []consoleInputRecord
		want    string
		resized bool
	}{
		{"letters, not their release", consoleKeys('a', 'b'), "ab", false},
		{"an arrow's sequence", consoleKeys(0x1b, '[', 'B'), "\x1b[B", false},
		{"the Escape key", consoleKeys(0x1b), "\x1b", false},
		{"a held key", []consoleInputRecord{held}, "jjj", false},
		{"a character in two halves", consoleKeys(0xD83D, 0xDE00), "😀", false},
		{"Alt and digits", []consoleInputRecord{altDigits}, "é", false},
		{"Ctrl and the key for NUL", []consoleInputRecord{nul}, "\x00", false},
		{"Ctrl alone", []consoleInputRecord{ctrl}, "", false},
		{"focus", []consoleInputRecord{focus}, "", false},
		{"a resize between keys", append(append(consoleKeys('a'), resize), consoleKeys('b')...), "ab", true},
	} {
		d := &consoleDecoder{nulKey: nulKey}
		resized := d.add(test.records)
		buf := make([]byte, 64)
		if got := string(buf[:d.take(buf, false)]); got != test.want || resized != test.resized {
			t.Errorf("%s: %q, resized %v; want %q, %v", test.name, got, resized, test.want, test.resized)
		}
	}
}

// However the records and the buffer cut the input, the bytes are the same,
// and no read ends in the ESC of a longer sequence.
func TestConsoleDecoderCuts(t *testing.T) {
	want := strings.Repeat("a\x1b[Bé😀", 20)
	var chars []uint16
	for _, r := range want {
		if r > 0xFFFF {
			chars = append(chars, 0xD83D, 0xDE00)
		} else {
			chars = append(chars, uint16(r))
		}
	}
	records := consoleKeys(chars...)
	for size := 2; size < 12; size++ {
		for batch := 1; batch < 12; batch++ {
			d := &consoleDecoder{}
			buf := make([]byte, size)
			var got []byte
			for start := 0; start < len(records); start += batch {
				end := min(start+batch, len(records))
				d.add(records[start:end])
				more := end < len(records)
				for {
					n := d.take(buf, more)
					if n == 0 {
						break
					}
					got = append(got, buf[:n]...)
					if buf[n-1] == 0x1b {
						t.Fatalf("size %d, batch %d: a read ended in ESC", size, batch)
					}
				}
			}
			if string(got) != want {
				t.Fatalf("size %d, batch %d: %q", size, batch, got)
			}
		}
	}
}
