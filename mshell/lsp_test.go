package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/mitchpaulus/mshell/lib"
	"go.lsp.dev/protocol"
)

// lspClient talks to a server over its input and output, as an editor does.
type lspClient struct {
	t         *testing.T
	in        io.Writer
	responses chan responseMessage
	lastID    int
	docs      int
}

// startLSP runs a server for the length of the test, which then shuts it
// down and checks that it stopped without an error.
func startLSP(t *testing.T) *lspClient {
	t.Helper()
	clientReader, clientWriter := io.Pipe()
	serverReader, serverWriter := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- RunLSP(clientReader, serverWriter)
		serverWriter.Close()
	}()
	c := &lspClient{t: t, in: clientWriter, responses: make(chan responseMessage, 1)}
	go c.read(serverReader)
	c.request(nil, "initialize", map[string]any{"capabilities": map[string]any{}})
	t.Cleanup(func() {
		c.request(nil, "shutdown", nil)
		c.send("exit", nil, nil)
		clientWriter.Close()
		if err := <-done; err != nil {
			t.Errorf("RunLSP returned error: %v", err)
		}
	})
	return c
}

func (c *lspClient) send(method string, id any, params any) {
	c.t.Helper()
	message := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		message["id"] = id
	}
	if params != nil {
		message["params"] = params
	}
	data, err := json.Marshal(message)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := fmt.Fprintf(c.in, "Content-Length: %d\r\n\r\n%s", len(data), data); err != nil {
		c.t.Fatal(err)
	}
}

// open opens a new document holding text.
func (c *lspClient) open(text string) protocol.DocumentURI {
	c.t.Helper()
	c.docs++
	uri := protocol.DocumentURI(fmt.Sprintf("file:///doc%d.msh", c.docs))
	c.send("textDocument/didOpen", nil, map[string]any{
		"textDocument": map[string]any{"uri": uri, "languageId": "mshell", "version": 1, "text": text},
	})
	return uri
}

// read hands on the server's responses, and leaves out its notifications,
// such as diagnostics. It reads all the time: the server may wait until a
// notification is read before it takes the next message.
func (c *lspClient) read(out io.Reader) {
	defer close(c.responses)
	for r := bufio.NewReader(out); ; {
		header, err := textproto.NewReader(r).ReadMIMEHeader()
		if err != nil {
			return // The server stopped.
		}
		length, err := strconv.Atoi(header.Get("Content-Length"))
		payload := make([]byte, max(length, 0))
		if err == nil {
			_, err = io.ReadFull(r, payload)
		}
		var resp responseMessage
		if err == nil {
			err = json.Unmarshal(payload, &resp)
		}
		if err != nil {
			c.t.Errorf("reading the server's output: %v", err)
			return
		}
		if resp.ID != nil {
			c.responses <- resp
		}
	}
}

// response sends a request and gives its response.
func (c *lspClient) response(method string, params any) responseMessage {
	c.t.Helper()
	c.lastID++
	c.send(method, c.lastID, params)
	resp, ok := <-c.responses
	if !ok {
		c.t.Fatalf("%s: the server gave no response", method)
	}
	return resp
}

// request sends a request that succeeds, and decodes its result into
// result unless that is nil.
func (c *lspClient) request(result any, method string, params any) {
	c.t.Helper()
	resp := c.response(method, params)
	if resp.Error != nil {
		c.t.Fatalf("%s returned error: %+v", method, resp.Error)
	}
	if result == nil {
		return
	}
	payload, err := json.Marshal(resp.Result)
	if err == nil {
		err = json.Unmarshal(payload, result)
	}
	if err != nil {
		c.t.Fatalf("%s result: %v", method, err)
	}
}

func lspAt(uri protocol.DocumentURI, line, character uint32) protocol.TextDocumentPositionParams {
	return protocol.TextDocumentPositionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Position:     protocol.Position{Line: line, Character: character},
	}
}

func TestLSPHover(t *testing.T) {
	c := startLSP(t)
	for _, tc := range []struct {
		doc             string
		line, character uint32
		want            string
	}{
		{"1 2 swap\n", 0, 5, "```mshell\nswap :: (a b -- b a)\n```\n\n_builtin_\n\nSwap the top two stack items."},
		{"def addOne (int -- int)\n    1 +\nend\n\n5 addOne\n", 4, 3, "```mshell\naddOne :: (int -- int)\n```\n\n_user-defined_"},
	} {
		var hover protocol.Hover
		c.request(&hover, "textDocument/hover", lspAt(c.open(tc.doc), tc.line, tc.character))
		if hover.Contents.Value != tc.want {
			t.Errorf("%q: hover %q, want %q", tc.doc, hover.Contents.Value, tc.want)
		}
	}
}

