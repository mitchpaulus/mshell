package main

import (
	"strings"
	"testing"
	"unicode"
)

// TestFirstToken checks where words that look alike part ways: the kind of
// the first token, and that it is the whole input or as much as rest says.
func TestFirstToken(t *testing.T) {
	cases := []struct {
		input string
		want  TokenType
		rest  string // what follows the token
	}{
		// Keywords, and words that only start like one.
		{"as", AS, ""},
		{"type", TYPE, ""},
		{"try", TRY, ""},
		{"fail", FAIL_KEYWORD, ""},
		{"pure", PURE, ""},
		{"true", TRUE, ""},
		{"false", FALSE, ""},
		{"float", TYPEFLOAT, ""},
		{"types", LITERAL, ""},
		{"asx", LITERAL, ""},
		{"trying", LITERAL, ""},
		{"failed", LITERAL, ""},
		{"purest", LITERAL, ""},
		{"else", ELSE, ""},
		{"else*", ELSESTAR, ""},
		{"elxx*", LITERAL, "*"},
		{"elsé*", LITERAL, "*"},
		{"elsex*", LITERAL, "*"},
		{"=>", FATARROW, ""},
		{"= >", EQUALS, " >"},
		{">=", GREATERTHANOREQUAL, ""},
		// Integers with a base; malformed ones, and digit separators, which
		// mshell does not have, make literals.
		{"0o644", INTEGER, ""},
		{"0O17", INTEGER, ""},
		{"0x1a4", INTEGER, ""},
		{"0XFF", INTEGER, ""},
		{"0b101", INTEGER, ""},
		{"0B0", INTEGER, ""},
		{"-0o10", INTEGER, ""},
		{"42", INTEGER, ""},
		{"0o", LITERAL, ""},
		{"0o8", LITERAL, ""},
		{"0xG", LITERAL, ""},
		{"0b2", LITERAL, ""},
		{"0o6_44", LITERAL, ""},
		{"0o644g", LITERAL, ""},
		{"10o", LITERAL, ""}, // a prefix is only valid right after a lone 0
		// A float ends at any token-ending character, not only at
		// whitespace; a literal character makes the whole token a literal.
		{"1.5", FLOAT, ""},
		{"7.", FLOAT, ""},
		{"1.5 x", FLOAT, " x"},
		{"1.5)", FLOAT, ")"},
		{"2.5]", FLOAT, "]"},
		{"3.5;", FLOAT, ";"},
		{"4.5,", FLOAT, ","},
		{"5.5}", FLOAT, "}"},
		{"6.5!", FLOAT, "!"},
		{"1.pdf", LITERAL, ""},
		{"1.5x", LITERAL, ""},
		{"1.5.6", LITERAL, ""},
	}
	for _, tc := range cases {
		tok := NewLexer(tc.input, nil).scanToken()
		if tok.Type != tc.want || tok.Lexeme+tc.rest != tc.input {
			t.Errorf("%q: got %s %q, want %s and then %q", tc.input, tok.Type, tok.Lexeme, tc.want, tc.rest)
		}
	}
}

// TestInvalidUTF8 checks that a byte that is not part of a valid UTF-8
// character is an error where it is, wherever it is.
func TestInvalidUTF8(t *testing.T) {
	cases := []struct {
		input string
		want  string // the error, or "" for none
	}{
		{"1 2 +", ""},
		{"'é' \uFFFD", ""},
		{"ab\xffcd", "1:3: Invalid UTF-8 encoding."},
		{"1\n  \"x\xe2\x82\"", "2:5: Invalid UTF-8 encoding."},
		{"1 # é\xc3", "1:6: Invalid UTF-8 encoding."},
		{"\xff", "1:1: Invalid UTF-8 encoding."},
		{"'a\nb\xf0\x9f\x98'", "2:2: Invalid UTF-8 encoding."},
		{"`p\xed\xa0\x80`", "1:3: Invalid UTF-8 encoding."},
	}
	for _, tc := range cases {
		_, err := NewLexer(tc.input, nil).Tokenize()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%q: unexpected error %v", tc.input, err)
		case tc.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.want)):
			t.Errorf("%q: got error %v, want %q", tc.input, err, tc.want)
		}
	}
}

