package main

import (
	"strings"
	"testing"
)

// testIsWord is the word test a session gives ToMShellFile: builtins only.
func testIsWord(name string) bool {
	_, ok := BuiltInList[name]
	return ok
}

// sourceOf writes tokens and lists the way they are typed, and marks a token
// that is of another type than its text.
func sourceOf(items []MShellParseItem) string {
	parts := make([]string, len(items))
	for i, item := range items {
		switch v := item.(type) {
		case *Token:
			parts[i] = v.Lexeme
			if typ := NewLexer(v.Lexeme, nil).scanToken().Type; typ != v.Type {
				parts[i] = "(" + v.Type.String() + ")" + v.Lexeme
			}
		case *MShellParseList:
			parts[i] = "[" + sourceOf(v.Items) + "]"
		default:
			parts[i] = item.DebugString()
		}
	}
	return strings.Join(parts, " ")
}

// A command line leaves no bare string: every word of a command that is
// not a builtin, a definition or an enum member becomes a quoted string,
// so the list is the one a script would write. A list among the arguments
// is ordinary mshell and is left as it was typed. The command's own name is
// always quoted, so a program wins over a builtin of the same name.
//
// A bare word after `<` names a file, so it becomes a path: a string given
// to `<` is the input text itself.
func TestSimpleCliParser(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"ls -la", "['ls' '-la'] ;"},
		{"git status -u --long", "['git' 'status' '-u' '--long'] ;"},
		{"sort data.txt", "['sort' 'data.txt'] ;"},
		{"ls '*.txt' glob", "['ls' '*.txt' glob] ;"},
		{"cat ~/notes.txt", "['cat' ~/notes.txt] ;"},
		{"redo 1.pdf", "['redo' '1.pdf'] ;"},
		{"sleep 5", "['sleep' 5] ;"},
		{"echo \"a b\" @x", "['echo' \"a b\" @x] ;"},
		{"echo [a b]", "['echo' [a b]] ;"},
		{"cat a.txt | grep -i foo", "[['cat' 'a.txt'] ['grep' '-i' 'foo']] | ;"},
		{"numargs 1 2 [4 5 6]", "['numargs' 1 2 [4 5 6]] ;"},
		{"cat f | grep foo | wc -l", "[['cat' 'f'] ['grep' 'foo'] ['wc' '-l']] | ;"},
		{"cat < input.txt", "['cat'] `input.txt` < ;"},
		{"cat < input.txt | wc -l", "[['cat'] `input.txt` < ['wc' '-l']] | ;"},
		{"sort < input.txt > out.txt", "['sort'] `input.txt` < 'out.txt' > ;"},
		{"cat file.txt | wc -l > count.txt", "[['cat' 'file.txt'] ['wc' '-l'] 'count.txt' >] | ;"},
	} {
		pipeline, err := NewMShellSimpleCliParser(NewLexer(tc.input, nil)).Parse()
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", tc.input, err)
		}
		file, err := pipeline.ToMShellFile(testIsWord)
		if err != nil {
			t.Fatalf("%q: unexpected error: %v", tc.input, err)
		}
		if got := sourceOf(file.Items); got != tc.want {
			t.Errorf("%q:\n got %s\nwant %s", tc.input, got, tc.want)
		}
	}
}

func TestSimpleCliParserErrors(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"cat file |", "expected command after '|'"},
		{"cat file >", "expected item after '>'"},
		{"cd `design\\", "Unterminated path"},
		{"grep foo < input.txt extra", "only a single item expected after '<' at 'extra'"},
		{"cat file > output.txt extra", "only a single item expected after '>' at 'extra'"},
	} {
		_, err := NewMShellSimpleCliParser(NewLexer(tc.input, nil)).Parse()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got error %v, want one containing %q", tc.input, err, tc.want)
		}
	}
	// An empty line is no pipeline, and no error.
	if pipeline, err := NewMShellSimpleCliParser(NewLexer("", nil)).Parse(); pipeline != nil || err != nil {
		t.Errorf("empty line: got %v, %v", pipeline, err)
	}
}