// TestLSPCompletion completes the text typed at the end of a document.
func TestLSPCompletion(t *testing.T) {
	binDir, bin := t.TempDir(), "lspbin"
	if runtime.GOOS == "windows" {
		bin += ".cmd"
	}
	if err := os.WriteFile(filepath.Join(binDir, bin), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("MSHELL_LSP_REAL", "1")
	c := startLSP(t)
	for _, tc := range []struct {
		name, before, typed string
		want                []string
		others              bool // Other items may be offered too.
		kind                protocol.CompletionItemKind
		detail              string
	}{
		{name: "variable", before: "foo!\nbar!\n", typed: "@fo", want: []string{"@foo"}, kind: protocol.CompletionItemKindVariable},
		{name: "only @", before: "hello!\n", typed: "@", want: []string{"@hello"}, kind: protocol.CompletionItemKindVariable},
		{name: "of the environment and of the file", before: "1 $MSHELL_LSP_FILE!\n", typed: "$MSHELL_LSP_",
			want: []string{"$MSHELL_LSP_FILE", "$MSHELL_LSP_REAL"}, kind: protocol.CompletionItemKindVariable},
		{name: "binary at the head of a list", before: "[ ", typed: "lspbin", want: []string{bin}, others: true},
		{name: "definition of the document", before: "def addOne (int -- int) 1 + end\n1 ", typed: "addO", want: []string{"addOne"}, detail: "(int -- int)"},
		{name: "standard library", typed: "chu", want: []string{"chunk", "chunkAcc"}, others: true},
	} {
		end := runeOffsetToLSPPosition(tc.before+tc.typed, len(tc.before+tc.typed))
		start := protocol.Position{Line: end.Line, Character: end.Character - uint32(len(tc.typed))}
		var items []protocol.CompletionItem
		c.request(&items, "textDocument/completion", lspAt(c.open(tc.before+tc.typed), end.Line, end.Character))
		var got []string
		for _, item := range items {
			if tc.others && !slices.Contains(tc.want, item.Label) {
				continue
			}
			got = append(got, item.Label)
			if item.TextEdit == nil || item.TextEdit.NewText != item.Label || item.TextEdit.Range != (protocol.Range{Start: start, End: end}) {
				t.Errorf("%s: %s has the edit %+v, want its label over %v-%v", tc.name, item.Label, item.TextEdit, start, end)
			}
			if tc.kind != 0 && item.Kind != tc.kind {
				t.Errorf("%s: %s has kind %v, want %v", tc.name, item.Label, item.Kind, tc.kind)
			}
			if !strings.Contains(item.Detail, tc.detail) {
				t.Errorf("%s: %s has detail %q, want %q in it", tc.name, item.Label, item.Detail, tc.detail)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: completions %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLSPRename(t *testing.T) {
	c := startLSP(t)
	uri := c.open("foo!\n@foo\ndup\n")
	for line, want := range []protocol.Range{
		{End: protocol.Position{Character: 3}},
		{Start: protocol.Position{Line: 1, Character: 1}, End: protocol.Position{Line: 1, Character: 4}},
	} {
		var got protocol.Range
		c.request(&got, "textDocument/prepareRename", lspAt(uri, uint32(line), 1))
		if got != want {
			t.Errorf("line %d: the name is at %+v, want %+v", line, got, want)
		}
	}
	if resp := c.response("textDocument/prepareRename", lspAt(uri, 2, 1)); resp.Error == nil || resp.Error.Code != jsonrpcCodeInvalidParams {
		t.Errorf("renaming a builtin: %+v", resp)
	}
	var edit protocol.WorkspaceEdit
	c.request(&edit, "textDocument/rename", protocol.RenameParams{TextDocumentPositionParams: lspAt(uri, 1, 2), NewName: "bar"})
	if got := formatEdits(edit.Changes[uri]); got != "[0:0-4=bar! 1:0-4=@bar]" {
		t.Errorf("edits %s", got)
	}
}

func TestBuildHoverIndex(t *testing.T) {
	stdlibDefs, _, err := loadStartupForLSP()
	if err != nil {
		t.Fatal(err)
	}
	builtins, stdlib := buildHoverIndex(NewCoreBase(stdlibDefs, nil), stdlibDefs)
	for _, tc := range []struct {
		sigs map[string][]string
		word string
		want []string
	}{
		{builtins, "over", []string{"--"}},                                              // typed by the checker's walker, not its table
		{builtins, "parseJson", []string{"-- new Json"}},                                // written as a def would declare it, `new` included
		{builtins, "urlEncode", []string{"(str -- str)", "({str: UrlEncodable} -- str)"}}, // one form from the table, one from the walker
		{stdlib, "chunk", []string{"--"}},
	} {
		got := strings.Join(tc.sigs[tc.word], " | ")
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s hover is %q, missing %q", tc.word, got, want)
			}
		}
	}
	if len(builtins["swap"]) != 1 {
		t.Errorf("swap hover has %d forms, want 1: %v", len(builtins["swap"]), builtins["swap"])
	}
}

// codeActionsAt runs the code actions of server at a position of a document.
func codeActionsAt(server *lspServer, uri protocol.DocumentURI, line, character uint32, only ...protocol.CodeActionKind) []protocol.CodeAction {
	pos := protocol.Position{Line: line, Character: character}
	return server.codeActions(protocol.CodeActionParams{
		TextDocument: protocol.TextDocumentIdentifier{URI: uri},
		Range:        protocol.Range{Start: pos, End: pos},
		Context:      protocol.CodeActionContext{Only: only},
	})
}

// atCursor takes the mark ¦ out of a document, and gives its position.
func atCursor(marked string) (string, protocol.Position) {
	before, after, _ := strings.Cut(marked, "¦")
	return before + after, runeOffsetToLSPPosition(before, len([]rune(before)))
}

// quoteList gives the line of the document uri at a position after each of
// the two quote actions there: all the literals of the list, and only those
// read as strings. It is empty for an action that is not offered.
func quoteList(t *testing.T, server *lspServer, uri protocol.DocumentURI, pos protocol.Position) (all, strs string) {
	t.Helper()
	lines := map[string]string{}
	for _, action := range codeActionsAt(server, uri, pos.Line, pos.Character, protocol.RefactorRewrite) {
		if action.Kind != protocol.RefactorRewrite {
			t.Errorf("%q has kind %q", action.Title, action.Kind)
		}
		text := applyTextEdits(t, server.documents[uri].Text, action.Edit.Changes[uri])
		lines[action.Title] = strings.Split(text, "\n")[pos.Line]
	}
	return lines["Quote all literals in list"], lines["Quote literals in list that are strings"]
}

// The second action leaves every word that is not read as the string of
// its text: a definition or an enum member of the document, a builtin, a
// member of a built-in enum, and a path under the home directory.
func TestCodeActionQuoteList(t *testing.T) {
	const decls = "def helper ( -- str) \"x\" end\nenum Color = red | green int end\n"
	pad := strings.Repeat("1 drop ", 20)
	for _, tc := range []struct{ name, doc, all, strs string }{
		{"innermost list, after wide characters", `[outer arg [echo café😀 ¦"already quoted" @value 3] tail]`,
			`[outer arg ['echo' 'café😀' "already quoted" @value 3] tail]`, `[outer arg ['echo' 'café😀' "already quoted" @value 3] tail]`},
		{"nested lists too", "[outer¦ [inner value] tail]", "['outer' ['inner' 'value'] 'tail']", "['outer' ['inner' 'value'] 'tail']"},
		{"not quotes and dicts", "[¦(danger) { 'key': risky } [inner arg] outer]",
			"[(danger) { 'key': risky } ['inner' 'arg'] 'outer']", "[(danger) { 'key': risky } ['inner' 'arg'] 'outer']"},
		// `Color` is a type, which is not a word.
		{"words that are called", decls + "[¦git helper [red Color] sort ok ~/notes x -v plain]\n",
			"['git' 'helper' ['red' 'Color'] 'sort' 'ok' '~/notes' 'x' '-v' 'plain']", "['git' helper [red 'Color'] sort ok ~/notes x '-v' 'plain']"},
		{"nothing read as a string", decls + "[¦helper red sort]\n", "['helper' 'red' 'sort']", ""},
		{"type declaration", "type A = str\ntype B = ¦[A]", "", ""},
		{"signature", "def f (¦[str] -- ) drop end", "", ""},
		{"list pattern", "[] match\n  ¦[head ...tail] : 1,\n  _ : 2,\nend", "", ""},
		{"match arm", "[] match\n  [head ...tail] : ¦[echo arg],\n  _ : [],\nend", "  [head ...tail] : ['echo' 'arg'],", "  [head ...tail] : ['echo' 'arg'],"},
		// More items than an action is given (itemsNearCursor).
		{"among many items", pad + "[¦a b] " + pad, pad + "['a' 'b'] " + pad, pad + "['a' 'b'] " + pad},
		{"in a long list", "[" + pad + "[¦a b] " + pad + "]", "[" + pad + "['a' 'b'] " + pad + "]", "[" + pad + "['a' 'b'] " + pad + "]"},
	} {
		uri := protocol.DocumentURI("file:///quote-list.msh")
		doc, pos := atCursor(tc.doc)
		server := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(doc)}}
		if all, strs := quoteList(t, server, uri, pos); all != tc.all || strs != tc.strs {
			t.Errorf("%s:\nall     %q\nwant    %q\nstrings %q\nwant    %q", tc.name, all, tc.all, strs, tc.strs)
		}
	}
}

func TestCodeActionsNotOffered(t *testing.T) {
	uri := protocol.DocumentURI("file:///none.msh")
	for _, tc := range []struct {
		name, doc string
		only      []protocol.CodeActionKind
	}{
		{"outside a list", "wo¦rd [echo arg]", nil},
		{"a rewrite, for a quick fix", "word [ec¦ho arg]", []protocol.CodeActionKind{protocol.QuickFix}},
		{"unclosed list", "[echo¦ arg", nil},
	} {
		doc, pos := atCursor(tc.doc)
		server := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(doc)}}
		if actions := codeActionsAt(server, uri, pos.Line, pos.Character, tc.only...); len(actions) != 0 {
			t.Errorf("%s: offered %+v", tc.name, actions)
		}
	}
}

// startupServer is a server whose startup files are the given files of
// dir, each a name and a text, in load order.
func startupServer(t *testing.T, dir string, files ...[2]string) *lspServer {
	t.Helper()
	s := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{}}
	for _, f := range files {
		path, text := filepath.Join(dir, f[0]), f[1]
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		parsed, err := parseMShellInput(text, &TokenFile{path})
		if err != nil {
			t.Fatal(err)
		}
		s.startupFiles = append(s.startupFiles, lspStartupFile{path: path, defs: parsed.Definitions, decls: declarationItems(parsed.Items), top: startupTopLevel(parsed), doc: newLSPDocument(text)})
	}
	s.stdlibDefs, s.startupDecls = joinStartupFiles(s.startupFiles)
	return s
}

// TestCodeActionQuoteStringsKeepsStartupWords: the definitions and enum
// members of the startup files a document is checked after are not read as
// strings. A document that is a startup file is not checked after itself or
// the files after it, so their names are strings there.
func TestCodeActionQuoteStringsKeepsStartupWords(t *testing.T) {
	dir := t.TempDir()
	stdText := "def stdOne ( -- int) 1 end\nenum StdColor = stdRed | stdBlue end\n[stdOne initOne stdRed word]\n"
	initText := "def initOne ( -- int) 2 end\n[stdOne initOne stdRed word]\n"
	server := startupServer(t, dir, [2]string{"std.msh", stdText}, [2]string{"init.msh", initText})
	for _, c := range []struct {
		name, text string
		line       uint32
		want       string
	}{
		{"other.msh", "[stdOne initOne stdRed word]\n", 0, "[stdOne initOne stdRed 'word']"},
		// Its own definition, and the standard library's before it.
		{"init.msh", initText, 1, "[stdOne initOne stdRed 'word']"},
		// The init file loads after the standard library.
		{"std.msh", stdText, 2, "[stdOne 'initOne' stdRed 'word']"},
	} {
		uri := fileURI(filepath.Join(dir, c.name))
		server.documents[uri] = newLSPDocument(c.text)
		if _, strs := quoteList(t, server, uri, protocol.Position{Line: c.line, Character: 1}); strs != c.want {
			t.Errorf("%s: quote strings: %q, want %q", c.name, strs, c.want)
		}
	}
}

// TestCoreBaseWordsAreRuntimeWords: every name the checker's table types is
// a builtin or a startup definition at run time, so IsWord calls nothing a
// word that a list would read as a string.
func TestCoreBaseWordsAreRuntimeWords(t *testing.T) {
	defs, decls, err := loadStartupForLSP()
	if err != nil {
		t.Fatal(err)
	}
	base := NewCoreBase(defs, decls)
	for id, sigs := range base.table.byName {
		name := base.names.Name(NameId(id))
		if _, builtin := BuiltInList[name]; len(sigs) > 0 && !builtin && !IsDefinitionDefined(name, defs) {
			t.Errorf("the table types %q, which is neither a builtin nor a startup definition", name)
		}
	}
	for _, name := range []string{"sort", "x", "return", "ok", "err", "just", "none", "map"} {
		if !base.IsWord(name) {
			t.Errorf("IsWord(%q) is false", name)
		}
	}
	for _, name := range []string{"git", "-v", "Result", "notAWordAnywhere"} {
		if base.IsWord(name) {
			t.Errorf("IsWord(%q) is true", name)
		}
	}
}