// The editor lexes a line whose last string is not closed yet; a script
// with one is refused.
func TestUnterminated(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  TokenType
	}{
		{`"Hello, world!`, UNFINISHEDSTRING},
		{`'Hello, world!`, UNFINISHEDSINGLEQUOTESTRING},
		{`$"abc`, UNFINISHEDFORMATSTRING},
		{`$"a {@x} bc`, UNFINISHEDFORMATSTRING},
		{`r'a`, UNFINISHEDRUNE},
	} {
		l := NewLexer(tc.input, nil)
		l.allowUnterminatedString = true
		tokens, err := l.Tokenize()
		if err != nil {
			t.Fatalf("%q: lex error: %v", tc.input, err)
		}
		// The unfinished token is the last, before EOF.
		if last := tokens[len(tokens)-2]; last.Type != tc.want {
			t.Errorf("%q: last token is %s, want %s", tc.input, last.Type, tc.want)
		}
		if _, err := NewLexer(tc.input, nil).Tokenize(); err == nil {
			t.Errorf("%q: expected an error without allowUnterminatedString", tc.input)
		}
	}
}

// peekToken must leave the format string state as it found it, including
// when the peeked token opens or closes an interpolation.
func TestFormatStringPeekRestoresState(t *testing.T) {
	input := `$"a {x} b {{"k": 1}} c"`
	plain, err := NewLexer(input, nil).Tokenize()
	if err != nil {
		t.Fatalf("lex error: %v", err)
	}

	l := NewLexer(input, nil)
	for i := range plain {
		peeked := l.peekToken()
		got := l.scanToken()
		if peeked.Type != got.Type || got.Type != plain[i].Type {
			t.Fatalf("token %d: peeked %s, scanned %s, want %s", i, peeked.Type, got.Type, plain[i].Type)
		}
	}
}

func TestRuneLiterals(t *testing.T) {
	cases := []struct {
		input string
		want  rune   // the value, for a RUNE token
		err   string // a part of the message, for an ERROR token
	}{
		{"r'a'", 'a', ""},
		{"r' '", ' ', ""},
		{`r'\'`, '\\', ""},
		{"r'😀'", 0x1F600, ""},
		{"r'é'", 0xE9, ""},
		{"U+001B", 0x1B, ""},
		{"U+1f600", 0x1F600, ""},
		{"U+10FFFF", 0x10FFFF, ""},
		{"r'asdf'", 0, "r is not a raw-string prefix"},
		{"r'é'", 0, "Use U+00E9, or write the runes separately: r'e' U+0301."},
		{"r'👨‍👩‍👧'", 0, "holds 5 code points"},
		{"r''", 0, "Empty rune literal"},
		{"r'''", 0, "write the apostrophe as U+0027"},
		{"r'a", 0, "Unterminated rune literal"},
		{"r'a\n'", 0, "closing quote on the same line"},
		{"r'\t'", 0, "write it as U+0009"},
		{"U+41", 0, "4 to 6 hex digits"},
		{"U+0000041", 0, "4 to 6 hex digits"},
		{"U+00GG", 0, "expected 4 to 6 hex digits"},
		{"U+0041x", 0, "expected 4 to 6 hex digits"},
		{"U+110000", 0, "above U+10FFFF"},
		{"U+D83D", 0, "is a surrogate"},
	}
	for _, tc := range cases {
		toks, _ := NewLexer(tc.input, nil).Tokenize()
		tok := toks[0]
		if tc.err != "" {
			if tok.Type != ERROR || !strings.Contains(tok.Lexeme, tc.err) {
				t.Errorf("%q: got %s %q, want an error containing %q", tc.input, tok.Type, tok.Lexeme, tc.err)
			}
			continue
		}
		v, ok := tok.Value.(MShellRune)
		if tok.Type != RUNE || !ok || v.Value != tc.want {
			t.Errorf("%q: got %s %q (%v), want rune %U", tc.input, tok.Type, tok.Lexeme, tok.Value, tc.want)
		}
	}

	// Words that only look like the start of a rune stay what they were.
	for _, input := range []string{"xr'a'", "u+0041", "U+", "Ux", "r"} {
		toks, _ := NewLexer(input, nil).Tokenize()
		if toks[0].Type != LITERAL {
			t.Errorf("%q: got %s, want LITERAL", input, toks[0].Type)
		}
	}
}

// Every rune prints in a form that lexes back to the same rune. Planes 0, 1
// and 14 hold every kind of rune; the others, one block of ideographs or
// private use each, are sampled.
func TestRuneSourceRoundTrip(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if plane := r >> 16; r >= 0xD800 && r <= 0xDFFF || plane > 1 && plane != 14 && r%101 != 0 && r != unicode.MaxRune {
			continue
		}
		src := runeSource(r)
		toks, _ := NewLexer(src, nil).Tokenize()
		v, ok := toks[0].Value.(MShellRune)
		if len(toks) != 2 || toks[0].Type != RUNE || !ok || v.Value != r {
			t.Fatalf("%U prints as %q, which lexes to %s %q", r, src, toks[0].Type, toks[0].Lexeme)
		}
	}
}
