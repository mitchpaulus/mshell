package main

import "testing"

// TestOptionalFieldsAndUnwrapHints checks what the scripts in tests/ cannot
// see: accepted programs whose rejection no script would show, and the hint
// that an unwrap always fails, which is not an error, so only the language
// server shows it.
func TestOptionalFieldsAndUnwrapHints(t *testing.T) {
	base := NewCoreBase(nil, nil)
	for _, tc := range []struct {
		src   string
		hints int
	}{
		// A value whose field is required can stand in for an optional parameter.
		{`def needsOpt ({ "timeout"?: int } -- int) :timeout 0 maybe end
def hasReq ({ "timeout": int } -- int) needsOpt end`, 0},
		{`{ "url": "https://example.com", "followRedirects": false } httpGet drop`, 0},

		// The hint is at the `?`, wherever the value came from.
		{`{ "a": 1 } :b? drop`, 1},
		{`{ "a": 1 } :b val! @val ?`, 1},
		{`none ?`, 1},
		{`none val! @val ?`, 1},
		// Always None, but never unwrapped.
		{`{ "a": 1 } :b val! @val drop`, 0},
		{`none 5 maybe drop`, 0},
		{`none isNone drop`, 0},
		// It may be there.
		{`{ "a": 1 } :a? drop`, 0},
		{`{ "a": 1 } as {str: int} :zzz? drop`, 0},
		{`def f ({ "timeout"?: int } -- int) :timeout? end`, 0},
	} {
		file, err := NewMShellParser(NewLexer(tc.src, nil)).ParseFile()
		if err != nil {
			t.Fatalf("%s: %v", tc.src, err)
		}
		hints := 0
		diags, arena, names := base.Diagnostics(file)
		for _, e := range diags {
			if e.Severity == SeverityError {
				t.Errorf("%s: unexpected error: %s", tc.src, e.Format(arena, names))
			} else if e.Severity == SeverityInfo && e.Kind == TErrUnwrapAlwaysFails {
				hints++
			}
		}
		if hints != tc.hints {
			t.Errorf("%s: %d always-fails hints, want %d", tc.src, hints, tc.hints)
		}
	}
}