// TestLSPLineScanMatchesTokenRange: a scan gives the range tokenRange
// gives, for tokens in the order of the text and in any other order, where
// a character is one, two or three bytes, or two UTF-16 code units.
func TestLSPLineScanMatchesTokenRange(t *testing.T) {
	doc := newLSPDocument("[a é😀 b [日本語 😀😀 c] d\n" +
		"\n" +
		"  e 😀 [f]\tg]\n" +
		"[h]")
	file, err := doc.parsed()
	if err != nil {
		t.Fatal(err)
	}
	var toks []*Token
	for _, item := range file.Items {
		toks = append(toks, collectListLiterals(item.(*MShellParseList))...)
	}
	if len(toks) != 12 {
		t.Fatalf("%d literals, want 12", len(toks))
	}
	check := func(scan *lspLineScan, tok *Token) {
		t.Helper()
		if got, want := scan.tokenRange(tok), doc.tokenRange(*tok); got != want {
			t.Errorf("%q at %d:%d: %+v, want %+v", tok.Lexeme, tok.Line, tok.Column, got, want)
		}
	}
	scan := &lspLineScan{doc: doc}
	for _, tok := range toks {
		check(scan, tok)
	}
	// Backwards, and each token twice: the scan starts its line again.
	for i := len(toks) - 1; i >= 0; i-- {
		check(scan, toks[i])
		check(scan, toks[i])
	}
	// Past the end of a line and of the document, and before their starts.
	for _, at := range [][2]int{{0, 1000}, {1, 5}, {99, 3}, {-1, 2}, {0, -4}, {2, 3}, {2, 1}} {
		if got, want := scan.position(at[0], at[1]), doc.position(at[0], at[1]); got != want {
			t.Errorf("position(%d, %d): %+v, want %+v", at[0], at[1], got, want)
		}
	}
}

// prefixQuoteResult runs the prefix quote code action at line and character
// of doc, and gives the text after its edit, or false if it is not offered.
func prefixQuoteResult(t *testing.T, doc string, line, character uint32) (string, bool) {
	t.Helper()
	return rewriteActionResult(t, "Convert to prefix quote", doc, line, character)
}

// rewriteActionResult runs the refactor.rewrite code action named title at
// line and character of doc, and gives the text after its edit, or false if
// it is not offered.
func rewriteActionResult(t *testing.T, title, doc string, line, character uint32) (string, bool) {
	t.Helper()
	uri := protocol.DocumentURI("file:///rewrite.msh")
	server := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(doc)}}
	for _, action := range codeActionsAt(server, uri, line, character, protocol.RefactorRewrite) {
		if action.Title != title {
			continue
		}
		if action.Kind != protocol.RefactorRewrite {
			t.Fatalf("unexpected code action kind: %q", action.Kind)
		}
		edits := action.Edit.Changes[uri]
		if len(edits) != 1 {
			t.Fatalf("expected one edit, got %+v", edits)
		}
		return applyTextEdits(t, doc, edits), true
	}
	return "", false
}

