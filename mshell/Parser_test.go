package main

import (
	"strings"
	"testing"
)

func TestParseErrors(t *testing.T) {
	cases := []struct {
		input string
		want  string // a part of the error, or "" for none
	}{
		{"[1] => [_]", "must bind at least one variable"},
		{"[1] => ['a' 1 [_ ..._]]", "must bind at least one variable"},
		{"[1] => [first ...middle ...last]", "one named spread binding"},
		{"[[1]] => [[first ...middle ...last]]", "one named spread binding"},
		{"['-h'] match [-h] : end", "To match the string, quote it: '-h'"},
		{"['a'] match [$\"a\"] : end", "A format string cannot be a match pattern"},
		{"[(1)] match [(1)] : end", "cannot be part of a pattern"},
		{"{'a': 1} => {'a': first second}", "must be one item"},
		{"{'a': {'b': 1}} => {'a': {'b': ...rest}}", "Dictionary destructuring does not support spread patterns"},
		{"{'a': 1} => {'a': ..._}", "Dictionary destructuring does not support spread patterns"},
		{"{'a': 1} match {'a': ...rest} : end", "Dictionary destructuring does not support spread patterns"},
		{"none => just _", "must bind at least one variable"},
		{"42 => int", "Expected a list, dictionary, or 'just <name>' pattern"},

		// Every literal, and a dict in a list, may be in a pattern.
		{"[1] match [1 2.5 true false `p` 'r' \"s\" none null -3] : , _ : , end", ""},
		{"[{'a': [1]}] => [{'a': [one]}]", ""},

		{"`design\\", "Unterminated path"}, // from the lexer

		{"type = int", "expected a type name after 'type'"},
		{"type X int", "expected '=' in type declaration"},
		{"type X = Maybe", "Maybe requires a type argument"},
		{"type X = {a: int, a: str}", "duplicate shape field 'a'"},
		{"type X = {str: int, str: bool}", "expected '}', got 'str'"},
		{"type X = (int)", "expected '--' in quote signature"},
	}
	for _, tc := range cases {
		parser := NewMShellParser(NewLexer(tc.input, nil))
		_, err := parser.ParseFile()
		if tc.want == "" {
			if err != nil {
				t.Errorf("%q: unexpected parse error: %v", tc.input, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%q: expected parse error", tc.input)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got error %q, want it to contain %q", tc.input, err, tc.want)
		}
	}
}

func TestStructuralBindingPatternItemLimit(t *testing.T) {
	atLimit := "[1] => [" + strings.Repeat("_ ", maxStructuralPatternItems-1) + "value]"
	parser := NewMShellParser(NewLexer(atLimit, nil))
	if _, err := parser.ParseFile(); err != nil {
		t.Fatalf("pattern at item limit should parse: %v", err)
	}

	overLimit := "[1] => [" + strings.Repeat("_ ", maxStructuralPatternItems) + "value]"
	parser = NewMShellParser(NewLexer(overLimit, nil))
	_, err := parser.ParseFile()
	if err == nil || !strings.Contains(err.Error(), "at most 256 positions") {
		t.Fatalf("pattern over item limit: got %v", err)
	}
}