func TestCodeActionPrefixQuote(t *testing.T) {
	tests := []struct {
		name      string
		doc       string
		line      uint32
		character uint32
		want      string
	}{
		{
			name:      "single line",
			doc:       "[1 2 3] ( 2 * ) map wl",
			character: 10,
			want:      "[1 2 3] map. 2 * end wl",
		},
		{
			name:      "cursor on the word",
			doc:       "[1 2 3] (2 *) map",
			character: 15,
			want:      "[1 2 3] map. 2 * end",
		},
		{
			name:      "cursor just after the word",
			doc:       "[1 2 3] (2 *) map",
			character: 17,
			want:      "[1 2 3] map. 2 * end",
		},
		{
			name:      "empty quote",
			doc:       "() myDef",
			character: 0,
			want:      "myDef. end",
		},
		{
			name:      "innermost quote",
			doc:       "@xs ((5 >) filter) map",
			character: 6,
			want:      "@xs (filter. 5 > end) map",
		},
		{
			name:      "outer quote",
			doc:       "@xs ((5 >) filter) map",
			character: 4,
			want:      "@xs map. (5 >) filter end",
		},
		{
			name:      "unicode before the quote",
			doc:       "\"café😀\" (wl) each",
			character: 10,
			want:      "\"café😀\" each. wl end",
		},
		{
			name: "multiline already on own lines",
			doc: "def f ([str] -- )\n" +
				"    @xs (\n" +
				"        @x wl\n" +
				"    ) each\n" +
				"end",
			line:      2,
			character: 8,
			want: "def f ([str] -- )\n" +
				"    @xs each.\n" +
				"        @x wl\n" +
				"    end\n" +
				"end",
		},
		{
			name: "multiline with body next to the parens",
			doc: "@xs (@x wl\n" +
				"    @y wl) each",
			line:      1,
			character: 4,
			want: "@xs each.\n" +
				"    @x wl\n" +
				"    @y wl\n" +
				"end",
		},
		{
			name: "multiline keeps the body's indentation",
			doc: "(a\n" +
				"b) wl",
			want: "wl.\n" +
				"a\n" +
				"b\n" +
				"end",
		},
		{
			name: "multiline indents with tabs after a tab",
			doc: "\t(a\n" +
				"\t) wl",
			character: 1,
			want: "\twl.\n" +
				"\t\ta\n" +
				"\tend",
		},
		{
			name: "multiline string in the body is unchanged",
			doc: "(\"x\n" +
				"  y\") wl",
			want: "wl.\n" +
				"  \"x\n" +
				"  y\"\n" +
				"end",
		},
		{
			name:      "word on the next line",
			doc:       "(\n  1\n)\nmap",
			line:      3,
			character: 1,
			want:      "map.\n  1\nend",
		},
		{
			name:      "in a definition",
			doc:       "def f (-- [int])\n  [1] (2 *) map\nend",
			line:      1,
			character: 7,
			want:      "def f (-- [int])\n  [1] map. 2 * end\nend",
		},
		{
			name:      "in an if body",
			doc:       "true if\n  [1] (2 *) map\nend",
			line:      1,
			character: 7,
			want:      "true if\n  [1] map. 2 * end\nend",
		},
		{
			name:      "in an else body",
			doc:       "true if 1 else\n  [1] (2 *) map\nend",
			line:      1,
			character: 7,
			want:      "true if 1 else\n  [1] map. 2 * end\nend",
		},
		{
			name:      "in a match arm",
			doc:       "1 match\n  1 : [1] (2 *) map\nend",
			line:      1,
			character: 11,
			want:      "1 match\n  1 : [1] map. 2 * end\nend",
		},
		{
			name:      "in a dict value",
			doc:       "{ \"a\": [1] (2 *) map }",
			character: 13,
			want:      "{ \"a\": [1] map. 2 * end }",
		},
		{
			name:      "in a list",
			doc:       "[ [1] (2 *) map ]",
			character: 7,
			want:      "[ [1] map. 2 * end ]",
		},
		{
			name:      "in a prefix quote",
			doc:       "[[1]] map.\n  (2 *) map\nend",
			line:      1,
			character: 3,
			want:      "[[1]] map.\n  map. 2 * end\nend",
		},
		{
			name:      "multiline with unicode before the paren",
			doc:       "\"😀\" (\n  wl\n) each",
			line:      1,
			character: 2,
			want:      "\"😀\" each.\n  wl\nend",
		},
		{
			name:      "word after the closing paren on the next line",
			doc:       "(1)\n  map",
			line:      1,
			character: 3,
			want:      "map. 1 end",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := prefixQuoteResult(t, tc.doc, tc.line, tc.character)
			if !ok {
				t.Fatal("expected a prefix quote code action")
			}
			if got != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestCodeActionPrefixQuoteUnavailable(t *testing.T) {
	tests := []struct {
		name      string
		doc       string
		line      uint32
		character uint32
	}{
		{name: "quote at the end", doc: "(1 2)", character: 1},
		{name: "quote followed by a string", doc: "(1 2) 'map'", character: 1},
		{name: "quote followed by a keyword", doc: "(1 2) if 1 end", character: 1},
		{name: "quote followed by a quote", doc: "(1) (2) map", character: 1},
		{name: "cursor outside", doc: "1 (2) map", character: 0},
		{name: "comment before the word", doc: "(1) # note\nmap", character: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := prefixQuoteResult(t, tc.doc, tc.line, tc.character); ok {
				t.Fatalf("expected no prefix quote code action, got %q", got)
			}
		})
	}
}

func TestCodeActionIffToIf(t *testing.T) {
	tests := []struct {
		name      string
		doc       string
		line      uint32
		character uint32
		want      string
	}{
		{
			name:      "true and false quotes on one line",
			doc:       "@ok (\"yes\" wl) (\"no\" wl) iff",
			character: 26,
			want:      "@ok if \"yes\" wl else \"no\" wl end",
		},
		{
			name:      "true quote only",
			doc:       "@n 0 > (@items process) iff",
			character: 25,
			want:      "@n 0 > if @items process end",
		},
		{
			name:      "cursor at the start of iff",
			doc:       "true (1) (2) iff wl",
			character: 13,
			want:      "true if 1 else 2 end wl",
		},
		{
			name:      "cursor just after iff",
			doc:       "true (1) (2) iff wl",
			character: 16,
			want:      "true if 1 else 2 end wl",
		},
		{
			name:      "spaces inside the parentheses",
			doc:       "true (  1 ) ( 2  )   iff",
			character: 22,
			want:      "true if 1 else 2 end",
		},
		{
			name:      "empty quotes",
			doc:       "true () () iff",
			character: 12,
			want:      "true if else end",
		},
		{
			name:      "empty true quote only",
			doc:       "true () iff",
			character: 9,
			want:      "true if end",
		},
		{
			name:      "no condition before the quote",
			doc:       "def f (bool --)\n  (1 wl) iff\nend",
			line:      1,
			character: 10,
			want:      "def f (bool --)\n  if 1 wl end\nend",
		},
		{
			name:      "a quote before the two quotes is left",
			doc:       "(0) true (1) (2) iff",
			character: 18,
			want:      "(0) true if 1 else 2 end",
		},
		{
			name:      "nested iff, the inner one",
			doc:       "true (false (1) (2) iff) (3) iff",
			character: 21,
			want:      "true (false if 1 else 2 end) (3) iff",
		},
		{
			name:      "nested iff, the outer one",
			doc:       "true (false (1) (2) iff) (3) iff",
			character: 30,
			want:      "true if false (1) (2) iff else 3 end",
		},
		{
			name:      "unicode before the quotes",
			doc:       "\"café😀\" wl true (1) (2) iff",
			character: 28,
			want:      "\"café😀\" wl true if 1 else 2 end",
		},
		{
			name: "multiline already laid out",
			doc: "def f (bool --)\n" +
				"    (\n" +
				"        \"yes\" wl\n" +
				"    ) (\n" +
				"        \"no\" wl\n" +
				"    ) iff\n" +
				"end",
			line:      5,
			character: 7,
			want: "def f (bool --)\n" +
				"    if\n" +
				"        \"yes\" wl\n" +
				"    else\n" +
				"        \"no\" wl\n" +
				"    end\n" +
				"end",
		},
		{
			name: "multiline true quote only",
			doc: "@ok (\n" +
				"  1 wl\n" +
				"  2 wl\n" +
				") iff wl",
			line:      3,
			character: 3,
			want: "@ok if\n" +
				"  1 wl\n" +
				"  2 wl\n" +
				"end wl",
		},
		{
			name: "multiline with bodies next to the parentheses",
			doc: "@ok (1 wl\n" +
				"    2 wl) (3 wl\n" +
				"    4 wl) iff",
			line:      2,
			character: 11,
			want: "@ok if\n" +
				"    1 wl\n" +
				"    2 wl\n" +
				"else\n" +
				"    3 wl\n" +
				"    4 wl\n" +
				"end",
		},
		{
			name: "one line quotes on separate lines",
			doc: "  @ok (1 wl)\n" +
				"      (2 wl) iff",
			line:      1,
			character: 14,
			want: "  @ok if\n" +
				"      1 wl\n" +
				"  else\n" +
				"      2 wl\n" +
				"  end",
		},
		{
			name: "one line quotes indent with tabs after a tab",
			doc: "\t@ok (1 wl)\n" +
				"\t(2 wl) iff",
			line:      1,
			character: 9,
			want: "\t@ok if\n" +
				"\t\t1 wl\n" +
				"\telse\n" +
				"\t\t2 wl\n" +
				"\tend",
		},
		{
			name: "one line quote takes the indent of the other quote's body",
			doc: "@ok (1 wl) (\n" +
				"  2 wl\n" +
				") iff",
			line:      2,
			character: 3,
			want: "@ok if\n" +
				"  1 wl\n" +
				"else\n" +
				"  2 wl\n" +
				"end",
		},
		{
			name: "iff on its own line",
			doc: "@ok (1) (2)\n" +
				"iff",
			line:      1,
			character: 1,
			want: "@ok if\n" +
				"    1\n" +
				"else\n" +
				"    2\n" +
				"end",
		},
		{
			name: "multiline with an empty quote",
			doc: "@ok () (\n" +
				"  2\n" +
				") iff",
			line:      2,
			character: 3,
			want: "@ok if\n" +
				"else\n" +
				"  2\n" +
				"end",
		},
		{
			name: "comments in the bodies are kept",
			doc: "@ok ( # yes\n" +
				"  1 # one\n" +
				") ( # no\n" +
				"  2\n" +
				"  # two\n" +
				") iff # done",
			line:      5,
			character: 3,
			want: "@ok if\n" +
				"  # yes\n" +
				"  1 # one\n" +
				"else\n" +
				"  # no\n" +
				"  2\n" +
				"  # two\n" +
				"end # done",
		},
		{
			name: "multiline string in a body is unchanged",
			doc: "@ok (\"x \n" +
				"  y\" wl) iff",
			line:      1,
			character: 10,
			want: "@ok if\n" +
				"  \"x \n" +
				"  y\" wl\n" +
				"end",
		},
		{
			name: "multiline with unicode before the quote",
			doc: "\"😀\" wl @ok (\n" +
				"  1\n" +
				") iff",
			line:      2,
			character: 4,
			want: "\"😀\" wl @ok if\n" +
				"  1\n" +
				"end",
		},
		{
			name: "carriage returns are kept",
			doc: "@ok (\r\n" +
				"  1\r\n" +
				") (2) iff\r\n" +
				"3",
			line:      2,
			character: 7,
			want: "@ok if\r\n" +
				"  1\r\n" +
				"else\r\n" +
				"  2\r\n" +
				"end\r\n" +
				"3",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := rewriteActionResult(t, iffToIfTitle, tc.doc, tc.line, tc.character)
			if !ok {
				t.Fatal("expected an iff to if code action")
			}
			if got != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tc.want)
			}
			// The rewrite parses.
			if _, err := NewMShellParser(NewLexer(got, nil)).ParseFile(); err != nil {
				t.Fatalf("the rewrite does not parse: %v\n%s", err, got)
			}
		})
	}
}

func TestCodeActionIffToIfUnavailable(t *testing.T) {
	tests := []struct {
		name      string
		doc       string
		line      uint32
		character uint32
	}{
		{name: "cursor on the condition", doc: "true (1) (2) iff", character: 2},
		{name: "cursor in a quote", doc: "true (1) (2) iff", character: 6},
		{name: "cursor past iff", doc: "true (1) (2) iff wl", character: 17},
		{name: "no quote before iff", doc: "true @q iff", character: 9},
		{name: "iff alone", doc: "iff", character: 1},
		{name: "a word between the quote and iff", doc: "true (1) dup iff", character: 14},
		{name: "comment before iff", doc: "true (1) # note\niff", line: 1, character: 1},
		{name: "comment between the quotes", doc: "true (1) # note\n(2) iff", line: 1, character: 5},
		{name: "prefix quote", doc: "true iff. 1 end", character: 6},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := rewriteActionResult(t, iffToIfTitle, tc.doc, tc.line, tc.character); ok {
				t.Fatalf("expected no iff to if code action, got %q", got)
			}
		})
	}
}

// TestCodeActionsFindCursorInLongLists checks the rewrites in lists of
// more items than itemsAtCursor gives to an action (itemsNearCursor), and
// in a file of many definitions, where the items and the definition at
// the cursor are found by binary search.
func TestCodeActionsFindCursorInLongLists(t *testing.T) {
	const iff, prefix = iffToIfTitle, "Convert to prefix quote"
	pad := strings.Repeat("1 drop ", 20)
	at := func(s string) uint32 { return uint32(len(pad) + len(s)) }
	wrap := func(s string) string { return pad + s + " " + pad }

	var defs strings.Builder
	for i := range 30 {
		fmt.Fprintf(&defs, "def f%d (--)\n    %s(%strue (1) (2) iff %s) drop %s\nend\n", i, pad, pad, pad, pad)
	}
	inDef := func(i int, line string) string {
		lines := strings.Split(defs.String(), "\n")
		lines[3*i+1] = line
		return strings.Join(lines, "\n")
	}
	defLine := "    " + pad + "(" + pad + "true (1) (2) iff " + pad + ") drop " + pad
	defWant := "    " + pad + "(" + pad + "true if 1 else 2 end " + pad + ") drop " + pad
	defAt := uint32(len("    "+pad+"("+pad) + len("true (1) (2) i"))

	tests := []struct {
		name, title, doc string
		line, character  uint32
		want             string
	}{
		{"iff in the middle", iff, wrap("true (1) (2) iff"), 0, at("true (1) (2) i"), wrap("true if 1 else 2 end")},
		{"iff just after its quote", iff, wrap("true (1) (2)iff"), 0, at("true (1) (2)"), wrap("true if 1 else 2 end")},
		{"iff with one quote", iff, wrap("true (1) iff"), 0, at("true (1) i"), wrap("true if 1 end")},
		{"iff last", iff, pad + "true (1) (2) iff", 0, at("true (1) (2) iff"), pad + "true if 1 else 2 end"},
		{"iff and one quote first", iff, "(1) iff " + pad, 0, 5, "if 1 end " + pad},
		{"iff and two quotes first", iff, "(1) (2) iff " + pad, 0, 9, "if 1 else 2 end " + pad},
		{"prefix quote, cursor in the quote", prefix, wrap("[1] (2 *) map"), 0, at("[1] (2"), wrap("[1] map. 2 * end")},
		{"prefix quote, cursor between quote and word", prefix, wrap("[1] (2 *)   map"), 0, at("[1] (2 *) "), wrap("[1] map. 2 * end")},
		{"prefix quote, cursor at the end of the word", prefix, wrap("[1] (2 *) map"), 0, at("[1] (2 *) map"), wrap("[1] map. 2 * end")},
		{"prefix quote last", prefix, pad + "[1] (2 *) map", 0, at("[1] (2 *) m"), pad + "[1] map. 2 * end"},
		{"first definition", iff, defs.String(), 1, defAt, inDef(0, defWant)},
		{"middle definition", iff, defs.String(), 3*14 + 1, defAt, inDef(14, defWant)},
		{"last definition", iff, defs.String(), 3*29 + 1, defAt, inDef(29, defWant)},
	}
	if lines := strings.Split(defs.String(), "\n"); lines[1] != defLine {
		t.Fatalf("definition line is %q, want %q", lines[1], defLine)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := rewriteActionResult(t, tt.title, tt.doc, tt.line, tt.character)
			if !ok {
				t.Fatalf("%q not offered", tt.title)
			}
			if got != tt.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// The errors about `new` on def outputs come with quick fixes, and one
// action fixes them all.
func TestCodeActionFixesNewMarks(t *testing.T) {
	uri := protocol.DocumentURI("file:///new-marks.msh")
	doc := "def a ( -- [int]) [1] end\ndef b ( -- new int) 1 end\n"
	server := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(doc)}}

	actions := codeActionsAt(server, uri, 0, 12, protocol.QuickFix)
	if len(actions) != 1 || actions[0].Title != "Mark this output `new`" {
		t.Fatalf("expected the add-new fix, got %+v", actions)
	}
	edit := actions[0].Edit.Changes[uri][0]
	if edit.NewText != "new " || edit.Range.Start != (protocol.Position{Line: 0, Character: 11}) || edit.Range.End != edit.Range.Start {
		t.Fatalf("unexpected edit %+v", edit)
	}

	actions = codeActionsAt(server, uri, 1, 11, protocol.QuickFix)
	if len(actions) != 1 || actions[0].Title != "Remove `new`" {
		t.Fatalf("expected the remove-new fix, got %+v", actions)
	}
	edit = actions[0].Edit.Changes[uri][0]
	if edit.NewText != "" || edit.Range.Start != (protocol.Position{Line: 1, Character: 11}) || edit.Range.End != (protocol.Position{Line: 1, Character: 15}) {
		t.Fatalf("unexpected edit %+v", edit)
	}

	actions = codeActionsAt(server, uri, 0, 0, sourceFixAll)
	if len(actions) != 1 || len(actions[0].Edit.Changes[uri]) != 2 {
		t.Fatalf("expected one fix-all action with two edits, got %+v", actions)
	}
}

// A bare word in a list that names nothing comes with a quick fix that
// quotes it, and one action, offered wherever the cursor is, quotes every
// such word in the file. Words that are called, patterns and types are left
// alone, and the file checks once the edits are made.
func TestCodeActionQuotesEveryUnknownWordInFile(t *testing.T) {
	uri := protocol.DocumentURI("file:///quote-file.msh")
	doc := "def helper ( -- str) \"h\" end\n" +
		"[git status helper -u] ;\n" +
		"[[printf \"café\\n\"] [grep café]] | ;\n" +
		"[1 2] => [a b]\n" +
		"(f! [cat @f] ;) drop\n"
	server := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(doc)}}

	// On one word: the fix for that word.
	actions := codeActionsAt(server, uri, 1, 6, protocol.QuickFix)
	if len(actions) != 1 || actions[0].Title != "Quote 'status'" || !actions[0].IsPreferred {
		t.Fatalf("expected the fix for status, got %+v", actions)
	}
	edit := actions[0].Edit.Changes[uri][0]
	if edit.NewText != "'status'" || edit.Range.Start != (protocol.Position{Line: 1, Character: 5}) || edit.Range.End != (protocol.Position{Line: 1, Character: 11}) {
		t.Fatalf("unexpected edit %+v", edit)
	}
	// A word that is called has no error, so no fix.
	if actions := codeActionsAt(server, uri, 1, 14, protocol.QuickFix); len(actions) != 0 {
		t.Fatalf("expected no fix on a definition's name, got %+v", actions)
	}

	// Anywhere in the file: every such word at once.
	actions = codeActionsAt(server, uri, 0, 0, sourceFixAll)
	if len(actions) != 1 || actions[0].Title != "Quote literals in file that are strings" || actions[0].Kind != sourceFixAll {
		t.Fatalf("expected the quote-in-file action, got %+v", actions)
	}
	edits := actions[0].Edit.Changes[uri]
	var got []string
	for _, e := range edits {
		got = append(got, e.NewText)
	}
	want := []string{"'git'", "'status'", "'-u'", "'printf'", "'grep'", "'café'", "'cat'"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("quoted %v, want %v", got, want)
	}
	// With no kind asked for, it is offered next to the list's own actions.
	found := false
	for _, a := range codeActionsAt(server, uri, 1, 6) {
		found = found || a.Title == "Quote literals in file that are strings"
	}
	if !found {
		t.Fatalf("the quote-in-file action is not offered when no kind is asked for")
	}

	// The edited file has no errors left.
	fixed := applyTextEdits(t, doc, edits)
	wantText := "def helper ( -- str) \"h\" end\n" +
		"['git' 'status' helper '-u'] ;\n" +
		"[['printf' \"café\\n\"] ['grep' 'café']] | ;\n" +
		"[1 2] => [a b]\n" +
		"(f! ['cat' @f] ;) drop\n"
	if fixed != wantText {
		t.Fatalf("edited text:\n%s\nwant:\n%s", fixed, wantText)
	}
	if diags := (&lspServer{}).computeDiagnostics("", fixed); len(diags) != 0 {
		t.Fatalf("the edited file still has diagnostics: %+v", diags)
	}
}

// applyTextEdits applies edits that do not overlap, last first.
func applyTextEdits(t *testing.T, text string, edits []protocol.TextEdit) string {
	t.Helper()
	doc := newLSPDocument(text)
	offset := func(p protocol.Position) int {
		off := 0
		for i := 0; i < int(p.Line); i++ {
			off += len(doc.Lines[i]) + 1
		}
		units := uint32(0)
		for i, r := range doc.Lines[p.Line] {
			if units >= p.Character {
				return off + i
			}
			units += uint32(len(utf16.Encode([]rune{r})))
		}
		return off + len(doc.Lines[p.Line])
	}
	for i := len(edits) - 1; i >= 0; i-- {
		text = text[:offset(edits[i].Range.Start)] + edits[i].NewText + text[offset(edits[i].Range.End):]
	}
	return text
}

// TestDiagnosticsNewestTextOnly sends many edits at once: the checks of a
// document do not overlap, the last publish is for the newest text, and a
// document closed while its check runs gets nothing from that check.
func TestDiagnosticsNewestTextOnly(t *testing.T) {
	var buf bytes.Buffer
	s := &lspServer{out: bufio.NewWriter(&buf), documents: map[protocol.DocumentURI]*lspDocument{}}
	uri := protocol.DocumentURI("file:///edits.msh")
	for i := range 50 {
		text := "1 wl\n"
		if i%2 == 0 || i == 49 {
			text = "1 \"a\" +\n"
		}
		s.updateDocument(uri, text)
	}
	closed := protocol.DocumentURI("file:///closed.msh")
	line := "1 2 + wl [1 2 3] (1 +) map len wl\n"
	s.updateDocument(closed, strings.Repeat(line, 8000)+"1 \"a\" +\n")
	s.closeDiagnostics(closed)
	for {
		s.diagMu.Lock()
		busy := false
		for _, st := range s.diag {
			busy = busy || st.running
		}
		s.diagMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	var last []protocol.Diagnostic
	n := 0
	for _, part := range strings.Split(buf.String(), "Content-Length: ")[1:] {
		body := part[strings.Index(part, "\r\n\r\n")+4:]
		var msg struct {
			Params protocol.PublishDiagnosticsParams `json:"params"`
		}
		if err := json.Unmarshal([]byte(body), &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Params.URI == closed {
			t.Fatalf("a closed document got diagnostics: %+v", msg.Params.Diagnostics)
		}
		last = msg.Params.Diagnostics
		n++
	}
	if len(last) != 1 {
		t.Fatalf("the last publish is not for the newest text: %+v", last)
	}
	if n >= 50 {
		t.Fatalf("%d publishes for 50 edits made at once; the checks were not coalesced", n)
	}
}

// formatEdits gives each edit as "line:start-end=text".
func formatEdits(edits []protocol.TextEdit) string {
	var out []string
	for _, e := range edits {
		out = append(out, fmt.Sprintf("%d:%d-%d=%s", e.Range.Start.Line, e.Range.Start.Character, e.Range.End.Character, e.NewText))
	}
	return fmt.Sprint(out)
}

// TestRenameReachesEveryBody renames through if arms, match arm bindings
// and bodies, `=>` bindings and prefix quotes, and counts columns in UTF-16
// code units as LSP does.
func TestRenameReachesEveryBody(t *testing.T) {
	cases := []struct {
		text       string
		line, char uint32
		want       string
	}{
		{"1 n!\ntrue if @n wl end\n@n wl\n", 0, 2, "[0:2-4=m! 1:8-10=@m 2:0-2=@m]"},
		{"[1 2] k!\n[3] map. @k len + end drop\n", 0, 6, "[0:6-8=m! 1:9-11=@m]"},
		{"[1 2] => [a b]\n@a @b + wl\n", 1, 1, "[0:10-11=m 1:0-2=@m]"},
		{"5 just match just n : @n wl, none : end\n", 0, 23, "[0:18-19=m 0:22-24=@m]"},
		{"\"😀\" n! @n wl\n", 0, 9, "[0:5-7=m! 0:8-10=@m]"},
		// A definition's variables are its own.
		{"n!\ndef sample ( -- )\n  n!\n  @n\nend\n@n\n", 3, 3, "[2:2-4=m! 3:2-4=@m]"},
	}
	uri := protocol.DocumentURI("file:///rename.msh")
	for _, c := range cases {
		s := &lspServer{documents: map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(c.text)}}
		edit, err := s.rename(protocol.RenameParams{TextDocumentPositionParams: lspAt(uri, c.line, c.char), NewName: "m"})
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		if got := formatEdits(edit.Changes[uri]); got != c.want {
			t.Errorf("%q: got %s, want %s", c.text, got, c.want)
		}
	}
}

// TestDiagnosticColumnsUTF16 puts a diagnostic after characters outside the
// basic plane at the UTF-16 position of its token.
func TestDiagnosticColumnsUTF16(t *testing.T) {
	s := &lspServer{}
	diags := s.computeDiagnostics("", "\"😀😀😀\" 1 +\n")
	if len(diags) != 1 {
		t.Fatalf("diagnostics: %+v", diags)
	}
	if r := diags[0].Range; r.Start.Character != 11 || r.End.Character != 12 {
		t.Fatalf("range %+v, want characters 11-12", r)
	}
}

// TestTypeExprParseErrorPosition places a parse error inside a type
// expression at its token, not at the top of the file, for each form that
// names where the type expression was.
func TestTypeExprParseErrorPosition(t *testing.T) {
	cases := []string{
		"type T = [\n  int,\n]\n",
		"def f (\n  [int,] -- int) end\n",
		"1 as [\n  int,]\n",
	}
	for _, src := range cases {
		diags := (&lspServer{}).computeDiagnostics("", src)
		if len(diags) == 0 {
			t.Fatalf("%q: no diagnostics", src)
		}
		if r := diags[0].Range; r.Start.Line != 1 {
			t.Fatalf("%q: range %+v (%s), want line 1", src, r, diags[0].Message)
		}
	}
}

// TestDiagnosticsShowStartupErrors shows an error in the startup files'
// declarations on every document, as the command line fails every script
// on it.
func TestDiagnosticsShowStartupErrors(t *testing.T) {
	parsed, err := parseMShellInput("type U = [int] | [str]\n", &TokenFile{"init.msh"})
	if err != nil {
		t.Fatal(err)
	}
	s := &lspServer{startupDecls: declarationItems(parsed.Items), startupErrs: []string{"the init file x does not parse"}}
	diags := s.computeDiagnostics("", "1 wl\n")
	if len(diags) != 2 || !strings.Contains(diags[0].Message, "does not parse") || !strings.Contains(diags[1].Message, "init.msh") {
		t.Fatalf("diagnostics: %+v", diags)
	}
}

// TestDiagnosticsStartupFileItself: a document that is one of the startup
// files is checked with only the files before it, as the command line runs
// it, so its definitions do not collide with themselves. Any other document
// still sees every startup file, and a collision names the file.
func TestDiagnosticsStartupFileItself(t *testing.T) {
	dir := t.TempDir()
	stdPath, initPath, other := filepath.Join(dir, "std.msh"), filepath.Join(dir, "init.msh"), filepath.Join(dir, "other.msh")
	stdText := "def stdOne ( -- int) 1 end\n"
	initText := "def initOne ( -- int) stdOne end\ntype InitT = int\n5 as InitT initOne + wl\n"
	s := startupServer(t, dir, [2]string{"std.msh", stdText}, [2]string{"init.msh", initText})
	if diags := s.computeDiagnostics(fileURI(initPath), initText); len(diags) != 0 {
		t.Fatalf("the init file itself: %+v", diags)
	}
	if diags := s.computeDiagnostics(fileURI(stdPath), stdText); len(diags) != 0 {
		t.Fatalf("the standard library itself: %+v", diags)
	}
	diags := s.computeDiagnostics(fileURI(other), "def initOne ( -- int) 2 end\n")
	if len(diags) != 1 || !strings.Contains(diags[0].Message, initPath) {
		t.Fatalf("another document: %+v", diags)
	}
	if diags := s.computeDiagnostics(fileURI(other), "initOne stdOne + wl\n"); len(diags) != 0 {
		t.Fatalf("another document using the startup files: %+v", diags)
	}
}

// TestDiagnosticsStartupDefErrors: an error in a startup def's body shows
// where the def is called, not on every document, and in the startup file
// itself when it is open.
func TestDiagnosticsStartupDefErrors(t *testing.T) {
	dir := t.TempDir()
	initPath, other := filepath.Join(dir, "init.msh"), filepath.Join(dir, "other.msh")
	initText := "def badBody (int -- int) \"oops\" end\ndef good ( -- int) 1 end\n"
	s := startupServer(t, dir, [2]string{"init.msh", initText})
	if diags := s.computeDiagnostics(fileURI(other), "good wl\n"); len(diags) != 0 {
		t.Fatalf("a document that does not call it: %+v", diags)
	}
	if diags := s.computeDiagnostics(fileURI(other), "5 badBody wl\n"); len(diags) != 1 || !strings.Contains(diags[0].Message, "its body has a type error") {
		t.Fatalf("a document that calls it: %+v", diags)
	}
	if diags := s.computeDiagnostics(fileURI(initPath), initText); len(diags) != 1 || diags[0].Range.Start.Line != 0 {
		t.Fatalf("the init file itself: %+v", diags)
	}
}

// TestDiagnosticsAfterStartupTopLevel: a document is checked after the
// startup files' top-level code, as the command line checks a script: it
// may use the variables and the stack init.msh leaves. A startup file
// whose top level does not check shows on every document, as the command
// line then runs no script.
func TestDiagnosticsAfterStartupTopLevel(t *testing.T) {
	dir := t.TempDir()
	initPath := filepath.Join(dir, "init.msh")
	uri := fileURI(filepath.Join(dir, "other.msh"))

	s := startupServer(t, dir, [2]string{"init.msh", "5 base!\n\"left\"\n"})
	if diags := s.computeDiagnostics(uri, "@base 1 + wl wl\n"); len(diags) != 0 {
		t.Fatalf("a document using init.msh's variable and stack: %+v", diags)
	}
	if diags := s.computeDiagnostics(uri, "@base \"a\" + wl\n"); len(diags) != 1 {
		t.Fatalf("a document misusing init.msh's variable: %+v", diags)
	}

	s = startupServer(t, dir, [2]string{"init.msh", "5 base!\n1 \"a\" +\n"})
	diags := s.computeDiagnostics(uri, "1 wl\n")
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "top-level code does not check") || !strings.Contains(diags[0].Message, initPath) {
		t.Fatalf("init.msh's top level does not check: %+v", diags)
	}
	if diags := s.computeDiagnostics(uri, "@base wl\n"); len(diags) != 2 {
		t.Fatalf("init.msh's top level did not run, so its variable is unset: %+v", diags)
	}
}

// declarationAt is the locations goto declaration gives at line:char of
// text, as "uri line:start-end".
func declarationAt(t *testing.T, s *lspServer, uri protocol.DocumentURI, text string, line, char uint32) []string {
	t.Helper()
	doc := newLSPDocument(text)
	s.documents = map[protocol.DocumentURI]*lspDocument{uri: doc}
	var out []string
	for _, loc := range s.declaration(lspAt(uri, line, char)) {
		out = append(out, fmt.Sprintf("%s %d:%d-%d", loc.URI, loc.Range.Start.Line, loc.Range.Start.Character, loc.Range.End.Character))
	}
	return out
}

// TestDeclarationInDocument: goto declaration on a type name, an enum
// name, an enum member and a definition goes to its declaration in the
// document, counting columns in UTF-16 code units; a word in a string or
// a builtin type has none.
func TestDeclarationInDocument(t *testing.T) {
	uri := protocol.DocumentURI("file:///decl.msh")
	text := "type P = {a: Shape}\n" +
		"enum Shape = circle float | dot end\n" +
		"enum Box[a] = box [a] | empty end\n" +
		"def area (Box[int] Shape -- P)\n" +
		"    match circle r : 1, Shape s : 2, end\n" +
		"end\n" +
		"\"😀\" 2.0 circle area \"Shape\" as Json\n"
	cases := []struct {
		line, char uint32
		want       string
	}{
		{0, 14, "file:///decl.msh 1:5-10"},  // Shape in a type body
		{3, 10, "file:///decl.msh 2:5-8"},   // Box in Box[int]
		{3, 20, "file:///decl.msh 1:5-10"},  // Shape in a signature
		{3, 28, "file:///decl.msh 0:5-6"},   // P in a signature
		{4, 12, "file:///decl.msh 1:13-19"}, // circle as a pattern
		{4, 26, "file:///decl.msh 1:5-10"},  // Shape as a type pattern
		{6, 10, "file:///decl.msh 1:13-19"}, // circle after a non-BMP rune
		{6, 16, "file:///decl.msh 3:4-8"},   // area, the definition
		{6, 23, ""},                         // Shape in a string
		{6, 33, ""},                         // the builtin Json
	}
	s := &lspServer{}
	for _, c := range cases {
		got := strings.Join(declarationAt(t, s, uri, text, c.line, c.char), ", ")
		if got != c.want {
			t.Errorf("%d:%d: got %q, want %q", c.line, c.char, got, c.want)
		}
	}
}

// TestDeclarationInStartupFile: a name declared in a startup file goes to
// that file, unless the document is that file or one before it.
func TestDeclarationInStartupFile(t *testing.T) {
	dir := t.TempDir()
	stdPath, initPath := filepath.Join(dir, "std.msh"), filepath.Join(dir, "init.msh")
	s := startupServer(t, dir, [2]string{"std.msh", "def stdOne ( -- int) 1 end\n"},
		[2]string{"init.msh", "# é\nenum Color = red | green end\ntype Pt = {px: int}\n"})
	other := fileURI(filepath.Join(dir, "other.msh"))
	text := "green stdOne { px: 1 } as Pt Color\n"
	for _, c := range []struct {
		char uint32
		want string
	}{
		{1, string(fileURI(initPath)) + " 1:19-24"},
		{8, string(fileURI(stdPath)) + " 0:4-10"},
		{26, string(fileURI(initPath)) + " 2:5-7"},
		{29, string(fileURI(initPath)) + " 1:5-10"},
	} {
		got := strings.Join(declarationAt(t, s, other, text, 0, c.char), ", ")
		if got != c.want {
			t.Errorf("0:%d: got %q, want %q", c.char, got, c.want)
		}
	}
	// The standard library is checked without the init file, so the init
	// file's declarations are not its own.
	if got := declarationAt(t, s, fileURI(stdPath), "green\n", 0, 1); len(got) != 0 {
		t.Errorf("the standard library itself: %v", got)
	}
}

// TestDeclarationInBuiltInStdLib: the standard library is in the binary,
// so the declaration of one of its names is in a copy of its text that the
// first such request writes to a temporary file. A document that is that
// copy is the standard library itself: it is checked alone, so its
// definitions do not collide with the built-in ones.
func TestDeclarationInBuiltInStdLib(t *testing.T) {
	t.Setenv("MSHINIT", filepath.Join(t.TempDir(), "no-init.msh"))
	files, _, err := loadStartupFilesForLSP()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !files[0].stdLib {
		t.Fatalf("startup files: %d, want only the built-in standard library", len(files))
	}
	s := &lspServer{startupFiles: files}
	s.stdlibDefs, s.startupDecls = joinStartupFiles(files)
	other := fileURI(filepath.Join(t.TempDir(), "other.msh"))

	// A document that is not the standard library defines one of its names.
	if diags := s.computeDiagnostics(other, "def chunk ( -- int) 1 end\n"); len(diags) != 1 {
		t.Fatalf("a document defining chunk: %+v", diags)
	}
	if s.stdLibCopy != "" {
		t.Fatalf("the copy %s was written before any declaration request", s.stdLibCopy)
	}

	got := declarationAt(t, s, other, "chunk\n", 0, 1)
	if len(got) != 1 {
		t.Fatalf("declaration of chunk: %v", got)
	}
	copyPath := s.stdLibCopy
	if copyPath == "" || filepath.Base(copyPath) != "std.msh" {
		t.Fatalf("the copy's path is %q", copyPath)
	}
	copyURI := fileURI(copyPath)
	var line, start, end int
	if _, err := fmt.Sscanf(strings.TrimPrefix(got[0], string(copyURI)+" "), "%d:%d-%d", &line, &start, &end); err != nil {
		t.Fatalf("declaration %q is not in %s: %v", got[0], copyURI, err)
	}
	written, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != lib.Std {
		t.Fatalf("the copy differs from the built-in standard library")
	}
	if text := strings.Split(lib.Std, "\n")[line]; !strings.HasPrefix(text, "def chunk ") || text[start:end] != "chunk" {
		t.Fatalf("the declaration is at line %d, %q", line, text)
	}

	// The same file again, and the copy checks as the standard library.
	if again := declarationAt(t, s, other, "chunk\n", 0, 1); len(again) != 1 || again[0] != got[0] {
		t.Fatalf("second declaration request: %v, want %v", again, got)
	}
	if diags := s.computeDiagnostics(copyURI, lib.Std); len(diags) != 0 {
		t.Fatalf("the copy of the standard library: %+v", diags)
	}

	s.removeStdLibCopy()
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatalf("the copy is still there after the server stopped: %v", err)
	}
}

// TestTreatAsStdLibCommand: a file named std.msh that defines the built-in
// standard library's names is offered a code action on those definitions,
// and the command it sends makes the server check that document alone, as
// the standard library. Other documents still get the built-in one.
func TestTreatAsStdLibCommand(t *testing.T) {
	t.Setenv("MSHINIT", filepath.Join(t.TempDir(), "no-init.msh"))
	files, _, err := loadStartupFilesForLSP()
	if err != nil {
		t.Fatal(err)
	}
	s := &lspServer{startupFiles: files, out: bufio.NewWriter(io.Discard)}
	s.stdlibDefs, s.startupDecls = joinStartupFiles(files)
	dir := t.TempDir()
	std, other := fileURI(filepath.Join(dir, "std.msh")), fileURI(filepath.Join(dir, "other.msh"))
	redefines := "def chunk ( -- int) 1 end\n"
	actionsAt := func(uri protocol.DocumentURI, text string) []protocol.CodeAction {
		s.documents = map[protocol.DocumentURI]*lspDocument{uri: newLSPDocument(text)}
		var out []protocol.CodeAction
		for _, a := range codeActionsAt(s, uri, 0, 4) {
			if a.Command != nil {
				out = append(out, a)
			}
		}
		return out
	}

	// The definition collides in both files; only std.msh gets the offer.
	if diags := s.computeDiagnostics(other, redefines); len(diags) != 1 {
		t.Fatalf("other.msh: %+v", diags)
	}
	if got := actionsAt(other, redefines); len(got) != 0 {
		t.Fatalf("other.msh is offered %+v", got)
	}
	if diags := s.computeDiagnostics(std, lib.Std); len(diags) == 0 {
		t.Fatalf("std.msh has no errors before the command")
	}
	got := actionsAt(std, redefines)
	if len(got) != 1 || got[0].Title != treatAsStdLibTitle || got[0].Command.Command != treatAsStdLibCommand ||
		len(got[0].Command.Arguments) != 1 || got[0].Command.Arguments[0] != string(std) {
		t.Fatalf("std.msh is offered %+v", got)
	}

	for _, bad := range []protocol.ExecuteCommandParams{
		{Command: "mshell.other", Arguments: []any{string(std)}},
		{Command: treatAsStdLibCommand},
		{Command: treatAsStdLibCommand, Arguments: []any{5}},
	} {
		if err := s.executeCommand(bad); err == nil {
			t.Errorf("executeCommand(%+v) gave no error", bad)
		}
	}

	// The open document is checked again, as a new document.
	before := newLSPDocument(lib.Std)
	s.documents = map[protocol.DocumentURI]*lspDocument{std: before}
	if err := s.executeCommand(protocol.ExecuteCommandParams{Command: got[0].Command.Command, Arguments: got[0].Command.Arguments}); err != nil {
		t.Fatal(err)
	}
	after := s.documents[std]
	if after == before || after.Text != before.Text {
		t.Fatalf("the open document was not replaced by one to check again")
	}
	if diags := s.checked(std, after).diags; len(diags) != 0 {
		t.Fatalf("std.msh after the command: %d errors, first %+v", len(diags), diags[0])
	}
	if got := actionsAt(std, redefines); len(got) != 0 {
		t.Fatalf("std.msh is still offered %+v", got)
	}
	// A type error in the standard library's own body is still reported.
	if diags := s.computeDiagnostics(std, "def wrongBody (int -- int) \"x\" end\n"); len(diags) != 1 {
		t.Fatalf("a wrong body in std.msh: %+v", diags)
	}
	if diags := s.computeDiagnostics(other, redefines); len(diags) != 1 {
		t.Fatalf("other.msh after the command: %+v", diags)
	}
	if diags := s.computeDiagnostics(other, "[1 2 3] 2 chunk len wl\n"); len(diags) != 0 {
		t.Fatalf("other.msh using the standard library: %+v", diags)
	}
}

// lspPositionToRuneOffset is the rune offset in text of an LSP position.
// It reads the whole text, so the server does not use it; tests check edits
// with it.
func lspPositionToRuneOffset(text string, position protocol.Position) (int, bool) {
	line := uint32(0)
	character := uint32(0)
	runes := []rune(text)
	for offset, r := range runes {
		if line == position.Line && character == position.Character {
			return offset, true
		}
		if r == '\n' {
			if line == position.Line {
				return 0, false
			}
			line++
			character = 0
			continue
		}
		character += uint32(utf16.RuneLen(r))
	}
	if line == position.Line && character == position.Character {
		return len(runes), true
	}
	return 0, false
}

// runeOffsetToLSPPosition is the LSP position of a rune offset in text.
func runeOffsetToLSPPosition(text string, target int) protocol.Position {
	line := uint32(0)
	character := uint32(0)
	for offset, r := range []rune(text) {
		if offset >= target {
			break
		}
		if r == '\n' {
			line++
			character = 0
			continue
		}
		character += uint32(utf16.RuneLen(r))
	}
	return protocol.Position{Line: line, Character: character}
}

func changeAt(sl, sc, el, ec uint32, text string) lspContentChange {
	return lspContentChange{Range: &protocol.Range{
		Start: protocol.Position{Line: sl, Character: sc},
		End:   protocol.Position{Line: el, Character: ec},
	}, Text: text}
}

func TestApplyChanges(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		changes []lspContentChange
		want    string
	}{
		{"insert", "ab\ncd", []lspContentChange{changeAt(1, 1, 1, 1, "X")}, "ab\ncXd"},
		{"delete across lines", "ab\ncd\nef", []lspContentChange{changeAt(0, 1, 2, 1, "")}, "af"},
		{"replace with lines", "ab", []lspContentChange{changeAt(0, 1, 0, 2, "1\n2\n")}, "a1\n2\n"},
		{"insert at the start", "ab", []lspContentChange{changeAt(0, 0, 0, 0, "X")}, "Xab"},
		{"insert at the end", "ab\n", []lspContentChange{changeAt(1, 0, 1, 0, "X")}, "ab\nX"},
		{"into an empty text", "", []lspContentChange{changeAt(0, 0, 0, 0, "X")}, "X"},
		{"UTF-16 columns", "😀a😀b", []lspContentChange{changeAt(0, 3, 0, 5, "")}, "😀ab"},
		{"carriage return stays", "ab\r\ncd", []lspContentChange{changeAt(0, 2, 0, 2, "X")}, "abX\r\ncd"},
		{"past the line end", "ab\ncd", []lspContentChange{changeAt(0, 9, 0, 9, "X")}, "abX\ncd"},
		{"past the last line", "ab", []lspContentChange{changeAt(5, 0, 5, 0, "X")}, "abX"},
		{"each on the text before", "abc", []lspContentChange{changeAt(0, 0, 0, 1, "xy"), changeAt(0, 2, 0, 3, "")}, "xyc"},
		{"whole text", "abc", []lspContentChange{{Text: "new"}}, "new"},
		{"whole text then a range", "abc", []lspContentChange{{Text: "new"}, changeAt(0, 0, 0, 1, "N")}, "New"},
	}
	s := &lspServer{}
	for _, c := range cases {
		if got := s.applyChanges(c.text, c.changes); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestApplyChangesRandom makes random edits, in batches, and checks each
// against the same edit made on runes.
func TestApplyChangesRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pieces := []string{"a", "b", " ", "\n", "\r\n", "é", "😀", "(", "end"}
	randText := func(n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		return b.String()
	}
	// randPos is a valid position in text.
	randPos := func(text string) protocol.Position {
		runes := []rune(text)
		return runeOffsetToLSPPosition(text, rng.Intn(len(runes)+1))
	}
	s := &lspServer{}
	text := randText(40)
	for i := range 5000 {
		want := text
		var batch []lspContentChange
		for range 1 + rng.Intn(3) {
			a, b := randPos(want), randPos(want)
			ao, _ := lspPositionToRuneOffset(want, a)
			bo, _ := lspPositionToRuneOffset(want, b)
			if bo < ao {
				a, b, ao, bo = b, a, bo, ao
			}
			insert := randText(rng.Intn(4))
			runes := []rune(want)
			want = string(runes[:ao]) + insert + string(runes[bo:])
			batch = append(batch, lspContentChange{Range: &protocol.Range{Start: a, End: b}, Text: insert})
		}
		got := s.applyChanges(text, batch)
		if got != want {
			t.Fatalf("edit %d: %+v on %q: got %q, want %q", i, batch, text, got, want)
		}
		text = got
		if len(text) > 400 {
			text = randText(40)
		}
	}
}

// TestDidChangeIncremental sends a document's edits as the client does:
// ranges, and a change to the whole text with no range.
func TestDidChangeIncremental(t *testing.T) {
	s := &lspServer{out: bufio.NewWriter(io.Discard), documents: map[protocol.DocumentURI]*lspDocument{}}
	send := func(method, params string) {
		t.Helper()
		if _, err := s.handleMessage(&jsonrpcMessage{Method: method, Params: json.RawMessage(params)}); err != nil {
			t.Fatal(err)
		}
	}
	uri := "file:///inc.msh"
	send("textDocument/didOpen", `{"textDocument":{"uri":"`+uri+`","languageId":"mshell","version":1,"text":"1 wl\n2 wl\n"}}`)
	send("textDocument/didChange", `{"textDocument":{"uri":"`+uri+`","version":2},"contentChanges":[`+
		`{"range":{"start":{"line":1,"character":0},"end":{"line":1,"character":1}},"text":"20"},`+
		`{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":0}},"text":"0 wl\n"}]}`)
	if got := s.documents[protocol.DocumentURI(uri)].Text; got != "0 wl\n1 wl\n20 wl\n" {
		t.Fatalf("after ranges: %q", got)
	}
	send("textDocument/didChange", `{"textDocument":{"uri":"`+uri+`","version":3},"contentChanges":[{"text":"3 wl\n"}]}`)
	if got := s.documents[protocol.DocumentURI(uri)].Text; got != "3 wl\n" {
		t.Fatalf("after the whole text: %q", got)
	}
}

// TestRequestsWhileDiagnosticsRun serves requests on a document while its
// diagnostics are worked out on their goroutine, as the server does; run
// with -race, it shows the two share the document's parse and check
// safely.
func TestRequestsWhileDiagnosticsRun(t *testing.T) {
	s := &lspServer{out: bufio.NewWriter(io.Discard), documents: map[protocol.DocumentURI]*lspDocument{}}
	uri := protocol.DocumentURI("file:///busy.msh")
	for i := range 100 {
		text := fmt.Sprintf("def f (int -- int) %d + end\n[1 2] (f) map wl\n[a b] wl\n1 \"a\" +\n", i)
		s.updateDocument(uri, text)
		for line := range uint32(4) {
			codeActionsAt(s, uri, line, 8)
			s.hover(protocol.HoverParams{TextDocumentPositionParams: lspAt(uri, 1, 8)})
			s.declaration(lspAt(uri, 1, 8))
		}
	}
	for {
		s.diagMu.Lock()
		busy := s.diag[uri] != nil && s.diag[uri].running
		s.diagMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
}
