package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/csv"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	// "golang.org/x/term"
	"crypto/md5"
	"golang.org/x/net/html"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"net/http"
	"net/url"
	_ "time/tzdata"
	"unicode"
	"unicode/utf8"
	"golang.org/x/term"
	// "net/http/httputil"
)

var oleAutomationEpoch = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
var randomFixedRand = rand.New(rand.NewSource(1))

type MShellStack []MShellObject

func (objList *MShellStack) Peek() (MShellObject, error) {
	if len(*objList) == 0 {
		return nil, fmt.Errorf("Empty stack")
	}
	return (*objList)[len(*objList)-1], nil
}

func (objList *MShellStack) Clear() {
	*objList = (*objList)[:0]
}

func (objList *MShellStack) Pop() (MShellObject, error) {
	if len(*objList) == 0 {
		return nil, fmt.Errorf("Empty stack")
	}
	popped := (*objList)[len(*objList)-1]
	*objList = (*objList)[:len(*objList)-1]
	return popped, nil
}

func (objList *MShellStack) Pop1(t Token) (MShellObject, error) {
	obj1, err := objList.Pop()
	if err != nil {
		return nil, fmt.Errorf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme)
	}
	return obj1, nil
}

// parseIntLiteral converts an integer literal lexeme to its value, honoring the
// 0o/0x/0b base prefixes the lexer accepts (in addition to plain decimal). The
// resulting int carries no record of which base was written; the prefix is
// purely a source-level convenience.
// joinStringItems joins string items with a separator, also after the last
// item when trailing is true. It sizes the result up front, so it allocates once.
// Returns the first item that is not a string, if any.
func joinStringItems(items []MShellObject, sep string, trailing bool) (string, MShellObject) {
	if len(items) == 0 {
		return "", nil
	}

	size := len(sep) * (len(items) - 1)
	if trailing {
		size += len(sep)
	}
	for _, item := range items {
		switch itemTyped := item.(type) {
		case MShellString:
			size += len(itemTyped.Content)
		default:
			return "", item
		}
	}

	var b strings.Builder
	b.Grow(size)
	for i, item := range items {
		if i > 0 {
			b.WriteString(sep)
		}
		switch itemTyped := item.(type) {
		case MShellString:
			b.WriteString(itemTyped.Content)
		}
	}
	if trailing {
		b.WriteString(sep)
	}
	return b.String(), nil
}

// parseDateTimeLiteral converts a DATETIME token lexeme, like 2023-10-01T13:01:30,
// into a date/time. Missing time components are zero.
func parseDateTimeLiteral(lexeme string) *MShellDateTime {
	year, _ := strconv.Atoi(lexeme[0:4])
	month, _ := strconv.Atoi(lexeme[5:7])
	day, _ := strconv.Atoi(lexeme[8:10])

	hour := 0
	minute := 0
	second := 0
	if len(lexeme) >= 13 {
		hour, _ = strconv.Atoi(lexeme[11:13])
	}

	if len(lexeme) >= 16 {
		minute, _ = strconv.Atoi(lexeme[14:16])
	}

	if len(lexeme) >= 19 {
		second, _ = strconv.Atoi(lexeme[17:19])
	}

	dt := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	return &MShellDateTime{Time: dt, OriginalString: lexeme}
}

func parseIntLiteral(s string) (int, error) {
	body := s
	neg := false
	if strings.HasPrefix(body, "-") {
		neg = true
		body = body[1:]
	}
	base := 10
	if len(body) > 2 && body[0] == '0' {
		switch body[1] {
		case 'o', 'O':
			base, body = 8, body[2:]
		case 'x', 'X':
			base, body = 16, body[2:]
		case 'b', 'B':
			base, body = 2, body[2:]
		}
	}
	v, err := strconv.ParseInt(body, base, 64)
	if err != nil {
		return 0, err
	}
	if neg {
		v = -v
	}
	return int(v), nil
}

// parseInBase parses a string as an integer in the given base (2-36), used by
// the 'fromBase' builtin. Surrounding whitespace and an optional sign are
// tolerated, as is a redundant 0o/0x/0b prefix when it matches the base (so
// "0o644" and "644" both parse under base 8).
func parseInBase(s string, base int) (int, error) {
	body := strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(body, "-") {
		neg = true
		body = body[1:]
	} else if strings.HasPrefix(body, "+") {
		body = body[1:]
	}
	if len(body) > 2 && body[0] == '0' {
		switch body[1] {
		case 'o', 'O':
			if base == 8 {
				body = body[2:]
			}
		case 'x', 'X':
			if base == 16 {
				body = body[2:]
			}
		case 'b', 'B':
			if base == 2 {
				body = body[2:]
			}
		}
	}
	v, err := strconv.ParseInt(body, base, 64)
	if err != nil {
		return 0, err
	}
	if neg {
		v = -v
	}
	return int(v), nil
}

// Returns two objects from the stack.
// obj1, obj2 := stack.Pop2(t)
// obj1 was on top of the stack, obj2 was below it.
func (objList *MShellStack) Pop2(t Token) (MShellObject, MShellObject, error) {
	obj1, err := objList.Pop1(t)
	if err != nil {
		return nil, nil, err
	}
	obj2, err := objList.Pop()
	if err != nil {
		return nil, nil, fmt.Errorf("%d:%d: Cannot do '%s' operation on a stack with only one item.\n", t.Line, t.Column, t.Lexeme)
	}

	return obj1, obj2, nil
}

// Returns three objects from the stack.
// obj1, obj2, obj3 := stack.Pop3(t)
// obj1 was on top of the stack, obj2 was below it, and obj3 was below that.
func (objList *MShellStack) Pop3(t Token) (MShellObject, MShellObject, MShellObject, error) {
	obj1, obj2, err := objList.Pop2(t)
	if err != nil {
		return nil, nil, nil, err
	}

	obj3, err := objList.Pop()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%d:%d: Cannot do '%s' operation on a stack with only two items.\n", t.Line, t.Column, t.Lexeme)
	}
	return obj1, obj2, obj3, nil
}

// Returns four objects from the stack.
// obj1, obj2, obj3, obj4 := stack.Pop4(t)
// obj1 was on top, obj4 is at the bottom.
func (objList *MShellStack) Pop4(t Token) (MShellObject, MShellObject, MShellObject, MShellObject, error) {
	obj1, obj2, obj3, err := objList.Pop3(t)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	obj4, err := objList.Pop()
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("%d:%d: Cannot do '%s' operation on a stack with only three items.\n", t.Line, t.Column, t.Lexeme)
	}
	return obj1, obj2, obj3, obj4, nil
}

// resetTo empties the stack and pushes item, reusing the stack's memory.
// Builtins that run a quotation once per element use it so that each
// element doesn't allocate a new stack.
func (objList *MShellStack) resetTo(item MShellObject) {
	*objList = append((*objList)[:0], item)
}

func (objList *MShellStack) Push(obj MShellObject) {
	*objList = append(*objList, obj)
}

func (objList *MShellStack) String() string {
	var builder strings.Builder
	builder.WriteString("Stack contents:\n")
	for i, obj := range *objList {
		strToWrite := fmt.Sprintf("%d: %s\n", i, obj.DebugString())
		builder.WriteString(strToWrite)
	}
	builder.WriteString("End of stack contents\n")
	return builder.String()
}

func getIntOption(dict *MShellDict, key string) (int, bool, error) {
	if val, ok := dict.Items[key]; ok {
		if intObj, ok := val.(MShellInt); ok {
			return intObj.Value, true, nil
		}
		return 0, true, fmt.Errorf("The '%s' option in 'numFmt' must be an int, found a %s (%s)", key, val.TypeName(), val.DebugString())
	}
	return 0, false, nil
}

func getStringOption(dict *MShellDict, key string) (string, bool, error) {
	if val, ok := dict.Items[key]; ok {
		str, err := val.CastString()
		if err != nil {
			return "", true, fmt.Errorf("The '%s' option in 'numFmt' must be a string, found a %s (%s)", key, val.TypeName(), val.DebugString())
		}
		return str, true, nil
	}
	return "", false, nil
}

func getBoolOption(dict *MShellDict, key string) (bool, bool, error) {
	if val, ok := dict.Items[key]; ok {
		boolObj, ok := val.(MShellBool)
		if !ok {
			return false, true, fmt.Errorf("The '%s' option in 'numFmt' must be a bool, found a %s (%s)", key, val.TypeName(), val.DebugString())
		}
		return boolObj.Value, true, nil
	}
	return false, false, nil
}

func escapeMshellString(input string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range input {
		switch r {
		case '\\':
			b.WriteString("\\\\")
		case '"':
			b.WriteString("\\\"")
		case '\n':
			b.WriteString("\\n")
		case '\t':
			b.WriteString("\\t")
		case '\r':
			b.WriteString("\\r")
		case '\033':
			b.WriteString("\\e")
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// containsNullByte checks if a string contains a null byte, which typically indicates
// the string was incorrectly built from UTF-16 data instead of UTF-8.
// quoteLeftMessage reports a quote run on the current stack (map on a
// Maybe, bind) that did not leave exactly one value in place of the one it
// was given; left is how many it left, negative when it took values below.
func quoteLeftMessage(t Token, word string, left int) string {
	if left < 0 {
		return fmt.Sprintf("%d:%d: The function in '%s' took values from below the one it was given.\n", t.Line, t.Column, word)
	}
	return fmt.Sprintf("%d:%d: The function in '%s' did not return a single value, found %d values.\n", t.Line, t.Column, word, left)
}

// maxAllocCount bounds sizes a builtin computes from an int argument, so
// that an absurd count is a checked failure, not a Go panic.
// It is 1<<40 where int is 64 bits and 1<<28 where int is 32 bits.
// The 32-bit value is small enough that a list of that many items
// still fits in a 4 GB address space.
const maxAllocCount = 1 << (28 + 12*(strconv.IntSize/64))

func containsNullByte(s string) bool {
	return strings.ContainsRune(s, 0)
}

func formatWithSigFigs(num float64, sigfigs int) string {
	if num == 0 {
		return fmt.Sprintf("0.%s", strings.Repeat("0", sigfigs))
	}

	sign := ""
	if num < 0 {
		sign = "-"
		num = -num
	}

	exp := int(math.Floor(math.Log10(num)))
	decimalsNeeded := sigfigs - (exp + 1)

	var digits string
	if decimalsNeeded >= 0 {
		scale := math.Pow10(decimalsNeeded)
		rounded := math.Round(num * scale)
		intVal := int64(rounded)
		digits = fmt.Sprintf("%d", intVal)
		if len(digits) < decimalsNeeded+1 {
			digits = strings.Repeat("0", decimalsNeeded+1-len(digits)) + digits
		}
		decimalPos := len(digits) - decimalsNeeded
		if decimalPos == len(digits) {
			return sign + digits
		}
		left := digits[:decimalPos]
		right := digits[decimalPos:]
		return sign + left + "." + right
	}

	// decimalsNeeded < 0 => round to whole number digits
	roundPow := -decimalsNeeded
	scale := math.Pow10(roundPow)
	rounded := math.Round(num / scale)
	intRounded := int64(rounded) * int64(scale)
	digits = fmt.Sprintf("%d", intRounded)
	return sign + digits
}

func getGroupingOption(dict *MShellDict, key string) ([]int, bool, error) {
	val, ok := dict.Items[key]
	if !ok {
		return nil, false, nil
	}

	list, ok := val.(*MShellList)
	if !ok {
		return nil, true, fmt.Errorf("The '%s' option in 'numFmt' must be a list of ints, found a %s (%s)", key, val.TypeName(), val.DebugString())
	}

	grouping := make([]int, len(list.Items))
	for i, item := range list.Items {
		intItem, ok := item.(MShellInt)
		if !ok {
			return nil, true, fmt.Errorf("The '%s' option in 'numFmt' must be a list of ints, found a %s (%s) at index %d", key, item.TypeName(), item.DebugString(), i)
		}
		if intItem.Value <= 0 {
			return nil, true, checkedErrorf("The '%s' option in 'numFmt' must contain positive integers, found %d at index %d", key, intItem.Value, i)
		}
		grouping[i] = intItem.Value
	}

	return grouping, true, nil
}

func groupIntPart(intPart string, sep string, grouping []int, hasSep bool, hasGrouping bool) string {
	if !hasSep || sep == "" {
		return intPart
	}

	if !hasGrouping {
		grouping = []int{3}
	}
	if len(grouping) == 0 {
		return intPart
	}

	if len(intPart) <= grouping[0] {
		return intPart
	}

	var parts []string
	remaining := intPart
	groupIdx := 0
	for len(remaining) > 0 {
		size := grouping[groupIdx]
		if size <= 0 {
			size = grouping[len(grouping)-1]
		}

		if len(remaining) <= size {
			parts = append(parts, remaining)
			break
		}

		parts = append(parts, remaining[len(remaining)-size:])
		remaining = remaining[:len(remaining)-size]

		if groupIdx < len(grouping)-1 {
			groupIdx++
		}
	}

	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	return strings.Join(parts, sep)
}

type EvalState struct {
	PositionalArgs []string
	LoopDepth      int

	// patternBinds holds the names a list or dict pattern binds until the
	// whole pattern has matched. It is kept to reuse its storage.
	patternBinds []patternBind

	StopOnError           bool
	CallStack             CallStack
	CompletionDefinitions map[string][]MShellDefinition
	PreviousDirectories   []string
	environmentHistory    *EnvironmentHistory

	defIndex    map[string]int
	defIndexLen int

	// frames is the evaluator's frame stack, shared by every Evaluate call,
	// including the ones builtins make to run a quotation. Keeping one
	// slice means its memory is reused rather than allocated per call.
	frames []EvaluationFrame


	// Numeric date order (m/d/y vs d/m/y vs y/m/d) learned from the first unambiguous toDt.
	DateOrder DateOrder

	// EnumMembers and EnumNames hold the declared enums (RegisterDeclarations).
	EnumMembers map[string]EnumMemberInfo
	EnumNames   map[string]bool
	// StartupDecls are the `type` and `enum` declarations of the startup
	// files, which the type checker sees as the script's own.
	StartupDecls []MShellParseItem
	// StartupBase is the type checker's base for the startup files'
	// definitions and declarations, and StartupSession the session their
	// top-level code was checked in, which the script or the interactive
	// shell's lines continue (loadStartupDefinitions).
	StartupBase    *CoreBase
	StartupSession *CoreSession
	// StartupTypeErrors are the type errors in the startup files'
	// top-level code, which was not run.
	StartupTypeErrors []string
	// ReturnedAtTop is set when a `return` ended the code being evaluated
	// rather than a def: the interactive shell exits on it, as a script ends.
	ReturnedAtTop bool
	// typeNames are the declared `type` names, declItems every `type` and
	// `enum` declaration registered so far, and typeEnv the types tryAs and
	// `is` validate against (Validate.go), made when first needed.
	typeNames map[string]bool
	declItems []MShellParseItem
	typeEnv   *runtimeTypes

	// FailureKind is the kind of the last runtime failure, or NoFailure.
	FailureKind FailureKind

	// PromptQuote is the quote setPrompt registered, run before each
	// interactive prompt (Prompt.go), and CursorShape the CursorShape
	// member setCursorShape chose, or "".
	PromptQuote *MShellQuotation
	// RightPromptQuote is the quote setRightPrompt registered.
	RightPromptQuote *MShellQuotation
	CursorShape string
	// Abbrs are the abbreviations abbrAdd added, oldest first (Abbr.go),
	// and AbbrWarnings the lines about abbreviations that never expand and
	// bindings that never fire that the interactive shell has not printed
	// yet. A script never prints them.
	Abbrs        []*abbrEntry
	AbbrWarnings []string
	// bindings and fmBindings are the keymaps of the shell (Bindings.go)
	// and of the file manager (FmBindings.go). shellKeymap and fmKeymap give
	// them with their defaults.
	bindings   keymap[*bindingEntry]
	fmBindings keymap[*fmBindingEntry]
	// lastExitCode is the exit code of the last process to finish, when
	// ranProcess is set.
	lastExitCode int
	ranProcess   bool
	// cancel, when set, stops the evaluation from another goroutine, and
	// failOut takes the messages Fail would print to stderr.
	cancel  *evalCancel
	failOut io.Writer
}

// FailureKind says whether a checked program may stop with a runtime
// failure (design doc, "What we are proving"). Every failure the evaluator
// reports has one, so the soundness tests can fail on a type mismatch.
type FailureKind uint8

const (
	NoFailure FailureKind = iota
	// TypeMismatch is a failure the type checker must prevent: a value of
	// the wrong runtime kind, too few values on the stack, a missing
	// required key, a quote that leaves the wrong number of values. Errors
	// that mean the interpreter itself is wrong count here too, since a
	// checked program must not reach them either.
	TypeMismatch
	// CheckedFailure is a failure a checked program may meet: an index out
	// of range, `?` on none, a missing file, a failed process, bad input
	// text, division by zero, a validation limit.
	CheckedFailure
)

func (kind FailureKind) String() string {
	switch kind {
	case TypeMismatch:
		return "type mismatch"
	case CheckedFailure:
		return "checked"
	default:
		return "none"
	}
}

// reportFailureKind prints each failure's kind after its message when the
// environment variable MSH_ERROR_KIND is set, for the soundness tests.
var reportFailureKind = os.Getenv("MSH_ERROR_KIND") != ""

// checkedError marks an error a checked program may meet, for helpers that
// can fail either way. failErr reads it; any other error is a mismatch.
type checkedError struct{ err error }

func (e checkedError) Error() string { return e.err.Error() }
func (e checkedError) Unwrap() error { return e.err }

// checkedErrorf is fmt.Errorf for a checked error.
func checkedErrorf(format string, args ...any) error {
	return checkedError{fmt.Errorf(format, args...)}
}

// asChecked marks err as a checked error. A nil err stays nil.
func asChecked(err error) error {
	if err == nil {
		return nil
	}
	return checkedError{err}
}

// errKind is the kind of a failure caused by err.
func errKind(err error) FailureKind {
	var checked checkedError
	if errors.As(err, &checked) {
		return CheckedFailure
	}
	return TypeMismatch
}

// declarationItems returns the `type` and `enum` declarations among items.
func declarationItems(items []MShellParseItem) []MShellParseItem {
	var out []MShellParseItem
	for _, item := range items {
		switch item.(type) {
		case *MShellTypeDecl, *MShellEnumDecl:
			out = append(out, item)
		}
	}
	return out
}

// EnumMemberInfo is what the runtime knows about one enum member: its enum,
// how many payload values its constructor takes, and its position in the
// declaration.
type EnumMemberInfo struct {
	EnumName string
	Arity    int
	Ordinal  int
}

// isPatternWord reports whether a match pattern gives word a meaning of its
// own; an enum member with one of these names could not be matched. It is a
// switch, not a map, so matchPattern can skip these words without hashing.
func isPatternWord(word string) bool {
	switch word {
	case "_", "just", "none", "null", "list", "dict",
		"path", "datetime", "rune", "quotation", "maybe", "binary",
		"Maybe", "Json", "Toml", "HtmlNode", "is":
		return true
	}
	return false
}

// RegisterDeclarations records the `type` and `enum` declarations among
// items: a member's name then constructs its value, an enum's name is a
// pattern, and tryAs and `is` can validate against the types (Validate.go).
// A name declared twice, or named like a builtin, a built-in type, a pattern
// word, an earlier declaration or one of defs, is an error, as is a body that
// names an unknown type, refers to itself with nothing in between, or has a
// union of two members of one kind; then nothing from items is recorded.
func (state *EvalState) RegisterDeclarations(items []MShellParseItem, defs []MShellDefinition) error {
	state.ensureBuiltinEnums()
	names := make(map[string]Token)
	for i := range defs {
		if _, ok := names[defs[i].Name]; !ok {
			names[defs[i].Name] = withFile(defs[i].NameToken, defs[i].File)
		}
	}
	taken := func(tok Token) error {
		name := tok.Lexeme
		if prev, ok := names[name]; ok {
			return fmt.Errorf("%s: '%s' is already declared or defined at %s.\n", tokenPosStr(tok), name, tokenPosStr(prev))
		}
		if state.EnumNames[name] {
			return fmt.Errorf("%s: '%s' is already declared as an enum.\n", tokenPosStr(tok), name)
		}
		if state.typeNames[name] {
			return fmt.Errorf("%s: '%s' is already declared as a type.\n", tokenPosStr(tok), name)
		}
		if info, ok := state.EnumMembers[name]; ok {
			return fmt.Errorf("%s: '%s' is already declared as a member of enum '%s'.\n", tokenPosStr(tok), name, info.EnumName)
		}
		if _, ok := BuiltInList[name]; ok {
			return fmt.Errorf("%s: '%s' is the name of a builtin.\n", tokenPosStr(tok), name)
		}
		if isPatternWord(name) {
			return fmt.Errorf("%s: '%s' has a meaning of its own in match patterns.\n", tokenPosStr(tok), name)
		}
		names[name] = tok
		return nil
	}
	for _, item := range items {
		switch d := item.(type) {
		case *MShellEnumDecl:
			if err := taken(withFile(d.NameToken, d.File)); err != nil {
				return err
			}
			for _, m := range d.MemberToks {
				if err := taken(withFile(m, d.File)); err != nil {
					return err
				}
			}
		case *MShellTypeDecl:
			tok := withFile(d.NameToken, d.File)
			if reservedTypeNames[d.Name] || builtinTypeNames()[d.Name] {
				return fmt.Errorf("%s: '%s' is a built-in type.\n", tokenPosStr(tok), d.Name)
			}
			if err := taken(tok); err != nil {
				return err
			}
		}
	}
	if decls := declarationItems(items); len(decls) > 0 {
		// The bodies: types that exist, recursion through a constructor,
		// unions of distinct kinds.
		if err := state.declareRuntimeTypes(decls); err != nil {
			return err
		}
	}
	for _, item := range items {
		switch d := item.(type) {
		case *MShellEnumDecl:
			state.EnumNames[d.Name] = true
			for i, m := range d.Members {
				state.EnumMembers[m] = EnumMemberInfo{EnumName: d.Name, Arity: len(d.MemberPayloads[i]), Ordinal: i}
			}
		case *MShellTypeDecl:
			if state.typeNames == nil {
				state.typeNames = make(map[string]bool)
			}
			state.typeNames[d.Name] = true
		}
	}
	state.declItems = append(state.declItems, declarationItems(items)...)
	return nil
}

// CheckDefinitionNames reports the first definition among added whose name
// is taken: by an earlier definition (in existing, or earlier in added), a
// builtin, or an enum member. Names do not shadow each other (design doc,
// "Names"); without this a later definition would be silently ignored, since
// the first one with a name is the one that runs.
func (state *EvalState) CheckDefinitionNames(existing, added []MShellDefinition) error {
	state.ensureBuiltinEnums()
	seen := make(map[string]Token, len(existing)+len(added))
	for i := range existing {
		if _, ok := seen[existing[i].Name]; !ok {
			seen[existing[i].Name] = withFile(existing[i].NameToken, existing[i].File)
		}
	}
	for i := range added {
		def := &added[i]
		at := withFile(def.NameToken, def.File)
		if prev, ok := seen[def.Name]; ok {
			return fmt.Errorf("%s: '%s' is already defined at %s.\n", tokenPosStr(at), def.Name, tokenPosStr(prev))
		}
		if _, ok := BuiltInList[def.Name]; ok {
			return fmt.Errorf("%s: '%s' is the name of a builtin.\n", tokenPosStr(at), def.Name)
		}
		if info, ok := state.EnumMembers[def.Name]; ok {
			return fmt.Errorf("%s: '%s' is a member of enum '%s'.\n", tokenPosStr(at), def.Name, info.EnumName)
		}
		seen[def.Name] = at
	}
	return nil
}

// tokenPosStr is a token's position for a message: `path:line:col`, or
// `line:col` when the token has no file (standard input).
func tokenPosStr(t Token) string {
	return tokenPos(t)
}

// withFile is tok with its file set, for a message that names where it is.
func withFile(tok Token, file *TokenFile) Token {
	tok.TokenFile = file
	return tok
}

func tokenPos(t Token) string {
	if t.TokenFile != nil && t.TokenFile.Path != "" {
		return fmt.Sprintf("%s:%d:%d", t.TokenFile.Path, t.Line, t.Column)
	}
	return fmt.Sprintf("%d:%d", t.Line, t.Column)
}

// constructEnum runs a member's constructor: it takes the payload values
// from the stack and pushes the enum value.
func (state *EvalState) constructEnum(t *Token, info EnumMemberInfo, stack *MShellStack) *EvalResult {
	if len(*stack) < info.Arity {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: '%s' takes %d value(s) from the stack.\n", t.Line, t.Column, t.Lexeme, info.Arity))
	}
	var e *MShellEnum
	switch info.Arity {
	case 0:
		e = &MShellEnum{}
	case 1:
		// One allocation holds the value and its payload.
		v := &struct {
			MShellEnum
			one [1]MShellObject
		}{}
		v.one[0], _ = stack.Pop()
		v.Payload = v.one[:]
		e = &v.MShellEnum
	default:
		e = &MShellEnum{Payload: make([]MShellObject, info.Arity)}
		for i := info.Arity - 1; i >= 0; i-- {
			e.Payload[i], _ = stack.Pop()
		}
	}
	e.EnumName, e.Member, e.MemberIndex = info.EnumName, t.Lexeme, info.Ordinal
	stack.Push(e)
	return nil
}

// matchEnumPattern matches a pattern that starts with an enum member or an
// enum's name. A member pattern (`circle r`, `empty`) matches that member and
// binds its payloads; an enum's name (`Shape`, `Shape s`) matches any value
// of that enum and binds the value. handled is false when the pattern's first
// word is neither.
// On a match, it sets the bound names in vars.
func (state *EvalState) matchEnumPattern(pattern []MShellParseItem, subject MShellObject, vars map[string]MShellObject) (handled bool, matched bool, result EvalResult) {
	first, ok := pattern[0].(*Token)
	if !ok || first.Type != LITERAL {
		return false, false, SimpleSuccess()
	}
	info, isMember := state.EnumMembers[first.Lexeme]
	if !isMember && !state.EnumNames[first.Lexeme] {
		return false, false, SimpleSuccess()
	}
	binds := pattern[1:]
	for _, b := range binds {
		bt, ok := b.(*Token)
		if !ok || bt.Type != LITERAL {
			start := b.GetStartToken()
			return true, false, state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' in a pattern is followed by names to bind, not '%s'.\n", start.Line, start.Column, first.Lexeme, start.Lexeme))
		}
	}
	value, isEnum := subject.(*MShellEnum)
	if isMember {
		if len(binds) != info.Arity {
			return true, false, state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' has %d payload value(s), and the pattern binds %d.\n", first.Line, first.Column, first.Lexeme, info.Arity, len(binds)))
		}
		if !isEnum || value.Member != first.Lexeme {
			return true, false, SimpleSuccess()
		}
		for i, b := range binds {
			if name := b.(*Token).Lexeme; name != "_" {
				vars[name] = value.Payload[i]
			}
		}
		return true, true, SimpleSuccess()
	}
	if state.EnumNames[first.Lexeme] {
		if len(binds) > 1 {
			return true, false, state.TypeMismatch(fmt.Sprintf("%d:%d: The pattern '%s' binds one name, the value.\n", first.Line, first.Column, first.Lexeme))
		}
		if !isEnum || value.EnumName != first.Lexeme {
			return true, false, SimpleSuccess()
		}
		if len(binds) == 1 {
			if name := binds[0].(*Token).Lexeme; name != "_" {
				vars[name] = subject
			}
		}
		return true, true, SimpleSuccess()
	}
	return false, false, SimpleSuccess()
}

func (state *EvalState) EnvironmentHistory() *EnvironmentHistory {
	if state.environmentHistory == nil {
		state.environmentHistory = NewEnvironmentHistory()
	}
	return state.environmentHistory
}

// RebuildDefinitionIndex records the first index for each name, matching
// the front-to-back, first-match-wins behavior of the linear scan it replaces.
func (state *EvalState) RebuildDefinitionIndex(definitions []MShellDefinition) {
	idx := make(map[string]int, len(definitions))
	for i, def := range definitions {
		if _, exists := idx[def.Name]; !exists {
			idx[def.Name] = i
		}
	}
	state.defIndex = idx
	state.defIndexLen = len(definitions)
}

func (state *EvalState) lookupDefinition(definitions []MShellDefinition, name string) (*MShellDefinition, bool) {
	if state.defIndex == nil || state.defIndexLen != len(definitions) {
		state.RebuildDefinitionIndex(definitions)
	}
	i, ok := state.defIndex[name]
	if !ok || i >= len(definitions) {
		return nil, false
	}
	return &definitions[i], true
}

func (state *EvalState) AddCompletionDefinitions(definitions []MShellDefinition) {
	if state.CompletionDefinitions == nil {
		state.CompletionDefinitions = make(map[string][]MShellDefinition)
	}
	for _, def := range definitions {
		names, err := completionMetadataNames(def)
		if err != nil {
			continue
		}
		for _, name := range names {
			state.CompletionDefinitions[name] = append(state.CompletionDefinitions[name], def)
		}
	}
}

type EvalResult struct {
	Success    bool
	Continue   bool
	BreakNum   int
	ExitCode   int
	ExitCalled bool
}

func (result EvalResult) ShouldPassResultUpStack() bool {
	return !result.Success || result.BreakNum > 0 || result.ExitCalled || result.Continue
}

func (result EvalResult) String() string {
	return fmt.Sprintf("EvalResult: Success: %t, Continue: %t, BreakNum: %d, ExitCode: %d, ExitCalled: %t", result.Success, result.Continue, result.BreakNum, result.ExitCode, result.ExitCalled)
}

// FrameType indicates the type of evaluation frame
type FrameType uint8

const (
	FRAME_NORMAL FrameType = iota // Standard evaluation (definition, quote, if body)
	FRAME_LIST                    // List literal - collect stack into list
	FRAME_DICT                    // Dict value - collect stack for key
	FRAME_FORMATSTRING            // Format string interpolation - collect stack for text
	FRAME_LOOP                    // Loop body - iterate until break
)

// loopMaxIterations is the most times a single 'loop' may run its body.
const loopMaxIterations = 15000000

// EvaluationFrame is one entry on the evaluator's frame stack: a sequence of
// parse items being run, and how far along it is.
//
// The fields read for every token (Objects, Index, Stack, FrameType) come
// first so they share a cache line. The rest are read when a frame starts,
// finishes, or calls a builtin.
type EvaluationFrame struct {
	Objects   []MShellParseItem
	Index     int
	Stack     *MShellStack
	FrameType FrameType

	// Whether to call Context.Close() when this frame is popped. Set only
	// when building the frame's context opened a file for a redirect.
	ShouldCloseContext bool

	// FRAME_LIST, FRAME_DICT, and FRAME_FORMATSTRING: the stack the finished
	// list, dict, or string is pushed onto.
	ParentStack *MShellStack

	// FRAME_DICT: the literal being evaluated, which key of it is being
	// evaluated, and the dict being built.
	ParseDict    *MShellParseDict
	DictKeyIndex int
	Dict         *MShellDict

	// FRAME_FORMATSTRING: the format string being evaluated, which
	// interpolation of it is being evaluated, and the text built so far.
	ParseFormatString *MShellParseFormatString
	FormatIndex       int
	FormatText        *strings.Builder

	// FRAME_LOOP: iterations completed, and the stack size the body must
	// leave unchanged.
	LoopCount        int
	InitialStackSize int

	Definitions   []MShellDefinition
	CallStackItem CallStackItem
	Context       ExecuteContext
}

type ExecuteContext struct {
	StandardInput     io.Reader
	StandardOutput    io.Writer
	StandardError     io.Writer
	Variables         map[string]MShellObject // Mapping from variable name without leading '@' or trailing '!' to object.
	Pbm               IPathBinManager
	PipelineGroup     *PipelineGroup  // Shared process-group coordinator for the pipeline (only set for pipelines)
	LaunchOnce        *sync.Once      // Signals this stage launched, exactly once (only set for pipeline stages)
	ShouldCloseInput  bool
	ShouldCloseOutput bool
	ShouldCloseError  bool
	InPipeline        bool            // True if this is part of a pipeline; foreground handling is done by RunPipeline
}

// opensFiles reports whether Close has anything to close.
func (context *ExecuteContext) opensFiles() bool {
	return context.ShouldCloseInput || context.ShouldCloseOutput || context.ShouldCloseError
}

type fileDescriptorProvider interface {
	Fd() uintptr
}

func streamIsTerminal(stream any, fallback *os.File) bool {
	if stream == nil {
		stream = fallback
	}

	fdProvider, ok := stream.(fileDescriptorProvider)
	if !ok {
		return false
	}

	return IsTerminal(int(fdProvider.Fd()))
}

func (context *ExecuteContext) CloneLessVariables() *ExecuteContext {
	newContext := &ExecuteContext{
		StandardInput:     context.StandardInput,
		StandardOutput:    context.StandardOutput,
		StandardError:     context.StandardError,
		ShouldCloseInput:  context.ShouldCloseInput,
		ShouldCloseOutput: context.ShouldCloseOutput,
		ShouldCloseError:  context.ShouldCloseError,
		Pbm:               context.Pbm,
		InPipeline:        context.InPipeline,
		PipelineGroup:     context.PipelineGroup,
		LaunchOnce:        context.LaunchOnce,
	}

	newContext.Variables = make(map[string]MShellObject)
	return newContext
}

func (context *ExecuteContext) Close() {
	if context.ShouldCloseInput {
		if context.StandardInput != nil {
			if closer, ok := context.StandardInput.(io.Closer); ok {
				closer.Close()
			}
		}
	}

	if context.ShouldCloseOutput {
		if context.StandardOutput != nil {
			if closer, ok := context.StandardOutput.(io.Closer); ok {
				closer.Close()
			}
		}
	}

	if context.ShouldCloseError {
		if context.StandardError != nil {
			if closer, ok := context.StandardError.(io.Closer); ok {
				closer.Close()
			}
		}
	}
}

func SimpleSuccess() EvalResult {
	// Return Eval result with success, 0 exit code, and no break statement
	return EvalResult{true, false, -1, 0, false}
}

// nilIfNothingToDo converts an EvalResult into the form returned by the
// per-token functions that Run calls. It returns nil when Run has nothing to
// do but move on to the next token. Otherwise it returns a pointer to the
// result, which Run must act on: a failure, an exit, a break, or a continue.
//
// Run's callees return a pointer rather than an EvalResult because passing
// the 32-byte struct back up through each layer of the dispatch, once per
// token, was the largest cost in the interpreter loop.
func nilIfNothingToDo(result EvalResult) *EvalResult {
	if result.Success && !result.ExitCalled && result.BreakNum <= 0 && !result.Continue {
		return nil
	}
	// Copy before taking the address, so only this branch allocates.
	escaped := result
	return &escaped
}

// TypeMismatch reports a failure the type checker must prevent.
func (state *EvalState) TypeMismatch(message string) EvalResult {
	return state.Fail(TypeMismatch, message)
}

// CheckedFailure reports a failure a checked program may meet.
func (state *EvalState) CheckedFailure(message string) EvalResult {
	return state.Fail(CheckedFailure, message)
}

// failErr reports a failure caused by err, a checked one when err is
// marked as such (checkedError), a type mismatch otherwise.
func (state *EvalState) failErr(err error, message string) EvalResult {
	return state.Fail(errKind(err), message)
}

// mismatchPtr, checkedPtr and failErrPtr are for functions that return
// *EvalResult.
func (state *EvalState) mismatchPtr(message string) *EvalResult {
	result := state.Fail(TypeMismatch, message)
	return &result
}

func (state *EvalState) checkedPtr(message string) *EvalResult {
	result := state.Fail(CheckedFailure, message)
	return &result
}

func (state *EvalState) failPtrKind(kind FailureKind, message string) *EvalResult {
	result := state.Fail(kind, message)
	return &result
}

// redirectConflictKind is the kind of a redirect that conflicts with one
// obj already has. The checker tracks the streams of a list or pipe, but a
// quote's redirects are not part of its type, and a stored quote keeps the
// redirects earlier code gave it.
func redirectConflictKind(obj MShellObject) FailureKind {
	if _, ok := obj.(*MShellQuotation); ok {
		return CheckedFailure
	}
	return TypeMismatch
}

func (state *EvalState) failErrPtr(err error, message string) *EvalResult {
	result := state.Fail(errKind(err), message)
	return &result
}

// Fail prints message with the call stack and returns a failed result.
func (state *EvalState) Fail(kind FailureKind, message string) EvalResult {
	state.FailureKind = kind
	var out io.Writer = os.Stderr
	if state.failOut != nil {
		out = state.failOut
	}
	if reportFailureKind {
		sep := ""
		if !strings.HasSuffix(message, "\n") {
			sep = "\n"
		}
		defer fmt.Fprintf(out, "%smsh error kind: %s\n", sep, kind)
	}
	// Messages quote user input and file names, which may hold bytes a
	// terminal would execute. Print them visibly instead.
	message = terminalSafeText(message, true)
	// Log message to stderr
	if state.CallStack == nil {
		fmt.Fprintf(out, "No call stack available.\n")
		fmt.Fprint(out, message)
		return EvalResult{false, false, -1, 1, false}
	}

	// fmt.Fprintf(os.Stderr, "Call stack (%d):\n", len(state.CallStack))
	for _, callStackItem := range state.CallStack {
		parseItem := callStackItem.MShellParseItem

		name := terminalSafeText(callStackItem.Name, false)
		if parseItem == nil {
			fmt.Fprintf(out, "%s\n", name)
		} else {
			startToken := parseItem.GetStartToken()
			if startToken.TokenFile != nil {
				fmt.Fprintf(out, "%s:%d:%d %s\n", terminalSafeText(startToken.TokenFile.Path, false), startToken.Line, startToken.Column, name)
			} else {
				fmt.Fprintf(out, "%d:%d %s\n", startToken.Line, startToken.Column, name)
			}
		}
	}

	fmt.Fprint(out, message)
	return EvalResult{false, false, -1, 1, false}
}

type CallStackType int

const (
	CALLSTACKFILE CallStackType = iota
	CALLSTACKLIST
	CALLSTACKDICT
	CALLSTACKFORMATSTRING
	CALLSTACKQUOTE
	CALLSTACKDEF
	CALLSTACKIF
	CALLSTACKMATCH
)

type CallStackItem struct {
	MShellParseItem MShellParseItem
	Name            string
	CallStackType   CallStackType
}

type CallStack []CallStackItem

func (stack *CallStack) Push(item CallStackItem) {
	*stack = append(*stack, item)
}

func (stack *CallStack) Pop() (CallStackItem, error) {
	if len(*stack) == 0 {
		return CallStackItem{}, fmt.Errorf("Empty stack")
	}
	popped := (*stack)[len(*stack)-1]
	*stack = (*stack)[:len(*stack)-1]
	return popped, nil
}

// Evaluate runs objects against stack and returns once they finish.
//
// It is the only evaluator: files, the REPL, and every builtin that runs a
// quotation (map, each, sortBy, ...) come through here. Calls nest, since a
// builtin runs while an outer Evaluate is still going, but they all share
// state.frames. A nested call adds its frames above the ones already there
// and removes them before it returns, so after the first few calls running
// code allocates no frame memory.
//
// A break or continue that finds no loop within this call is returned to the
// caller (for example, a 'break' in an 'each' body ends the 'each' and the
// loop around it). The parser only allows 'return' where it cannot leave
// the Evaluate call it runs in: directly in a body, or in an if or match
// inside one. See checkReturnPlacement.
func (state *EvalState) Evaluate(objects []MShellParseItem, stack *MShellStack, context ExecuteContext, definitions []MShellDefinition, callStackItem CallStackItem) EvalResult {
	base, callStackLen, loopDepth := len(state.frames), len(state.CallStack), state.LoopDepth
	frame := state.pushEvaluateFrame(objects, stack, definitions, callStackItem)
	frame.Context = context
	return state.finishEvaluate(base, callStackLen, loopDepth)
}

// EvaluateQuote runs quotation on stack, with the context its redirects
// describe. Builtins use it to run the quotations they are given.
func (state *EvalState) EvaluateQuote(quotation *MShellQuotation, stack *MShellStack, outerContext ExecuteContext, definitions []MShellDefinition) (EvalResult, error) {
	base, callStackLen, loopDepth := len(state.frames), len(state.CallStack), state.LoopDepth
	callStackItem := CallStackItem{MShellParseItem: quotation, Name: "Quote", CallStackType: CALLSTACKQUOTE}
	frame := state.pushEvaluateFrame(quotation.Tokens, stack, definitions, callStackItem)
	if err := quotation.BuildExecutionContext(&frame.Context, &outerContext); err != nil {
		state.popFrame()
		return EvalResult{}, err
	}
	frame.ShouldCloseContext = frame.Context.opensFiles()
	return state.finishEvaluate(base, callStackLen, loopDepth), nil
}

// pushEvaluateFrame pushes the bottom frame of an Evaluate call. The caller
// sets its Context.
func (state *EvalState) pushEvaluateFrame(objects []MShellParseItem, stack *MShellStack, definitions []MShellDefinition, callStackItem CallStackItem) *EvaluationFrame {
	state.ensureBuiltinEnums()
	if callStackItem.MShellParseItem != nil {
		state.CallStack.Push(callStackItem)
	}
	frame := state.pushEmptyFrame()
	frame.Objects = objects
	frame.Stack = stack
	frame.FrameType = FRAME_NORMAL
	frame.Definitions = definitions
	frame.CallStackItem = callStackItem
	return frame
}

// finishEvaluate runs the frames an Evaluate call pushed above base.
func (state *EvalState) finishEvaluate(base int, callStackLen int, loopDepth int) EvalResult {
	result := state.run(base)

	// After a success every frame above base has already been popped. After
	// a failure, an exit, or a break or continue leaving this call, some
	// remain: close what they opened and drop them, so the caller sees the
	// frame stack, call stack, and loop depth as they were.
	for len(state.frames) > base {
		state.popFrame()
	}
	state.CallStack = state.CallStack[:callStackLen]
	state.LoopDepth = loopDepth
	return result
}

// pushEmptyFrame adds a zeroed frame to the top of state.frames and returns
// it. Frames are filled in place rather than built and copied in, since a
// frame is several cache lines.
//
// It may move state.frames, so a frame pointer taken before the call must
// not be used after it. pushChildFrame returns a fresh parent pointer.
func (state *EvalState) pushEmptyFrame() *EvaluationFrame {
	n := len(state.frames)
	if n < cap(state.frames) {
		// popFrame zeroed this slot.
		state.frames = state.frames[:n+1]
	} else {
		state.frames = append(state.frames, EvaluationFrame{})
	}
	return &state.frames[n]
}

// pushChildFrame pushes a zeroed frame above the current top frame, which
// it returns as parent. The child shares the parent's definitions.
func (state *EvalState) pushChildFrame() (parent *EvaluationFrame, child *EvaluationFrame) {
	child = state.pushEmptyFrame()
	parent = &state.frames[len(state.frames)-2]
	child.Definitions = parent.Definitions
	return parent, child
}

// run executes frames until only the bottom base frames remain.
func (state *EvalState) run(base int) EvalResult {
	for len(state.frames) > base {
		frame := &state.frames[len(state.frames)-1]

		if frame.Index >= len(frame.Objects) {
			if result := state.completeFrame(); result != nil {
				return *result
			}
			continue
		}

		if state.cancel != nil && state.cancel.requested.Load() {
			return cancelledResult()
		}

		token := frame.Objects[frame.Index]
		frame.Index++

		// nil means carry on with the next token. frame must not be used
		// after this call: it may have pushed frames, and a builtin that
		// ran a quotation may have grown (and so moved) state.frames.
		result := state.processToken(token, frame, base)
		if result == nil {
			continue
		}
		if !result.Success || result.ExitCalled {
			return *result
		}

		// A break or continue passed back by a builtin that ran a
		// quotation, such as a 'break' inside an 'each' body.
		if result.BreakNum > 0 {
			if result := state.handleBreak(base, result.BreakNum); result != nil {
				return *result
			}
		} else if result.Continue {
			if result := state.handleContinue(base); result != nil {
				return *result
			}
		}
	}

	return SimpleSuccess()
}

// popFrame removes the top frame, undoing what pushing it did: closing
// files its context opened, popping its call stack entry, and leaving the
// loop if it was one.
func (state *EvalState) popFrame() {
	frame := &state.frames[len(state.frames)-1]
	if frame.ShouldCloseContext {
		frame.Context.Close()
	}
	if frame.CallStackItem.MShellParseItem != nil {
		state.CallStack.Pop()
	}
	if frame.FrameType == FRAME_LOOP {
		state.LoopDepth--
	}
	// Clear the slot so the reused slice doesn't keep the frame's stack,
	// variables, and files reachable.
	*frame = EvaluationFrame{}
	state.frames = state.frames[:len(state.frames)-1]
}

// handleBreak pops frames until it has left breakNum loops. If it reaches
// base first, it returns a result carrying the loops still to leave, for
// the caller of this Evaluate to handle. A break may not leave a format
// string interpolation.
func (state *EvalState) handleBreak(base int, breakNum int) *EvalResult {
	for breakNum > 0 {
		if len(state.frames) == base {
			return &EvalResult{Success: true, BreakNum: breakNum}
		}
		frame := &state.frames[len(state.frames)-1]
		switch frame.FrameType {
		case FRAME_LOOP:
			breakNum--
		case FRAME_FORMATSTRING:
			return state.mismatchPtr(fmt.Sprintf("%s'break' cannot leave a format string interpolation.\n", formatInterpolationLocation(frame.ParseFormatString, frame.FormatIndex)))
		}
		state.popFrame()
	}
	return nil
}

// handleContinue pops frames down to the innermost loop and restarts its
// body. If it reaches base first, it returns a continue result for the
// caller of this Evaluate to handle.
func (state *EvalState) handleContinue(base int) *EvalResult {
	for len(state.frames) > base {
		frame := &state.frames[len(state.frames)-1]
		switch frame.FrameType {
		case FRAME_LOOP:
			// Restarting counts as finishing the iteration.
			return state.finishLoopIteration(frame)
		case FRAME_FORMATSTRING:
			return state.mismatchPtr(fmt.Sprintf("%s'continue' cannot leave a format string interpolation.\n", formatInterpolationLocation(frame.ParseFormatString, frame.FormatIndex)))
		}
		state.popFrame()
	}
	return &EvalResult{Success: true, Continue: true}
}

// handleReturn pops frames until it has popped the frame of the definition
// being run, or reaches base (a 'return' in top-level code).
//
// The parser only allows 'return' directly in a body or in an if or match
// inside one, so the frames above the definition's are all if and match
// bodies, and the return never has to leave this Evaluate call.
func (state *EvalState) handleReturn(base int) {
	for len(state.frames) > base {
		frame := &state.frames[len(state.frames)-1]
		isDefFrame := frame.FrameType == FRAME_NORMAL && frame.CallStackItem.CallStackType == CALLSTACKDEF
		state.popFrame()
		if isDefFrame {
			return
		}
	}
	state.ReturnedAtTop = true
}

// finishLoopIteration checks the loop body left the stack as it found it,
// then starts the next iteration.
func (state *EvalState) finishLoopIteration(frame *EvaluationFrame) *EvalResult {
	if len(*frame.Stack) != frame.InitialStackSize {
		location := ""
		// Quotations built by builtins have no parse quote to point at.
		if q, ok := frame.CallStackItem.MShellParseItem.(*MShellQuotation); ok && q.MShellParseQuote != nil {
			location = fmt.Sprintf("%d:%d: ", q.MShellParseQuote.StartToken.Line, q.MShellParseQuote.StartToken.Column)
		}
		return state.mismatchPtr(fmt.Sprintf("%sStack size changed from %d to %d in loop.\n", location, frame.InitialStackSize, len(*frame.Stack)))
	}
	frame.LoopCount++
	if frame.LoopCount >= loopMaxIterations {
		return state.checkedPtr(fmt.Sprintf("Loop exceeded maximum number of iterations (%d).\n", loopMaxIterations))
	}
	frame.Index = 0
	return nil
}

// completeFrame handles the top frame running out of items.
func (state *EvalState) completeFrame() *EvalResult {
	frame := &state.frames[len(state.frames)-1]

	switch frame.FrameType {
	case FRAME_LIST:
		// Collect the list's own stack into a list on the parent stack.
		list := NewList(len(*frame.Stack))
		copy(list.Items, *frame.Stack)
		frame.ParentStack.Push(list)
		state.popFrame()

	case FRAME_DICT:
		kv := &frame.ParseDict.Items[frame.DictKeyIndex]
		if len(*frame.Stack) != 1 {
			return state.dictValueFailure(kv, len(*frame.Stack))
		}
		frame.Dict.Items[kv.Key] = (*frame.Stack)[0]

		frame.DictKeyIndex++
		if frame.DictKeyIndex < len(frame.ParseDict.Items) {
			// Evaluate the next key's value on the same, now empty, stack.
			frame.Objects = frame.ParseDict.Items[frame.DictKeyIndex].Value
			frame.Index = 0
			*frame.Stack = (*frame.Stack)[:0]
		} else {
			frame.ParentStack.Push(frame.Dict)
			state.popFrame()
		}

	case FRAME_FORMATSTRING:
		fs := frame.ParseFormatString
		if len(*frame.Stack) != 1 {
			return state.mismatchPtr(fmt.Sprintf("%sFormat string interpolation must produce exactly one value, got %d.\n", formatInterpolationLocation(fs, frame.FormatIndex), len(*frame.Stack)))
		}
		text, err := (*frame.Stack)[0].CastString()
		if err != nil {
			return state.mismatchPtr(fmt.Sprintf("%sFormat string interpolation must produce a str, path, or int, got %s.\n", formatInterpolationLocation(fs, frame.FormatIndex), (*frame.Stack)[0].TypeName()))
		}
		frame.FormatText.WriteString(text)
		frame.FormatIndex++
		frame.FormatText.WriteString(fs.ChunkText(frame.FormatIndex))

		if frame.FormatIndex < len(fs.Interpolations) {
			// Evaluate the next interpolation on the same, now empty, stack.
			frame.Objects = fs.Interpolations[frame.FormatIndex]
			frame.Index = 0
			*frame.Stack = (*frame.Stack)[:0]
		} else {
			frame.ParentStack.Push(MShellString{frame.FormatText.String()})
			state.popFrame()
		}

	case FRAME_LOOP:
		return state.finishLoopIteration(frame)

	case FRAME_NORMAL:
		state.popFrame()
	}

	return nil
}

// formatInterpolationLocation is the "line:col: " prefix for an error in
// interpolation i of fs.
func formatInterpolationLocation(fs *MShellParseFormatString, i int) string {
	startToken := fs.InterpolationStart(i)
	return fmt.Sprintf("%d:%d: ", startToken.Line, startToken.Column)
}

func (state *EvalState) dictValueFailure(kv *MShellParseDictKeyValue, stackLen int) *EvalResult {
	location := ""
	if len(kv.Value) > 0 {
		startToken := kv.Value[0].GetStartToken()
		location = fmt.Sprintf("%d:%d: ", startToken.Line, startToken.Column)
	}
	if stackLen == 0 {
		return state.mismatchPtr(fmt.Sprintf("%sDictionary key '%s' evaluated to an empty stack.\n", location, kv.Key))
	}
	return state.mismatchPtr(fmt.Sprintf("%sDictionary key '%s' evaluated to a stack with more than one item.\n", location, kv.Key))
}

// pushBodyFrame pushes a frame that runs objects on the top frame's stack
// and with its context, for the body of an if or match.
func (state *EvalState) pushBodyFrame(objects []MShellParseItem, callStackItem CallStackItem) {
	state.CallStack.Push(callStackItem)
	parent, child := state.pushChildFrame()
	child.Objects = objects
	child.Stack = parent.Stack
	child.FrameType = FRAME_NORMAL
	child.CallStackItem = callStackItem
	child.Context = parent.Context
}

// pushQuotationFrame pushes a frame that runs a quotation from the stack on
// the top frame's stack, with the context the quotation's redirects
// describe.
func (state *EvalState) pushQuotationFrame(quotation *MShellQuotation) *EvalResult {
	callStackItem := CallStackItem{MShellParseItem: quotation, Name: "Quote", CallStackType: CALLSTACKQUOTE}
	state.CallStack.Push(callStackItem)
	parent, child := state.pushChildFrame()
	child.CallStackItem = callStackItem
	if err := quotation.BuildExecutionContext(&child.Context, &parent.Context); err != nil {
		state.popFrame()
		return state.checkedPtr(err.Error())
	}
	child.Objects = quotation.Tokens
	child.Stack = parent.Stack
	child.FrameType = FRAME_NORMAL
	child.ShouldCloseContext = child.Context.opensFiles()
	return nil
}

// processToken runs one parse item from frame. It returns nil to carry on
// with the next item, or a result Run must act on.
func (state *EvalState) processToken(token MShellParseItem, frame *EvaluationFrame, base int) *EvalResult {
	stack := frame.Stack

	switch t := token.(type) {
	case *Token:
		// Literals were decoded once at lex time.
		if t.Value != nil {
			stack.Push(t.Value)
			return nil
		}
		if result, handled := state.evalSimpleToken(t, stack, &frame.Context); handled {
			return result
		}
		return state.processTokenToken(token, t, frame, base)

	case *MShellParseList:
		// The list's items run on their own stack, which becomes the list.
		callStackItem := CallStackItem{MShellParseItem: t, Name: "list", CallStackType: CALLSTACKLIST}
		state.CallStack.Push(callStackItem)
		parent, child := state.pushChildFrame()
		child.Objects = t.Items
		child.Stack = &MShellStack{}
		child.FrameType = FRAME_LIST
		child.ParentStack = stack
		child.CallStackItem = callStackItem
		child.Context = parent.Context
		return nil

	case *MShellParseDict:
		if len(t.Items) == 0 {
			stack.Push(NewDict())
			return nil
		}

		// Each key's value runs on the frame's own stack, one key after
		// another; see completeFrame.
		callStackItem := CallStackItem{MShellParseItem: t, Name: "dict", CallStackType: CALLSTACKDICT}
		state.CallStack.Push(callStackItem)
		parent, child := state.pushChildFrame()
		child.Objects = t.Items[0].Value
		child.Stack = &MShellStack{}
		child.FrameType = FRAME_DICT
		child.ParentStack = stack
		child.ParseDict = t
		child.Dict = NewDict()
		child.CallStackItem = callStackItem
		child.Context = parent.Context
		return nil

	case *MShellParseFormatString:
		// Each interpolation runs on the frame's own stack, one after
		// another; see completeFrame.
		callStackItem := CallStackItem{MShellParseItem: t, Name: "format string", CallStackType: CALLSTACKFORMATSTRING}
		state.CallStack.Push(callStackItem)
		parent, child := state.pushChildFrame()
		child.Objects = t.Interpolations[0]
		child.Stack = &MShellStack{}
		child.FrameType = FRAME_FORMATSTRING
		child.ParentStack = stack
		child.ParseFormatString = t
		child.FormatText = &strings.Builder{}
		child.FormatText.WriteString(t.ChunkText(0))
		child.CallStackItem = callStackItem
		child.Context = parent.Context
		return nil

	case *MShellParseGrid:
		return nilIfNothingToDo(state.evaluateParseGrid(t, stack, frame.Context, frame.Definitions))

	case *MShellParseQuote:
		stack.Push(&MShellQuotation{Tokens: t.Items, Variables: frame.Context.Variables, MShellParseQuote: t})
		return nil

	case *MShellParsePrefixQuote:
		// `.fn body end` pushes (body), then calls fn.
		stack.Push(&MShellQuotation{Tokens: t.Items, Variables: frame.Context.Variables, MShellParseQuote: t.Quote})

		// The function name is the lexeme without its trailing '.'.
		lexeme := t.StartToken.Lexeme
		funcToken := Token{
			Line:   t.StartToken.Line,
			Column: t.StartToken.Column,
			Start:  t.StartToken.Start,
			Lexeme: lexeme[:len(lexeme)-1],
			Type:   LITERAL,
		}

		if funcToken.Lexeme == "x" {
			return state.processInterpret(&funcToken, frame)
		}
		if def, ok := state.lookupDefinition(frame.Definitions, funcToken.Lexeme); ok {
			return state.callDefinition(def, t, frame)
		}
		return nilIfNothingToDo(state.evaluateBuiltinToken(funcToken, stack, frame.Context, frame.Definitions))

	case *MShellParseIfBlock:
		return state.processIfBlock(t, frame)

	case *MShellParseMatchBlock:
		return state.processMatchBlock(t, frame)

	case *MShellIndexerList:
		return state.processIndexerList(t, frame)

	case MShellVarstoreList:
		return state.processVarstoreList(t, frame)

	case *MShellGetter:
		return state.processGetter(t, frame)

	case *MShellTypeDecl:
		// Static-only: type declarations have no runtime effect by design.
		return nil

	case *MShellEnumDecl:
		// Enums are recorded before the code runs (RegisterDeclarations).
		return nil

	case *MShellAsCast:
		// Static-only: `as` is a checker hint; no runtime work.
		return nil

	case *MShellTryAs:
		return state.processTryAs(t, frame.Stack)

	default:
		return state.mismatchPtr(fmt.Sprintf("Unknown token type: %T\n", token))
	}
}

// callDefinition runs def, called from callSite (the item that named it).
//
// When callSite is the last item of a plain frame, that frame is reused for
// def rather than a new one pushed (tail call), so tail recursion runs in
// constant space. A frame that must close redirect files when it finishes
// is not reused: def's output may still be going to those files.
func (state *EvalState) callDefinition(def *MShellDefinition, callSite MShellParseItem, frame *EvaluationFrame) *EvalResult {
	// callSite is already an interface value, so storing it here doesn't
	// allocate. Building the item from a Token value would.
	callStackItem := CallStackItem{MShellParseItem: callSite, Name: def.Name, CallStackType: CALLSTACKDEF}

	// Each call has its own variables, and otherwise the caller's context.
	var variables map[string]MShellObject
	if !def.NeverUsesVariables {
		variables = make(map[string]MShellObject)
	}

	if frame.Index == len(frame.Objects) && frame.FrameType == FRAME_NORMAL && !frame.ShouldCloseContext {
		if frame.CallStackItem.MShellParseItem != nil {
			state.CallStack.Pop()
		}
		state.CallStack.Push(callStackItem)
		frame.Objects = def.Items
		frame.Index = 0
		frame.Context.Variables = variables
		frame.CallStackItem = callStackItem
		return nil
	}

	state.CallStack.Push(callStackItem)
	parent, child := state.pushChildFrame()
	child.Objects = def.Items
	child.Stack = parent.Stack
	child.FrameType = FRAME_NORMAL
	child.CallStackItem = callStackItem
	child.Context = parent.Context
	child.Context.Variables = variables
	return nil
}

// ifCondition converts the value an 'if' or 'else if' tests to a bool.
// Integers follow exit code convention: 0 is true.
func ifCondition(obj MShellObject) (condition bool, ok bool) {
	switch typed := obj.(type) {
	case MShellBool:
		return typed.Value, true
	case MShellInt:
		return typed.Value == 0, true
	}
	return false, false
}

// processIfBlock handles if/else-if/else blocks
func (state *EvalState) processIfBlock(ifBlock *MShellParseIfBlock, frame *EvaluationFrame) *EvalResult {
	stack := frame.Stack
	startToken := ifBlock.GetStartToken()

	condObj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot evaluate 'if' on an empty stack.\n", startToken.Line, startToken.Column))
	}
	condition, ok := ifCondition(condObj)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Expected a boolean or integer for if condition, received a %s.\n", startToken.Line, startToken.Column, condObj.TypeName()))
	}
	if condition {
		state.pushBodyFrame(ifBlock.IfBody, CallStackItem{MShellParseItem: ifBlock, Name: "if", CallStackType: CALLSTACKIF})
		return nil
	}

	for _, elseIf := range ifBlock.ElseIfs {
		callStackItem := CallStackItem{MShellParseItem: ifBlock, Name: "else-if-condition", CallStackType: CALLSTACKIF}
		result := state.Evaluate(elseIf.Condition, stack, frame.Context, frame.Definitions, callStackItem)
		// The condition may have run builtins that grew state.frames.
		// Evaluate leaves this frame on top again, possibly moved.
		frame = &state.frames[len(state.frames)-1]
		if !result.Success || result.ExitCalled {
			return nilIfNothingToDo(result)
		}
		if result.BreakNum > 0 {
			return state.mismatchPtr("Encountered break within else-if condition.\n")
		}
		if result.Continue {
			return state.mismatchPtr("Encountered continue within else-if condition.\n")
		}

		elseIfCondObj, err := stack.Pop()
		if err != nil {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Found an empty stack when evaluating else-if condition.\n", startToken.Line, startToken.Column))
		}
		elseIfCondition, ok := ifCondition(elseIfCondObj)
		if !ok {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Expected a boolean or integer for else-if condition, received a %s.\n", startToken.Line, startToken.Column, elseIfCondObj.TypeName()))
		}
		if elseIfCondition {
			state.pushBodyFrame(elseIf.Body, CallStackItem{MShellParseItem: ifBlock, Name: "else-if", CallStackType: CALLSTACKIF})
			return nil
		}
	}

	if len(ifBlock.ElseBody) > 0 {
		state.pushBodyFrame(ifBlock.ElseBody, CallStackItem{MShellParseItem: ifBlock, Name: "else", CallStackType: CALLSTACKIF})
	}
	return nil
}

// processTryAs runs `tryAs T`: it validates the top of the stack against T
// in place and replaces it by `ok` with the same value, or `err` with why
// the value does not conform.
func (state *EvalState) processTryAs(t *MShellTryAs, stack *MShellStack) *EvalResult {
	value, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: 'tryAs' needs a value on the stack.\n", t.Tok.Line, t.Tok.Column))
	}
	conforms, why, err := state.tryValidate(value, t.Target, &t.resolved)
	if err != nil {
		return state.failErrPtr(err, fmt.Sprintf("%d:%d: 'tryAs %s': %s.\n", t.Tok.Line, t.Tok.Column, t.Target.DebugString(), err))
	}
	if conforms {
		stack.Push(newResult(true, value))
	} else {
		stack.Push(newResult(false, MShellString{Content: why}))
	}
	return nil
}

// newResult makes `v ok`, or `v err` when ok is false, in one allocation.
func newResult(ok bool, v MShellObject) *MShellEnum {
	r := &struct {
		MShellEnum
		one [1]MShellObject
	}{}
	r.one[0] = v
	r.Payload = r.one[:]
	r.EnumName, r.Member, r.MemberIndex = "Result", "ok", 0
	if !ok {
		r.Member, r.MemberIndex = "err", 1
	}
	return &r.MShellEnum
}

// processMatchBlock handles match...end blocks
func (state *EvalState) processMatchBlock(matchBlock *MShellParseMatchBlock, frame *EvaluationFrame) *EvalResult {
	matchBlock.assertAssertiveInvariant()
	stack := frame.Stack
	startToken := matchBlock.GetStartToken()

	subject, err := stack.Peek()
	if err != nil {
		return nilIfNothingToDo(state.emptyMatchSubjectFailure(matchBlock))
	}

	for _, arm := range matchBlock.Arms {
		matched, result := state.matchPattern(arm.Pattern, arm.RepeatsWord, subject, startToken, frame.Context.Variables)
		if !result.Success {
			return nilIfNothingToDo(result)
		}
		if matched {
			if arm.Consume {
				stack.Pop()
			}
			state.pushBodyFrame(arm.Body, CallStackItem{MShellParseItem: matchBlock, Name: "match", CallStackType: CALLSTACKMATCH})
			return nil
		}
	}

	return nilIfNothingToDo(state.matchBlockFailure(matchBlock))
}

func (state *EvalState) matchBlockFailure(matchBlock *MShellParseMatchBlock) EvalResult {
	startToken := matchBlock.GetStartToken()
	if matchBlock.Assertive {
		return state.CheckedFailure(fmt.Sprintf("%d:%d: Pattern after '%s' did not match.\n", startToken.Line, startToken.Column, startToken.Lexeme))
	}
	return state.TypeMismatch(fmt.Sprintf("%d:%d: No matching arm found in match block and no wildcard '_' arm provided.\n", startToken.Line, startToken.Column))
}

func (state *EvalState) emptyMatchSubjectFailure(matchBlock *MShellParseMatchBlock) EvalResult {
	startToken := matchBlock.GetStartToken()
	return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot evaluate '%s' on an empty stack.\n", startToken.Line, startToken.Column, startToken.Lexeme))
}

// matchPattern checks if a subject matches a pattern (list of parse items).
// On a match, the names the pattern binds are set in vars. A list or dict
// pattern can fail part way through, so it sets them only once all of it
// has matched.
func (state *EvalState) matchPattern(pattern []MShellParseItem, repeatsWord bool, subject MShellObject, startToken Token, vars map[string]MShellObject) (bool, EvalResult) {
	// Only a word that is not a pattern word can name an enum or a member.
	// Checking first keeps other patterns from paying for the call.
	if first, ok := pattern[0].(*Token); ok && first.Type == LITERAL && !isPatternWord(first.Lexeme) {
		if handled, matched, result := state.matchEnumPattern(pattern, subject, vars); handled {
			return matched, result
		}
	}
	if is, ok := pattern[0].(*MShellIsPattern); ok && len(pattern) == 1 {
		conforms, err := state.validateValue(subject, is.Target, &is.resolved)
		if err != nil {
			return false, state.failErr(err, fmt.Sprintf("%d:%d: 'is %s': %s.\n", is.IsTok.Line, is.IsTok.Column, is.Target.DebugString(), err))
		}
		if !conforms {
			return false, SimpleSuccess()
		}
		if is.Binding.Lexeme != "_" {
			vars[is.Binding.Lexeme] = subject
		}
		return true, SimpleSuccess()
	}
	// Handle multi-token patterns (e.g., "just v" for maybe destructuring,
	// or "<typekeyword> name" for type-test binding).
	if len(pattern) == 2 {
		first, firstOk := pattern[0].(*Token)
		second, secondOk := pattern[1].(*Token)
		if firstOk && secondOk && second.Type == LITERAL {
			if first.Type == LITERAL && first.Lexeme == "just" {
				// Maybe Just destructuring
				var maybeVal Maybe
				var ok bool
				switch m := subject.(type) {
				case Maybe:
					maybeVal = m
					ok = true
				case *Maybe:
					maybeVal = *m
					ok = true
				}
				if !ok || maybeVal.IsNone() {
					return false, SimpleSuccess()
				}
				if second.Lexeme != "_" {
					vars[second.Lexeme] = maybeVal.obj
				}
				return true, SimpleSuccess()
			}
			// `<typekeyword> name`: match on the type, then bind the
			// matched value to name.
			if isTypeKeywordToken(*first) {
				matched, result := state.matchTokenPattern(*first, subject)
				if !result.Success {
					return false, result
				}
				if !matched {
					return false, SimpleSuccess()
				}
				if second.Lexeme != "_" {
					vars[second.Lexeme] = subject
				}
				return true, SimpleSuccess()
			}
		}
	}

	if len(pattern) != 1 {
		return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Match arm pattern must be a single item, 'just <name>', '<type> <name>', or multiple same-kind literals (OR). %s\n", startToken.Line, startToken.Column, matchPatternFormsHint))
	}

	patternItem := pattern[0]

	switch p := patternItem.(type) {
	case *Token:
		matched, result := state.matchTokenPattern(*p, subject)
		return matched, result
	case *MShellParseOrPattern:
		// OR alternatives: match if the subject equals any literal.
		for _, tok := range p.Tokens {
			matched, result := state.matchTokenPattern(tok, subject)
			if !result.Success {
				return false, result
			}
			if matched {
				return true, SimpleSuccess()
			}
		}
		return false, SimpleSuccess()
	case *MShellParseList, *MShellParseDict:
		// A nested pattern can match and bind names before a later
		// position fails, so the names are only set once all of it matches.
		binds := state.patternBinds[:0]
		matched, result := state.matchInnerPattern(p, subject, &binds, repeatsWord)
		if result.Success && matched {
			for _, b := range binds {
				vars[b.name] = b.value
			}
		}
		clear(binds)
		state.patternBinds = binds[:0]
		return matched && result.Success, result
	default:
		return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Unsupported pattern type: %T\n", startToken.Line, startToken.Column, patternItem))
	}
}

// matchTokenPattern matches a single token pattern against a subject.
func (state *EvalState) matchTokenPattern(p Token, subject MShellObject) (bool, EvalResult) {
	// Value literals were decoded once at lex time.
	if p.Value != nil {
		switch p.Type {
		case INTEGER, FLOAT, STRING, SINGLEQUOTESTRING, RUNE:
			eq, err := subject.Equals(p.Value)
			if err != nil {
				return false, SimpleSuccess()
			}
			return eq, SimpleSuccess()
		}
	}

	switch p.Type {
	case LITERAL:
		if p.Lexeme == "_" {
			return true, SimpleSuccess()
		}
		if p.Lexeme == "none" {
			switch m := subject.(type) {
			case Maybe:
				if m.IsNone() {
					return true, SimpleSuccess()
				}
			case *Maybe:
				if m.IsNone() {
					return true, SimpleSuccess()
				}
			}
			return false, SimpleSuccess()
		}
		if p.Lexeme == "null" {
			_, ok := subject.(MShellNull)
			return ok, SimpleSuccess()
		}
		// Type matching keywords
		switch p.Lexeme {
		case "list":
			_, ok := subject.(*MShellList)
			return ok, SimpleSuccess()
		case "dict":
			_, ok := subject.(*MShellDict)
			return ok, SimpleSuccess()
		case "path":
			_, ok := subject.(MShellPath)
			return ok, SimpleSuccess()
		case "datetime":
			_, ok := subject.(*MShellDateTime)
			return ok, SimpleSuccess()
		case "rune":
			_, ok := subject.(MShellRune)
			return ok, SimpleSuccess()
		case "quotation":
			_, ok := subject.(*MShellQuotation)
			return ok, SimpleSuccess()
		case "maybe":
			switch subject.(type) {
			case Maybe, *Maybe:
				return true, SimpleSuccess()
			}
			return false, SimpleSuccess()
		case "binary":
			_, ok := subject.(MShellBinary)
			return ok, SimpleSuccess()
		}
		return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Unknown match pattern literal '%s'. %s\n", p.Line, p.Column, p.Lexeme, matchPatternFormsHint))

	case TYPEINT:
		_, ok := subject.(MShellInt)
		return ok, SimpleSuccess()
	case TYPEFLOAT:
		_, ok := subject.(MShellFloat)
		return ok, SimpleSuccess()
	case STR:
		_, ok := subject.(MShellString)
		return ok, SimpleSuccess()
	case TYPEBOOL:
		_, ok := subject.(MShellBool)
		return ok, SimpleSuccess()

	case INTEGER:
		intVal, err := parseIntLiteral(p.Lexeme)
		if err != nil {
			return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing integer in match pattern: %s\n", p.Line, p.Column, err.Error()))
		}
		patternObj := MShellInt{intVal}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	case FLOAT:
		floatVal, err := strconv.ParseFloat(p.Lexeme, 64)
		if err != nil {
			return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing float in match pattern: %s\n", p.Line, p.Column, err.Error()))
		}
		patternObj := MShellFloat{floatVal}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	case STRING:
		parsedString, err := ParseRawString(p.Lexeme)
		if err != nil {
			return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing string in match pattern: %s\n", p.Line, p.Column, err.Error()))
		}
		patternObj := MShellString{parsedString}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	case SINGLEQUOTESTRING:
		patternObj := MShellString{p.Lexeme[1 : len(p.Lexeme)-1]}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	case TRUE:
		patternObj := MShellBool{true}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	case FALSE:
		patternObj := MShellBool{false}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	case PATH:
		patternObj := MShellPath{p.Lexeme[1 : len(p.Lexeme)-1]}
		eq, err := subject.Equals(patternObj)
		if err != nil {
			return false, SimpleSuccess()
		}
		return eq, SimpleSuccess()

	default:
		return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Unsupported token type in match pattern: %s\n", p.Line, p.Column, p.Type))
	}
}

// patternBind is a name a list or dict pattern binds, and its value.
type patternBind struct {
	name  string
	value MShellObject
}

// matchInnerPattern matches a list or dict pattern, or one position of one,
// against value. The names it binds are added to binds.
func (state *EvalState) matchInnerPattern(item MShellParseItem, value MShellObject, binds *[]patternBind, repeatsWord bool) (bool, EvalResult) {
	switch p := item.(type) {
	case *MShellParseList:
		return state.matchListPattern(p, value, binds, repeatsWord)
	case *MShellParseDict:
		return state.matchDictPattern(p, value, binds, repeatsWord)
	case *Token:
		if p.Type == LITERAL && p.Lexeme != "none" && p.Lexeme != "null" {
			if p.Lexeme == "_" {
				return true, SimpleSuccess()
			}
			// An enum member without payload values is a whole value in
			// one word, so it tests the element. Any other word is a name.
			if info, ok := state.EnumMembers[p.Lexeme]; ok && info.Arity == 0 {
				e, isEnum := value.(*MShellEnum)
				return isEnum && e.EnumName == info.EnumName && e.Member == p.Lexeme, SimpleSuccess()
			}
			return state.addPatternBind(p, p.Lexeme, value, binds, repeatsWord)
		}
		return state.matchTokenPattern(*p, value)
	}
	start := item.GetStartToken()
	return false, state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' cannot be part of a pattern. %s\n", start.Line, start.Column, start.Lexeme, listPatternPositionHint))
}

// addPatternBind adds the name bound to value, unless it is `_`.
func (state *EvalState) addPatternBind(tok *Token, name string, value MShellObject, binds *[]patternBind, repeatsWord bool) (bool, EvalResult) {
	if name == "_" {
		return true, SimpleSuccess()
	}
	if repeatsWord {
		for _, b := range *binds {
			if b.name == name {
				return false, state.TypeMismatch(fmt.Sprintf("%d:%d: A destructuring pattern cannot bind '%s' more than once.\n", tok.Line, tok.Column, name))
			}
		}
	}
	*binds = append(*binds, patternBind{name: name, value: value})
	return true, SimpleSuccess()
}

// matchListPattern matches a list pattern: every position against the
// element there, and a `...rest` against the elements between.
func (state *EvalState) matchListPattern(pattern *MShellParseList, subject MShellObject, binds *[]patternBind, repeatsWord bool) (bool, EvalResult) {
	list, ok := subject.(*MShellList)
	if !ok {
		return false, SimpleSuccess()
	}
	spreadIndex := slices.IndexFunc(pattern.Items, isSpreadToken)
	n := len(list.Items)
	if spreadIndex < 0 {
		// Without a spread the lengths must be equal.
		if n != len(pattern.Items) {
			return false, SimpleSuccess()
		}
		for i, item := range pattern.Items {
			if matched, result := state.matchInnerPattern(item, list.Items[i], binds, repeatsWord); !matched || !result.Success {
				return false, result
			}
		}
		return true, SimpleSuccess()
	}

	// Positions before the spread match from the front, those after it
	// from the back.
	after := len(pattern.Items) - spreadIndex - 1
	if n < spreadIndex+after {
		return false, SimpleSuccess()
	}
	for i := range spreadIndex {
		if matched, result := state.matchInnerPattern(pattern.Items[i], list.Items[i], binds, repeatsWord); !matched || !result.Success {
			return false, result
		}
	}
	for i := range after {
		if matched, result := state.matchInnerPattern(pattern.Items[spreadIndex+1+i], list.Items[n-after+i], binds, repeatsWord); !matched || !result.Success {
			return false, result
		}
	}

	// The rest is a new list with its own storage, like `skip`: no two
	// lists share a backing array, so setAt, del and append on the rest
	// never change the source. It is made last, once everything else
	// has matched.
	spreadTok := pattern.Items[spreadIndex].(*Token)
	if name := spreadTok.Lexeme[3:]; name != "_" {
		rest := &MShellList{Items: slices.Clone(list.Items[spreadIndex : n-after])}
		return state.addPatternBind(spreadTok, name, rest, binds, repeatsWord)
	}
	return true, SimpleSuccess()
}

// matchDictPattern matches a dict pattern: each key must be present, and
// its value must match the pattern given for it. Other keys are allowed.
func (state *EvalState) matchDictPattern(pattern *MShellParseDict, subject MShellObject, binds *[]patternBind, repeatsWord bool) (bool, EvalResult) {
	dict, ok := subject.(*MShellDict)
	if !ok {
		return false, SimpleSuccess()
	}
	for _, kv := range pattern.Items {
		val, exists := dict.Items[kv.Key]
		if !exists {
			return false, SimpleSuccess()
		}
		if len(kv.Value) != 1 {
			return false, state.TypeMismatch(fmt.Sprintf("%d:%d: Each value in a dict pattern must be one item. %s\n", pattern.StartToken.Line, pattern.StartToken.Column, dictPatternValueHint))
		}
		if matched, result := state.matchInnerPattern(kv.Value[0], val, binds, repeatsWord); !matched || !result.Success {
			return false, result
		}
	}
	return true, SimpleSuccess()
}

// processTokenToken handles the Token kinds evalSimpleToken doesn't.
// item is t as an interface value, used as the call site of a definition.
func (state *EvalState) processTokenToken(item MShellParseItem, t *Token, frame *EvaluationFrame, base int) *EvalResult {
	switch t.Type {
	case EOF:
		return nil

	case LITERAL:
		if t.Lexeme == "return" {
			state.handleReturn(base)
			return nil
		}
		if t.Lexeme == "x" {
			return state.processInterpret(t, frame)
		}
		if def, ok := state.lookupDefinition(frame.Definitions, t.Lexeme); ok {
			return state.callDefinition(def, item, frame)
		}
		return nilIfNothingToDo(state.evaluateBuiltinToken(*t, frame.Stack, frame.Context, frame.Definitions))

	case BREAK:
		if state.LoopDepth == 0 {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: break used outside of loop.\n", t.Line, t.Column))
		}
		return state.handleBreak(base, 1)

	case CONTINUE:
		if state.LoopDepth == 0 {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: continue used outside of loop.\n", t.Line, t.Column))
		}
		return state.handleContinue(base)

	case LOOP:
		return state.processLoop(t, frame)

	case IFF:
		return state.processIff(t, frame)

	}

	return nilIfNothingToDo(state.evaluateBuiltinToken(*t, frame.Stack, frame.Context, frame.Definitions))
}

// processInterpret handles the builtin `x`: it pops a quotation and pushes
// a frame that runs it on the frame's stack. It is not in
// evaluateBuiltinToken because it needs the frame.
func (state *EvalState) processInterpret(t *Token, frame *EvaluationFrame) *EvalResult {
	obj, err := frame.Stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot interpret an empty stack.\n", t.Line, t.Column))
	}
	quotation, ok := obj.(*MShellQuotation)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Argument for interpret expected to be a quotation, received a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
	}
	return state.pushQuotationFrame(quotation)
}

// processLoop handles the loop construct
func (state *EvalState) processLoop(t *Token, frame *EvaluationFrame) *EvalResult {
	stack := frame.Stack

	obj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do a loop on an empty stack.\n", t.Line, t.Column))
	}

	quotation, ok := obj.(*MShellQuotation)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Argument for loop expected to be a quotation, received a %s\n", t.Line, t.Column, obj.TypeName()))
	}

	if len(quotation.Tokens) == 0 {
		return state.checkedPtr(fmt.Sprintf("%d:%d: Loop quotation needs a minimum of one token.\n", t.Line, t.Column))
	}

	callStackItem := CallStackItem{MShellParseItem: quotation, Name: "loop", CallStackType: CALLSTACKQUOTE}
	state.CallStack.Push(callStackItem)
	parent, child := state.pushChildFrame()
	child.CallStackItem = callStackItem
	// BuildExecutionContext handles all the quotation's redirections
	// (stdin, stdout, stderr, merges) and propagates the outer context's
	// streams when the quotation has none of its own.
	if err := quotation.BuildExecutionContext(&child.Context, &parent.Context); err != nil {
		state.popFrame()
		return state.checkedPtr(err.Error())
	}
	// The body runs in the quotation's own variables, as with x and each.
	// A literal at the loop was made in the code around it, so for one
	// that is the same scope.
	child.Objects = quotation.Tokens
	child.Stack = stack
	child.FrameType = FRAME_LOOP
	child.ShouldCloseContext = child.Context.opensFiles()
	child.InitialStackSize = len(*stack)
	// Counted only once the frame is a FRAME_LOOP, so the popFrame above
	// doesn't undo an increment that never happened.
	state.LoopDepth++
	return nil
}

// processIff handles iff by pushing the chosen quotation as a frame.
func (state *EvalState) processIff(t *Token, frame *EvaluationFrame) *EvalResult {
	stack := frame.Stack

	iff_name := "iff"
	firstObj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do an '%s' on a stack with only two items.\n", t.Line, t.Column, iff_name))
	}

	firstQuote, ok := firstObj.(*MShellQuotation)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Expected a quotation on top of stack for %s, received a %s.\n", t.Line, t.Column, iff_name, firstObj.TypeName()))
	}

	secondObj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do an '%s' on a stack with only one item.\n", t.Line, t.Column, iff_name))
	}

	var trueQuote *MShellQuotation
	var falseQuote *MShellQuotation
	var condition bool

	switch secondTyped := secondObj.(type) {
	case *MShellQuotation:
		falseQuote = firstQuote
		trueQuote = secondTyped

		thirdObj, err := stack.Pop()
		if err != nil {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do an '%s' on a stack with only two quotes.\n", t.Line, t.Column, iff_name))
		}
		condition, ok = ifCondition(thirdObj)
		if !ok {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Expected a boolean or integer for %s condition, received a %s.\n", t.Line, t.Column, iff_name, thirdObj.TypeName()))
		}
	case MShellBool:
		trueQuote = firstQuote
		condition = secondTyped.Value
	case MShellInt:
		trueQuote = firstQuote
		condition = secondTyped.Value == 0
	default:
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Expected a quotation or boolean for %s, received a %s.\n", t.Line, t.Column, iff_name, secondObj.TypeName()))
	}

	quoteToExecute := falseQuote
	if condition {
		quoteToExecute = trueQuote
	}
	// The false quote is nil in the true-only form of iff.
	if quoteToExecute == nil {
		return nil
	}
	return state.pushQuotationFrame(quoteToExecute)
}

// processIndexerList handles indexers like :0:, 1:, :2, and 1:3, and lists
// of them, which concatenate their results.
func (state *EvalState) processIndexerList(indexerList *MShellIndexerList, frame *EvaluationFrame) *EvalResult {
	stack := frame.Stack
		obj1, err := stack.Pop()
		if err != nil {
			startToken := indexerList.GetStartToken()
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do 'indexer' operation on an empty stack.\n", startToken.Line, startToken.Column))
		}

				if len(indexerList.Indexers) == 1 && indexerList.Indexers[0].(*Token).Type == INDEXER {
			t := indexerList.Indexers[0].(*Token)
			// Indexer is a digit between ':' and ':'. Remove ends and parse the number
			indexStr := t.Lexeme[1 : len(t.Lexeme)-1]
			index, err := strconv.Atoi(indexStr)
			if err != nil {
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing index: %s\n", t.Line, t.Column, err.Error()))
			}

			result, err := obj1.Index(index)
			if err != nil {
				return state.failErrPtr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
			}
			stack.Push(result)
		} else {
			var newObject MShellObject
			newObject = nil

			for _, indexer := range indexerList.Indexers {
				indexerToken := indexer.(*Token)
				switch indexerToken.Type {
				case INDEXER:
					indexStr := indexerToken.Lexeme[1 : len(indexerToken.Lexeme)-1]
					index, err := strconv.Atoi(indexStr)
					if err != nil {
						return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing index: %s\n", indexerToken.Line, indexerToken.Column, err.Error()))
					}

					result, err := obj1.Index(index)
					if err != nil {
						return state.failErrPtr(err, fmt.Sprintf("%d:%d: %s", indexerToken.Line, indexerToken.Column, err.Error()))
					}

					var wrappedResult MShellObject
					switch obj1.(type) {
					case *MShellList:
						wrappedResult = NewList(0)
						wrappedResult.(*MShellList).Items = append(wrappedResult.(*MShellList).Items, result)
					case *MShellQuotation:
						wrappedResult = &MShellQuotation{Tokens: []MShellParseItem{result.(MShellParseItem)}, StandardInputFile: "", StandardOutputFile: "", StandardErrorFile: "", Variables: frame.Context.Variables, MShellParseQuote: nil}
					case *MShellPipe:
						newList := NewList(0)
						wrappedResult = &MShellPipe{List: *newList, StdoutBehavior: STDOUT_NONE}
						wrappedResult.(*MShellPipe).List.Items = append(wrappedResult.(*MShellPipe).List.Items, result)
					default:
						wrappedResult = result
					}

					if newObject == nil {
						newObject = wrappedResult
					} else {
						newObject, err = newObject.Concat(wrappedResult)
						if err != nil {
							return state.mismatchPtr(fmt.Sprintf("%d:%d: %s", indexerToken.Line, indexerToken.Column, err.Error()))
						}
					}
				case STARTINDEXER, ENDINDEXER:
					var indexStr string
					// Parse the index value
					if indexerToken.Type == ENDINDEXER {
						indexStr = indexerToken.Lexeme[1:]
					} else {
						indexStr = indexerToken.Lexeme[:len(indexerToken.Lexeme)-1]
					}

					index, err := strconv.Atoi(indexStr)
					if err != nil {
						return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing index: %s\n", indexerToken.Line, indexerToken.Column, err.Error()))
					}

					var result MShellObject
					if indexerToken.Type == ENDINDEXER {
						result, err = obj1.SliceEnd(index)
					} else {
						result, err = obj1.SliceStart(index)
					}

					if err != nil {
						return state.failErrPtr(err, fmt.Sprintf("%d:%d: %s", indexerToken.Line, indexerToken.Column, err.Error()))
					}

					if newObject == nil {
						newObject = result
					} else {
						newObject, err = newObject.Concat(result)
						if err != nil {
							return state.mismatchPtr(fmt.Sprintf("%d:%d: %s", indexerToken.Line, indexerToken.Column, err.Error()))
						}
					}

				case SLICEINDEXER:
					// StartInc:EndExc
					parts := strings.Split(indexerToken.Lexeme, ":")
					startInt, err := strconv.Atoi(parts[0])
					endInt, err2 := strconv.Atoi(parts[1])

					if err != nil || err2 != nil {
						return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing slice indexes: %s\n", indexerToken.Line, indexerToken.Column, errors.Join(err, err2).Error()))
					}

					result, err := obj1.Slice(startInt, endInt)
					if err != nil {
						return state.failErrPtr(err, fmt.Sprintf("%d:%d: %s.\n", indexerToken.Line, indexerToken.Column, err.Error()))
					}

					if newObject == nil {
						newObject = result
					} else {
						newObject, err = newObject.Concat(result)
						if err != nil {
							return state.mismatchPtr(fmt.Sprintf("%d:%d: %s", indexerToken.Line, indexerToken.Column, err.Error()))
						}
					}

				}
			}

			stack.Push(newObject)
		}
	return nil
}

// processVarstoreList handles variable storage
func (state *EvalState) processVarstoreList(varstoreList MShellVarstoreList, frame *EvaluationFrame) *EvalResult {
	stack := frame.Stack

	// First check lengths
	if len(varstoreList.VarStores) > len(*stack) {
		if len(varstoreList.VarStores) == 1 {
			return nilIfNothingToDo(state.TypeMismatch(fmt.Sprintf("%d:%d: Nothing on the stack to store into variable %s.\n", varstoreList.GetStartToken().Line, varstoreList.GetStartToken().Column, varstoreList.VarStores[0].Lexeme)))
		} else {
			return nilIfNothingToDo(state.TypeMismatch(fmt.Sprintf("%d:%d: Not enough items on stack (%d) to store into %d variables (%s).\n", varstoreList.GetStartToken().Line, varstoreList.GetStartToken().Column, len(*stack), len(varstoreList.VarStores), varstoreList.DebugString())))
		}
	}

	// Have to bind in reverse order
	for i := len(varstoreList.VarStores) - 1; i >= 0; i-- {
		varstoreToken := varstoreList.VarStores[i]
		obj, _ := stack.Pop()
		varName := varstoreToken.Lexeme[0 : len(varstoreToken.Lexeme)-1] // Remove the trailing !
		frame.Context.Variables[varName] = obj
	}
	return nil
}

// gridColumnAsList materializes the named column of a Grid as a fresh
// list. Returns (list, true) on hit, (nil, false) when the column is
// absent.
func gridColumnAsList(g *MShellGrid, name string) (*MShellList, bool) {
	col := g.GetColumn(name)
	if col == nil {
		return nil, false
	}
	out := NewList(g.RowCount)
	for i := 0; i < g.RowCount; i++ {
		out.Items[i] = col.Get(i)
	}
	return out, true
}

// gridViewColumnAsList materializes the named column of a GridView,
// honoring the view's row indices.
func gridViewColumnAsList(v *MShellGridView, name string) (*MShellList, bool) {
	col := v.Source.GetColumn(name)
	if col == nil {
		return nil, false
	}
	out := NewList(len(v.Indices))
	for i, idx := range v.Indices {
		out.Items[i] = col.Get(idx)
	}
	return out, true
}

// processGetter handles ':' getter operations for dictionaries, grid
// rows, and grids/grid views (column lookup).
func (state *EvalState) processGetter(getter *MShellGetter, frame *EvaluationFrame) *EvalResult {
	stack := frame.Stack

	obj, err := stack.Pop()
	if err != nil {
		return nilIfNothingToDo(state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do ':' operation on an empty stack.\n", getter.Token.Line, getter.Token.Column)))
	}

	var value MShellObject
	var ok bool

	switch objTyped := obj.(type) {
	case *MShellDict:
		value, ok = objTyped.Items[getter.String]
	case *MShellGridRow:
		value, ok = objTyped.Get(getter.String)
	case *MShellGrid:
		value, ok = gridColumnAsList(objTyped, getter.String)
	case *MShellGridView:
		value, ok = gridViewColumnAsList(objTyped, getter.String)
	default:
		return nilIfNothingToDo(state.TypeMismatch(fmt.Sprintf("%d:%d: The stack parameter for ':' is not a dictionary, GridRow, Grid, or GridView. Found a %s (%s). Key: %s\n", getter.Token.Line, getter.Token.Column, obj.TypeName(), obj.DebugString(), getter.String)))
	}

	if !ok {
		stack.Push(&Maybe{obj: nil})
	} else {
		maybe := Maybe{obj: value}
		stack.Push(&maybe)
	}
	return nil
}

func (state *EvalState) evaluateParseGrid(parseGrid *MShellParseGrid, stack *MShellStack, context ExecuteContext, definitions []MShellDefinition) EvalResult {
	grid := NewGrid()

	// Evaluate grid metadata if present.
	if parseGrid.GridMeta != nil {
		var metaStack MShellStack
		metaStack = []MShellObject{}
		metaItems := []MShellParseItem{parseGrid.GridMeta}
		callStackItem := CallStackItem{MShellParseItem: parseGrid, Name: "grid-meta", CallStackType: CALLSTACKDICT}
		result := state.Evaluate(metaItems, &metaStack, context, definitions, callStackItem)
		if !result.Success {
			return result
		}
		if result.ExitCalled {
			return result
		}
		if len(metaStack) != 1 {
			return state.TypeMismatch(fmt.Sprintf("%d:%d: Grid metadata must evaluate to exactly one value.\n", parseGrid.GridMeta.GetStartToken().Line, parseGrid.GridMeta.GetStartToken().Column))
		}
		metaDict, ok := metaStack[0].(*MShellDict)
		if !ok {
			return state.TypeMismatch(fmt.Sprintf("%d:%d: Grid metadata must be a dictionary.\n", parseGrid.GridMeta.GetStartToken().Line, parseGrid.GridMeta.GetStartToken().Column))
		}
		grid.Meta = metaDict
	}

	numCols := len(parseGrid.Columns)
	numRows := len(parseGrid.Rows)
	grid.RowCount = numRows

	for _, colDef := range parseGrid.Columns {
		col := NewGridColumn(colDef.Name, numRows)

		if colDef.Meta != nil {
			var colMetaStack MShellStack
			colMetaStack = []MShellObject{}
			colMetaItems := []MShellParseItem{colDef.Meta}
			callStackItem := CallStackItem{MShellParseItem: parseGrid, Name: "col-meta", CallStackType: CALLSTACKDICT}
			result := state.Evaluate(colMetaItems, &colMetaStack, context, definitions, callStackItem)
			if !result.Success {
				return result
			}
			if result.ExitCalled {
				return result
			}
			if len(colMetaStack) != 1 {
				return state.TypeMismatch(fmt.Sprintf("%d:%d: Column metadata must evaluate to exactly one value.\n", colDef.Meta.GetStartToken().Line, colDef.Meta.GetStartToken().Column))
			}
			colMetaDict, ok := colMetaStack[0].(*MShellDict)
			if !ok {
				return state.TypeMismatch(fmt.Sprintf("%d:%d: Column metadata must be a dictionary.\n", colDef.Meta.GetStartToken().Line, colDef.Meta.GetStartToken().Column))
			}
			col.Meta = colMetaDict
		}

		grid.AddColumn(col)
	}

	for rowIdx, rowItems := range parseGrid.Rows {
		if len(rowItems) != numCols {
			startToken := parseGrid.GetStartToken()
			return state.TypeMismatch(fmt.Sprintf("%d:%d: Row %d has %d items but grid has %d columns.\n", startToken.Line, startToken.Column, rowIdx+1, len(rowItems), numCols))
		}

		for colIdx, cellItem := range rowItems {
			var cellStack MShellStack
			cellStack = []MShellObject{}
			cellItems := []MShellParseItem{cellItem}
			callStackItem := CallStackItem{MShellParseItem: parseGrid, Name: "grid-cell", CallStackType: CALLSTACKDICT}
			result := state.Evaluate(cellItems, &cellStack, context, definitions, callStackItem)
			if !result.Success {
				return result
			}
			if result.ExitCalled {
				return result
			}
			if len(cellStack) != 1 {
				return state.TypeMismatch(fmt.Sprintf("%d:%d: Grid cell must evaluate to exactly one value.\n", cellItem.GetStartToken().Line, cellItem.GetStartToken().Column))
			}
			grid.Columns[colIdx].GenericData[rowIdx] = cellStack[0]
		}
	}

	for _, col := range grid.Columns {
		optimizeColumnStorage(col)
	}

	stack.Push(grid)
	return SimpleSuccess()
}

func getGridSourceAndIndices(obj MShellObject) (*MShellGrid, []int, error) {
	switch gridTyped := obj.(type) {
	case *MShellGrid:
		indices := make([]int, gridTyped.RowCount)
		for i := range indices {
			indices[i] = i
		}
		return gridTyped, indices, nil
	case *MShellGridView:
		return gridTyped.Source, gridTyped.Indices, nil
	default:
		return nil, nil, fmt.Errorf("expected Grid or GridView, found %s", obj.TypeName())
	}
}

func projectGridColumns(sourceGrid *MShellGrid, sourceIndices []int, colNames []string) *MShellGrid {
	newGrid := NewGrid()
	newGrid.Meta = sourceGrid.Meta
	newGrid.RowCount = len(sourceIndices)

	for _, colName := range colNames {
		srcCol := sourceGrid.GetColumn(colName)
		newCol := NewGridColumn(srcCol.Name, newGrid.RowCount)
		newCol.Meta = srcCol.Meta

		for rowIdx, srcIdx := range sourceIndices {
			newCol.GenericData[rowIdx] = srcCol.Get(srcIdx)
		}

		optimizeColumnStorage(newCol)
		newGrid.AddColumn(newCol)
	}

	return newGrid
}

// projectGridAllColumns builds a new Grid containing every column from
// sourceGrid, with rows materialized from the given source indices in order.
func projectGridAllColumns(sourceGrid *MShellGrid, sourceIndices []int) *MShellGrid {
	colNames := make([]string, len(sourceGrid.Columns))
	for i, col := range sourceGrid.Columns {
		colNames[i] = col.Name
	}
	return projectGridColumns(sourceGrid, sourceIndices, colNames)
}

func isNoneCell(v MShellObject) bool {
	if v == nil {
		return true
	}
	if m, ok := v.(*Maybe); ok {
		return m.IsNone()
	}
	if m, ok := v.(Maybe); ok {
		return m.IsNone()
	}
	return false
}

func unwrapMaybeCell(v MShellObject) MShellObject {
	if m, ok := v.(*Maybe); ok {
		return m.obj
	}
	if m, ok := v.(Maybe); ok {
		return m.obj
	}
	return v
}

// compareGridGenericCells compares two values from a generic column under
// sortBy semantics: `none` last, error on cross-type. Maybe wrappers are
// unwrapped so a Just(x) compares as x.
func compareGridGenericCells(colName string, a, b MShellObject) (int, error) {
	aNone := isNoneCell(a)
	bNone := isNoneCell(b)
	if aNone && bNone {
		return 0, nil
	}
	if aNone {
		return 1, nil
	}
	if bNone {
		return -1, nil
	}
	a = unwrapMaybeCell(a)
	b = unwrapMaybeCell(b)

	switch av := a.(type) {
	case MShellInt:
		if bv, ok := b.(MShellInt); ok {
			if av.Value < bv.Value {
				return -1, nil
			}
			if av.Value > bv.Value {
				return 1, nil
			}
			return 0, nil
		}
	case MShellFloat:
		if bv, ok := b.(MShellFloat); ok {
			return compareFloatsNoneLast(av.Value, bv.Value), nil
		}
	case MShellString:
		if bv, ok := b.(MShellString); ok {
			return strings.Compare(av.Content, bv.Content), nil
		}
	case *MShellDateTime:
		if bv, ok := b.(*MShellDateTime); ok {
			if av.Time.Before(bv.Time) {
				return -1, nil
			}
			if av.Time.After(bv.Time) {
				return 1, nil
			}
			return 0, nil
		}
	case MShellBool:
		if bv, ok := b.(MShellBool); ok {
			if !av.Value && bv.Value {
				return -1, nil
			}
			if av.Value && !bv.Value {
				return 1, nil
			}
			return 0, nil
		}
	}
	return 0, fmt.Errorf("Cannot sort column '%s': cannot compare %s and %s.", colName, a.TypeName(), b.TypeName())
}

// compareFloatsNoneLast compares two floats with NaN sorted last (mirroring
// `none`-last semantics).
func compareFloatsNoneLast(a, b float64) int {
	aNaN := math.IsNaN(a)
	bNaN := math.IsNaN(b)
	if aNaN && bNaN {
		return 0
	}
	if aNaN {
		return 1
	}
	if bNaN {
		return -1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// mergeSortMShellByQuotation does a stable merge sort of items using a
// quotation that pops two values and pushes a comparison int (-1 / 0 / 1).
// The returned slice may be either the original input slice or a freshly
// allocated buffer; callers must use the return value rather than the input.
func (state *EvalState) mergeSortMShellByQuotation(t Token, items []MShellObject, quotation *MShellQuotation, context ExecuteContext, definitions []MShellDefinition, label string) ([]MShellObject, EvalResult) {
	n := len(items)
	if n < 2 {
		return items, SimpleSuccess()
	}

	array1 := items
	array2 := make([]MShellObject, n)

	curr_array := 0
	sorted_array := array1
	work_array := array2

	cmpStack := MShellStack{}

	for width := 1; width < n; width = 2 * width {
		for i := 0; i < n; i = i + 2*width {
			iLeftStart := i
			iRightStart := min(i+width, n)
			iEnd := min(i+2*width, n)

			leftIndex := iLeftStart
			rightIndex := iRightStart

			for k := iLeftStart; k < iEnd; k++ {
				if leftIndex < iRightStart {
					if rightIndex >= iEnd {
						work_array[k] = sorted_array[leftIndex]
						leftIndex++
					} else {
						cmpStack.Clear()
						cmpStack.Push(sorted_array[leftIndex])
						cmpStack.Push(sorted_array[rightIndex])

						result, err := state.EvaluateQuote(quotation, &cmpStack, context, definitions)
						if err != nil {
							return nil, state.CheckedFailure(err.Error())
						}
						if result.ShouldPassResultUpStack() {
							return nil, result
						}

						cmpResult, err := cmpStack.Pop()
						if err != nil {
							return nil, state.TypeMismatch(fmt.Sprintf("%d:%d: The function in '%s' did not return a value, found an empty stack.\n", t.Line, t.Column, label))
						}
						cmpInt, ok := cmpResult.(MShellInt)
						if !ok {
							return nil, state.TypeMismatch(fmt.Sprintf("%d:%d: The function in '%s' did not return an integer, found a %s (%s).\n", t.Line, t.Column, label, cmpResult.TypeName(), cmpResult.DebugString()))
						}

						if cmpInt.Value <= 0 {
							work_array[k] = sorted_array[leftIndex]
							leftIndex++
						} else {
							work_array[k] = sorted_array[rightIndex]
							rightIndex++
						}
					}
				} else {
					work_array[k] = sorted_array[rightIndex]
					rightIndex++
				}
			}
		}

		curr_array = 1 - curr_array
		if curr_array == 0 {
			sorted_array = array1
			work_array = array2
		} else {
			sorted_array = array2
			work_array = array1
		}
	}

	return sorted_array, SimpleSuccess()
}

// compareGridCellsForSort compares two cells from the same column under sortBy
// semantics. Returns -1, 0, or 1, or an error on incompatible types in a
// generic column.
func compareGridCellsForSort(col *GridColumn, idxA, idxB int) (int, error) {
	switch col.ColType {
	case COL_INT:
		a, b := col.IntData[idxA], col.IntData[idxB]
		if a < b {
			return -1, nil
		}
		if a > b {
			return 1, nil
		}
		return 0, nil
	case COL_FLOAT:
		return compareFloatsNoneLast(col.FloatData[idxA], col.FloatData[idxB]), nil
	case COL_STRING:
		return strings.Compare(col.StringData[idxA], col.StringData[idxB]), nil
	case COL_DICT_STRING:
		a, b := col.DictCodes[idxA], col.DictCodes[idxB]
		if a == b {
			return 0, nil
		}
		return strings.Compare(col.DictValues[a], col.DictValues[b]), nil
	case COL_DATETIME:
		a, b := col.DateTimeData[idxA], col.DateTimeData[idxB]
		if a.Before(b) {
			return -1, nil
		}
		if a.After(b) {
			return 1, nil
		}
		return 0, nil
	default:
		return compareGridGenericCells(col.Name, col.GenericData[idxA], col.GenericData[idxB])
	}
}

// resolveColType applies the concat type lattice: same non-generic type wins;
// any other combination produces COL_GENERIC. There is no numeric promotion.
// Plain and dictionary string storage are the same type and combine to plain strings.
func resolveColType(a, b ColumnType) ColumnType {
	if a == b && a != COL_GENERIC {
		return a
	}
	if isStringColType(a) && isStringColType(b) {
		return COL_STRING
	}
	return COL_GENERIC
}

// mergeMetaLeftWins shallow-merges two meta dicts. Keys present in left override right.
// Returns nil if both inputs are nil.
func mergeMetaLeftWins(left, right *MShellDict) *MShellDict {
	if left == nil && right == nil {
		return nil
	}
	out := NewDict()
	if right != nil {
		for k, v := range right.Items {
			out.Items[k] = v
		}
	}
	if left != nil {
		for k, v := range left.Items {
			out.Items[k] = v
		}
	}
	return out
}

// gridSchemaDiff reports columns missing-in-right and extra-in-right relative to left.
// Returned slices are sorted alphabetically.
func gridSchemaDiff(left, right *MShellGrid) (missingInRight, extraInRight []string) {
	for name := range left.ColIndex {
		if _, ok := right.ColIndex[name]; !ok {
			missingInRight = append(missingInRight, name)
		}
	}
	for name := range right.ColIndex {
		if _, ok := left.ColIndex[name]; !ok {
			extraInRight = append(extraInRight, name)
		}
	}
	sort.Strings(missingInRight)
	sort.Strings(extraInRight)
	return
}

// formatColumnNameList renders a list of column names, capping at 10 with a
// "(... N more)" trailer to avoid flooding the terminal on pathological mismatches.
func formatColumnNameList(names []string) string {
	const cap = 10
	if len(names) <= cap {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:cap], ", ") + fmt.Sprintf(", ... (%d more)", len(names)-cap)
}

// validateGridSchemaMatch enforces strict-by-name matching. Types are not checked
// here; type handling happens dynamically per column.
func validateGridSchemaMatch(left, right *MShellGrid) error {
	if len(left.ColIndex) != len(right.ColIndex) {
		return formatGridSchemaMismatch(left, right)
	}
	for name := range left.ColIndex {
		if _, ok := right.ColIndex[name]; !ok {
			return formatGridSchemaMismatch(left, right)
		}
	}
	return nil
}

func formatGridSchemaMismatch(left, right *MShellGrid) error {
	missing, extra := gridSchemaDiff(left, right)
	var sb strings.Builder
	sb.WriteString("Cannot concat grids: column sets differ.")
	if len(missing) > 0 {
		sb.WriteString("\n  Missing in right: ")
		sb.WriteString(formatColumnNameList(missing))
	}
	if len(extra) > 0 {
		sb.WriteString("\n  Extra in right:   ")
		sb.WriteString(formatColumnNameList(extra))
	}
	sb.WriteString("\n")
	return fmt.Errorf("%s", sb.String())
}

// concatGrids returns a new grid containing left's rows followed by right's rows.
// Accepts Grid or GridView in either position. Deep-copies storage; result shares
// no slice backing with either input.
func concatGrids(leftObj, rightObj MShellObject) (*MShellGrid, error) {
	leftSrc, leftIndices, err := getGridSourceAndIndices(leftObj)
	if err != nil {
		return nil, err
	}
	rightSrc, rightIndices, err := getGridSourceAndIndices(rightObj)
	if err != nil {
		return nil, err
	}
	if err := validateGridSchemaMatch(leftSrc, rightSrc); err != nil {
		return nil, err
	}

	leftRows := len(leftIndices)
	rightRows := len(rightIndices)
	totalRows := leftRows + rightRows

	newGrid := NewGrid()
	newGrid.RowCount = totalRows
	newGrid.Meta = mergeMetaLeftWins(leftSrc.Meta, rightSrc.Meta)

	for _, leftCol := range leftSrc.Columns {
		rightCol := rightSrc.GetColumn(leftCol.Name)
		resolved := resolveColType(leftCol.ColType, rightCol.ColType)

		newCol := &GridColumn{
			Name:    leftCol.Name,
			Meta:    mergeMetaLeftWins(leftCol.Meta, rightCol.Meta),
			ColType: resolved,
		}

		switch resolved {
		case COL_INT:
			newCol.IntData = make([]int64, totalRows)
			for i, idx := range leftIndices {
				newCol.IntData[i] = leftCol.IntData[idx]
			}
			for i, idx := range rightIndices {
				newCol.IntData[leftRows+i] = rightCol.IntData[idx]
			}
		case COL_FLOAT:
			newCol.FloatData = make([]float64, totalRows)
			for i, idx := range leftIndices {
				newCol.FloatData[i] = leftCol.FloatData[idx]
			}
			for i, idx := range rightIndices {
				newCol.FloatData[leftRows+i] = rightCol.FloatData[idx]
			}
		case COL_STRING:
			newCol.StringData = make([]string, totalRows)
			for i, idx := range leftIndices {
				newCol.StringData[i] = leftCol.StringAt(idx)
			}
			for i, idx := range rightIndices {
				newCol.StringData[leftRows+i] = rightCol.StringAt(idx)
			}
		case COL_DICT_STRING:
			// Keep the left dictionary as is and remap the right one onto it.
			newCol.DictValues = append([]string(nil), leftCol.DictValues...)
			newCol.DictCodes = make([]int32, totalRows)
			for i, idx := range leftIndices {
				newCol.DictCodes[i] = leftCol.DictCodes[idx]
			}
			remap := make([]int32, len(rightCol.DictValues))
			for code, value := range rightCol.DictValues {
				remap[code] = newCol.internDictString(value)
			}
			for i, idx := range rightIndices {
				newCol.DictCodes[leftRows+i] = remap[rightCol.DictCodes[idx]]
			}
		case COL_DATETIME:
			newCol.DateTimeData = make([]time.Time, totalRows)
			for i, idx := range leftIndices {
				newCol.DateTimeData[i] = leftCol.DateTimeData[idx]
			}
			for i, idx := range rightIndices {
				newCol.DateTimeData[leftRows+i] = rightCol.DateTimeData[idx]
			}
		default:
			newCol.GenericData = make([]MShellObject, totalRows)
			for i, idx := range leftIndices {
				newCol.GenericData[i] = leftCol.Get(idx)
			}
			for i, idx := range rightIndices {
				newCol.GenericData[leftRows+i] = rightCol.Get(idx)
			}
		}

		newGrid.AddColumn(newCol)
	}

	return newGrid, nil
}

// widenColumnToGeneric rewrites a column's storage to COL_GENERIC in place.
// The *GridColumn pointer is preserved so existing GridView references remain valid.
func widenColumnToGeneric(col *GridColumn) {
	if col.ColType == COL_GENERIC {
		return
	}
	n := col.Len()
	generic := make([]MShellObject, n)
	for i := 0; i < n; i++ {
		generic[i] = col.Get(i)
	}
	col.GenericData = generic
	col.IntData = nil
	col.FloatData = nil
	col.StringData = nil
	col.DateTimeData = nil
	col.DictCodes = nil
	col.DictValues = nil
	col.dictIndex = nil
	col.ColType = COL_GENERIC
}

// appendColumnRows appends the given source rows onto dst in place. dst must already
// be widened (if needed) so that resolveColType(dst, src) == dst.ColType,
// or both columns hold strings.
func appendColumnRows(dst, src *GridColumn, srcIndices []int) {
	if dst.ColType == COL_DICT_STRING && isStringColType(src.ColType) {
		for _, idx := range srcIndices {
			dst.DictCodes = append(dst.DictCodes, dst.internDictString(src.StringAt(idx)))
		}
		return
	}
	if dst.ColType == COL_STRING && src.ColType == COL_DICT_STRING {
		for _, idx := range srcIndices {
			dst.StringData = append(dst.StringData, src.StringAt(idx))
		}
		return
	}
	if dst.ColType == src.ColType && dst.ColType != COL_GENERIC {
		switch dst.ColType {
		case COL_INT:
			for _, idx := range srcIndices {
				dst.IntData = append(dst.IntData, src.IntData[idx])
			}
		case COL_FLOAT:
			for _, idx := range srcIndices {
				dst.FloatData = append(dst.FloatData, src.FloatData[idx])
			}
		case COL_STRING:
			for _, idx := range srcIndices {
				dst.StringData = append(dst.StringData, src.StringData[idx])
			}
		case COL_DATETIME:
			for _, idx := range srcIndices {
				dst.DateTimeData = append(dst.DateTimeData, src.DateTimeData[idx])
			}
		}
		return
	}
	// dst must be COL_GENERIC at this point.
	for _, idx := range srcIndices {
		dst.GenericData = append(dst.GenericData, src.Get(idx))
	}
}

// extendGrid mutates the receiver in place to include source's rows after its own.
// receiver may be Grid or GridView; if a view, its underlying source grid is
// mutated and the view's Indices are extended to include the new row indices.
// Returns the original receiver object for the caller to push back on the stack.
func extendGrid(receiverObj, sourceObj MShellObject) (MShellObject, error) {
	var receiverView *MShellGridView
	var receiverGrid *MShellGrid
	switch r := receiverObj.(type) {
	case *MShellGrid:
		receiverGrid = r
	case *MShellGridView:
		receiverView = r
		receiverGrid = r.Source
	default:
		return nil, fmt.Errorf("extend receiver must be a Grid or GridView, found %s", receiverObj.TypeName())
	}

	sourceGrid, sourceIndices, err := getGridSourceAndIndices(sourceObj)
	if err != nil {
		return nil, err
	}
	if err := validateGridSchemaMatch(receiverGrid, sourceGrid); err != nil {
		return nil, asChecked(err)
	}

	sourceRowCount := len(sourceIndices)
	if sourceRowCount == 0 {
		return receiverObj, nil
	}

	oldReceiverRowCount := receiverGrid.RowCount

	for _, recvCol := range receiverGrid.Columns {
		srcCol := sourceGrid.GetColumn(recvCol.Name)
		resolved := resolveColType(recvCol.ColType, srcCol.ColType)
		bothStrings := isStringColType(recvCol.ColType) && isStringColType(srcCol.ColType)
		if resolved != recvCol.ColType && !bothStrings {
			widenColumnToGeneric(recvCol)
		}
		appendColumnRows(recvCol, srcCol, sourceIndices)
		recvCol.Meta = mergeMetaLeftWins(recvCol.Meta, srcCol.Meta)
	}

	receiverGrid.RowCount += sourceRowCount
	receiverGrid.Meta = mergeMetaLeftWins(receiverGrid.Meta, sourceGrid.Meta)

	if receiverView != nil {
		for i := 0; i < sourceRowCount; i++ {
			receiverView.Indices = append(receiverView.Indices, oldReceiverRowCount+i)
		}
		return receiverView, nil
	}
	return receiverGrid, nil
}

func buildGridFromStringRows(rows *MShellList) (*MShellGrid, error) {
	if len(rows.Items) == 0 {
		return nil, checkedErrorf("toGrid requires at least one row for headers.\n")
	}

	headerRow, ok := rows.Items[0].(*MShellList)
	if !ok {
		return nil, fmt.Errorf("toGrid requires each row to be a list. Header row was %s.\n", rows.Items[0].TypeName())
	}

	colNames := make([]string, len(headerRow.Items))
	seenCols := make(map[string]struct{}, len(headerRow.Items))
	for i, item := range headerRow.Items {
		colName, err := item.CastString()
		if err != nil {
			return nil, fmt.Errorf("toGrid header at column %d could not be converted to a string.\n", i+1)
		}
		if _, exists := seenCols[colName]; exists {
			return nil, checkedErrorf("toGrid found duplicate header '%s'.\n", colName)
		}
		seenCols[colName] = struct{}{}
		colNames[i] = colName
	}

	newGrid := NewGrid()
	newGrid.RowCount = len(rows.Items) - 1
	for _, colName := range colNames {
		newGrid.AddColumn(NewGridColumn(colName, newGrid.RowCount))
	}

	for rowIdx := 1; rowIdx < len(rows.Items); rowIdx++ {
		row, ok := rows.Items[rowIdx].(*MShellList)
		if !ok {
			return nil, fmt.Errorf("toGrid requires each row to be a list. Row %d was %s.\n", rowIdx+1, rows.Items[rowIdx].TypeName())
		}
		if len(row.Items) != len(colNames) {
			return nil, checkedErrorf("Row %d has %d values but grid has %d columns.\n", rowIdx, len(row.Items), len(colNames))
		}

		for colIdx, item := range row.Items {
			cellStr, err := item.CastString()
			if err != nil {
				return nil, fmt.Errorf("toGrid cell at row %d, column %d could not be converted to a string. Found type %s.\n", rowIdx+1, colIdx+1, item.TypeName())
			}
			newGrid.Columns[colIdx].GenericData[rowIdx-1] = MShellString{Content: cellStr}
		}
	}

	for _, col := range newGrid.Columns {
		optimizeColumnStorage(col)
	}

	return newGrid, nil
}

func isContainerType(obj MShellObject) bool {
	switch obj.(type) {
	case *MShellList, *MShellDict, *MShellGrid, *MShellGridView, *MShellGridRow:
		return true
	default:
		return false
	}
}

type gridGroupByAggSpec struct {
	Name  string
	Meta  *MShellDict
	Quote *MShellQuotation
}

// Grouping and join keys are internal map keys, never shown to users.
// Each part is a type tag byte followed by a self-delimiting payload
// (fixed width, or a length prefix), so concatenated parts are unambiguous
// without escaping, and equal values of different types never collide.
const (
	keyTagNil       byte = 'n'
	keyTagBool      byte = 'b'
	keyTagInt       byte = 'i'
	keyTagFloat     byte = 'f'
	keyTagStr       byte = 's'
	keyTagPath      byte = 'p'
	keyTagDate      byte = 'd'
	keyTagMaybeNone byte = 'N'
	keyTagMaybeJust byte = 'J'
	keyTagList      byte = 'L'
	keyTagOther     byte = 'o'
)

func appendKeyUint64(buf []byte, v uint64) []byte {
	return binary.BigEndian.AppendUint64(buf, v)
}

func appendKeyBytes(buf []byte, tag byte, s string) []byte {
	buf = append(buf, tag)
	buf = binary.AppendUvarint(buf, uint64(len(s)))
	return append(buf, s...)
}

func appendKeyFloat(buf []byte, f float64) []byte {
	return appendKeyUint64(append(buf, keyTagFloat), canonicalFloatBits(f))
}

func appendGridKeyPart(buf []byte, obj MShellObject) ([]byte, error) {
	if obj == nil {
		return append(buf, keyTagNil), nil
	}
	if isContainerType(obj) {
		return buf, fmt.Errorf("groupBy key values cannot be container types, got %s", obj.TypeName())
	}

	switch objTyped := obj.(type) {
	case MShellBool:
		if objTyped.Value {
			return append(buf, keyTagBool, 1), nil
		}
		return append(buf, keyTagBool, 0), nil
	case MShellInt:
		return appendKeyUint64(append(buf, keyTagInt), uint64(objTyped.Value)), nil
	case MShellFloat:
		return appendKeyFloat(buf, objTyped.Value), nil
	case MShellString:
		return appendKeyBytes(buf, keyTagStr, objTyped.Content), nil
	case MShellPath:
		return appendKeyBytes(buf, keyTagPath, objTyped.Path), nil
	case *MShellDateTime:
		return appendKeyUint64(append(buf, keyTagDate), uint64(objTyped.Time.UnixNano())), nil
	case *Maybe:
		if objTyped.obj == nil {
			return append(buf, keyTagMaybeNone), nil
		}
		return appendGridKeyPart(append(buf, keyTagMaybeJust), objTyped.obj)
	default:
		buf = appendKeyBytes(buf, keyTagOther, obj.TypeName())
		return appendKeyBytes(buf, keyTagOther, obj.ToJson()), nil
	}
}

func parseGridGroupByAggSpecs(aggList *MShellList) ([]gridGroupByAggSpec, error) {
	specs := make([]gridGroupByAggSpec, len(aggList.Items))
	allowedKeys := map[string]struct{}{
		"agg":  {},
		"name": {},
		"meta": {},
	}

	for i, item := range aggList.Items {
		specDict, ok := item.(*MShellDict)
		if !ok {
			return nil, fmt.Errorf("groupBy aggregation spec %d must be a dictionary, got %s", i+1, item.TypeName())
		}

		for key := range specDict.Items {
			if _, ok := allowedKeys[key]; !ok {
				return nil, fmt.Errorf("groupBy aggregation spec %d has unknown key '%s'", i+1, key)
			}
		}

		aggObj, ok := specDict.Items["agg"]
		if !ok {
			return nil, fmt.Errorf("groupBy aggregation spec %d is missing required key 'agg'", i+1)
		}
		aggQuote, ok := aggObj.(*MShellQuotation)
		if !ok {
			return nil, fmt.Errorf("groupBy aggregation spec %d key 'agg' must be a quotation, got %s", i+1, aggObj.TypeName())
		}

		name := fmt.Sprintf("AggCol%d", i+1)
		if nameObj, ok := specDict.Items["name"]; ok {
			nameStr, ok := nameObj.(MShellString)
			if !ok {
				return nil, fmt.Errorf("groupBy aggregation spec %d key 'name' must be a string, got %s", i+1, nameObj.TypeName())
			}
			name = nameStr.Content
		}

		meta := NewDict()
		if metaObj, ok := specDict.Items["meta"]; ok {
			metaDict, ok := metaObj.(*MShellDict)
			if !ok {
				return nil, fmt.Errorf("groupBy aggregation spec %d key 'meta' must be a dictionary, got %s", i+1, metaObj.TypeName())
			}
			meta = metaDict
		}

		specs[i] = gridGroupByAggSpec{
			Name:  name,
			Meta:  meta,
			Quote: aggQuote,
		}
	}

	return specs, nil
}

type joinKind int

const (
	joinInner joinKind = iota
	joinLeft
	joinOuter
)

// evaluatedJoinKey converts a quotation result into a stable string key.
// Returns (key, isNone, err). isNone=true means the row should not match anything,
// matching SQL NULL ≠ NULL semantics. A list is treated as a tuple key; any none
// component makes the whole compound key isNone.
func evaluatedJoinKey(obj MShellObject) (string, bool, error) {
	buf, isNone, err := appendJoinKey(nil, obj)
	if err != nil || isNone {
		return "", isNone, err
	}
	return string(buf), false, nil
}

func appendJoinKey(buf []byte, obj MShellObject) ([]byte, bool, error) {
	if obj == nil {
		return buf, true, nil
	}
	if maybe, ok := obj.(*Maybe); ok {
		if maybe.obj == nil {
			return buf, true, nil
		}
		return appendJoinKey(buf, maybe.obj)
	}
	if list, ok := obj.(*MShellList); ok {
		buf = append(buf, keyTagList)
		buf = binary.AppendUvarint(buf, uint64(len(list.Items)))
		for _, item := range list.Items {
			if _, isList := item.(*MShellList); isList {
				return buf, false, fmt.Errorf("compound join key may not contain nested lists")
			}
			var isNone bool
			var err error
			buf, isNone, err = appendJoinKey(buf, item)
			if err != nil || isNone {
				return buf, isNone, err
			}
		}
		return buf, false, nil
	}
	if isContainerType(obj) {
		return buf, false, fmt.Errorf("join key may not be a %s", obj.TypeName())
	}
	buf, err := appendGridKeyPart(buf, obj)
	return buf, false, err
}

// evaluateJoinKeys runs the key extractor quotation against every row in the source
// view and returns parallel slices of key strings and isNone flags.
func (state *EvalState) evaluateJoinKeys(t Token, side string, sourceGrid *MShellGrid, sourceIndices []int, quote *MShellQuotation, context ExecuteContext, definitions []MShellDefinition) ([]string, []bool, EvalResult) {
	keys := make([]string, len(sourceIndices))
	isNone := make([]bool, len(sourceIndices))
	var qStack MShellStack
	for i, srcIdx := range sourceIndices {
		row := &MShellGridRow{Grid: sourceGrid, RowIndex: srcIdx}
		qStack.resetTo(row)
		result, err := state.EvaluateQuote(quote, &qStack, context, definitions)
		if err != nil {
			return nil, nil, state.CheckedFailure(err.Error())
		}
		if result.ShouldPassResultUpStack() {
			return nil, nil, result
		}
		if len(qStack) != 1 {
			return nil, nil, state.TypeMismatch(fmt.Sprintf("%d:%d: %s %s key quotation must return exactly one value, found %d values.\n", t.Line, t.Column, t.Lexeme, side, len(qStack)))
		}
		keyVal, _ := qStack.Pop()
		keyStr, none, err := evaluatedJoinKey(keyVal)
		if err != nil {
			return nil, nil, state.TypeMismatch(fmt.Sprintf("%d:%d: %s %s key error: %s.\n", t.Line, t.Column, t.Lexeme, side, err.Error()))
		}
		keys[i] = keyStr
		isNone[i] = none
	}
	return keys, isNone, SimpleSuccess()
}

// executeGridJoin pops 4 items from stack (leftGrid rightGrid leftQuote rightQuote)
// and pushes the joined Grid. SQL-style NULL semantics: rows whose extractor returns
// none never match anything, but appear as orphans in left/outer joins.
func (state *EvalState) executeGridJoin(t Token, stack *MShellStack, kind joinKind, context ExecuteContext, definitions []MShellDefinition) EvalResult {
	obj1, obj2, obj3, obj4, err := stack.Pop4(t)
	if err != nil {
		return state.TypeMismatch(err.Error())
	}

	rightQuote, ok := obj1.(*MShellQuotation)
	if !ok {
		return state.TypeMismatch(fmt.Sprintf("%d:%d: %s requires a right key quotation, got %s.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
	}
	leftQuote, ok := obj2.(*MShellQuotation)
	if !ok {
		return state.TypeMismatch(fmt.Sprintf("%d:%d: %s requires a left key quotation, got %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName()))
	}

	leftGrid, leftIndices, err := getGridSourceAndIndices(obj4)
	if err != nil {
		return state.TypeMismatch(fmt.Sprintf("%d:%d: %s requires a Grid or GridView for the left side, got %s.\n", t.Line, t.Column, t.Lexeme, obj4.TypeName()))
	}
	rightGrid, rightIndices, err := getGridSourceAndIndices(obj3)
	if err != nil {
		return state.TypeMismatch(fmt.Sprintf("%d:%d: %s requires a Grid or GridView for the right side, got %s.\n", t.Line, t.Column, t.Lexeme, obj3.TypeName()))
	}

	rightColNameSet := make(map[string]struct{}, len(rightGrid.Columns))
	for _, col := range rightGrid.Columns {
		rightColNameSet[col.Name] = struct{}{}
	}
	for _, col := range leftGrid.Columns {
		if _, exists := rightColNameSet[col.Name]; exists {
			return state.CheckedFailure(fmt.Sprintf("%d:%d: %s: column '%s' appears in both grids; rename or exclude before joining.\n", t.Line, t.Column, t.Lexeme, col.Name))
		}
	}

	rightKeys, rightKeyIsNone, keyResult := state.evaluateJoinKeys(t, "right", rightGrid, rightIndices, rightQuote, context, definitions)
	if !keyResult.Success || keyResult.ShouldPassResultUpStack() {
		return keyResult
	}

	buildMap := make(map[string][]int, len(rightKeys))
	for i, key := range rightKeys {
		if rightKeyIsNone[i] {
			continue
		}
		buildMap[key] = append(buildMap[key], i)
	}

	leftKeys, leftKeyIsNone, keyResult := state.evaluateJoinKeys(t, "left", leftGrid, leftIndices, leftQuote, context, definitions)
	if !keyResult.Success || keyResult.ShouldPassResultUpStack() {
		return keyResult
	}

	type joinPair struct {
		leftLocalIdx  int
		rightLocalIdx int
	}
	pairs := make([]joinPair, 0, len(leftIndices))
	matchedRight := make([]bool, len(rightIndices))

	for li := range leftIndices {
		var matches []int
		if !leftKeyIsNone[li] {
			matches = buildMap[leftKeys[li]]
		}
		if len(matches) > 0 {
			for _, ri := range matches {
				pairs = append(pairs, joinPair{leftLocalIdx: li, rightLocalIdx: ri})
				matchedRight[ri] = true
			}
		} else if kind == joinLeft || kind == joinOuter {
			pairs = append(pairs, joinPair{leftLocalIdx: li, rightLocalIdx: -1})
		}
	}

	if kind == joinOuter {
		for ri := range rightIndices {
			if !matchedRight[ri] {
				pairs = append(pairs, joinPair{leftLocalIdx: -1, rightLocalIdx: ri})
			}
		}
	}

	newGrid := NewGrid()
	newGrid.Meta = leftGrid.Meta
	newGrid.RowCount = len(pairs)

	for _, leftCol := range leftGrid.Columns {
		newCol := NewGridColumn(leftCol.Name, newGrid.RowCount)
		newCol.Meta = leftCol.Meta
		for outIdx, p := range pairs {
			if p.leftLocalIdx == -1 {
				newCol.GenericData[outIdx] = &Maybe{obj: nil}
			} else {
				newCol.GenericData[outIdx] = leftCol.Get(leftIndices[p.leftLocalIdx])
			}
		}
		newGrid.AddColumn(newCol)
	}

	for _, rightCol := range rightGrid.Columns {
		newCol := NewGridColumn(rightCol.Name, newGrid.RowCount)
		newCol.Meta = rightCol.Meta
		for outIdx, p := range pairs {
			if p.rightLocalIdx == -1 {
				newCol.GenericData[outIdx] = &Maybe{obj: nil}
			} else {
				newCol.GenericData[outIdx] = rightCol.Get(rightIndices[p.rightLocalIdx])
			}
		}
		newGrid.AddColumn(newCol)
	}

	for _, col := range newGrid.Columns {
		optimizeColumnStorage(col)
	}

	stack.Push(newGrid)
	return SimpleSuccess()
}

type Executable interface {
	Execute(state *EvalState, context ExecuteContext, stack *MShellStack) (EvalResult, int, []byte, []byte)
	GetStandardInputFile() string
	GetStandardOutputFile() string
}

// stdoutDestinationDescOf / stderrDestinationDescOf describe the operator
// that already claimed the stream on a redirectable object, or "" when the
// stream is unclaimed (or the object is not redirectable).
func stdoutDestinationDescOf(obj MShellObject) string {
	switch o := obj.(type) {
	case *MShellList:
		return o.StdoutDestinationDesc()
	case *MShellQuotation:
		return o.StdoutDestinationDesc()
	case *MShellPipe:
		return o.StdoutDestinationDesc()
	}
	return ""
}

func stderrDestinationDescOf(obj MShellObject) string {
	switch o := obj.(type) {
	case *MShellList:
		return o.StderrDestinationDesc()
	case *MShellQuotation:
		return o.StderrDestinationDesc()
	case *MShellPipe:
		return o.StderrDestinationDesc()
	}
	return ""
}

func (list *MShellList) Execute(state *EvalState, context ExecuteContext, stack *MShellStack) (EvalResult, int, []byte, []byte) {
	result, exitCode, stdoutResult, stderrResult := RunProcess(*list, context, state)
	return result, exitCode, stdoutResult, stderrResult
}

func (list *MShellList) GetStandardInputFile() string {
	return list.StandardInputFile
}

func (list *MShellList) GetStandardOutputFile() string {
	return list.StandardOutputFile
}

func (quotation *MShellQuotation) GetStandardInputFile() string {
	return quotation.StandardInputFile
}

func (quotation *MShellQuotation) GetStandardOutputFile() string {
	return quotation.StandardOutputFile
}

func (state *EvalState) ChangeDirectory(dir string, source string) (EvalResult, int, []byte, []byte) {
	cwd, currDirErr := os.Getwd()

	err := os.Chdir(dir)
	if err != nil {
		return state.CheckedFailure(fmt.Sprintf("Error changing directory to %s: %s\n", dir, err.Error())), 1, nil, nil
	}

	if currDirErr == nil {
		// Update OLDPWD and PWD
		err = state.EnvironmentHistory().Set("OLDPWD", cwd, source)
		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error setting OLDPWD: %s\n", err.Error())), 1, nil, nil
		}

		err = state.EnvironmentHistory().Set("PWD", dir, source)
		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error setting PWD: %s\n", err.Error())), 1, nil, nil
		}

		state.AddPreviousDirectory(cwd)
	}

	return SimpleSuccess(), 0, nil, nil
}

func (state *EvalState) AddPreviousDirectory(dir string) {
	if dir == "" {
		return
	}

	normalizedDir := filepath.Clean(dir)
	writeIndex := 0
	for _, existingDir := range state.PreviousDirectories {
		if existingDir == normalizedDir {
			continue
		}
		state.PreviousDirectories[writeIndex] = existingDir
		writeIndex++
	}

	state.PreviousDirectories = state.PreviousDirectories[:writeIndex]
	state.PreviousDirectories = append(state.PreviousDirectories, normalizedDir)
}

func cdhSelectionToIndex(selection string, maxIndex int) (int, bool) {
	selection = strings.TrimSpace(selection)
	if selection == "" {
		return 0, false
	}

	if selectionNum, err := strconv.Atoi(selection); err == nil {
		if selectionNum < 1 || selectionNum > maxIndex {
			return 0, false
		}
		return selectionNum, true
	}

	if len(selection) == 1 {
		selectionRune := unicode.ToLower(rune(selection[0]))
		if selectionRune >= 'a' && selectionRune <= 'z' {
			letterIndex := int(selectionRune-'a') + 1
			if letterIndex >= 1 && letterIndex <= maxIndex {
				return letterIndex, true
			}
		}
	}

	return 0, false
}

func isValidCdhSelectionByte(b byte, maxEntries int) bool {
	if maxEntries <= 0 {
		return false
	}

	if b >= '1' && b <= '9' {
		return int(b-'0') <= maxEntries
	}

	if b >= 'a' && b <= 'z' {
		return int(b-'a'+1) <= maxEntries
	}

	if b >= 'A' && b <= 'Z' {
		return int(b-'A'+1) <= maxEntries
	}

	return false
}

type promptTTYIO struct {
	// input reads user keystrokes from the controlling TTY.
	input *os.File
	// output writes prompt text to the controlling TTY. This is separate from
	// input on Windows (CONIN$ vs CONOUT$), but may be the same file on Unix.
	output *os.File
}

func (tty *promptTTYIO) Close() {
	if tty == nil {
		return
	}
	if tty.input != nil {
		tty.input.Close()
	}
	if tty.output != nil && tty.output != tty.input {
		tty.output.Close()
	}
}

// openPromptTTYFunc is overridable in tests so prompt behavior can be verified
// without requiring a real controlling terminal in the test runner.
var openPromptTTYFunc = defaultOpenPromptTTY

// defaultOpenPromptTTY opens the process controlling terminal for production use.
func defaultOpenPromptTTY() (*promptTTYIO, error) {
	if runtime.GOOS == "windows" {
		input, err := os.OpenFile("CONIN$", os.O_RDONLY, 0)
		if err != nil {
			return nil, err
		}

		output, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
		if err != nil {
			input.Close()
			return nil, err
		}

		return &promptTTYIO{input: input, output: output}, nil
	}

	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	return &promptTTYIO{input: tty, output: tty}, nil
}

func readPromptLine(reader io.Reader) (string, error) {
	bufferedReader := bufio.NewReader(reader)
	line, err := bufferedReader.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return "", io.EOF
			}
		} else {
			return "", err
		}
	}

	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}

	return line, nil
}

func readPromptFromTTY(promptText string) (string, error) {
	tty, err := openPromptTTYFunc()
	if err != nil {
		return "", err
	}
	defer tty.Close()

	_, err = tty.output.Write([]byte(promptText))
	if err != nil {
		return "", err
	}

	return readPromptLine(tty.input)
}

func readCdhSelection(stdin io.Reader, stdout io.Writer, maxEntries int) (string, error) {
	if stdinFile, ok := stdin.(*os.File); ok {
		stdinFd := int(stdinFile.Fd())
		if term.IsTerminal(stdinFd) {
			oldState, err := term.MakeRaw(stdinFd)
			if err == nil {
				defer term.Restore(stdinFd, oldState)

				for {
					buf := make([]byte, 1)
					n, readErr := stdinFile.Read(buf)
					if n > 0 {
						b := buf[0]
						if b == 3 {
							fmt.Fprint(stdout, "\r\n")
							return "", nil
						}
						if b == '\r' || b == '\n' {
							fmt.Fprint(stdout, "\r\n")
							return "", nil
						}
						if b == 127 || b == 8 {
							continue
						}

						if !isValidCdhSelectionByte(b, maxEntries) {
							continue
						}

						fmt.Fprintf(stdout, "%c", b)
						fmt.Fprint(stdout, "\r\n")
						return string([]byte{b}), nil
					}

					if readErr != nil {
						if errors.Is(readErr, io.EOF) {
							return "", nil
						}
						return "", readErr
					}
				}
			}
		}
	}

	reader := bufio.NewReader(stdin)
	selection, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}

	trimmed := strings.TrimSpace(selection)
	for i := 0; i < len(trimmed); i++ {
		b := trimmed[i]
		if b == 3 {
			return "", nil
		}
		if isValidCdhSelectionByte(b, maxEntries) {
			return string([]byte{b}), nil
		}
	}
	return "", nil
}

func (state *EvalState) RunCdh(context ExecuteContext) (EvalResult, error) {
	if len(state.PreviousDirectories) == 0 {
		return SimpleSuccess(), nil
	}

	stdout := context.StandardOutput
	if stdout == nil {
		stdout = os.Stdout
	}

	stdin := context.StandardInput
	if stdin == nil {
		stdin = os.Stdin
	}

	currentDir, err := os.Getwd()
	if err != nil {
		return state.CheckedFailure(fmt.Sprintf("Error getting current directory: %s\n", err.Error())), err
	}
	currentDir = filepath.Clean(currentDir)

	selectableDirs := make([]string, 0, len(state.PreviousDirectories))
	for _, dir := range state.PreviousDirectories {
		if filepath.Clean(dir) == currentDir {
			continue
		}
		selectableDirs = append(selectableDirs, dir)
	}

	if len(selectableDirs) == 0 {
		return SimpleSuccess(), nil
	}

	maxEntries := min(len(selectableDirs), 9)

	start := len(selectableDirs) - maxEntries
	for i := start; i < len(selectableDirs); i++ {
		selectionIndex := len(selectableDirs) - i
		selectionLetter := rune('a' + selectionIndex - 1)
		fmt.Fprintf(stdout, " %c  %d)  %s\n", selectionLetter, selectionIndex, selectableDirs[i])
	}

	fmt.Fprint(stdout, "Select directory by letter or number: ")
	selection, err := readCdhSelection(stdin, stdout, maxEntries)
	if err != nil {
		return state.CheckedFailure(fmt.Sprintf("Error reading cdh selection: %s\n", err.Error())), err
	}

	if selection == "" {
		return SimpleSuccess(), nil
	}

	selectionIndex, ok := cdhSelectionToIndex(selection, maxEntries)
	if !ok {
		return state.CheckedFailure("Invalid cdh selection.\n"), fmt.Errorf("invalid cdh selection")
	}

	targetDir := selectableDirs[len(selectableDirs)-selectionIndex]
	result, exitCode, _, _ := state.ChangeDirectory(targetDir, "cdh")
	if exitCode != 0 {
		return result, fmt.Errorf("cdh change directory failed")
	}
	return result, nil
}

func (state *EvalState) RunCdp() (EvalResult, error) {
	if len(state.PreviousDirectories) == 0 {
		return SimpleSuccess(), nil
	}

	targetDir := state.PreviousDirectories[len(state.PreviousDirectories)-1]
	result, exitCode, _, _ := state.ChangeDirectory(targetDir, "cdp")
	if exitCode != 0 {
		return result, fmt.Errorf("cdp change directory failed")
	}
	return result, nil
}

// Negative exit codes returned by RunProcess/RunPipeline encode *why* a command
// could not run, in disjoint bands so a script can tell every failure apart.
// Real processes only return 0..255, so negatives never collide with them.
//
//	-(128 + N)   killed by signal N            (signal = -code - 128)
//	-255         not found while searching PATH (mshell-level, pre-exec)
//	-256         start failed, OS error could not be extracted
//	-(256 + E)   POSIX start failure, raw errno E   (errno  = -code - 256)
//	-(1024 + W)  Windows start failure, raw error W (winErr = -code - 1024)
//
// classifyStartError and signalExitCode are defined per-platform (Pathbin_*.go).
const (
	signalBase         = 128
	ExitNotFoundOnPath = -255
	ExitStartUnknown   = -256
)

func RunProcess(list MShellList, context ExecuteContext, state *EvalState) (EvalResult, int, []byte, []byte) {
	// Returns the result of running the process, the exit code, and the stdout result

	// Check for empty list
	if len(list.Items) == 0 {
		return state.CheckedFailure("Cannot execute an empty list.\n"), 1, nil, nil
	}

	commandLineArgs := make([]string, 0)
	var commandLineQueue []MShellObject

	// Add all items to the queue, first in is the end of the slice, so add in reverse order
	for i := len(list.Items) - 1; i >= 0; i-- {
		commandLineQueue = append(commandLineQueue, list.Items[i])
	}

	for len(commandLineQueue) > 0 {
		item := commandLineQueue[len(commandLineQueue)-1]
		commandLineQueue = commandLineQueue[:len(commandLineQueue)-1]

		if innerList, ok := item.(*MShellList); ok {
			// Add to queue, first in is the end of the slice, so add in reverse order
			for i := len(innerList.Items) - 1; i >= 0; i-- {
				commandLineQueue = append(commandLineQueue, innerList.Items[i])
			}
		} else if !item.IsCommandLineable() {
			return state.TypeMismatch(fmt.Sprintf("Item (%s) cannot be used as a command line argument.\n", item.DebugString())), 1, nil, nil
		} else {
			commandLineArgs = append(commandLineArgs, item.CommandLine())
		}
	}

	// Need to check length here. You could have had a list of empty lists like:
	// [[] [] [] []]
	if len(commandLineArgs) == 0 {
		return state.CheckedFailure("After list flattening, there still were no arguments to execute.\n"), 1, nil , nil
	}

	// Handle cd command specially
	if commandLineArgs[0] == "cd" {
		if len(commandLineArgs) > 3 {
			fmt.Fprint(os.Stderr, "cd command only takes one argument.\n")
		} else if len(commandLineArgs) == 2 {
			// Check for -h or --help
			if commandLineArgs[1] == "-h" || commandLineArgs[1] == "--help" {
				fmt.Fprint(os.Stderr, "cd: cd [dir]\nChange the shell working directory.\n")
				return SimpleSuccess(), 0, nil, nil
			} else {
				return state.ChangeDirectory(commandLineArgs[1], "cd command")
			}
		} else {
			// else cd to home directory
			homeDir, err := os.UserHomeDir()
			if err != nil {
				return state.CheckedFailure(fmt.Sprintf("Error getting home directory: %s\n", err.Error())), 1, nil, nil
			}

			return state.ChangeDirectory(homeDir, "cd command")
		}

		return SimpleSuccess(), 0, nil, nil
	}

	// Handle cdh/cdp commands specially
	if commandLineArgs[0] == "cdh" || commandLineArgs[0] == "cdp" {
		commandName := commandLineArgs[0]
		takesNoArgsMessage := fmt.Sprintf("%s command takes no arguments.\n", commandName)

		if len(commandLineArgs) > 2 {
			fmt.Fprint(os.Stderr, takesNoArgsMessage)
			return SimpleSuccess(), 0, nil, nil
		}

		if len(commandLineArgs) == 2 {
			if commandLineArgs[1] == "-h" || commandLineArgs[1] == "--help" {
				if commandName == "cdh" {
					fmt.Fprint(os.Stderr, "cdh: cdh\nShow previous directories and select one to cd into.\n")
				} else {
					fmt.Fprint(os.Stderr, "cdp: cdp\nChange directory to the most recent previous directory.\n")
				}
			} else {
				fmt.Fprint(os.Stderr, takesNoArgsMessage)
			}
			return SimpleSuccess(), 0, nil, nil
		}

		var result EvalResult
		var err error
		if commandName == "cdh" {
			result, err = state.RunCdh(context)
		} else {
			result, err = state.RunCdp()
		}

		if err != nil {
			return result, 1, nil, nil
		}
		return result, 0, nil, nil
	}

	// Check that we find the command in the path

	var allArgs []string
	var cmdPath string

	// Check if there is a directory separator in the name of the command trying to execute.
	// Use the platform IsPathSeparator so that './script' is a file reference on Windows too,
	// where os.PathSeparator alone would miss the forward slash.
	if strings.ContainsFunc(commandLineArgs[0], func(r rune) bool { return r < 256 && IsPathSeparator(uint8(r)) }) {
		cmdPath = commandLineArgs[0]
	} else {
		var found bool
		if context.Pbm == nil {
			// A missing command is a recoverable runtime condition, not a hard
			// abort: report it and leave the not-found code so ?/; continue.
			fmt.Fprintf(os.Stderr, "Command '%s' not found: no path context available.\n", commandLineArgs[0])
			return SimpleSuccess(), ExitNotFoundOnPath, nil, nil
		}

		cmdPath, found = context.Pbm.Lookup(commandLineArgs[0])
		if !found {
			fmt.Fprintf(os.Stderr, "Command '%s' not found in path.\n", commandLineArgs[0])
			return SimpleSuccess(), ExitNotFoundOnPath, nil, nil
		}
	}

	// For interpreted files on Windows, we need to essentially do what a shebang on Linux does
	cmdItems, err := context.Pbm.ExecuteArgs(cmdPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Could not resolve an interpreter for '%s'.\n", cmdPath)
		return SimpleSuccess(), ExitNotFoundOnPath, nil, nil
	}

	allArgs = make([]string, 0, len(cmdItems)+len(commandLineArgs))
	allArgs = append(allArgs, cmdItems...)
	allArgs = append(allArgs, commandLineArgs[1:]...)

	cmd := context.Pbm.SetupCommand(allArgs)
	// cmd := exec.Command(allArgs[0], allArgs[1:]...)
	// cmd := exec.Command(commandLineArgs[0], commandLineArgs[1:]...)
	cmd.Env = os.Environ()

	// Check for same-path stdout/stderr redirection
	// If both are redirecting to the exact same path string, use a single file descriptor
	samePath := list.StandardOutputFile != "" && list.StandardOutputFile == list.StandardErrorFile
	if samePath && list.AppendOutput != list.AppendError {
		return state.CheckedFailure(fmt.Sprintf("Cannot redirect stdout and stderr to the same file '%s' with different append modes.\n", list.StandardOutputFile)), 1, nil, nil
	}

	// STDOUT HANDLING
	var commandSubWriter bytes.Buffer
	var sharedOutputFile *os.File // Used when stdout and stderr go to the same file
	var inPlaceFileMode os.FileMode // File mode for in-place file, preserved across write
	// TBD: Should we allow command substituation and redirection at the same time?
	// Probably more hassle than worth including, with probable workarounds for that rare case.
	if list.StdoutBehavior != STDOUT_NONE {
		cmd.Stdout = &commandSubWriter
	} else if list.InPlaceFile != "" {
		// In-place file modification: capture stdout to buffer, write back on success
		// Get original file permissions to preserve them
		fileInfo, err := os.Stat(list.InPlaceFile)
		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error getting file info for '%s': %s\n", list.InPlaceFile, err.Error())), 1, nil, nil
		}
		inPlaceFileMode = fileInfo.Mode()
		cmd.Stdout = &commandSubWriter
	} else if list.StandardOutputFile != "" {
		// Open the file for writing
		var file *os.File
		if list.AppendOutput {
			file, err = os.OpenFile(list.StandardOutputFile, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
		} else {
			file, err = os.Create(list.StandardOutputFile)
		}

		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error opening file %s for writing: %s\n", list.StandardOutputFile, err.Error())), 1, nil, nil
		}
		cmd.Stdout = file
		if samePath {
			sharedOutputFile = file
		}
		defer file.Close()
	} else if context.StandardOutput != nil {
		cmd.Stdout = context.StandardOutput
	} else {
		if list.RunInBackground {
			cmd.Stdout = nil
		} else {
			// Default to stdout of this process itself
			cmd.Stdout = os.Stdout
			// cmd.Stdout = nil
		}
	}

	// STDIN HANDLING
	if list.StdinBehavior != STDIN_NONE {
		switch list.StdinBehavior {
		case STDIN_CONTENT:
			cmd.Stdin = strings.NewReader(list.StandardInputContents)
		case STDIN_BINARY:
			cmd.Stdin = bytes.NewReader(list.StandardInputBinary)
		case STDIN_FILE:
			// Open the file for reading
			file, err := os.Open(list.StandardInputFile)
			if err != nil {
				return state.CheckedFailure(fmt.Sprintf("Error opening file %s for reading: %s\n", list.StandardInputFile, err.Error())), 1, nil, nil
			}
			cmd.Stdin = file
			defer file.Close()
		default:
			panic("Unknown stdin behavior")
		}

	} else if context.StandardInput != nil {
		cmd.Stdin = context.StandardInput

		// Print position of reader
		// position, err := cmd.Stdin.(*os.File).Seek(0, io.SeekCurrent)
		// if err != nil {
		// return state.CheckedFailure(fmt.Sprintf("Error getting position of reader: %s\n", err.Error())), 1
		// }
		// fmt.Fprintf(os.Stderr, "Position of reader: %d\n", position)
	} else {
		// Default to stdin of this process itself
		cmd.Stdin = os.Stdin
	}

	// STDERR HANDLING
	var stderrBuffer bytes.Buffer

	if list.StderrBehavior != STDERR_NONE {
		cmd.Stderr = &stderrBuffer
	} else if sharedOutputFile != nil {
		// Use the same file descriptor as stdout
		cmd.Stderr = sharedOutputFile
	} else if list.StandardErrorFile != "" {
		// Open the file for writing
		var file *os.File
		if list.AppendError {
			file, err = os.OpenFile(list.StandardErrorFile, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
		} else {
			file, err = os.Create(list.StandardErrorFile)
		}
		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error opening file %s for writing: %s\n", list.StandardErrorFile, err.Error())), 1, nil, nil
		}
		cmd.Stderr = file
		defer file.Close()
	} else if context.StandardError != nil {
		cmd.Stderr = context.StandardError
	} else {
		if list.RunInBackground {
			cmd.Stderr = nil
		} else {
			// Default to stderr of this process itself
			cmd.Stderr = os.Stderr
		}
	}

	// MERGE REDIRECTS: at most one of these is set (enforced when the token
	// is applied). The merged stream aliases the other stream's resolved
	// destination. os/exec passes a duplicated fd when both are the same
	// *os.File and serializes Writes when both are the same writer, so this
	// is safe on every platform.
	if list.StdoutToStderr {
		cmd.Stdout = cmd.Stderr
	} else if list.StderrToStdout {
		cmd.Stderr = cmd.Stdout
	}

	resolvedStdio := resolveProcessStdio(cmd.Stdin, cmd.Stdout, cmd.Stderr)
	if context.InPipeline && context.PipelineGroup != nil {
		if err := context.PipelineGroup.registerTerminal(resolvedStdio.ControlTerminal()); err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error retaining pipeline terminal: %s\n", err)), 1, commandSubWriter.Bytes(), stderrBuffer.Bytes()
		}
	}

	var startErr error
	var exitCode int

	// Pipeline job control: place every external stage in one shared process
	// group so RunPipeline can make the whole pipeline the terminal's foreground
	// process group at once. The first stage to reach this point leads the group
	// (its own new group); the rest join the leader's group. This is what lets an
	// interactive stage like 'nvim -' or 'less' own the terminal instead of being
	// stopped by SIGTTIN. SetCommandPgid is a no-op on Windows.
	pgIsLeader := false
	if context.InPipeline && context.PipelineGroup != nil {
		pgIsLeader = context.PipelineGroup.claimLeader()
		if pgIsLeader {
			SetCommandPgid(cmd, 0) // 0 => start a new process group led by this child
		} else {
			SetCommandPgid(cmd, context.PipelineGroup.leaderPgid())
		}
	}

	// publishLeader unblocks the follower stages once the leader has started.
	// Always called right after the leader's Start (even on failure) so followers
	// never hang waiting for a pgid that will never arrive.
	publishLeader := func() {
		if pgIsLeader {
			pid := 0
			if cmd.Process != nil {
				pid = cmd.Process.Pid
			}
			context.PipelineGroup.publishLeaderPid(pid)
		}
	}

	// markLaunched reports that this stage has finished launching (forked, or
	// failed to). Called right after Start so the leader's launch barrier counts
	// it whether or not the exec succeeded. Start never blocks on pipe data, so a
	// follower reports here promptly even though it will later block reading its
	// input -- the leader therefore never waits on downstream data flow.
	markLaunched := func() {
		if context.InPipeline && context.PipelineGroup != nil && context.LaunchOnce != nil {
			context.LaunchOnce.Do(context.PipelineGroup.markStageLaunched)
		}
	}

	if list.RunInBackground {
		// Print out current stdout and stderr
		startErr = cmd.Start()
		publishLeader()
		if startErr == nil && context.InPipeline && context.PipelineGroup != nil {
			context.PipelineGroup.registerProcess(cmd.Process)
		}
		markLaunched()

		if startErr != nil {
			fmt.Fprintf(os.Stderr, "Error starting command: %s\n", startErr.Error())
			exitCode = classifyStartError(startErr)
		} else {
			// Backgrounded and started: we don't wait, so there is no exit code yet.
			exitCode = 0
		}
	} else {
		// Use Start + Wait instead of Run so we can set the foreground process group
		startErr = cmd.Start()
		publishLeader()
		if startErr == nil && context.InPipeline && context.PipelineGroup != nil {
			context.PipelineGroup.registerProcess(cmd.Process)
		}
		markLaunched()
		if startErr != nil {
			fmt.Fprintf(os.Stderr, "Error starting command: %s\n", startErr.Error())
			fmt.Fprintf(os.Stderr, "Command: '%s'\n", cmd.Path)
			for i, arg := range cmd.Args {
				fmt.Fprintf(os.Stderr, "Arg %d: '%s'\n", i, arg)
			}
			exitCode = classifyStartError(startErr)
		} else {
			// The child endpoint was resolved after redirection.  It may be a terminal
			// even when mshell's inherited os.Stdin is a pipe.
			var foregroundLease *ForegroundLease
			if !context.InPipeline && cmd.Process != nil {
				foregroundLease, err = acquireForeground(resolvedStdio.ControlTerminal(), cmd.Process.Pid)
				if err != nil {
					// A terminal-reading child can otherwise remain stopped in SIGTTIN
					// forever.  Terminate the group and reap the immediate child before
					// returning the failed control transaction.
					KillProcessGroup(cmd.Process.Pid)
					cmd.Process.Kill()
					cmd.Wait()
					return state.CheckedFailure(fmt.Sprintf("Error acquiring terminal control: %s\n", err)), 1, commandSubWriter.Bytes(), stderrBuffer.Bytes()
				}
			}

			// As the pipeline group leader, wait until every other stage has
			// launched (and joined this process group) before reaping ourselves.
			// Reaping the leader first would tear down the shared process group
			// while a follower is still calling setpgid to join it, which fails
			// with EPERM and drops that stage's output. Followers do not need this
			// barrier: reaping a non-leader never destroys the group.
			if pgIsLeader && context.PipelineGroup != nil {
				context.PipelineGroup.waitAllStagesLaunched()
			}

			stopWatch := state.killOnCancel(cmd.Process)
			waitErr := cmd.Wait()
			stopWatch()

			// Reclaim the terminal before evaluation can resume shell input.  A
			// reclaim failure is shell bookkeeping and must not override the
			// child's own result: the child may have exited 0.
			if err := foregroundLease.Release(); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: reclaiming terminal control: %s\n", err)
			}

			if waitErr != nil {
				if _, ok := waitErr.(*exec.ExitError); !ok {
					fmt.Fprintf(os.Stderr, "Error running command: %s\n", waitErr.Error())
					exitCode = ExitStartUnknown
				} else if code, signalled := signalExitCode(cmd.ProcessState); signalled {
					// Killed by a signal: encode it as -(128 + signal).
					exitCode = code
				} else {
					// Command exited with non-zero exit code
					exitCode = waitErr.(*exec.ExitError).ExitCode()
				}
			} else {
				exitCode = cmd.ProcessState.ExitCode()
			}
			state.cancelOnInterrupt(exitCode)
		}
	}

	// In-place file modification: write stdout back to file on success (exit code 0)
	if list.InPlaceFile != "" && exitCode == 0 {
		err := os.WriteFile(list.InPlaceFile, commandSubWriter.Bytes(), inPlaceFileMode)
		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error writing to in-place file '%s': %s\n", list.InPlaceFile, err.Error())), 1, nil, nil
		}
	}

	return SimpleSuccess(), exitCode, commandSubWriter.Bytes(), stderrBuffer.Bytes()
}

// PipelineGroup coordinates a single, shared process group for every external
// stage of a pipeline. The first external stage to start becomes the group
// leader (its own new process group); the remaining external stages join the
// leader's group. This lets the whole pipeline be made the terminal's
// foreground process group at once, which is required for an interactive stage
// (e.g. 'nvim -', 'less', 'fzf') to read the controlling terminal without being
// stopped by SIGTTIN. On Windows there is no such gating; see SetCommandPgid.
type PipelineGroup struct {
	mu      sync.Mutex
	claimed bool          // whether a leader has been chosen
	pgid    int           // leader pid == process group id; 0 until known/usable
	ready   chan struct{} // closed once the leader has started (or failed to)
	terminal  *TerminalEndpoint // resolved controlling terminal for the job, if any
	processes []*os.Process     // immediate processes retained for failed-launch cleanup

	// Launch barrier: the leader must not reap itself (cmd.Wait) until every
	// stage has finished launching, otherwise reaping destroys the shared
	// process group while a follower is still calling setpgid to join it, which
	// fails with EPERM and silently drops that stage. launchRemaining starts at
	// the stage count and is decremented once per stage; launchDone closes at 0.
	launchRemaining int
	launchDone      chan struct{}
}

func (pg *PipelineGroup) registerProcess(process *os.Process) {
	if process == nil {
		return
	}
	pg.mu.Lock()
	pg.processes = append(pg.processes, process)
	pg.mu.Unlock()
}

func (pg *PipelineGroup) killProcesses() {
	pg.mu.Lock()
	processes := append([]*os.Process(nil), pg.processes...)
	pg.mu.Unlock()
	for _, process := range processes {
		process.Kill()
	}
}

// registerTerminal records a controlling terminal from a stage's resolved stdio.
// A pipeline is one job, so RunPipeline performs one foreground transaction.
func (pg *PipelineGroup) registerTerminal(endpoint *TerminalEndpoint) error {
	if endpoint == nil {
		return nil
	}
	terminal, err := duplicateTerminalEndpoint(endpoint)
	if err != nil {
		return err
	}
	pg.mu.Lock()
	if pg.terminal == nil {
		pg.terminal = terminal
		terminal = nil
	}
	pg.mu.Unlock()
	if terminal != nil {
		return terminal.Close()
	}
	return nil
}

func (pg *PipelineGroup) foregroundTerminal() *TerminalEndpoint {
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.terminal == nil {
		return nil
	}
	terminal := *pg.terminal
	return &terminal
}

func (pg *PipelineGroup) closeTerminal() error {
	pg.mu.Lock()
	terminal := pg.terminal
	pg.terminal = nil
	pg.mu.Unlock()
	return terminal.Close()
}

func NewPipelineGroup(totalStages int) *PipelineGroup {
	return &PipelineGroup{
		ready:           make(chan struct{}),
		launchRemaining: totalStages,
		launchDone:      make(chan struct{}),
	}
}

// markStageLaunched records that one pipeline stage has finished launching its
// process (or determined it has none to launch, e.g. a 'cd' stage or a command
// that was not found). It must be called exactly once per stage; callers use a
// per-stage sync.Once to guarantee that. When the last stage reports in, the
// launch barrier opens.
func (pg *PipelineGroup) markStageLaunched() {
	pg.mu.Lock()
	pg.launchRemaining--
	last := pg.launchRemaining == 0
	pg.mu.Unlock()
	if last {
		close(pg.launchDone)
	}
}

// waitAllStagesLaunched blocks until every stage of the pipeline has launched.
// The group leader calls this before reaping itself so that no follower's
// setpgid races against the leader's process group going away.
func (pg *PipelineGroup) waitAllStagesLaunched() {
	<-pg.launchDone
}

// claimLeader returns true for exactly one caller per pipeline: the stage that
// should start as the group leader. All other callers get false and must join
// the leader's group via leaderPgid.
func (pg *PipelineGroup) claimLeader() bool {
	pg.mu.Lock()
	defer pg.mu.Unlock()
	if pg.claimed {
		return false
	}
	pg.claimed = true
	return true
}

// publishLeaderPid records the leader's pid (the group id) and unblocks any
// followers waiting in leaderPgid. A pid of 0 means the leader failed to start;
// followers then fall back to their own process groups.
func (pg *PipelineGroup) publishLeaderPid(pid int) {
	pg.mu.Lock()
	pg.pgid = pid
	pg.mu.Unlock()
	close(pg.ready)
}

// leaderPgid blocks until the leader has started, then returns the shared pgid
// (0 if there is no usable leader, meaning "create your own group").
func (pg *PipelineGroup) leaderPgid() int {
	<-pg.ready
	pg.mu.Lock()
	defer pg.mu.Unlock()
	return pg.pgid
}

// foregroundPgid waits up to the given timeout for the leader to start and
// returns its pgid, or 0 if no external leader started in time (e.g. an
// all-builtin pipeline).
func (pg *PipelineGroup) foregroundPgid(timeout time.Duration) int {
	select {
	case <-pg.ready:
		pg.mu.Lock()
		defer pg.mu.Unlock()
		return pg.pgid
	case <-time.After(timeout):
		return 0
	}
}

func (state *EvalState) RunPipeline(MShellPipe MShellPipe, context ExecuteContext, stack *MShellStack) (EvalResult, int, []byte, []byte) {
	if len(MShellPipe.List.Items) == 0 {
		return state.CheckedFailure("Cannot execute an empty pipe.\n"), 1, nil, nil
	}

	// Check that all list items are Executables
	for i, item := range MShellPipe.List.Items {
		if _, ok := item.(Executable); !ok {
			return state.TypeMismatch(fmt.Sprintf("Item %d (%s) in pipe is not a list or a quotation.\n", i, item.DebugString())), 1, nil, nil
		}
	}

	if len(MShellPipe.List.Items) == 1 {
		// Just run the Execute on the first item
		asExecutable, _ := MShellPipe.List.Items[0].(Executable)
		return asExecutable.Execute(state, context, stack)
	}

	// Have at least 2 items here, create pipeline of Executables, set up list of contexts
	contexts := make([]ExecuteContext, len(MShellPipe.List.Items))

	pipeReaders := make([]io.Reader, len(MShellPipe.List.Items)-1)
	pipeWriters := make([]io.Writer, len(MShellPipe.List.Items)-1)

	// Set up pipes
	for i := 0; i < len(MShellPipe.List.Items)-1; i++ {
		pipeReader, pipeWriter, err := os.Pipe()
		if err != nil {
			return state.CheckedFailure(fmt.Sprintf("Error creating pipe: %s\n", err.Error())), 1, nil, nil
		}
		pipeReaders[i] = pipeReader
		pipeWriters[i] = pipeWriter
	}

	var buf bytes.Buffer
	var stdErrBuf bytes.Buffer

	// Coordinator that places all external stages in one process group so the
	// whole pipeline can be made the terminal's foreground process group.
	pipelineGroup := NewPipelineGroup(len(MShellPipe.List.Items))

	for i := 0; i < len(MShellPipe.List.Items); i++ {
		newContext := ExecuteContext{
			StandardInput:  nil,
			StandardOutput: nil,
			Variables:      context.Variables,
			Pbm:            context.Pbm,
			InPipeline:     true,
			PipelineGroup:  pipelineGroup,
			LaunchOnce:     &sync.Once{},
		}

		if i == 0 {
			// Stdin should use the context of this function, or the file marked on the initial object
			executableStdinFile := MShellPipe.List.Items[i].(Executable).GetStandardInputFile()

			if executableStdinFile != "" {
				file, err := os.Open(executableStdinFile)
				if err != nil {
					return state.CheckedFailure(fmt.Sprintf("Error opening file %s for reading: %s\n", executableStdinFile, err.Error())), 1, nil, nil
				}
				newContext.StandardInput = file
				defer file.Close()
			} else if context.StandardInput != nil {
				newContext.StandardInput = context.StandardInput
			} else {
				// Default to stdin of this process itself
				newContext.StandardInput = os.Stdin
			}

			newContext.StandardOutput = pipeWriters[0]
		} else if i == len(MShellPipe.List.Items)-1 {
			newContext.StandardInput = pipeReaders[len(pipeReaders)-1]

			// Stdout should use the context of this function
			if MShellPipe.StdoutBehavior != STDOUT_NONE {
				newContext.StandardOutput = &buf
			} else {
				newContext.StandardOutput = context.StandardOutput
			}

			// Handle the stderr behavior
			if MShellPipe.StderrBehavior != STDERR_NONE {
				newContext.StandardError = &stdErrBuf
			} else {
				newContext.StandardError = context.StandardError
			}
		} else {
			newContext.StandardInput = pipeReaders[i-1]
			newContext.StandardOutput = pipeWriters[i]
		}

		contexts[i] = newContext
	}

	// Run the executables concurrently
	var wg sync.WaitGroup
	results := make([]EvalResult, len(MShellPipe.List.Items))
	exitCodes := make([]int, len(MShellPipe.List.Items))

	for i, item := range MShellPipe.List.Items {
		wg.Add(1)
		go func(i int, item Executable) {
			defer wg.Done()
			// fmt.Fprintf(os.Stderr, "Running item %d\n", i)
			results[i], exitCodes[i], _, _ = item.Execute(state, contexts[i], stack)

			// Fallback for stages that returned before reaching cmd.Start (a 'cd'
			// stage, a command not found, or a setup error): they never reported
			// to the launch barrier from RunProcess. Signal here so the leader can
			// never hang waiting on a stage that has no process to launch. This is
			// a no-op for stages that already reported after their Start.
			if contexts[i].LaunchOnce != nil {
				contexts[i].LaunchOnce.Do(pipelineGroup.markStageLaunched)
			}

			// Close pipe ends that are no longer needed
			if i > 0 {
				pipeReaders[i-1].(io.Closer).Close()
			}
			if i < len(MShellPipe.List.Items)-1 {
				pipeWriters[i].(io.Closer).Close()
			}
		}(i, item.(Executable))
	}

	// Wait until every stage has either started or failed before choosing the
	// resolved terminal endpoint.  This is also the pipeline launch barrier in
	// the formal stream-lifecycle model.
	pipelineGroup.waitAllStagesLaunched()
	pgid := pipelineGroup.foregroundPgid(100 * time.Millisecond)
	foregroundLease, foregroundErr := acquireForeground(pipelineGroup.foregroundTerminal(), pgid)
	if foregroundErr != nil {
		if pgid > 0 {
			KillProcessGroup(pgid)
		}
		pipelineGroup.killProcesses()
	}

	// Wait for all processes to complete
	wg.Wait()

	var reclaimErr error
	if foregroundLease != nil {
		reclaimErr = foregroundLease.Release()
	}
	closeTerminalErr := pipelineGroup.closeTerminal()

	var stdoutBytes []byte
	var stderrBytes []byte

	if MShellPipe.StdoutBehavior != STDOUT_NONE {
		stdoutBytes = buf.Bytes()
	} else {
		stdoutBytes = nil
	}

	if MShellPipe.StderrBehavior != STDERR_NONE {
		stderrBytes = stdErrBuf.Bytes()
	} else {
		stderrBytes = nil
	}

	if foregroundErr != nil {
		return state.CheckedFailure(fmt.Sprintf("Error acquiring pipeline terminal control: %s\n", foregroundErr)), 1, stdoutBytes, stderrBytes
	}
	// Reclaim and handle-close failures are shell bookkeeping and must not
	// override the pipeline's own result.
	if reclaimErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: reclaiming pipeline terminal control: %s\n", reclaimErr)
	}
	if closeTerminalErr != nil {
		fmt.Fprintf(os.Stderr, "Warning: closing retained pipeline terminal: %s\n", closeTerminalErr)
	}

	// Check for errors
	for i, result := range results {
		if !result.Success {
			return result, exitCodes[i], stdoutBytes, stderrBytes
		}
	}

	return SimpleSuccess(), exitCodes[len(exitCodes)-1], stdoutBytes, stderrBytes
}

func CopyFile(source string, dest string) error {
	srcInfo, err := os.Lstat(source)
	if err != nil {
		return err
	}

	// Handle symlinks
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(target, dest)
	}

	// Handle directories recursively
	if srcInfo.IsDir() {
		if err := os.MkdirAll(dest, srcInfo.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			srcPath := filepath.Join(source, entry.Name())
			dstPath := filepath.Join(dest, entry.Name())
			if err := CopyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
		return nil
	}

	// Regular file: preserve permissions
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()

	output, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, srcInfo.Mode().Perm())
	if err != nil {
		return err
	}
	defer output.Close()

	_, err = io.Copy(output, input)
	return err
}

func VersionSortComparer(a_str string, b_str string) int {
	a := []rune(a_str)
	b := []rune(b_str)

	a_index := 0
	b_index := 0

	a_end_index := 0
	b_end_index := 0

	for {
		if a_index >= len(a) {
			if b_index >= len(b) {
				return 0 // Both strings are equal
			} else {
				return -1 // a is shorter than b
			}
		}

		if b_index >= len(b) {
			return 1 // b is shorter than a
		}

		cur_a := a[a_index]
		cur_b := b[b_index]

		if unicode.IsDigit(cur_a) && unicode.IsDigit(cur_b) {
			a_end_index = a_index
			b_end_index = b_index

			// Find the end of the digit sequence in a
			for a_end_index < len(a) && unicode.IsDigit(a[a_end_index]) {
				a_end_index++
			}

			a_int, _ := strconv.Atoi(string(a[a_index:a_end_index]))

			// Find the end of the digit sequence in b
			for b_end_index < len(b) && unicode.IsDigit(b[b_end_index]) {
				b_end_index++
			}

			b_int, _ := strconv.Atoi(string(b[b_index:b_end_index]))

			if a_int < b_int {
				return -1
			} else if a_int > b_int {
				return 1
			} else {
				a_index = a_end_index
				b_index = b_end_index
			}
		} else if unicode.IsDigit(cur_a) {
			// Check is b is less than 0
			if cur_b < '0' {
				return 1
			} else {
				return -1
			}
		} else if unicode.IsDigit(cur_b) {
			// Check is a is less than 0
			if cur_a < '0' {
				return -1
			} else {
				return 1
			}
		} else {
			if cur_a < cur_b {
				return -1
			} else if cur_a > cur_b {
				return 1
			} else {
				a_index++
				b_index++
			}
		}
	}
}

// decodeJson parses JSON text, keeping numbers as their text (json.Number),
// so ParseJsonObjToMshell can tell an integer from a float.
func decodeJson(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	if err == nil {
		if n, ok := jsonNumberOutOfRange(v); ok {
			return nil, fmt.Errorf("the number %s is out of range for a float", n)
		}
		if _, next := dec.Token(); next == io.EOF {
			return v, nil
		}
	}
	// Not one JSON value: report it as Unmarshal does.
	var discard any
	if err := json.Unmarshal(data, &discard); err != nil {
		return nil, err
	}
	if err == nil {
		err = fmt.Errorf("unexpected data after the JSON value")
	}
	return nil, err
}

// jsonNumberOutOfRange finds a number in v too large for a float (`1e400`),
// which json.Unmarshal refuses too.
func jsonNumberOutOfRange(v any) (json.Number, bool) {
	switch o := v.(type) {
	case json.Number:
		if _, err := o.Float64(); err != nil {
			return o, true
		}
	case []any:
		for _, x := range o {
			if n, ok := jsonNumberOutOfRange(x); ok {
				return n, true
			}
		}
	case map[string]any:
		for _, x := range o {
			if n, ok := jsonNumberOutOfRange(x); ok {
				return n, true
			}
		}
	}
	return "", false
}

// jsonNumber converts a JSON number: an integer (no fraction, no exponent)
// that fits in an int is an int, and anything else is a float (design doc,
// "JSON").
func jsonNumber(n json.Number) MShellObject {
	if !strings.ContainsAny(string(n), ".eE") {
		if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
			return MShellInt{int(i)}
		}
	}
	f, _ := n.Float64()
	return MShellFloat{f}
}

func ParseJsonObjToMshell(jsonObj any) MShellObject {
	// See https://pkg.go.dev/encoding/json#Unmarshal
	switch o := jsonObj.(type) {
	case []any:
		list := NewList(0)
		for _, item := range o {
			parsedItem := ParseJsonObjToMshell(item)
			list.Items = append(list.Items, parsedItem)
		}
		return list

	case map[string]any:
		dict := NewDict()
		// TODO: decide and document how to handle duplicate keys in JSON objects
		for key, value := range o {
			dict.Items[key] = ParseJsonObjToMshell(value)
		}
		return dict

	case string:
		return MShellString{o}
	case json.Number:
		return jsonNumber(o)
	case float64:
		return MShellFloat{o}
	case bool:
		if o {
			return MShellBool{true}
		} else {
			return MShellBool{false}
		}
	case nil:
		return MShellNull{}
	default:
		panic(fmt.Sprintf("Unknown JSON object type: %T", jsonObj))
		// There should be no other types in JSON, but if there are, we can handle them here
	}
}

// These 2 are courtesy of GPT-5.
// Don't make me regret this.

// StripVolumePrefix removes the Windows volume prefix from p (e.g. "C:",
// "\\server\\share", "\\\\?\\C:", "\\\\?\\UNC\\server\\share", "\\\\.\\COM1",
// "\\\\?\\Volume{GUID}") and returns the remainder. The result is guaranteed
// NOT to start with '\' or '/'.
//
// Examples (on Windows):
//
//	"C:\\foo\\bar"                         -> "foo\\bar"
//	"C:relative\\path"                     -> "relative\\path"
//	"\\\\server\\share\\dir\\file"         -> "dir\\file"
//	"\\\\?\\C:\\path\\to\\file"            -> "path\\to\\file"
//	"\\\\?\\UNC\\server\\share\\dir"       -> "dir"
//	"\\\\?\\Volume{GUID}\\Windows\\Temp"   -> "Windows\\Temp"
//	"\\\\.\\COM1"                          -> ""  (device path, no remainder)
// UUID generation per RFC 9562. The version-4 and version-7 bit layouts are
// fixed by the spec. For version 7 we also stash the sub-millisecond fraction
// of the clock into the rand_a field and bump it on collisions, so that UUIDs
// minted within the same millisecond still sort in creation order — a
// monotonicity technique popularized by github.com/google/uuid, implemented
// here from scratch to avoid taking on a dependency.

var (
	uuidMu     sync.Mutex
	uuidLastV7 int64 // previous (unixMilli<<12 | subMilliSeq), guards monotonicity
)

// randomUuidBytes returns 16 random bytes with the RFC 4122 variant bits set.
// Callers stamp in the version nibble for their specific UUID version.
func randomUuidBytes() ([16]byte, error) {
	var b [16]byte
	if _, err := crand.Read(b[:]); err != nil {
		return b, err
	}
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10xx
	return b, nil
}

// NewUuidV4 returns a random (version 4) UUID as a canonical hyphenated string.
func NewUuidV4() (string, error) {
	b, err := randomUuidBytes()
	if err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	return formatUuid(b), nil
}

// NewUuidV7 returns a time-ordered (version 7) UUID as a canonical hyphenated
// string: a 48-bit Unix-millisecond timestamp, then a 12-bit sub-millisecond
// sequence in rand_a for in-creation-order sorting, then random bits.
func NewUuidV7() (string, error) {
	b, err := randomUuidBytes()
	if err != nil {
		return "", err
	}
	milli, seq := nextUuidV7Time()
	b[0] = byte(milli >> 40)
	b[1] = byte(milli >> 32)
	b[2] = byte(milli >> 24)
	b[3] = byte(milli >> 16)
	b[4] = byte(milli >> 8)
	b[5] = byte(milli)
	b[6] = 0x70 | (byte(seq>>8) & 0x0f) // version 7 over the top of rand_a
	b[7] = byte(seq)
	return formatUuid(b), nil
}

// nextUuidV7Time returns the current Unix time in milliseconds plus a 12-bit
// sequence taken from the sub-millisecond fraction. The combined value
// (milli<<12 | seq) strictly increases across calls, so two version-7 UUIDs
// generated in the same millisecond never share a time-ordered prefix.
func nextUuidV7Time() (milli, seq int64) {
	const nanosPerMilli = 1_000_000

	uuidMu.Lock()
	defer uuidMu.Unlock()

	nanos := time.Now().UnixNano()
	milli = nanos / nanosPerMilli
	seq = (nanos % nanosPerMilli) >> 8 // 0..3905, fits in 12 bits
	combined := milli<<12 | seq
	if combined <= uuidLastV7 {
		combined = uuidLastV7 + 1
		milli = combined >> 12
		seq = combined & 0xfff
	}
	uuidLastV7 = combined
	return milli, seq
}

// formatUuid renders 16 bytes as the canonical lowercase 8-4-4-4-12 string.
func formatUuid(b [16]byte) string {
	const hexDigits = "0123456789abcdef"
	var out [36]byte
	i := 0
	for pos, n := range b {
		if pos == 4 || pos == 6 || pos == 8 || pos == 10 {
			out[i] = '-'
			i++
		}
		out[i] = hexDigits[n>>4]
		out[i+1] = hexDigits[n&0x0f]
		i += 2
	}
	return string(out[:])
}

func StripVolumePrefix(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	vol := filepath.VolumeName(p)
	rest := strings.TrimPrefix(p, vol)
	// Remove any leading separators so it doesn't begin with "\" or "/".
	rest = strings.TrimLeft(rest, `\/`)
	return rest
}

// DirNoVolume is a convenience wrapper that returns the directory of p
// with any Windows volume removed and no leading separator.
func DirNoVolume(p string) string {
	if runtime.GOOS != "windows" {
		return filepath.Dir(p)
	}
	dir := filepath.Dir(p)
	return StripVolumePrefix(dir)
}

func VersionSortCmp(s1 string, s2 string) int {
	i := 0
	j := 0

	for {
		if i >= len(s1) {
			if j >= len(s2) {
				return 0
			}
			return -1
		}
		if j >= len(s2) {
			return 1
		}

		iStart := i
		jStart := j

		char1 := s1[i]
		char2 := s2[j]
		i++
		j++
		isDigit1 := false
		isDigit2 := false

		if char1 >= '0' && char1 <= '9' {
			isDigit1 = true
		}

		if char2 >= '0' && char2 <= '9' {
			isDigit2 = true
		}

		if isDigit1 && !isDigit2 {
			return 1
		}

		if !isDigit1 && isDigit2 {
			return -1
		}

		if !isDigit1 && !isDigit2 {
			if char1 < char2 {
				return -1
			} else if char1 > char2 {
				return 1
			} else {
				continue
			}
		}

		// Both digits, read in all digits
		for i < len(s1) {
			if s1[i] >= '0' && s1[i] <= '9' {
				i++
			} else {
				break
			}
		}

		// Both digits, read in all digits
		for j < len(s2) {
			if s2[j] >= '0' && s2[j] <= '9' {
				j++
			} else {
				break
			}
		}

		// Get the integer representations
		num1, _ := strconv.Atoi(s1[iStart:i])
		num2, _ := strconv.Atoi(s2[jStart:j])

		if num1 < num2 {
			return -1
		} else if num1 > num2 {
			return 1
		} else if (i - iStart) > (j - jStart) { // Sort more leading zeros after
			return 1
		} else if (i - iStart) < (j - jStart) {
			return -1
		}
		// else continue because they are equal
	}
}

type LinkHeader struct {
	Uri    string
	Rel    string
	Params map[string]string
}

type zipPackItem struct {
	SourcePath   string
	ArchivePath  string
	ModeOverride *os.FileMode
	PreserveRoot bool
}

type zipEntryMetadata struct {
	Name             string
	CompressedSize   int
	UncompressedSize int
	Modified         time.Time
	IsDir            bool
	Mode             os.FileMode
}

type zipWriteOptions struct {
	overwrite           bool
	skipExisting        bool
	preservePermissions bool
	maxBytes            int64 // 0 = unlimited; total uncompressed bytes for the extraction
	sanitize            bool  // rewrite entry names so they are valid on every OS
}

// byteBudget bounds the total number of uncompressed bytes written during a
// single archive extraction, defending against decompression bombs. A limit of
// zero (or negative) means unlimited.
type byteBudget struct {
	limit int64
	used  int64
}

func newByteBudget(limit int64) *byteBudget {
	return &byteBudget{limit: limit}
}

// copy streams src to dst while enforcing the budget. When a limit is set it
// copies at most one byte past the remaining allowance so an overflow is
// detected deterministically, then reports which entry blew the budget.
func (b *byteBudget) copy(dst io.Writer, src io.Reader, entryName string) error {
	if b == nil || b.limit <= 0 {
		_, err := io.Copy(dst, src)
		return err
	}
	remaining := b.limit - b.used
	n, err := io.Copy(dst, io.LimitReader(src, remaining+1))
	b.used += n
	if err != nil {
		return err
	}
	if b.used > b.limit {
		return fmt.Errorf("extraction exceeded maxBytes limit of %d bytes at entry %s", b.limit, entryName)
	}
	return nil
}

// rejectNULInPath refuses an archive entry name or link target that contains
// an embedded NUL byte before it is used as a filesystem path. The OS would
// reject it too, but rejecting early keeps the failure clear and avoids
// relying on that behavior. (A crafted PAX path/linkpath record can carry a
// NUL that Go's archive/tar does not necessarily strip.)
func rejectNULInPath(fields ...string) error {
	for _, f := range fields {
		if strings.IndexByte(f, 0) >= 0 {
			return fmt.Errorf("Refusing entry with embedded NUL byte in path %q", f)
		}
	}
	return nil
}

// createExtractedFileInRoot is the os.Root-relative form of createExtractedFile:
// it opens rel (a root-relative path) with O_EXCL so an existing name is never
// written through, and for overwrite removes the existing name (via root, which
// cannot follow an escaping symlink) before an exclusive recreate. Returns
// (nil, nil) when skipExisting applies. display is only for error messages.
func createExtractedFileInRoot(root *os.Root, rel string, mode os.FileMode, options zipWriteOptions, display string) (*os.File, error) {
	flags := os.O_CREATE | os.O_WRONLY | os.O_EXCL
	f, err := root.OpenFile(rel, flags, mode)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, err
	}

	if options.skipExisting {
		return nil, nil
	}
	if !options.overwrite {
		return nil, fmt.Errorf("Destination %s already exists", display)
	}

	if err := root.Remove(rel); err != nil {
		return nil, fmt.Errorf("Error replacing %s: %w", display, err)
	}
	f, err = root.OpenFile(rel, flags, mode)
	if err != nil {
		return nil, err
	}
	return f, nil
}

type zipExtractOptions struct {
	zipWriteOptions
	stripComponents int
	pattern         string
}

type zipExtractEntryOptions struct {
	zipWriteOptions
	mkdirs bool
}

func zipDirectory(sourceDir, zipPath string, preserveRoot bool) error {
	info, err := os.Stat(sourceDir)
	if err != nil {
		return fmt.Errorf("Error stating %s: %w", sourceDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("zipDir expects a directory. %s is not a directory", sourceDir)
	}

	srcAbs, err := filepath.Abs(sourceDir)
	if err != nil {
		return fmt.Errorf("Error resolving %s: %w", sourceDir, err)
	}
	if err := ensureZipTargetNotInsideSource(srcAbs, zipPath); err != nil {
		return err
	}

	packItem := zipPackItem{
		SourcePath:   sourceDir,
		PreserveRoot: preserveRoot,
	}
	return buildZipFromEntries([]zipPackItem{packItem}, zipPath)
}

func ensureZipTargetNotInsideSource(sourceAbs string, zipPath string) error {
	zipAbs, err := filepath.Abs(zipPath)
	if err != nil {
		return fmt.Errorf("Error resolving destination %s: %w", zipPath, err)
	}
	sourceWithSep := ensureTrailingSeparator(sourceAbs)
	if zipAbs == sourceAbs || strings.HasPrefix(zipAbs, sourceWithSep) {
		return fmt.Errorf("Zip destination %s cannot be inside the source directory %s", zipPath, sourceAbs)
	}
	return nil
}

func buildZipFromEntries(items []zipPackItem, zipPath string) error {
	if len(items) == 0 {
		return fmt.Errorf("zipPack requires at least one entry")
	}

	if err := os.MkdirAll(filepath.Dir(zipPath), 0755); err != nil {
		return fmt.Errorf("Error creating parent directory for %s: %w", zipPath, err)
	}

	output, err := os.Create(zipPath)
	if err != nil {
		return fmt.Errorf("Error creating %s: %w", zipPath, err)
	}
	defer output.Close()

	zipWriter := zip.NewWriter(output)
	defer zipWriter.Close()

	zipAbs, err := filepath.Abs(zipPath)
	if err != nil {
		return fmt.Errorf("Error resolving %s: %w", zipPath, err)
	}

	for _, item := range items {
		info, err := os.Stat(item.SourcePath)
		if err != nil {
			return fmt.Errorf("Error stating %s: %w", item.SourcePath, err)
		}

		sourceAbs, err := filepath.Abs(item.SourcePath)
		if err != nil {
			return fmt.Errorf("Error resolving %s: %w", item.SourcePath, err)
		}
		sourceAbsWithSep := ensureTrailingSeparator(sourceAbs)
		if zipAbs == sourceAbs || strings.HasPrefix(zipAbs, sourceAbsWithSep) {
			return fmt.Errorf("Zip destination %s cannot be inside the source path %s", zipPath, sourceAbs)
		}

		if info.IsDir() {
			prefix := strings.Trim(item.ArchivePath, "/")
			if prefix == "" && item.PreserveRoot {
				prefix = filepath.Base(sourceAbs)
			}
			if err := addDirectoryToZip(zipWriter, item.SourcePath, prefix, item.ModeOverride); err != nil {
				return err
			}
			continue
		}

		name := item.ArchivePath
		if name == "" {
			name = filepath.Base(item.SourcePath)
		}
		name = strings.Trim(name, "/")
		if name == "" {
			return fmt.Errorf("zipPack entry for %s produced an empty archive path", item.SourcePath)
		}

		if err := addFileToZip(zipWriter, item.SourcePath, name, info, item.ModeOverride); err != nil {
			return err
		}
	}

	if err := zipWriter.Close(); err != nil {
		return fmt.Errorf("Error finalizing zip %s: %w", zipPath, err)
	}
	if err := output.Close(); err != nil {
		return fmt.Errorf("Error closing %s: %w", zipPath, err)
	}
	return nil
}

func addDirectoryToZip(zipWriter *zip.Writer, sourcePath, archivePrefix string, modeOverride *os.FileMode) error {
	cleanPrefix := strings.Trim(archivePrefix, "/")
	return filepath.WalkDir(sourcePath, func(pathStr string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		relPath, err := filepath.Rel(sourcePath, pathStr)
		if err != nil {
			return err
		}
		relPath = filepath.ToSlash(relPath)

		var entryName string
		if relPath == "." {
			entryName = cleanPrefix
		} else if cleanPrefix == "" {
			entryName = relPath
		} else {
			entryName = path.Join(cleanPrefix, relPath)
		}

		entryName = strings.Trim(entryName, "/")
		if entryName == "" {
			// We skip the implicit root when no prefix is requested.
			return nil
		}
		if info.IsDir() {
			entryName += "/"
		}

		return addFileToZip(zipWriter, pathStr, entryName, info, modeOverride)
	})
}

func addFileToZip(zipWriter *zip.Writer, sourcePath, entryName string, info os.FileInfo, modeOverride *os.FileMode) error {
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = path.Clean(strings.ReplaceAll(entryName, "\\", "/"))
	if info.IsDir() && !strings.HasSuffix(header.Name, "/") {
		header.Name += "/"
	}
	if modeOverride != nil {
		header.SetMode(*modeOverride)
	}
	if !info.IsDir() {
		header.Method = zip.Deflate
	}

	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return err
	}

	if info.IsDir() {
		return nil
	}

	file, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer file.Close()

	if _, err := io.Copy(writer, file); err != nil {
		return err
	}
	return nil
}

func safeSizeToInt(size uint64) (int, error) {
	if size > math.MaxInt {
		return 0, fmt.Errorf("Zip entry size %d exceeds supported range", size)
	}
	return int(size), nil
}

func collectZipMetadata(zipPath string) ([]zipEntryMetadata, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("Error opening %s: %w", zipPath, err)
	}
	defer reader.Close()

	entries := make([]zipEntryMetadata, 0, len(reader.File))
	for _, file := range reader.File {
		compressed, err := safeSizeToInt(file.CompressedSize64)
		if err != nil {
			return nil, err
		}
		uncompressed, err := safeSizeToInt(file.UncompressedSize64)
		if err != nil {
			return nil, err
		}
		info := file.FileInfo()
		entry := zipEntryMetadata{
			Name:             file.Name,
			CompressedSize:   compressed,
			UncompressedSize: uncompressed,
			Modified:         file.Modified,
			IsDir:            info.IsDir(),
			Mode:             info.Mode(),
		}
		entries = append(entries, entry)
	}

	return entries, nil
}

func parseZipExtractOptions(dict *MShellDict) (zipExtractOptions, error) {
	options := zipExtractOptions{
		zipWriteOptions: zipWriteOptions{
			overwrite:           false,
			skipExisting:        false,
			preservePermissions: true,
		},
		stripComponents: 0,
		pattern:         "",
	}

	if val, ok, err := boolOption(dict, "overwrite"); err != nil {
		return options, err
	} else if ok {
		options.overwrite = val
	}

	if val, ok, err := boolOption(dict, "skipExisting"); err != nil {
		return options, err
	} else if ok {
		options.skipExisting = val
	}

	if options.overwrite && options.skipExisting {
		return options, checkedErrorf("options 'overwrite' and 'skipExisting' are mutually exclusive")
	}

	if val, ok, err := boolOption(dict, "preservePermissions"); err != nil {
		return options, err
	} else if ok {
		options.preservePermissions = val
	}

	if val, ok, err := intOption(dict, "stripComponents"); err != nil {
		return options, err
	} else if ok {
		if val < 0 {
			return options, checkedErrorf("option 'stripComponents' must be >= 0")
		}
		options.stripComponents = val
	}

	if val, ok, err := stringOption(dict, "pattern"); err != nil {
		return options, err
	} else if ok {
		options.pattern = val
	}

	if err := parseMaxBytesOption(dict, &options.zipWriteOptions); err != nil {
		return options, err
	}

	if val, ok, err := boolOption(dict, "sanitize"); err != nil {
		return options, err
	} else if ok {
		options.sanitize = val
	}

	return options, nil
}

// parseMaxBytesOption reads the optional `maxBytes` cap (total uncompressed
// bytes for the extraction). 0 means unlimited; negative is rejected.
func parseMaxBytesOption(dict *MShellDict, opts *zipWriteOptions) error {
	if val, ok, err := intOption(dict, "maxBytes"); err != nil {
		return err
	} else if ok {
		if val < 0 {
			return checkedErrorf("option 'maxBytes' must be >= 0")
		}
		opts.maxBytes = int64(val)
	}
	return nil
}

func parseZipExtractEntryOptions(dict *MShellDict) (zipExtractEntryOptions, error) {
	options := zipExtractEntryOptions{
		zipWriteOptions: zipWriteOptions{
			overwrite:           false,
			skipExisting:        false,
			preservePermissions: true,
		},
		mkdirs: true,
	}

	if val, ok, err := boolOption(dict, "overwrite"); err != nil {
		return options, err
	} else if ok {
		options.overwrite = val
	}

	if val, ok, err := boolOption(dict, "skipExisting"); err != nil {
		return options, err
	} else if ok {
		options.skipExisting = val
	}

	if options.overwrite && options.skipExisting {
		return options, checkedErrorf("options 'overwrite' and 'skipExisting' are mutually exclusive")
	}

	if val, ok, err := boolOption(dict, "preservePermissions"); err != nil {
		return options, err
	} else if ok {
		options.preservePermissions = val
	}

	if val, ok, err := boolOption(dict, "mkdirs"); err != nil {
		return options, err
	} else if ok {
		options.mkdirs = val
	}

	if err := parseMaxBytesOption(dict, &options.zipWriteOptions); err != nil {
		return options, err
	}

	if val, ok, err := boolOption(dict, "sanitize"); err != nil {
		return options, err
	} else if ok {
		options.sanitize = val
	}

	return options, nil
}

// parseTarDestination interprets the destination argument of the tar write
// builtins. A plain string/path infers gzip compression from the extension
// (isGzipTarget); a dict form {path, compress?} makes the choice explicit,
// overriding the extension in either direction.
func parseTarDestination(obj MShellObject) (string, bool, error) {
	if dict, ok := obj.(*MShellDict); ok {
		pathObj, ok := dict.Items["path"]
		if !ok {
			return "", false, fmt.Errorf("destination dict is missing required 'path'")
		}
		tarPath, err := pathObj.CastString()
		if err != nil {
			return "", false, fmt.Errorf("destination 'path' must be a string or path, found %s", pathObj.TypeName())
		}
		compress := isGzipTarget(tarPath)
		if val, ok, err := boolOption(dict, "compress"); err != nil {
			return "", false, err
		} else if ok {
			compress = val
		}
		return tarPath, compress, nil
	}

	tarPath, err := obj.CastString()
	if err != nil {
		return "", false, fmt.Errorf("Cannot tar into a %s", obj.TypeName())
	}
	return tarPath, isGzipTarget(tarPath), nil
}

func boolOption(dict *MShellDict, key string) (bool, bool, error) {
	item, ok := dict.Items[key]
	if !ok {
		return false, false, nil
	}
	boolVal, ok := item.(MShellBool)
	if !ok {
		return false, true, fmt.Errorf("Option '%s' must be a bool, found %s", key, item.TypeName())
	}
	return boolVal.Value, true, nil
}

func intOption(dict *MShellDict, key string) (int, bool, error) {
	item, ok := dict.Items[key]
	if !ok {
		return 0, false, nil
	}
	intVal, ok := item.(MShellInt)
	if !ok {
		return 0, true, fmt.Errorf("Option '%s' must be an int, found %s", key, item.TypeName())
	}
	return intVal.Value, true, nil
}

func stringOption(dict *MShellDict, key string) (string, bool, error) {
	item, ok := dict.Items[key]
	if !ok {
		return "", false, nil
	}
	val, err := item.CastString()
	if err != nil {
		return "", true, fmt.Errorf("Option '%s' must be a string/path, found %s", key, item.TypeName())
	}
	return val, true, nil
}

func extractZipArchive(zipPath, destDir string, options zipExtractOptions) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("Error opening %s: %w", zipPath, err)
	}
	defer reader.Close()

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return fmt.Errorf("Error resolving destination %s: %w", destDir, err)
	}

	if err := os.MkdirAll(absDest, 0755); err != nil {
		return fmt.Errorf("Error creating destination %s: %w", absDest, err)
	}
	root, err := os.OpenRoot(absDest)
	if err != nil {
		return fmt.Errorf("Error opening destination %s: %w", absDest, err)
	}
	defer root.Close()
	baseWithSep := ensureTrailingSeparator(absDest)
	budget := newByteBudget(options.maxBytes)

	// The zip directory lists every entry up front, so the output names are all
	// worked out, and two entries sanitized to the same name are reported,
	// before anything is written.
	var names *sanitizedNames
	if options.sanitize {
		names = newSanitizedNames()
	}
	planned := make([]zipPlannedEntry, 0, len(reader.File))

	for _, file := range reader.File {
		if file.FileInfo().Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Refusing to extract symlink %s", file.Name)
		}

		entryName := normalizeZipEntryName(file.Name)
		if entryName == "" {
			continue
		}

		if options.pattern != "" {
			match, err := path.Match(options.pattern, entryName)
			if err != nil {
				return fmt.Errorf("Invalid zipExtract pattern '%s': %w", options.pattern, err)
			}
			if !match {
				continue
			}
		}

		stripped, err := stripZipComponents(entryName, options.stripComponents, file.FileInfo().IsDir())
		if err != nil {
			return err
		}
		if stripped == "" {
			continue
		}

		outName, err := extractionName(stripped, names)
		if err != nil {
			return err
		}

		// Lexical containment as a cheap first layer; os.Root is authoritative.
		target := filepath.Clean(filepath.Join(absDest, filepath.FromSlash(outName)))
		if err := ensureWithinBase(target, absDest, baseWithSep); err != nil {
			return err
		}
		planned = append(planned, zipPlannedEntry{file: file, outName: outName})
	}

	for _, entry := range planned {
		if err := writeZipEntryToRoot(root, absDest, entry.file, entry.outName, options.zipWriteOptions, budget); err != nil {
			return err
		}
	}

	return nil
}

// zipPlannedEntry is a zip entry together with the destination-relative
// forward-slash name it will be written under.
type zipPlannedEntry struct {
	file    *zip.File
	outName string
}

func extractZipEntry(zipPath, entryPath, destPath string, options zipExtractEntryOptions) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("Error opening %s: %w", zipPath, err)
	}
	defer reader.Close()

	targetName := normalizeZipEntryName(entryPath)
	if targetName == "" {
		return fmt.Errorf("Entry path %s resolves to an empty name", entryPath)
	}

	var fileEntry *zip.File
	dirExists := false

	for _, file := range reader.File {
		name := normalizeZipEntryName(file.Name)
		if name != targetName {
			continue
		}

		if file.FileInfo().IsDir() {
			dirExists = true
			break
		}
		fileEntry = file
		break
	}

	if dirExists {
		return extractZipDirectoryEntries(reader.File, targetName, destPath, options)
	}

	if fileEntry != nil {
		return extractZipFileEntry(fileEntry, destPath, options)
	}

	prefix := targetName + "/"
	for _, file := range reader.File {
		name := normalizeZipEntryName(file.Name)
		if strings.HasPrefix(name, prefix) {
			dirExists = true
			break
		}
	}

	if dirExists {
		return extractZipDirectoryEntries(reader.File, targetName, destPath, options)
	}

	return fmt.Errorf("Entry '%s' not found in %s", entryPath, zipPath)
}

func extractZipDirectoryEntries(files []*zip.File, targetName, destPath string, options zipExtractEntryOptions) error {
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return fmt.Errorf("Error resolving destination %s: %w", destPath, err)
	}

	if options.mkdirs {
		if err := os.MkdirAll(absDest, 0755); err != nil {
			return fmt.Errorf("Error creating destination %s: %w", absDest, err)
		}
	} else {
		info, err := os.Stat(absDest)
		if err != nil {
			return fmt.Errorf("Destination %s does not exist", absDest)
		}
		if !info.IsDir() {
			return fmt.Errorf("Destination %s is not a directory", absDest)
		}
	}

	root, err := os.OpenRoot(absDest)
	if err != nil {
		return fmt.Errorf("Error opening destination %s: %w", absDest, err)
	}
	defer root.Close()
	baseWithSep := ensureTrailingSeparator(absDest)
	prefix := targetName + "/"
	budget := newByteBudget(options.maxBytes)

	var names *sanitizedNames
	if options.sanitize {
		names = newSanitizedNames()
	}
	planned := make([]zipPlannedEntry, 0, len(files))

	for _, file := range files {
		if file.FileInfo().Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Refusing to extract symlink %s", file.Name)
		}

		name := normalizeZipEntryName(file.Name)
		if name == targetName && file.FileInfo().IsDir() {
			continue
		}
		if !strings.HasPrefix(name, prefix) {
			continue
		}

		relative := strings.TrimPrefix(name, prefix)
		if relative == "" {
			continue
		}

		outName, err := extractionName(relative, names)
		if err != nil {
			return err
		}

		target := filepath.Clean(filepath.Join(absDest, filepath.FromSlash(outName)))
		if err := ensureWithinBase(target, absDest, baseWithSep); err != nil {
			return err
		}
		planned = append(planned, zipPlannedEntry{file: file, outName: outName})
	}

	for _, entry := range planned {
		if err := writeZipEntryToRoot(root, absDest, entry.file, entry.outName, options.zipWriteOptions, budget); err != nil {
			return err
		}
	}

	return nil
}

func extractZipFileEntry(file *zip.File, destPath string, options zipExtractEntryOptions) error {
	if file.FileInfo().Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Refusing to extract symlink %s", file.Name)
	}

	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return fmt.Errorf("Error resolving destination %s: %w", destPath, err)
	}

	parent := filepath.Dir(absDest)
	if options.mkdirs {
		if err := os.MkdirAll(parent, 0755); err != nil {
			return fmt.Errorf("Error creating parent directory %s: %w", parent, err)
		}
	} else {
		if _, err := os.Stat(parent); err != nil {
			return fmt.Errorf("Parent directory %s does not exist", parent)
		}
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		return fmt.Errorf("Error opening destination %s: %w", parent, err)
	}
	defer root.Close()

	return writeZipEntryToRoot(root, parent, file, filepath.Base(absDest), options.zipWriteOptions, newByteBudget(options.maxBytes))
}

// writeZipEntryToRoot writes a zip entry (directory or regular file — zip
// symlinks are refused by the callers) at the root-relative path relSlash. All
// filesystem operations go through root, so the write cannot escape the
// destination. base is used only for error-message paths.
func writeZipEntryToRoot(root *os.Root, base string, file *zip.File, relSlash string, options zipWriteOptions, budget *byteBudget) error {
	if err := rejectNULInPath(file.Name); err != nil {
		return err
	}
	rel := filepath.FromSlash(relSlash)
	display := filepath.Join(base, rel)
	info := file.FileInfo()

	if info.IsDir() {
		if err := root.MkdirAll(rel, 0755); err != nil {
			return fmt.Errorf("Error creating directory %s: %w", display, err)
		}
		if options.preservePermissions {
			if err := root.Chmod(rel, info.Mode().Perm()); err != nil && !errors.Is(err, os.ErrPermission) {
				return fmt.Errorf("Error setting permissions on %s: %w", display, err)
			}
		}
		return nil
	}

	if err := mkdirAllParent(root, relSlash, display); err != nil {
		return err
	}

	outFile, err := createExtractedFileInRoot(root, rel, info.Mode().Perm(), options, display)
	if err != nil {
		return err
	}
	if outFile == nil {
		return nil // skipExisting: the destination already exists
	}
	defer outFile.Close()

	reader, err := file.Open()
	if err != nil {
		return err
	}
	defer reader.Close()

	if err := budget.copy(outFile, reader, file.Name); err != nil {
		return err
	}

	if options.preservePermissions {
		// Chmod via the open descriptor, not the path.
		if err := outFile.Chmod(info.Mode()); err != nil && !errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("Error setting permissions on %s: %w", display, err)
		}
	}
	return nil
}

func readZipEntry(zipPath, entryPath string) ([]byte, bool, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, false, fmt.Errorf("Error opening %s: %w", zipPath, err)
	}
	defer reader.Close()

	target := normalizeZipEntryName(entryPath)
	if target == "" {
		return nil, false, fmt.Errorf("Entry path %s resolves to an empty name", entryPath)
	}

	for _, file := range reader.File {
		name := normalizeZipEntryName(file.Name)
		if name != target {
			continue
		}

		if file.FileInfo().IsDir() {
			return nil, false, fmt.Errorf("zipRead cannot read directory entries (%s)", entryPath)
		}

		rc, err := file.Open()
		if err != nil {
			return nil, false, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, false, err
		}
		return data, true, nil
	}

	return nil, false, nil
}

func normalizeZipEntryName(name string) string {
	cleaned := strings.ReplaceAll(name, "\\", "/")
	for strings.HasPrefix(cleaned, "./") {
		cleaned = strings.TrimPrefix(cleaned, "./")
	}
	cleaned = path.Clean(cleaned)
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func stripZipComponents(name string, components int, isDir bool) (string, error) {
	if components == 0 || name == "" {
		return name, nil
	}

	parts := strings.Split(name, "/")
	if len(parts) <= components {
		if isDir {
			return "", nil
		}
		return "", fmt.Errorf("Cannot strip %d components from entry %s", components, name)
	}
	return strings.Join(parts[components:], "/"), nil
}

// The `sanitize` option of the zip/tar extract builtins rewrites entry names
// so that they are valid on every operating system. The rules are the Windows
// ones, since they are the strictest, and they are applied on every OS so the
// same archive always extracts to the same names.

// windowsReservedNames are the device names Windows refuses as a file name,
// with or without an extension ("NUL", "nul.txt").
var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {}, "CONIN$": {}, "CONOUT$": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"COM¹": {}, "COM²": {}, "COM³": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	"LPT¹": {}, "LPT²": {}, "LPT³": {},
}

func isWindowsInvalidNameByte(c byte) bool {
	if c < 0x20 {
		return true
	}
	switch c {
	case '<', '>', ':', '"', '|', '?', '*', '\\':
		return true
	}
	return false
}

// sanitizeNameComponent rewrites one path component (no slashes):
//   - `< > : " | ? * \` and control characters each become `_`
//   - each byte that is not part of valid UTF-8 becomes `_`
//   - each trailing dot or space becomes `_`
//   - a reserved device name gets a `_` prefix
//
// "." and ".." are returned unchanged, so an entry that tries to leave the
// destination is still rejected by the caller rather than renamed into it.
func sanitizeNameComponent(component string) string {
	if component == "" || component == "." || component == ".." {
		return component
	}

	end := len(component)
	for end > 0 && (component[end-1] == '.' || component[end-1] == ' ') {
		end--
	}

	needsRewrite := end != len(component) || !utf8.ValidString(component)
	if !needsRewrite {
		for i := 0; i < len(component); i++ {
			if isWindowsInvalidNameByte(component[i]) {
				needsRewrite = true
				break
			}
		}
	}

	result := component
	if needsRewrite {
		buf := []byte(component)
		for i := 0; i < len(buf); {
			// A byte that does not start a valid UTF-8 character decodes as
			// RuneError with size 1. (A real U+FFFD in the name has size 3.)
			r, size := utf8.DecodeRune(buf[i:])
			if i >= end || isWindowsInvalidNameByte(buf[i]) || (r == utf8.RuneError && size == 1) {
				buf[i] = '_'
			}
			i += size
		}
		result = string(buf)
	}

	stem := result
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	stem = strings.TrimRight(stem, " ")
	if _, reserved := windowsReservedNames[strings.ToUpper(stem)]; reserved {
		result = "_" + result
	}
	return result
}

// sanitizeSlashPath applies sanitizeNameComponent to every component of a
// forward-slash path. The number of components never changes.
func sanitizeSlashPath(slashPath string) string {
	if !strings.Contains(slashPath, "/") {
		return sanitizeNameComponent(slashPath)
	}
	parts := strings.Split(slashPath, "/")
	for i, part := range parts {
		parts[i] = sanitizeNameComponent(part)
	}
	return strings.Join(parts, "/")
}

// sanitizedNames records, for one extraction, which archive name each output
// name came from, so that two different archive names that end up as the same
// output name are reported instead of one silently replacing the other.
// Output names are compared ignoring case, because Windows and the default
// macOS filesystem treat names that differ only by case as the same file.
type sanitizedNames struct {
	// lower-cased output path (file or directory) -> archive path it came from
	sources map[string]string
}

func newSanitizedNames() *sanitizedNames {
	return &sanitizedNames{sources: make(map[string]string)}
}

// add sanitizes the entry's forward-slash path and returns the result. It
// fails when the path, or any of its parent directories, ends up with the same
// output name as a different path seen earlier in this extraction.
func (n *sanitizedNames) add(original string) (string, error) {
	sanitized := sanitizeSlashPath(original)
	lowered := strings.ToLower(sanitized)

	// Sanitizing keeps the number of slashes, so the i-th slash of each string
	// ends the same component.
	originalEnd, loweredEnd := 0, 0
	for {
		originalSlash := strings.IndexByte(original[originalEnd:], '/')
		loweredSlash := strings.IndexByte(lowered[loweredEnd:], '/')
		last := originalSlash < 0 || loweredSlash < 0
		if last {
			originalEnd, loweredEnd = len(original), len(lowered)
		} else {
			originalEnd += originalSlash
			loweredEnd += loweredSlash
		}

		key := lowered[:loweredEnd]
		source := original[:originalEnd]
		if previous, ok := n.sources[key]; !ok {
			n.sources[key] = source
		} else if previous != source {
			return "", fmt.Errorf("Archive entries '%s' and '%s' would both be extracted to '%s' with the 'sanitize' option (names are compared ignoring case)",
				previous, source, sanitizeSlashPath(source))
		}

		if last {
			return sanitized, nil
		}
		originalEnd++
		loweredEnd++
	}
}

// extractionName returns the name an entry is written under, relative to the
// destination. Without the sanitize option that is the archive name itself and
// names may be nil.
func extractionName(relSlash string, names *sanitizedNames) (string, error) {
	if names == nil {
		return relSlash, nil
	}
	return names.add(relSlash)
}

func ensureWithinBase(candidate, base, baseWithSep string) error {
	candidate = filepath.Clean(candidate)
	if candidate == base {
		return nil
	}
	if !strings.HasPrefix(candidate, baseWithSep) {
		return fmt.Errorf("Refusing to write outside destination directory %s (attempted %s)", base, candidate)
	}
	return nil
}

func ensureTrailingSeparator(path string) string {
	if strings.HasSuffix(path, string(os.PathSeparator)) {
		return path
	}
	return path + string(os.PathSeparator)
}

func EatLinkHeaderWhitespace(linkHeader string, i int) int {
	for i < len(linkHeader) {
		if unicode.IsSpace(rune(linkHeader[i])) {
			i++
		} else {
			break
		}
	}
	return i
}

// https://datatracker.ietf.org/doc/html/rfc8288

// Link       = #link-value
// link-value = "<" URI-Reference ">" *( OWS ";" OWS link-param )
// link-param = token BWS [ "=" BWS ( token / quoted-string ) ]

// https://datatracker.ietf.org/doc/html/rfc7230

// token          = 1*tchar

// tchar          = "!" / "#" / "$" / "%" / "&" / "'" / "*"
// 					 / "+" / "-" / "." / "^" / "_" / "`" / "|" / "~"
// 					/ DIGIT / ALPHA
// 					; any VCHAR, except delimiters

// quoted-string  = DQUOTE *( qdtext / quoted-pair ) DQUOTE
// qdtext         = HTAB / SP / %x21 / %x23-5B / %x5D-7E / obs-text
// obs-text       = %x80-FF
// quoted-pair    = "\" ( HTAB / SP / VCHAR / obs-text )

func IsTChar(char rune) bool {
	return unicode.IsLetter(char) || unicode.IsDigit(char) || char == '!' || char == '#' || char == '$' || char == '%' ||
		char == '&' || char == '\'' || char == '*' || char == '+' || char == '-' ||
		char == '.' || char == '^' || char == '_' || char == '`' || char == '|' ||
		char == '~'
}

func ParseLinkHeaders(linkHeader string) ([]LinkHeader, error) {
	var headers []LinkHeader
	i := 0

	for {
		i = EatLinkHeaderWhitespace(linkHeader, i)
		if i >= len(linkHeader) {
			break
		}

		header, nextIndex, err := ParseLinkHeader(linkHeader, i)
		if err != nil {
			return nil, fmt.Errorf("Error parsing link header at position %d: %s", i, err.Error())
		}
		headers = append(headers, header)
		i = nextIndex

		i = EatLinkHeaderWhitespace(linkHeader, i)
		if i >= len(linkHeader) {
			break
		}

		if linkHeader[i] != ',' {
			return nil, fmt.Errorf("Expected ',' after link header at position %d, found '%c'", i, linkHeader[i])
		}
		i++
	}

	if len(headers) == 0 {
		return nil, fmt.Errorf("Empty link header")
	}

	return headers, nil
}

func ParseLinkHeader(linkHeader string, i int) (LinkHeader, int, error) {
	i = EatLinkHeaderWhitespace(linkHeader, i)
	if i >= len(linkHeader) {
		return LinkHeader{}, i, fmt.Errorf("Empty link header")
	}

	if linkHeader[i] != '<' {
		return LinkHeader{}, i, fmt.Errorf("Link header does not start with '<': %s", linkHeader)
	}
	i++

	uriStart := i
	for i < len(linkHeader) && linkHeader[i] != '>' {
		i++
	}
	if i >= len(linkHeader) {
		return LinkHeader{}, i, fmt.Errorf("Empty link header")
	}
	uri := linkHeader[uriStart:i]
	i++ // Skip '>'

	params := make(map[string]string)
	rel := ""

	for {
		i = EatLinkHeaderWhitespace(linkHeader, i)
		if i >= len(linkHeader) || linkHeader[i] == ',' {
			if len(rel) == 0 {
				return LinkHeader{}, i, fmt.Errorf("Link header does not have a 'rel' parameter: %s", linkHeader)
			}
			return LinkHeader{Uri: uri, Rel: rel, Params: params}, i, nil
		}

		if linkHeader[i] != ';' {
			return LinkHeader{}, i, fmt.Errorf("Expected ';' before link parameter at position %d: %s", i, linkHeader)
		}
		i++

		paramName, paramValue, nextIndex, err := ParseLinkParam(linkHeader, i)
		if err != nil {
			return LinkHeader{}, i, fmt.Errorf("Error parsing link parameter: %s", err.Error())
		}
		i = nextIndex

		if paramName == "" {
			return LinkHeader{}, i, fmt.Errorf("Empty link parameter name")
		}

		if paramValue == "" {
			return LinkHeader{}, i, fmt.Errorf("Empty link parameter value")
		}

		if paramName == "rel" {
			rel = paramValue
		} else {
			params[paramName] = paramValue
		}
	}
}

func ParseLinkParam(linkHeader string, i int) (string, string, int, error) {
	i = EatLinkHeaderWhitespace(linkHeader, i)
	if i >= len(linkHeader) {
		return "", "", i, fmt.Errorf("Empty link parameter")
	}

	paramStart := i
	for i < len(linkHeader) && IsTChar(rune(linkHeader[i])) {
		i++
	}

	if paramStart == i {
		return "", "", i, fmt.Errorf("Empty link parameter name")
	}

	paramName := linkHeader[paramStart:i]

	i = EatLinkHeaderWhitespace(linkHeader, i)
	if i >= len(linkHeader) || linkHeader[i] != '=' {
		return "", "", i, fmt.Errorf("Link parameter '%s' does not have a value", paramName)
	}
	i++

	i = EatLinkHeaderWhitespace(linkHeader, i)
	if i >= len(linkHeader) {
		return "", "", i, fmt.Errorf("Link parameter '%s' does not have a value, expected value after '='", paramName)
	}

	var paramValue strings.Builder

	if linkHeader[i] == '"' {
		i++
		for {
			if i >= len(linkHeader) {
				return "", "", i, fmt.Errorf("Unfinished quoted string for link parameter '%s'", paramName)
			}

			c := linkHeader[i]
			i++

			if c == '"' {
				break
			}

			if c == '\\' {
				if i >= len(linkHeader) {
					return "", "", i, fmt.Errorf("Unfinished escape sequence in quoted string for link parameter '%s'", paramName)
				}
				paramValue.WriteByte(linkHeader[i])
				i++
				continue
			}

			paramValue.WriteByte(c)
		}
	} else {
		valueStart := i
		for i < len(linkHeader) && IsTChar(rune(linkHeader[i])) {
			i++
		}
		if valueStart == i {
			return "", "", i, fmt.Errorf("Link parameter '%s' does not have a value, expected value after '='", paramName)
		}
		paramValue.WriteString(linkHeader[valueStart:i])
	}

	i = EatLinkHeaderWhitespace(linkHeader, i)
	return paramName, paramValue.String(), i, nil
}

// optimizeColumnStorage attempts to convert a generic column to a typed column
// for better performance when all values are of the same type.
func optimizeColumnStorage(col *GridColumn) {
	if col.ColType != COL_GENERIC || len(col.GenericData) == 0 {
		return
	}

	// Check if all values are of the same type
	allInts := true
	allFloats := true
	allStrings := true
	allDateTimes := true

	for _, val := range col.GenericData {
		if val == nil {
			continue // Skip nil values (None)
		}

		switch val.(type) {
		case MShellInt:
			allStrings = false
			allDateTimes = false
		case MShellFloat:
			allInts = false
			allStrings = false
			allDateTimes = false
		case MShellString:
			allInts = false
			allFloats = false
			allDateTimes = false
		case *MShellDateTime:
			allInts = false
			allFloats = false
			allStrings = false
		default:
			// Mixed type, keep as generic
			return
		}
	}

	numRows := len(col.GenericData)

	// Convert to typed storage
	if allInts {
		col.IntData = make([]int64, numRows)
		for i, val := range col.GenericData {
			if val == nil {
				col.IntData[i] = 0 // Default for None
			} else if intVal, ok := val.(MShellInt); ok {
				col.IntData[i] = int64(intVal.Value)
			}
		}
		col.ColType = COL_INT
		col.GenericData = nil
	} else if allFloats {
		col.FloatData = make([]float64, numRows)
		for i, val := range col.GenericData {
			if val == nil {
				col.FloatData[i] = 0.0 // Default for None
			} else if floatVal, ok := val.(MShellFloat); ok {
				col.FloatData[i] = floatVal.Value
			} else if intVal, ok := val.(MShellInt); ok {
				// Promote int to float
				col.FloatData[i] = float64(intVal.Value)
			}
		}
		col.ColType = COL_FLOAT
		col.GenericData = nil
	} else if allStrings {
		if !dictEncodeStringColumn(col) {
			col.StringData = make([]string, numRows)
			for i, val := range col.GenericData {
				if val == nil {
					col.StringData[i] = "" // Default for None
				} else if strVal, ok := val.(MShellString); ok {
					col.StringData[i] = strVal.Content
				}
			}
			col.ColType = COL_STRING
		}
		col.GenericData = nil
	} else if allDateTimes {
		col.DateTimeData = make([]time.Time, numRows)
		for i, val := range col.GenericData {
			if val == nil {
				col.DateTimeData[i] = time.Time{} // Default for None
			} else if dtVal, ok := val.(*MShellDateTime); ok {
				col.DateTimeData[i] = dtVal.Time
			}
		}
		col.ColType = COL_DATETIME
		col.GenericData = nil
	}
	// If none of the above, keep as generic
}

// dictEncodeStringColumn converts a generic column of strings to COL_DICT_STRING.
// Repeated strings are stored once, and grouping on the column works on integer codes.
// It gives up and returns false, leaving col unchanged, when most values are distinct,
// since a dictionary then costs more than it saves. The limit is against the total
// row count, so it gives up as soon as the outcome is certain, whatever the row order.
func dictEncodeStringColumn(col *GridColumn) bool {
	maxDistinct := max(len(col.GenericData)/2, 1024)
	codes := make([]int32, len(col.GenericData))
	interner := newStringInterner()
	values := make([]string, 0)
	for i, val := range col.GenericData {
		s := "" // Default for None
		if strVal, ok := val.(MShellString); ok {
			s = strVal.Content
		}
		code, added := interner.intern(s)
		if added {
			if len(values) >= maxDistinct {
				return false
			}
			values = append(values, s)
		}
		codes[i] = code
	}
	col.DictCodes = codes
	col.DictValues = values
	col.ColType = COL_DICT_STRING
	return true
}

// evalTildeToken pushes ~ or ~/rest with the home directory expanded.
func (state *EvalState) evalTildeToken(t *Token, stack *MShellStack) EvalResult {
	// Only do tilde expansion
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return state.CheckedFailure(fmt.Sprintf("%d:%d: Error expanding ~: %s\n", t.Line, t.Column, err.Error()))
	}

	var tildeExpanded string
	if t.Lexeme == "~" {
		tildeExpanded = homeDir
	} else {
		tildeExpanded = filepath.Join(homeDir, t.Lexeme[2:])
	}

	stack.Push(MShellString{tildeExpanded})
	return SimpleSuccess()
}

// evaluateBuiltinToken evaluates a token that is not a call to a
// definition. Callers must have already checked for a definition.
func (state *EvalState) evaluateBuiltinToken(t Token, stack *MShellStack, context ExecuteContext, definitions []MShellDefinition) EvalResult {
			if t.Type == EOF {
				return SimpleSuccess()
			} else if t.Type == LITERAL {
				switch t.Lexeme {
				case "stack":
					// Print current stack
					fmt.Fprint(os.Stderr, stack.String())
				case "binPaths":
					stack.Push(context.Pbm.DebugList())

				case "defs":
					// Print out available definitions
					fmt.Fprint(os.Stderr, "Available definitions:\n")
					for _, definition := range definitions {
						fmt.Fprintf(os.Stderr, "%s\n", definition.Name)
					}
				case "completionDefs":
					dict := &MShellDict{Items: make(map[string]MShellObject)}
					for name, defs := range state.CompletionDefinitions {
						quotations := make([]MShellObject, len(defs))
						for i, def := range defs {
							// The quote calls the definition by name, so the body
							// runs in its own scope and `return` leaves only it.
							call := def.NameToken
							call.Type, call.Lexeme = LITERAL, def.Name
							quotations[i] = &MShellQuotation{Tokens: []MShellParseItem{&call}, StdinBehavior: STDIN_NONE, Variables: make(map[string]MShellObject)}
						}
						dict.Items[name] = &MShellList{Items: quotations}
					}
					stack.Push(dict)
				case "env":
					// Print a list of all environment variables, sorted by key
					envVars := os.Environ()
					slices.Sort(envVars)

					for _, envVar := range envVars {
						fmt.Fprintf(os.Stderr, "%s\n", envVar)
					}
				case "envInspect":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'envInspect' operation on an empty stack.\n", t.Line, t.Column))
					}

					name, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as an environment variable name.\n", t.Line, t.Column, obj.TypeName()))
					}

					events := state.EnvironmentHistory().Inspect(name)
					result := NewList(len(events))
					for i, event := range events {
						result.Items[i] = &MShellDict{Items: map[string]MShellObject{
							"dt":      &MShellDateTime{Time: event.DateTime, OriginalString: event.DateTime.Format("2006-01-02T15:04:05")},
							"kind":    MShellString{Content: event.Kind},
							"source":  MShellString{Content: event.Source},
							"changed": MShellBool{Value: event.Changed},
						}}
					}
					stack.Push(result)
				case "getEnv":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'getEnv' operation on an empty stack.\n", t.Line, t.Column))
					}

					name, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as an environment variable name.\n", t.Line, t.Column, obj.TypeName()))
					}

					value, found := os.LookupEnv(name)
					if found {
						stack.Push(&Maybe{obj: MShellString{Content: value}})
					} else {
						stack.Push(&Maybe{obj: nil})
					}
				case "dup":
					top, err := stack.Peek()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot duplicate an empty stack.\n", t.Line, t.Column))
					}
					stack.Push(top)
				case "over":
					stackLen := len(*stack)
					if stackLen < 2 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'over' operation on a stack with less than two items.\n", t.Line, t.Column))
					}

					obj := (*stack)[stackLen-2]
					stack.Push(obj)
				case "swap":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					stack.Push(obj1)
					stack.Push(obj2)
				case "drop":
					_, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot drop an empty stack.\n", t.Line, t.Column))
					}
				case "rot":
					// Check that there are at least 3 items on the stack
					stackLen := len(*stack)
					if stackLen < 3 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'rot' operation on a stack with less than three items.\n", t.Line, t.Column))
					}
					top, _ := stack.Pop()
					second, _ := stack.Pop()
					third, _ := stack.Pop()
					stack.Push(second)
					stack.Push(top)
					stack.Push(third)
				case "-rot":
					// Check that there are at least 3 items on the stack
					if len(*stack) < 3 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '-rot' operation on a stack with less than three items.\n", t.Line, t.Column))
					}
					top, _ := stack.Pop()
					second, _ := stack.Pop()
					third, _ := stack.Pop()
					stack.Push(top)
					stack.Push(third)
					stack.Push(second)
				case "nip":
					if len(*stack) < 2 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'nip' operation on a stack with less than two items.\n", t.Line, t.Column))
					}
					top, _ := stack.Pop()
					_, _ = stack.Pop()
					stack.Push(top)
				case "glob":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'glob' operation on an empty stack.\n", t.Line, t.Column))
					}

					globStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot glob a %s (%s).\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					files, err := filepath.Glob(globStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Malformed glob pattern: %s\n", t.Line, t.Column, err.Error()))
					}

					newList := NewList(len(files))
					for i, file := range files {
						newList.Items[i] = MShellPath{file}
					}

					stack.Push(newList)
				case "stdin":
					// Dump all of current stdin onto the stack as a string.
					// The read is capped by MSH_READ_LIMIT (default 100 MiB) so a
					// huge or nonterminating input fails instead of exhausting memory.
					var reader io.Reader
					if context.StandardInput == nil {
						reader = os.Stdin
					} else {
						reader = context.StandardInput
					}
					limit, err := readLimit()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot read stdin: %s\n", t.Line, t.Column, err.Error()))
					}
					data, err := readAllBounded(reader, limit)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading from stdin: %s\n", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{string(data)})
				case "stdinIsTerminal":
					stack.Push(MShellBool{streamIsTerminal(context.StandardInput, os.Stdin)})
				case "stdoutIsTerminal":
					stack.Push(MShellBool{streamIsTerminal(context.StandardOutput, os.Stdout)})
				case "stderrIsTerminal":
					stack.Push(MShellBool{streamIsTerminal(context.StandardError, os.Stderr)})
				case "prompt":
					obj1, err := stack.Pop1(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					promptText, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Prompt input expected to be a string, received a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					line, err := readPromptFromTTY(promptText)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading from TTY prompt: %s\n", t.Line, t.Column, err.Error()))
					}

					stack.Push(MShellString{line})
				case "append":
						obj1, err := stack.Pop()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'append' operation on an empty stack.\n", t.Line, t.Column))
						}

					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'append' operation on a stack with only one item.\n", t.Line, t.Column))
					}

					// Can do append with list and object in either order. If two lists, append obj1 into obj2
					switch obj1Typed := obj1.(type) {
					case *MShellList:
						switch obj2Typed := obj2.(type) {
						case *MShellList:
							obj2Typed.Items = append(obj2Typed.Items, obj1)
							stack.Push(obj2Typed)
						default:
							obj1Typed.Items = append(obj1Typed.Items, obj2)
							stack.Push(obj1Typed)
						}
					default:
						switch obj2Typed := obj2.(type) {
						case *MShellList:
							obj2Typed.Items = append(obj2Typed.Items, obj1)
							stack.Push(obj2Typed)
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot append a %s to a %s.\n", t.Line, t.Column, obj1.TypeName(), obj2.TypeName()))
						}
					}
				case "args":
					// Dump the positional arguments onto the stack as a list of strings
					newList := NewList(len(state.PositionalArgs))
					for i, arg := range state.PositionalArgs {
						newList.Items[i] = MShellString{arg}
					}
					stack.Push(newList)
				case "len":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'len' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case *MShellList:
						stack.Push(MShellInt{len(objTyped.Items)})
					case MShellString:
						stack.Push(MShellInt{len(objTyped.Content)})
					case MShellPath:
						stack.Push(MShellInt{len(objTyped.Path)})
					case *MShellGrid:
						stack.Push(MShellInt{objTyped.RowCount})
					case *MShellGridView:
						stack.Push(MShellInt{len(objTyped.Indices)})
					case *MShellGridRow:
						stack.Push(MShellInt{len(objTyped.Grid.Columns)})
					case *MShellDict:
						stack.Push(MShellInt{len(objTyped.Items)})
					case MShellBinary:
						stack.Push(MShellInt{len(objTyped.Data)})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get length of a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "nth":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'nth' operation on an empty stack.\n", t.Line, t.Column))
					}

					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'nth' operation on a stack with only one item.\n", t.Line, t.Column))
					}

					int1, ok := obj1.(MShellInt)
					if ok {
						result, err := obj2.Index(int1.Value)
						if err != nil {
							return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
						}
						stack.Push(result)
					} else {
						int2, ok := obj2.(MShellInt)
						if ok {
							result, err := obj1.Index(int2.Value)
							if err != nil {
								return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
							}
							stack.Push(result)
						} else {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'nth' with a %s and a %s.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
						}
					}
				case "w", "wl", "we", "wle":
					// Print the top of the stack to the console.
					top, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot write an empty stack.\n", t.Line, t.Column))
					}

					var writer io.Writer
					if t.Lexeme == "we" || t.Lexeme == "wle" {
						if context.StandardError == nil {
							writer = os.Stderr
						} else {
							writer = context.StandardError
						}
					} else {
						if context.StandardOutput == nil {
							writer = os.Stdout
						} else {
							writer = context.StandardOutput
						}
					}

					switch topTyped := top.(type) {
					case MShellString:
						fmt.Fprint(writer, topTyped.Content)
					case MShellInt:
						fmt.Fprint(writer, topTyped.Value)
					case MShellRune:
						fmt.Fprint(writer, string(topTyped.Value))
					case MShellBinary:
						if t.Lexeme == "wl" || t.Lexeme == "wle" {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot write a binary with a newline. You are allowed to write contents directly with `w` or `we`.\n", t.Line, t.Column))
						}
						_, _ = writer.Write(topTyped.Data)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot write a %s.\n", t.Line, t.Column, top.TypeName()))
					}

					if t.Lexeme == "wl" || t.Lexeme == "wle" {
						fmt.Fprint(writer, "\n")
					}
				case "findReplace":
					// Do simple find replace with the top three strings on stack
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					var replacementStr string
					var findStr string
					var originalStr string

					replacementStr, err = obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot find-replace with a %s as the replacement string.\n", t.Line, t.Column, obj1.TypeName()))
					}

					findStr, err = obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot find-replace with a %s as the find string.\n", t.Line, t.Column, obj2.TypeName()))
					}

					originalStr, err = obj3.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot find-replace with a %s as the original string.\n", t.Line, t.Column, obj3.TypeName()))
					}

					stack.Push(MShellString{strings.ReplaceAll(originalStr, findStr, replacementStr)})
				case "strEscape":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'strEscape' operation on an empty stack.\n", t.Line, t.Column))
					}

					strToEscape, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot escape a %s (%s).\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					stack.Push(MShellString{escapeMshellString(strToEscape)})
				case "split":
					delimiter, strLiteral, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					delimiterStr, err := delimiter.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot split with a %s (%s).\n", t.Line, t.Column, delimiter.TypeName(), delimiter.DebugString()))
					}

					strToSplit, err := strLiteral.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot split a %s (%s).\n", t.Line, t.Column, strLiteral.TypeName(), strLiteral.DebugString()))
					}

					split := strings.Split(strToSplit, delimiterStr)
					newList := NewList(len(split))
					for i, item := range split {
						newList.Items[i] = MShellString{item}
					}
					stack.Push(newList)
				case "splitOnce":
					delimiter, strLiteral, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					delimiterStr, err := delimiter.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot split with a %s (%s).\n", t.Line, t.Column, delimiter.TypeName(), delimiter.DebugString()))
					}

					strToSplit, err := strLiteral.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot split a %s (%s).\n", t.Line, t.Column, strLiteral.TypeName(), strLiteral.DebugString()))
					}

					before, after, found := cutOnce(strToSplit, delimiterStr)
					if !found {
						stack.Push(&Maybe{obj: nil})
					} else {
						newList := NewList(2)
						newList.Items[0] = MShellString{before}
						newList.Items[1] = MShellString{after}
						stack.Push(&Maybe{obj: newList})
					}
				case "wsplit":
					// Split on whitespace
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'wsplit' operation on an empty stack.\n", t.Line, t.Column))
					}
					strToSplit, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'wsplit' operation on a %s (%s).\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					split := strings.Fields(strToSplit)
					newList := NewList(len(split))
					for i, item := range split {
						newList.Items[i] = MShellString{item}
					}

					stack.Push(newList)
				case "join":
					if len(*stack) >= 1 {
						if _, isQuote := (*stack)[len(*stack)-1].(*MShellQuotation); isQuote {
							result := state.executeGridJoin(t, stack, joinInner, context, definitions)
							if result.ShouldPassResultUpStack() {
								return result
							}
							return SimpleSuccess()
						}
					}
					// This is a string join function
					delimiter, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'join' operation on an empty stack.\n", t.Line, t.Column))
					}

					list, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'join' operation on a stack with only one item.\n", t.Line, t.Column))
					}

					var delimiterStr string

					switch delimiterTyped := delimiter.(type) {
					case MShellString:
						delimiterStr = delimiterTyped.Content
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot join with a %s.\n", t.Line, t.Column, delimiter.TypeName()))
					}

					listTyped, ok := list.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Expected a list as the second item on stack for join, received a %s (%s). The delimiter was '%s'\n", t.Line, t.Column, list.TypeName(), list.DebugString(), delimiterStr))
					}

					joined, badItem := joinStringItems(listTyped.Items, delimiterStr, false)
					if badItem != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot join a list with a %s inside (%s).\n", t.Line, t.Column, badItem.TypeName(), badItem.DebugString()))
					}
					stack.Push(MShellString{joined})
				case "unlines", "unlinesCrLf":
					list, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					listTyped, ok := list.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Expected a list for '%s', received a %s (%s).\n", t.Line, t.Column, t.Lexeme, list.TypeName(), list.DebugString()))
					}

					lineEnding := "\n"
					if t.Lexeme == "unlinesCrLf" {
						lineEnding = "\r\n"
					}

					joined, badItem := joinStringItems(listTyped.Items, lineEnding, true)
					if badItem != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' on a list with a %s inside (%s).\n", t.Line, t.Column, t.Lexeme, badItem.TypeName(), badItem.DebugString()))
					}
					stack.Push(MShellString{joined})
				case "lines":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot evaluate 'lines' on an empty stack.\n", t.Line, t.Column))
					}

					s1, ok := obj.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot evaluate 'lines' on a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					newList := NewList(0)
					for line := range strings.Lines(s1.Content) {
						if len(line) > 0 && line[len(line)-1] == '\n' {
							line = line[:len(line)-1]
							if len(line) > 0 && line[len(line)-1] == '\r' {
								line = line[:len(line)-1]
							}
						}

						newList.Items = append(newList.Items, MShellString{line})
					}

					stack.Push(newList)
				case "setAt":
					// Expected stack:
					// List item index
					// Index 0 based, negative indexes allowed
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					obj1Index, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set at a non-integer index at top of stack, found a %s (%s).\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					obj3List, ok := obj3.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set into a non-list as third item on stack, found a %s (%s).\n", t.Line, t.Column, obj3.TypeName(), obj3.DebugString()))
					}

					if obj1Index.Value < 0 {
						obj1Index.Value = len(obj3List.Items) + obj1Index.Value
					}

					if obj1Index.Value < 0 || obj1Index.Value >= len(obj3List.Items) {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Index out of range for 'setAt'.\n", t.Line, t.Column))
					}

					obj3List.Items[obj1Index.Value] = obj2
					stack.Push(obj3List)
				case "insert":
					// Expected stack:
					// List item index
					// Index 0 based, negative indexes allowed
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					obj1Index, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot insert at a non-integer index.\n", t.Line, t.Column))
					}

					obj3List, ok := obj3.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot insert into a non-list.\n", t.Line, t.Column))
					}

					if obj1Index.Value < 0 {
						obj1Index.Value = len(obj3List.Items) + obj1Index.Value
					}

					if obj1Index.Value < 0 || obj1Index.Value > len(obj3List.Items) {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Index out of range for 'insert'.\n", t.Line, t.Column))
					}

					obj3List.Items = append(obj3List.Items[:obj1Index.Value], append([]MShellObject{obj2}, obj3List.Items[obj1Index.Value:]...)...)
					stack.Push(obj3List)
				case "del":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					switch obj1.(type) {
					case MShellInt:
						switch obj2.(type) {
						case *MShellList:
							index := obj1.(MShellInt).Value
							if index < 0 {
								index = len(obj2.(*MShellList).Items) + index
							}

							if index < 0 || index >= len(obj2.(*MShellList).Items) {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Index out of range for 'del'.\n", t.Line, t.Column))
							}
							obj2.(*MShellList).Items = append(obj2.(*MShellList).Items[:index], obj2.(*MShellList).Items[index+1:]...)
							stack.Push(obj2)
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot delete from a %s.\n", t.Line, t.Column, obj2.TypeName()))
						}
					case *MShellList:
						switch obj2.(type) {
						case MShellInt:
							index := obj2.(MShellInt).Value
							if index < 0 {
								index = len(obj1.(*MShellList).Items) + index
							}
							if index < 0 || index >= len(obj1.(*MShellList).Items) {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Index out of range for 'del'.\n", t.Line, t.Column))
							}
							obj1.(*MShellList).Items = append(obj1.(*MShellList).Items[:index], obj1.(*MShellList).Items[index+1:]...)
							stack.Push(obj1)
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot delete from a %s.\n", t.Line, t.Column, obj2.TypeName()))
						}
					case MShellString, MShellPath:
						// `dict key del`: remove the key, if present, and give the dict back.
						dict, ok := obj2.(*MShellDict)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot delete a key from a %s.\n", t.Line, t.Column, obj2.TypeName()))
						}
						key, _ := obj1.CastString()
						delete(dict.Items, key)
						stack.Push(dict)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot delete from a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}
				case "readFile":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'readFile' operation on an empty stack.\n", t.Line, t.Column))
					}

					filePath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot read from a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					content, err := os.ReadFile(filePath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file: %s\n", t.Line, t.Column, err.Error()))
					}

					stack.Push(MShellString{string(content)})
				case "clip":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'clip' operation on an empty stack.\n", t.Line, t.Column))
					}

					text, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot copy a %s to the clipboard.\n", t.Line, t.Column, obj1.TypeName()))
					}

					if err := writeSystemClipboard(text); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error copying to clipboard: %s\n", t.Line, t.Column, err.Error()))
					}
				case "readFileBytes":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'readFileBytes' operation on an empty stack.\n", t.Line, t.Column))
					}

					filePath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot read from a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					content, err := os.ReadFile(filePath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file: %s\n", t.Line, t.Column, err.Error()))
					}

					stack.Push(newBinary(content))
				case "cd":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'cd' operation on an empty stack.\n", t.Line, t.Column))
					}

					dir, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot cd to a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					result, _, _, _ := state.ChangeDirectory(dir, environmentSource(t))
					if !result.Success {
						return result
					}
				case "cdh":
					result, _ := state.RunCdh(context)
					if !result.Success {
						return result
					}
				case "cdp":
					result, _ := state.RunCdp()
					if !result.Success {
						return result
					}
				case "mshFileManager":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'mshFileManager' on an empty stack.\n", t.Line, t.Column))
					}

					dir, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a starting directory for mshFileManager.\n", t.Line, t.Column, obj.TypeName()))
					}

					newDir, exit := RunFileManagerBuiltin(state, context, definitions, dir)
					if exit != nil {
						return *exit
					}
					if newDir != "" {
						result, _, _, _ := state.ChangeDirectory(newDir, environmentSource(t))
						if !result.Success {
							return result
						}
					}
				case "in":
					substring, stringOrDict, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					substringText, err := substring.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot search for a %s.\n", t.Line, t.Column, substring.TypeName()))
					}

					if dict, ok := stringOrDict.(*MShellDict); ok {
						// Check if the substring is a key in the dictionary
						_, exists := dict.Items[substringText]
						stack.Push(MShellBool{exists})
					} else {
						totalStringText, err := stringOrDict.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot search in a %s.\n", t.Line, t.Column, stringOrDict.TypeName()))
						}

						stack.Push(MShellBool{strings.Contains(totalStringText, substringText)})
					}
				case "/":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					if obj1.IsNumeric() && obj2.IsNumeric() {
						switch obj1 := obj1.(type) {
						case MShellInt:
							if obj1.Value == 0 {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot divide by zero.\n", t.Line, t.Column))
							}
							switch obj2 := obj2.(type) {
							case MShellInt:
								stack.Push(MShellInt{obj2.Value / obj1.Value})
							case MShellFloat:
								return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot divide a float by an int.\n", t.Line, t.Column))
							}
						case MShellFloat:
							if obj1.Value == 0 {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot divide by zero.\n", t.Line, t.Column))
							}

							switch obj2 := obj2.(type) {
							case MShellInt:
								return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot divide an int by a float.\n", t.Line, t.Column))
							case MShellFloat:
								stack.Push(MShellFloat{obj2.Value / obj1.Value})
							}
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot divide a %s and a %s.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
						}
					} else {
						// Check if both are paths
						switch obj1.(type) {
						case MShellPath:
							switch obj2.(type) {
							case MShellPath:
								// This is a path join operation
								newPath := filepath.Join(obj2.(MShellPath).Path, obj1.(MShellPath).Path)
								stack.Push(MShellPath{newPath})
							default:
								return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do a join between a %s (%s) and a %s (%s).\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString(), obj1.TypeName(), obj1.DebugString()))
							}
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do a '%s' operation between a %s and a %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
						}
					}
				case "exit":
					exitCode, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'exit' operation on an empty stack. If you are trying to exit out of the interactive shell, you are probably looking to do `0 exit`.\n", t.Line, t.Column))
					}

					exitInt, ok := exitCode.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot exit with a %s.\n", t.Line, t.Column, exitCode.TypeName()))
					}

					if exitInt.Value < 0 || exitInt.Value > 255 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot exit with a value outside of 0-255.\n", t.Line, t.Column))
					}

					// Frames of enclosing Evaluate calls stay on state.frames,
					// so this sees every interpolation the exit is inside.
					for i := range state.frames {
						if state.frames[i].FrameType == FRAME_FORMATSTRING {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: 'exit' cannot be used inside a format string interpolation.\n", t.Line, t.Column))
						}
					}

					if exitInt.Value == 0 {
						return EvalResult{true, false, -1, 0, true}
					} else {
						return EvalResult{false, false, -1, exitInt.Value, true}
					}
				case "toFloat":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toFloat' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case MShellString:
						floatVal, err := strconv.ParseFloat(strings.TrimSpace(objTyped.Content), 64)
						if err != nil {
							stack.Push(&Maybe{obj: nil})
						} else {
							stack.Push(&Maybe{obj: MShellFloat{floatVal}})
						}
						// I don't believe checking for literal is required, because it should have been parsed as a float to start with?
					case MShellInt:
						stack.Push(MShellFloat{float64(objTyped.Value)})
					case MShellFloat:
						stack.Push(obj)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a float.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "toInt":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toInt' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case MShellString:
						intVal, err := strconv.Atoi(strings.TrimSpace(objTyped.Content))
						if err != nil {
							stack.Push(&Maybe{obj: nil})
						} else {
							stack.Push(&Maybe{obj: MShellInt{intVal}})
						}
						// I don't believe checking for literal is required, because it should have been parsed as a float to start with?
					case MShellInt:
						stack.Push(obj)
					case MShellFloat:
						stack.Push(MShellInt{int(objTyped.Value)})
					case MShellRune:
						stack.Push(MShellInt{int(objTyped.Value)})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to an int.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "toRune":
					// (int -- Maybe[rune]) a Unicode scalar value, or none.
					// (str -- Maybe[rune]) the string's one code point, or none.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toRune' operation on an empty stack.\n", t.Line, t.Column))
					}
					switch objTyped := obj.(type) {
					case MShellInt:
						if objTyped.Value < 0 || objTyped.Value > unicode.MaxRune || !utf8.ValidRune(rune(objTyped.Value)) {
							stack.Push(&Maybe{obj: nil})
						} else {
							stack.Push(&Maybe{obj: MShellRune{rune(objTyped.Value)}})
						}
					case MShellString:
						r, size := utf8.DecodeRuneInString(objTyped.Content)
						if size == 0 || size != len(objTyped.Content) || (r == utf8.RuneError && size == 1) {
							stack.Push(&Maybe{obj: nil})
						} else {
							stack.Push(&Maybe{obj: MShellRune{r}})
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a rune.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "toBase":
					// (int:value int:base -- str) Format an integer in the given
					// base (2-36) as bare digits (no 0o/0x/0b prefix).
					baseObj, valObj, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					baseInt, ok := baseObj.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'toBase' requires the base as an integer on top of the stack. Found %s.\n", t.Line, t.Column, baseObj.TypeName()))
					}
					valInt, ok := valObj.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'toBase' requires an integer to format. Found %s.\n", t.Line, t.Column, valObj.TypeName()))
					}
					if baseInt.Value < 2 || baseInt.Value > 36 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: 'toBase' base must be between 2 and 36. Found %d.\n", t.Line, t.Column, baseInt.Value))
					}
					stack.Push(MShellString{strconv.FormatInt(int64(valInt.Value), baseInt.Value)})
				case "fromBase":
					// (str int:base -- Maybe[int]) Parse a string in the given base
					// (2-36). Returns none when the string is not a valid number.
					baseObj, strObj, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					baseInt, ok := baseObj.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'fromBase' requires the base as an integer on top of the stack. Found %s.\n", t.Line, t.Column, baseObj.TypeName()))
					}
					if baseInt.Value < 2 || baseInt.Value > 36 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: 'fromBase' base must be between 2 and 36. Found %d.\n", t.Line, t.Column, baseInt.Value))
					}
					var s string
					switch strTyped := strObj.(type) {
					case MShellString:
						s = strTyped.Content
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'fromBase' requires a string to parse. Found %s.\n", t.Line, t.Column, strObj.TypeName()))
					}
					if intVal, perr := parseInBase(s, baseInt.Value); perr != nil {
						stack.Push(&Maybe{obj: nil})
					} else {
						stack.Push(&Maybe{obj: MShellInt{intVal}})
					}
				case "toDt":
					dateStrObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toDt' operation on an empty stack.\n", t.Line, t.Column))
					}

					var dateStr string
					switch dateStrTyped := dateStrObj.(type) {
					case MShellString:
						dateStr = dateStrTyped.Content
					case *MShellDateTime:
						stack.Push(dateStrObj)
						return SimpleSuccess()
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a datetime.\n", t.Line, t.Column, dateStrObj.TypeName()))
					}

					// TODO: Don't make a new lexer object each time.
					parsedTime, err := ParseDateTime(dateStr, &state.DateOrder)
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: "Cannot parse '" + dateStr + "' as a date/time: " + err.Error()}))
					} else {
						dt := MShellDateTime{Time: parsedTime, OriginalString: dateStr}
						stack.Push(newResult(true, &dt))
					}
				case "files", "dirs":
					// Dump all the files in the current directory to the stack. No sub-directories.
					files, err := os.ReadDir(".")
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading current directory: %s\n", t.Line, t.Column, err.Error()))
					}

					newList := NewList(0)
					if t.Lexeme == "files" {
						for _, file := range files {
							if !file.IsDir() {
								newList.Items = append(newList.Items, MShellPath{file.Name()})
							}
						}
					} else {
						for _, file := range files {
							if file.IsDir() {
								newList.Items = append(newList.Items, MShellPath{file.Name()})
							}
						}
					}
					stack.Push(newList)
				case "isDir", "isFile":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'isDir' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot check if a %s for %s.\n", t.Line, t.Column, obj.TypeName(), t.Lexeme))
					}

					fileInfo, err := os.Stat(path)
					if err != nil {
						if errors.Is(err, os.ErrNotExist) {
							stack.Push(MShellBool{false})
						} else {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error checking if %s is a directory: %s\n", t.Line, t.Column, path, err.Error()))
						}
					} else {
						switch t.Lexeme {
						case "isDir":
							stack.Push(MShellBool{fileInfo.IsDir()})
						case "isFile":
							stack.Push(MShellBool{!fileInfo.IsDir()})
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Unknown operation: %s\n", t.Line, t.Column, t.Lexeme))
						}
					}
				case "mkdir", "mkdirp":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'mkdir' operation on an empty stack.\n", t.Line, t.Column))
					}

					dirPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot make a directory with a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}
					switch t.Lexeme {
					case "mkdir":
						err = os.Mkdir(dirPath, 0755)
					case "mkdirp":
						err = os.MkdirAll(dirPath, 0755)
					}

					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error creating directory: %s\n", t.Line, t.Column, err.Error()))
					}
				case "~":
					return state.evalTildeToken(&t, stack)
				case "pwd":
					pwd, err := os.Getwd()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error getting current directory: %s\n", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{pwd})
				case "psub":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'psub' operation on an empty stack.\n", t.Line, t.Column))
					}

					// Check the type before creating the file, so a bad input leaves no file behind.
					var contents string
					switch obj1Typed := obj1.(type) {
					case MShellString:
						contents = obj1Typed.Content
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'psub' with a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					// Do process substitution with temporary files
					tmpfile, err := os.CreateTemp("", "msh-")
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error creating temporary file: %s\n", t.Line, t.Column, err.Error()))
					}
					registerTempFileForCleanup(tmpfile.Name())

					_, err = tmpfile.WriteString(contents)
					if err != nil {
						tmpfile.Close()
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error writing to temporary file: %s\n", t.Line, t.Column, err.Error()))
					}
					tmpfile.Close()
					stack.Push(MShellString{tmpfile.Name()})
				case "now":
					// Drop current local date time onto the stack
					now := time.Now()
					stack.Push(&MShellDateTime{Time: now, OriginalString: now.Format(time.RFC3339)})
				case "date":
					dateTimeObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'date' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTime, ok := dateTimeObj.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the date component of a %s.\n", t.Line, t.Column, dateTimeObj.TypeName()))
					}

					datePortion := time.Date(dateTime.Time.Year(), dateTime.Time.Month(), dateTime.Time.Day(), 0, 0, 0, 0, dateTime.Time.Location())
					// Original string is ISO 8601 format
					stack.Push(&MShellDateTime{Time: datePortion, OriginalString: datePortion.Format(time.RFC3339)})
				case "day":
					dateTimeObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'day' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTime, ok := dateTimeObj.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the day of a %s.\n", t.Line, t.Column, dateTimeObj.TypeName()))
					}

					stack.Push(MShellInt{dateTime.Time.Day()})
				case "month":
					dateTimeObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'month' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTime, ok := dateTimeObj.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the month of a %s.\n", t.Line, t.Column, dateTimeObj.TypeName()))
					}

					stack.Push(MShellInt{int(dateTime.Time.Month())})

				case "year":
					dateTimeObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'year' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTime, ok := dateTimeObj.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the year of a %s.\n", t.Line, t.Column, dateTimeObj.TypeName()))
					}

					stack.Push(MShellInt{dateTime.Time.Year()})
				case "hour":
					dateTimeObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'hour' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTime, ok := dateTimeObj.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the hour of a %s.\n", t.Line, t.Column, dateTimeObj.TypeName()))
					}

					stack.Push(MShellInt{dateTime.Time.Hour()})
				case "minute":
					dateTimeObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'minute' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTime, ok := dateTimeObj.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the minute of a %s.\n", t.Line, t.Column, dateTimeObj.TypeName()))
					}

					stack.Push(MShellInt{dateTime.Time.Minute()})
				case "mod":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'mod' operation on an empty stack.\n", t.Line, t.Column))
					}

					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'mod' operation on a stack with only one item.\n", t.Line, t.Column))
					}

					switch obj1.(type) {
					case MShellInt:
						switch obj2.(type) {
						case MShellInt:
							if obj1.(MShellInt).Value == 0 {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot mod by zero.\n", t.Line, t.Column))
							}

							stack.Push(MShellInt{obj2.(MShellInt).Value % obj1.(MShellInt).Value})
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot mod a %s by an integer. Use 'toFloat' / 'toInt' to convert explicitly — 'mod' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
						}

					case MShellFloat:
						switch obj2.(type) {
						case MShellFloat:
							if obj1.(MShellFloat).Value == 0 {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot mod by zero.\n", t.Line, t.Column))
							}

							stack.Push(MShellFloat{math.Mod(obj2.(MShellFloat).Value, obj1.(MShellFloat).Value)})
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot mod a %s by a float. Use 'toFloat' / 'toInt' to convert explicitly — 'mod' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do a 'mod' operation between a %s and a %s.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
					}
				case "basename", "dirname", "ext", "stem":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the %s of a %s.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
					}

					switch t.Lexeme {
					case "basename":
						stack.Push(MShellPath{filepath.Base(path)})
					case "dirname":
						stack.Push(MShellPath{filepath.Dir(path)})
					case "ext":
						stack.Push(MShellString{filepath.Ext(path)})
					case "stem":
						// This should include previous dir if it exists

						stack.Push(MShellPath{strings.TrimSuffix(path, filepath.Ext(path))})
					}
				case "toPath":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toPath' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a path.\n", t.Line, t.Column, obj1.TypeName()))
					}

					stack.Push(MShellPath{path})
				case "setenv":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'setenv' operation on an empty stack.\n", t.Line, t.Column))
					}

					varValue, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as an environment variable value.\n", t.Line, t.Column, obj1.TypeName()))
					}

					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'setenv' operation on a stack with less than two items.\n", t.Line, t.Column))
					}

					varName, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as an environment variable key.\n", t.Line, t.Column, obj2.TypeName()))
					}

					err = state.EnvironmentHistory().Set(varName, varValue, environmentSource(t))
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Could not set the environment variable '%s' to '%s'.\n", t.Line, t.Column, varName, varValue))
					}

					// If it was the PATH, refresh all the binaries
					if varName == "PATH" {
						context.Pbm.Update()
					}
				case "unsetenv":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'unsetenv' operation on an empty stack.\n", t.Line, t.Column))
					}

					varName, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as an environment variable name.\n", t.Line, t.Column, obj1.TypeName()))
					}

					err = state.EnvironmentHistory().Unset(varName, environmentSource(t))
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Could not unset the environment variable '%s'.\n", t.Line, t.Column, varName))
					}

					// If it was the PATH, refresh all the binaries
					if varName == "PATH" {
						context.Pbm.Update()
					}
				case "dateFmt":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'dateFmt' operation on an empty stack.\n", t.Line, t.Column))
					}

					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'dateFmt' operation on a stack with only one item.\n", t.Line, t.Column))
					}

					// Obj1 should be the format string, obj2 should be the date time object
					formatString, ok := obj1.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot format a date with a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					dateTime, ok := obj2.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot format a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					newStr := dateTime.Time.Format(formatString.Content)
					stack.Push(MShellString{newStr})
				case "trim", "trimStart", "trimEnd":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					str, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot trim a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					switch t.Lexeme {
					case "trim":
						stack.Push(MShellString{strings.TrimSpace(str)})
					case "trimStart":
						stack.Push(MShellString{strings.TrimLeft(str, " \t\n")})
					case "trimEnd":
						stack.Push(MShellString{strings.TrimRight(str, " \t\n")})
					}
				case "upper", "lower", "title":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					var f func(string) string
					switch t.Lexeme {
					case "upper":
						f = strings.ToUpper
					case "lower":
						f = strings.ToLower
					case "title":
						titleCaser := cases.Title(language.English)
						f = titleCaser.String
					}

					switch obj1Typed := obj1.(type) {
					case MShellString:
						stack.Push(MShellString{f(obj1Typed.Content)})
					case MShellPath:
						stack.Push(MShellPath{f(obj1Typed.Path)})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot %s a %s (%s).\n", t.Line, t.Column, t.Lexeme, obj1.TypeName(), obj1.DebugString()))
					}
				case "numFmt":
					optionsObj, numberObj, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					optionsDict, ok := optionsObj.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack for 'numFmt' must be a dictionary, found a %s (%s)\n", t.Line, t.Column, optionsObj.TypeName(), optionsObj.DebugString()))
					}

					var num float64
					switch n := numberObj.(type) {
					case MShellInt:
						num = float64(n.Value)
					case MShellFloat:
						num = n.Value
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'numFmt' must be numeric, found a %s (%s)\n", t.Line, t.Column, numberObj.TypeName(), numberObj.DebugString()))
					}

					decimals, hasDecimals, err := getIntOption(optionsDict, "decimals")
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					sigfigs, hasSigfigs, err := getIntOption(optionsDict, "sigFigs")
					if err == nil && !hasSigfigs {
						sigfigs, hasSigfigs, err = getIntOption(optionsDict, "sigfigs")
					}
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					preserveInt, _, err := getBoolOption(optionsDict, "preserveInt")
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					thousandsSep, hasThousandsSep, err := getStringOption(optionsDict, "thousandsSep")
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					decimalPoint, hasDecimalPoint, err := getStringOption(optionsDict, "decimalPoint")
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					grouping, hasGrouping, err := getGroupingOption(optionsDict, "grouping")
					if err != nil {
						return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					if hasDecimals && decimals < 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: 'decimals' in 'numFmt' must be non-negative, got %d\n", t.Line, t.Column, decimals))
					}
					if hasSigfigs && sigfigs <= 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: 'sigfigs' in 'numFmt' must be positive, got %d\n", t.Line, t.Column, sigfigs))
					}
					// A float holds about 17 significant digits; more were never right.
					if hasSigfigs && sigfigs > 17 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: 'sigfigs' in 'numFmt' can be at most 17, got %d\n", t.Line, t.Column, sigfigs))
					}

					if !hasDecimals && !hasSigfigs {
						sigfigs = 3
						hasSigfigs = true
					}

					if !hasDecimalPoint {
						decimalPoint = "."
					}

					// I Basically hate all this codex generated code, but it works for now.
					// Turns out formating a float isn't trivial.
					// See:
					// G. L. Steele and J. L. White. How to print floating-point numbers accurately. In PLDI, 1991.
					// F. Loitsch. Printing floating-point numbers quickly and accurately with integers. In PLDI, 2010.
					// Andrysco Jhala Lerner - Printing Floating-Point Numbers An Always Correct Method
					var formatted string
					if hasDecimals {
						formatted = fmt.Sprintf("%.*f", decimals, num)
					} else if hasSigfigs {
						if preserveInt {
							if intObj, ok := numberObj.(MShellInt); ok {
								absStr := fmt.Sprintf("%d", int(math.Abs(float64(intObj.Value))))
								if len(absStr) > sigfigs {
									formatted = fmt.Sprintf("%d", intObj.Value)
								}
							}
						}
						if formatted == "" {
							formatted = formatWithSigFigs(num, sigfigs)
						}
					} else {
						switch n := numberObj.(type) {
						case MShellInt:
							formatted = fmt.Sprintf("%d", n.Value)
						case MShellFloat:
							formatted = strconv.FormatFloat(n.Value, 'f', -1, 64)
						}
					}

					sign := ""
					if strings.HasPrefix(formatted, "-") {
						sign = "-"
						formatted = formatted[1:]
					}

					intPart := formatted
					fracPart := ""
					if idx := strings.IndexByte(formatted, '.'); idx != -1 {
						intPart = formatted[:idx]
						fracPart = formatted[idx+1:]
					}

					intPart = groupIntPart(intPart, thousandsSep, grouping, hasThousandsSep, hasGrouping)

					if fracPart != "" {
						formatted = sign + intPart + "." + fracPart
					} else {
						formatted = sign + intPart
					}

					if decimalPoint != "." {
						if idx := strings.IndexByte(formatted, '.'); idx != -1 {
							formatted = formatted[:idx] + decimalPoint + formatted[idx+1:]
						}
					}

					stack.Push(MShellString{formatted})
				case "hardLink":
					newTarget, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'hardLink' operation on an empty stack.\n", t.Line, t.Column))
					}

					existingSource, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'hardLink' operation on a stack with only one item.\n", t.Line, t.Column))
					}

					sourcePath, err := existingSource.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot hardLink a %s.\n", t.Line, t.Column, existingSource.TypeName()))
					}

					targetPath, err := newTarget.CastString()
					if err != nil {

						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot hardLink to a %s.\n", t.Line, t.Column, newTarget.TypeName()))
					}

					err = os.Link(sourcePath, targetPath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error hardLinking %s to %s: %s\n", t.Line, t.Column, sourcePath, targetPath, err.Error()))
					}
				case "tempFile":
					tmpfile, err := os.CreateTemp("", "msh-")
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error creating temporary file: %s\n", t.Line, t.Column, err.Error()))
					}
					if err := tmpfile.Close(); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error closing temporary file: %s\n", t.Line, t.Column, err.Error()))
					}
					// Dump the full path to the stack
					stack.Push(MShellPath{tmpfile.Name()})
				case "tempFileExt":
					extValue, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'tempFileExt' operation on an empty stack.\n", t.Line, t.Column))
					}

					extStr, err := extValue.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot create tempFileExt with a %s.\n", t.Line, t.Column, extValue.TypeName()))
					}

					if extStr != "" && !strings.HasPrefix(extStr, ".") {
						extStr = "." + extStr
					}

					tmpfile, err := os.CreateTemp("", "msh-*"+extStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error creating temporary file: %s\n", t.Line, t.Column, err.Error()))
					}
					if err := tmpfile.Close(); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error closing temporary file: %s\n", t.Line, t.Column, err.Error()))
					}
					// Dump the full path to the stack
					stack.Push(MShellPath{tmpfile.Name()})
				case "tempDir":
					tmpdir := os.TempDir()
					stack.Push(MShellPath{tmpdir})
				case "endsWith", "startsWith":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					str1, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot check if a %s %s a %s.\n", t.Line, t.Column, obj1.TypeName(), t.Lexeme, obj2.TypeName()))
					}

					str2, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot check if a %s %s a %s.\n", t.Line, t.Column, obj2.TypeName(), t.Lexeme, obj1.TypeName()))
					}

					switch t.Lexeme {
					case "endsWith":
						stack.Push(MShellBool{strings.HasSuffix(str2, str1)})
					case "startsWith":
						stack.Push(MShellBool{strings.HasPrefix(str2, str1)})
					}
				case "leftPad", "rightPad":
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					totalLen, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot %s with a %s as the total length.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
					}

					padStr, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot %s with a %s as the pad string.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName()))
					}

					if padStr == "" {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot %s with an empty pad string.\n", t.Line, t.Column, t.Lexeme))
					}

					inputStr, err := obj3.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot %s a %s.\n", t.Line, t.Column, t.Lexeme, obj3.TypeName()))
					}

					if totalLen.Value < 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot %s to a negative total length (%d).\n", t.Line, t.Column, t.Lexeme, totalLen.Value))
					}

					// Lengths count runes, so a multi-byte pad character is never cut.
					inputLen := utf8.RuneCountInString(inputStr)
					if inputLen >= totalLen.Value {
						stack.Push(MShellString{inputStr})
					} else {
						needed := totalLen.Value - inputLen
						if needed > maxAllocCount/len(padStr) {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot %s to a total length of %d.\n", t.Line, t.Column, t.Lexeme, totalLen.Value))
						}
						// Bytes of padding to write: whole copies of the pad string, then its first few runes.
						padBytes := needed
						if len(padStr) > 1 {
							padRuneCount := utf8.RuneCountInString(padStr)
							padBytes = needed / padRuneCount * len(padStr)
							remainder := needed % padRuneCount
							for i := range padStr {
								if remainder == 0 {
									padBytes += i
									break
								}
								remainder--
							}
						}

						var builder strings.Builder
						builder.Grow(len(inputStr) + padBytes)

						padStart := 0
						if t.Lexeme == "rightPad" {
							builder.WriteString(inputStr)
							padStart = len(inputStr)
						}

						// Write the pad string once, then keep doubling the padding by copying
						// what is already in the builder, so long pads take few large copies.
						builder.WriteString(padStr[:min(len(padStr), padBytes)])
						for written := builder.Len() - padStart; written < padBytes; written = builder.Len() - padStart {
							builder.WriteString(builder.String()[padStart : padStart+min(written, padBytes-written)])
						}

						if t.Lexeme == "leftPad" {
							builder.WriteString(inputStr)
						}
						stack.Push(MShellString{builder.String()})
					}
				case "isWeekend", "isWeekday", "dow":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					dateTimeObj, ok := obj1.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' on a %s. Expected a datetime.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
					}

					dayOfWeek := int(dateTimeObj.Time.Weekday())
					switch t.Lexeme {
					case "isWeekend":
						stack.Push(MShellBool{dayOfWeek == 0 || dayOfWeek == 6})
					case "isWeekday":
						stack.Push(MShellBool{dayOfWeek != 0 && dayOfWeek != 6})
					case "dow":
						stack.Push(MShellInt{dayOfWeek})
					}
				case "toUnixTime", "toUnixTimeMilli", "toUnixTimeMicro", "toUnixTimeNano":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}
					dateTimeObj, ok := obj1.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the unix time of a %s (%s).\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					switch t.Lexeme {
					case "toUnixTime":
						stack.Push(MShellInt{int(dateTimeObj.Time.Unix())})
					case "toUnixTimeMilli":
						stack.Push(MShellInt{int(dateTimeObj.Time.UnixMilli())})
					case "toUnixTimeMicro":
						stack.Push(MShellInt{int(dateTimeObj.Time.UnixMicro())})
					case "toUnixTimeNano":
						stack.Push(MShellInt{int(dateTimeObj.Time.UnixNano())})
					}
				case "toOleDate":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toOleDate' operation on an empty stack.\n", t.Line, t.Column))
					}

					dateTimeObj, ok := obj1.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get an OLE date from a %s (%s).\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					oleDays := dateTimeObj.Time.In(time.UTC).Sub(oleAutomationEpoch).Hours() / 24
					stack.Push(MShellFloat{oleDays})
				case "fromUnixTime", "fromUnixTimeMilli", "fromUnixTimeMicro", "fromUnixTimeNano":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					intVal, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s (%s) to a datetime.\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					var newTime time.Time
					switch t.Lexeme {
					case "fromUnixTime":
						newTime = time.Unix(int64(intVal.Value), 0).UTC()
					case "fromUnixTimeMilli":
						newTime = time.UnixMilli(int64(intVal.Value)).UTC()
					case "fromUnixTimeMicro":
						newTime = time.UnixMicro(int64(intVal.Value)).UTC()
					case "fromUnixTimeNano":
						newTime = time.Unix(0, int64(intVal.Value)).UTC()
					}

					stack.Push(&MShellDateTime{Time: newTime, OriginalString: newTime.Format("2006-01-02T15:04")})
				case "fromOleDate":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					if !obj1.IsNumeric() {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s (%s) to a datetime.\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					oleDays := obj1.FloatNumeric()
					newTime := oleAutomationEpoch.Add(time.Duration(oleDays * float64(24*time.Hour)))
					stack.Push(&MShellDateTime{Time: newTime, OriginalString: ""})
				case "writeFile", "appendFile":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot write to a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					var contentBytes []byte
					if asBinary, ok := obj2.(MShellBinary); ok {
						contentBytes = asBinary.Data
					} else {
						contentStr, err := obj2.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot write a %s to a file.\n", t.Line, t.Column, obj2.TypeName()))
						}
						contentBytes = []byte(contentStr)
					}

					var file *os.File
					switch t.Lexeme {
					case "writeFile":
						file, err = os.Create(path)
					case "appendFile":
						file, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0644)
					}
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error opening file %s: %s\n", t.Line, t.Column, path, err.Error()))
					}

					_, err = file.Write(contentBytes)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error writing to file %s: %s\n", t.Line, t.Column, path, err.Error()))
					}
					err = file.Close()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error closing file %s: %s\n", t.Line, t.Column, path, err.Error()))
					}
				case "rm", "rmf":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'rm' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot remove a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					// Check if the path is '/'. Refuse to remove it.
					if path == "/" {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: I'm sorry, I'm going to refuse to delete your root directory. Find another way.\n", t.Line, t.Column))
					}

					err = os.Remove(path)
					if err != nil && t.Lexeme == "rm" {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error removing file %s: %s\n", t.Line, t.Column, path, err.Error()))
					}
				case "mv", "cp":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					destination, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot %s to a %s.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
					}

					source, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot %s from a %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName()))
					}

					// Check for null bytes in file paths
					if containsNullByte(source) {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Found a null byte in the source file path for '%s'. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column, t.Lexeme))
					}
					if containsNullByte(destination) {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Found a null byte in the destination file path for '%s'. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column, t.Lexeme))
					}

					// Check if destination is a directory
					if fi, err := os.Stat(destination); err == nil && fi.IsDir() {
						// If it is a directory, append the source file name to the destination
						destination = filepath.Join(destination, filepath.Base(source))
					}

					if t.Lexeme == "mv" {
						const tries = 5
						var mvErr error
						mvErr = nil
						for mvTryCount := range tries {
							mvErr = os.Rename(source, destination)
							if mvErr == nil {
								break
							} else {
								time.Sleep(time.Duration(25*(mvTryCount+1)) * time.Millisecond) // linear backoff
							}
						}

						if mvErr != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error in %s from '%s' to '%s': %s\n", t.Line, t.Column, t.Lexeme, source, destination, mvErr.Error()))
						}
					} else if t.Lexeme == "cp" {
						err = CopyFile(source, destination)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error in %s from '%s' to '%s': %s\n", t.Line, t.Column, t.Lexeme, source, destination, err.Error()))
						}
					}
				case "zipDirInc", "zipDirExc":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					zipPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot zip into a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					sourceDir, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot zip from a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					preserveRoot := t.Lexeme == "zipDirInc"
					if err := zipDirectory(sourceDir, zipPath, preserveRoot); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "zipPack":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					zipPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot zip into a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					list, ok := obj2.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipPack expects a list of dictionaries describing the entries to add. Found %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					entries := make([]zipPackItem, 0, len(list.Items))
					for idx, item := range list.Items {
						entryDict, ok := item.(*MShellDict)
						if !ok {
							switch pathItem := item.(type) {
							case MShellString:
								entries = append(entries, zipPackItem{SourcePath: pathItem.Content, PreserveRoot: true})
								continue
							case MShellPath:
								entries = append(entries, zipPackItem{SourcePath: pathItem.Path, PreserveRoot: true})
								continue
							}
							return state.TypeMismatch(fmt.Sprintf("%d:%d: zipPack entry %d is not a string, path, or dictionary. Found %s.\n", t.Line, t.Column, idx, item.TypeName()))
						}

						sourceObj, ok := entryDict.Items["path"]
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: zipPack entry %d is missing required 'path'.\n", t.Line, t.Column, idx))
						}

						sourcePath, err := sourceObj.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: zipPack entry %d had a non-string path (%s).\n", t.Line, t.Column, idx, sourceObj.TypeName()))
						}

						packItem := zipPackItem{SourcePath: sourcePath, PreserveRoot: true}
						if archiveObj, ok := entryDict.Items["archivePath"]; ok {
							archivePath, err := archiveObj.CastString()
							if err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: zipPack entry %d had an invalid archivePath (%s).\n", t.Line, t.Column, idx, archiveObj.TypeName()))
							}
							packItem.ArchivePath = archivePath
							packItem.PreserveRoot = false
						}
						if modeObj, ok := entryDict.Items["mode"]; ok {
							modeInt, ok := modeObj.(MShellInt)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: zipPack entry %d had a non-integer mode (%s).\n", t.Line, t.Column, idx, modeObj.TypeName()))
							}
							mode := os.FileMode(modeInt.Value)
							packItem.ModeOverride = &mode
						}
						entries = append(entries, packItem)
					}

					if err := buildZipFromEntries(entries, zipPath); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "zipList":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'zipList' operation on an empty stack.\n", t.Line, t.Column))
					}

					zipPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot list entries in a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					entries, err := collectZipMetadata(zipPath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					result := NewList(0)
					for _, entry := range entries {
						dict := NewDict()
						dict.Items["name"] = MShellString{entry.Name}
						dict.Items["compressedSize"] = MShellInt{entry.CompressedSize}
						dict.Items["uncompressedSize"] = MShellInt{entry.UncompressedSize}
						dict.Items["isDir"] = MShellBool{entry.IsDir}
						dict.Items["perm"] = MShellInt{int(entry.Mode.Perm())}
						dict.Items["executable"] = MShellBool{!entry.IsDir && entry.Mode.Perm()&0o111 != 0}
						dict.Items["modified"] = &MShellDateTime{Time: entry.Modified, OriginalString: entry.Modified.Format("2006-01-02T15:04:05")}
						result.Items = append(result.Items, dict)
					}
					stack.Push(result)
				case "zipExtract":
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					optionsDict, ok := obj1.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtract expects an options dictionary. Found %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					destDir, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtract destination must be a string/path. Found %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					zipPath, err := obj3.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtract source must be a string/path. Found %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					options, err := parseZipExtractOptions(optionsDict)
					if err != nil {
						return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					if err := extractZipArchive(zipPath, destDir, options); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "zipExtractEntry":
					optionsObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'zipExtractEntry' operation on an empty stack.\n", t.Line, t.Column))
					}
					destObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry requires four arguments.\n", t.Line, t.Column))
					}
					entryObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry requires four arguments.\n", t.Line, t.Column))
					}
					zipObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry requires four arguments.\n", t.Line, t.Column))
					}

					optionsDict, ok := optionsObj.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry expects an options dictionary. Found %s.\n", t.Line, t.Column, optionsObj.TypeName()))
					}

					destPath, err := destObj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry destination must be a string/path. Found %s.\n", t.Line, t.Column, destObj.TypeName()))
					}

					entryPath, err := entryObj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry entry name must be a string/path. Found %s.\n", t.Line, t.Column, entryObj.TypeName()))
					}

					zipPath, err := zipObj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipExtractEntry source must be a string/path. Found %s.\n", t.Line, t.Column, zipObj.TypeName()))
					}

					options, err := parseZipExtractEntryOptions(optionsDict)
					if err != nil {
						return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					if err := extractZipEntry(zipPath, entryPath, destPath, options); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "zipRead":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					entryPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipRead entry name must be a string/path. Found %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					zipPath, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: zipRead archive path must be a string/path. Found %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					data, found, err := readZipEntry(zipPath, entryPath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					if !found {
						stack.Push(&Maybe{obj: nil})
					} else {
						stack.Push(&Maybe{obj: newBinary(data)})
					}
				case "tarDirInc", "tarDirExc":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					tarPath, compress, err := parseTarDestination(obj1)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s: %s\n", t.Line, t.Column, t.Lexeme, err.Error()))
					}

					sourceDir, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot tar from a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					preserveRoot := t.Lexeme == "tarDirInc"
					if err := tarDirectory(sourceDir, tarPath, preserveRoot, compress); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "tarPack":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					tarPath, compress, err := parseTarDestination(obj1)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack: %s\n", t.Line, t.Column, err.Error()))
					}

					list, ok := obj2.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack expects a list of dictionaries describing the entries to add. Found %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					entries := make([]zipPackItem, 0, len(list.Items))
					for idx, item := range list.Items {
						entryDict, ok := item.(*MShellDict)
						if !ok {
							switch pathItem := item.(type) {
							case MShellString:
								entries = append(entries, zipPackItem{SourcePath: pathItem.Content, PreserveRoot: true})
								continue
							case MShellPath:
								entries = append(entries, zipPackItem{SourcePath: pathItem.Path, PreserveRoot: true})
								continue
							}
							return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack entry %d is not a string, path, or dictionary. Found %s.\n", t.Line, t.Column, idx, item.TypeName()))
						}

						sourceObj, ok := entryDict.Items["path"]
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack entry %d is missing required 'path'.\n", t.Line, t.Column, idx))
						}

						sourcePath, err := sourceObj.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack entry %d had a non-string path (%s).\n", t.Line, t.Column, idx, sourceObj.TypeName()))
						}

						packItem := zipPackItem{SourcePath: sourcePath, PreserveRoot: true}
						if archiveObj, ok := entryDict.Items["archivePath"]; ok {
							archivePath, err := archiveObj.CastString()
							if err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack entry %d had an invalid archivePath (%s).\n", t.Line, t.Column, idx, archiveObj.TypeName()))
							}
							packItem.ArchivePath = archivePath
							packItem.PreserveRoot = false
						}
						if modeObj, ok := entryDict.Items["mode"]; ok {
							modeInt, ok := modeObj.(MShellInt)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: tarPack entry %d had a non-integer mode (%s).\n", t.Line, t.Column, idx, modeObj.TypeName()))
							}
							mode := os.FileMode(modeInt.Value)
							packItem.ModeOverride = &mode
						}
						entries = append(entries, packItem)
					}

					if err := buildTarFromEntries(entries, tarPath, compress); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "tarList":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'tarList' operation on an empty stack.\n", t.Line, t.Column))
					}

					tarPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot list entries in a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					entries, err := collectTarMetadata(tarPath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					result := NewList(0)
					for _, entry := range entries {
						dict := NewDict()
						dict.Items["name"] = MShellString{entry.Name}
						dict.Items["compressedSize"] = MShellInt{entry.Size}
						dict.Items["uncompressedSize"] = MShellInt{entry.Size}
						dict.Items["isDir"] = MShellBool{entry.IsDir}
						dict.Items["perm"] = MShellInt{int(entry.Mode.Perm())}
						dict.Items["executable"] = MShellBool{entry.Type == "file" && entry.Mode.Perm()&0o111 != 0}
						dict.Items["modified"] = &MShellDateTime{Time: entry.Modified, OriginalString: entry.Modified.Format("2006-01-02T15:04:05")}
						dict.Items["type"] = MShellString{entry.Type}
						dict.Items["linkTarget"] = MShellString{entry.LinkTarget}
						result.Items = append(result.Items, dict)
					}
					stack.Push(result)
				case "tarExtract":
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					optionsDict, ok := obj1.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtract expects an options dictionary. Found %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					destDir, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtract destination must be a string/path. Found %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					tarPath, err := obj3.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtract source must be a string/path. Found %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					options, err := parseZipExtractOptions(optionsDict)
					if err != nil {
						return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					if err := extractTarArchive(tarPath, destDir, options); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "tarExtractEntry":
					optionsObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'tarExtractEntry' operation on an empty stack.\n", t.Line, t.Column))
					}
					destObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry requires four arguments.\n", t.Line, t.Column))
					}
					entryObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry requires four arguments.\n", t.Line, t.Column))
					}
					tarObj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry requires four arguments.\n", t.Line, t.Column))
					}

					optionsDict, ok := optionsObj.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry expects an options dictionary. Found %s.\n", t.Line, t.Column, optionsObj.TypeName()))
					}

					destPath, err := destObj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry destination must be a string/path. Found %s.\n", t.Line, t.Column, destObj.TypeName()))
					}

					entryPath, err := entryObj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry entry name must be a string/path. Found %s.\n", t.Line, t.Column, entryObj.TypeName()))
					}

					tarPath, err := tarObj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarExtractEntry source must be a string/path. Found %s.\n", t.Line, t.Column, tarObj.TypeName()))
					}

					options, err := parseZipExtractEntryOptions(optionsDict)
					if err != nil {
						return state.failErr(err, fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}

					if err := extractTarEntry(tarPath, entryPath, destPath, options); err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
				case "tarRead":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					entryPath, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarRead entry name must be a string/path. Found %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					tarPath, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: tarRead archive path must be a string/path. Found %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					data, found, err := readTarEntry(tarPath, entryPath)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
					}
					if !found {
						stack.Push(&Maybe{obj: nil})
					} else {
						stack.Push(&Maybe{obj: newBinary(data)})
					}
				case "e", "ec", "es":
					// Token Type
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set stderr behavior to lines on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case *MShellList:
						list := objTyped
						switch t.Lexeme {
						case "e":
							list.StderrBehavior = STDERR_LINES
						case "es":
							list.StderrBehavior = STDERR_STRIPPED
						case "ec":
							list.StderrBehavior = STDERR_COMPLETE
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: We haven't implemented the token type '%s' yet.\n", t.Line, t.Column, t.Type))
						}
						stack.Push(list)
					case *MShellPipe:
						pipe := objTyped
						switch t.Lexeme {
						case "e":
							pipe.StderrBehavior = STDERR_LINES
						case "es":
							pipe.StderrBehavior = STDERR_STRIPPED
						case "ec":
							pipe.StderrBehavior = STDERR_COMPLETE
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: We haven't implemented the token type '%s' yet.\n", t.Line, t.Column, t.Type))
						}
						stack.Push(pipe)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set stdout behavior on a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "fileSize":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'fileSize' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the file size of a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					var fileInfo os.FileInfo
					fileInfo, err = os.Stat(path)
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: err.Error()}))
					} else {
						stack.Push(newResult(true, MShellInt{int(fileInfo.Size())}))
					}
				case "modTime":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'modTime' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the modification time of a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					var fileInfo os.FileInfo
					fileInfo, err = os.Stat(path)
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: err.Error()}))
					} else {
						modTime := fileInfo.ModTime()
						stack.Push(newResult(true, &MShellDateTime{Time: modTime, OriginalString: modTime.Format(time.RFC3339)}))
					}
				case "evalSymLinks":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'evalSymLinks' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot evaluate the symlinks of a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					resolved, err := filepath.EvalSymlinks(path)
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: err.Error()}))
					} else {
						stack.Push(newResult(true, MShellPath{Path: resolved}))
					}
				case "linkCount":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'linkCount' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the link count of a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					count, err := fileLinkCount(path)
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: err.Error()}))
					} else {
						stack.Push(newResult(true, MShellInt{count}))
					}
				case "sameFile":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					path2, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sameFile' on a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}
					path1, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sameFile' on a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					// A path that does not exist is not the same file as anything.
					// Any other error means we can't tell, so fail.
					same := true
					var infos [2]os.FileInfo
					for i, p := range []string{path1, path2} {
						infos[i], err = os.Stat(p)
						if err != nil {
							if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
								same = false
								break
							}
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error in 'sameFile' reading %s: %s\n", t.Line, t.Column, p, err.Error()))
						}
					}
					if same {
						same = os.SameFile(infos[0], infos[1])
					}
					stack.Push(MShellBool{same})
				case "hardLinks":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'hardLinks' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the hard links of a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					names, err := fileHardLinks(path)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error in 'hardLinks' for %s: %s\n", t.Line, t.Column, path, err.Error()))
					}

					list := NewList(len(names))
					for i, name := range names {
						list.Items[i] = MShellPath{Path: name}
					}
					stack.Push(list)
				case "lsDir":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'lsDir' operation on an empty stack.\n", t.Line, t.Column))
					}
					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the files in a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					// Get all the items in the directory
					files, err := os.ReadDir(path)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error getting items in directory %s: %s\n", t.Line, t.Column, path, err.Error()))
					}

					// Create a new list and add the files to it, full paths
					newList := NewList(0)
					for _, file := range files {
						newList.Items = append(newList.Items, MShellPath{filepath.Join(path, file.Name())})
					}

					stack.Push(newList)
				case "runtime":
					// Place the name of the current OS runtime on the stack
					stack.Push(MShellString{runtime.GOOS})
				case "sort", "sortV":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sort' operation on an empty stack.\n", t.Line, t.Column))
					}

					// Check that obj1 is a list
					list, ok := obj1.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot sort a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					var sortedList *MShellList

					if t.Lexeme == "sortV" || t.Lexeme == "sortVu" {
						sortedList, err = SortListFunc(list, VersionSortComparer)
					} else {
						sortedList, err = SortList(list)
					}

					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					stack.Push(sortedList)
				case "sortBy":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					sourceGrid, sourceIndices, err := getGridSourceAndIndices(obj2)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: sortBy requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					var colNames []string
					switch spec := obj1.(type) {
					case MShellString:
						colNames = []string{spec.Content}
					case *MShellList:
						colNames = make([]string, len(spec.Items))
						for i, item := range spec.Items {
							s, err := item.CastString()
							if err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: sortBy column names must be strings, got %s.\n", t.Line, t.Column, item.TypeName()))
							}
							colNames[i] = s
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: sortBy requires a column name (str) or list of column names ([str]), got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					if len(colNames) == 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: sortBy requires at least one column name.\n", t.Line, t.Column))
					}

					sortCols := make([]*GridColumn, len(colNames))
					for i, name := range colNames {
						col := sourceGrid.GetColumn(name)
						if col == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, name))
						}
						sortCols[i] = col
					}

					permutation := make([]int, len(sourceIndices))
					copy(permutation, sourceIndices)

					var sortErr error
					sort.SliceStable(permutation, func(a, b int) bool {
						if sortErr != nil {
							return false
						}
						for _, col := range sortCols {
							cmp, err := compareGridCellsForSort(col, permutation[a], permutation[b])
							if err != nil {
								sortErr = err
								return false
							}
							if cmp != 0 {
								return cmp < 0
							}
						}
						return false
					})
					if sortErr != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, sortErr.Error()))
					}

					stack.Push(projectGridAllColumns(sourceGrid, permutation))
				case "seq":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'seq' operation on an empty stack.\n", t.Line, t.Column))
					}
					countObj, ok := obj.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'seq' requires an int, found a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
					// Negative counts produce an empty list, matching the old std.msh definition.
					count := max(countObj.Value, 0)
					if count > maxAllocCount {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: 'seq' cannot make a list of %d items.\n", t.Line, t.Column, count))
					}
					// The final length is known, so fill one slice of exactly that size
					// instead of growing it with append.
					newList := NewList(count)
					for i := range newList.Items {
						newList.Items[i] = MShellInt{i}
					}
					stack.Push(newList)
				case "reverse":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'reverse' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch target := obj.(type) {
					case *MShellList:
						newItems := make([]MShellObject, len(target.Items))
						for i, v := range target.Items {
							newItems[len(target.Items)-1-i] = v
						}
						newList := NewList(0)
						newList.Items = newItems
						stack.Push(newList)
					case *MShellGrid, *MShellGridView:
						sourceGrid, sourceIndices, err := getGridSourceAndIndices(target)
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
						}
						permutation := make([]int, len(sourceIndices))
						for i, idx := range sourceIndices {
							permutation[len(sourceIndices)-1-i] = idx
						}
						stack.Push(projectGridAllColumns(sourceGrid, permutation))
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot reverse a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "sha256sum":
					// Get the SHA256 hash of a file
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sha256sum' operation on an empty stack.\n", t.Line, t.Column))
					}

					path, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the SHA256 hash of a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					// Open the file
					file, err := os.Open(path)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error opening file %s: %s\n", t.Line, t.Column, path, err.Error()))
					}

					// Create a new SHA256 hash
					h := sha256.New()
					// Read the file and write it to the hash
					_, err = io.Copy(h, file)
					file.Close()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error hashing file %s: %s\n", t.Line, t.Column, path, err.Error()))
					}

					// Get the hash sum
					sum := h.Sum(nil)
					// Convert to hex string
					hash := hex.EncodeToString(sum)
					// Push the hash onto the stack
					stack.Push(MShellString{hash})
				case "get":
					// Get a value from string key for a dictionary or GridRow.
					// dict "key" get
					// gridrow "colname" get
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					keyStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The stack parameter for the key is not a string. Found a %s (%s).\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					var value MShellObject
					var ok bool
					switch obj2Typed := obj2.(type) {
					case *MShellDict:
						value, ok = obj2Typed.Items[keyStr]
					case *MShellGridRow:
						value, ok = obj2Typed.Get(keyStr)
					case *MShellGrid:
						value, ok = gridColumnAsList(obj2Typed, keyStr)
					case *MShellGridView:
						value, ok = gridViewColumnAsList(obj2Typed, keyStr)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The stack parameter for 'get' is not a dictionary, GridRow, Grid, or GridView. Found a %s (%s). Key: %s\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString(), keyStr))
					}
					if !ok {
						stack.Push(&Maybe{obj: nil})
					} else {
						maybe := Maybe{obj: value}
						stack.Push(&maybe)
					}
				case "getDef":
					// Get a value from string key for a dictionary.
					// dict "key" default getDef
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					keyStr, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The stack parameter for the dictionary key is not a string. Found a %s (%s).\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					dict, ok := obj3.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The stack parameter for the dictionary in '%s' is not a dictionary. Found a %s (%s). Key: %s\n, Default: %s\n", t.Line, t.Column, t.Lexeme, obj3.TypeName(), obj3.DebugString(), keyStr, obj1.DebugString()))
					}

					value, ok := dict.Items[keyStr]
					if !ok {
						stack.Push(obj1) // Push the default value
					} else {
						stack.Push(value)
					}
				case "set", "setd":
					// Set a value in a dictionary with a string key.
					// dict "key" value set
					value, key, dict, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					keyStr, err := key.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set a value in a %s with a key %s.\n", t.Line, t.Column, dict.TypeName(), keyStr))
					}

					dictObj, ok := dict.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set a value in a %s with a key %s.\n", t.Line, t.Column, dict.TypeName(), keyStr))
					}

					dictObj.Items[keyStr] = value
					if t.Lexeme == "set" {
						stack.Push(dictObj)
					}
				case "keys", "values":
					// Get the keys of a dictionary.
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					dict, ok := obj1.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the %s of a %s.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
					}

					// Create a new list and add the keys to it
					newList := NewList(len(dict.Items))
					i := 0

					switch t.Lexeme {
					case "keys":
						for key := range dict.Items {
							newList.Items[i] = MShellString{key}
							i++
						}
						sort.Slice(newList.Items, func(a, b int) bool {
							return newList.Items[a].(MShellString).Content < newList.Items[b].(MShellString).Content
						})
					case "values":
						for _, value := range dict.Items {
							newList.Items[i] = value
							i++
						}
						sort.Slice(newList.Items, func(a, b int) bool {
							return newList.Items[a].DebugString() < newList.Items[b].DebugString()
						})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: We haven't implemented the token type '%s' yet.\n", t.Line, t.Column, t.Lexeme))
					}

					stack.Push(newList)
				case "gridRows":
					// Get the number of rows in a Grid or GridView.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'gridRows' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case *MShellGrid:
						stack.Push(MShellInt{objTyped.RowCount})
					case *MShellGridView:
						stack.Push(MShellInt{len(objTyped.Indices)})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get rows of a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "gridCols":
					// Get the list of column names from a Grid or GridView.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'gridCols' operation on an empty stack.\n", t.Line, t.Column))
					}

					var grid *MShellGrid
					switch objTyped := obj.(type) {
					case *MShellGrid:
						grid = objTyped
					case *MShellGridView:
						grid = objTyped.Source
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get columns of a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					newList := NewList(len(grid.Columns))
					for i, col := range grid.Columns {
						newList.Items[i] = MShellString{col.Name}
					}
					stack.Push(newList)
				case "gridMeta":
					// Get the grid-level metadata dict from a Grid or GridView.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'gridMeta' operation on an empty stack.\n", t.Line, t.Column))
					}

					var grid *MShellGrid
					switch objTyped := obj.(type) {
					case *MShellGrid:
						grid = objTyped
					case *MShellGridView:
						grid = objTyped.Source
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get metadata of a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					if grid.Meta != nil {
						stack.Push(&Maybe{obj: grid.Meta})
					} else {
						stack.Push(&Maybe{obj: nil})
					}
				case "gridColMeta":
					// Get the column metadata dict from a Grid or GridView.
					// grid "colname" gridColMeta
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					colName, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Column name must be a string, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					var grid *MShellGrid
					switch objTyped := obj2.(type) {
					case *MShellGrid:
						grid = objTyped
					case *MShellGridView:
						grid = objTyped.Source
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get column metadata of a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					col := grid.GetColumn(colName)
					if col == nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
					}

					if col.Meta != nil {
						stack.Push(&Maybe{obj: col.Meta})
					} else {
						stack.Push(&Maybe{obj: nil})
					}
				case "gridCol":
					// Extract a single column as a list.
					// grid "colname" gridCol
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					colName, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Column name must be a string, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					switch objTyped := obj2.(type) {
					case *MShellGrid:
						col := objTyped.GetColumn(colName)
						if col == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
						}
						newList := NewList(objTyped.RowCount)
						for i := 0; i < objTyped.RowCount; i++ {
							newList.Items[i] = col.Get(i)
						}
						stack.Push(newList)
					case *MShellGridView:
						col := objTyped.Source.GetColumn(colName)
						if col == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
						}
						newList := NewList(len(objTyped.Indices))
						for i, idx := range objTyped.Indices {
							newList.Items[i] = col.Get(idx)
						}
						stack.Push(newList)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot extract column from a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}
				case "gridValues":
					// Extract grid values as row-major list of lists, without headers.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'gridValues' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case *MShellGrid:
						newOuterList := NewList(objTyped.RowCount)
						for rowIdx := 0; rowIdx < objTyped.RowCount; rowIdx++ {
							newInnerList := NewList(len(objTyped.Columns))
							for colIdx, col := range objTyped.Columns {
								newInnerList.Items[colIdx] = col.Get(rowIdx)
							}
							newOuterList.Items[rowIdx] = newInnerList
						}
						stack.Push(newOuterList)
					case *MShellGridView:
						newOuterList := NewList(len(objTyped.Indices))
						for rowIdx, sourceRowIdx := range objTyped.Indices {
							newInnerList := NewList(len(objTyped.Source.Columns))
							for colIdx, col := range objTyped.Source.Columns {
								newInnerList.Items[colIdx] = col.Get(sourceRowIdx)
							}
							newOuterList.Items[rowIdx] = newInnerList
						}
						stack.Push(newOuterList)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot extract values from a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "toCsv":
					// Write a list of string rows, or a grid with a header row, as CSV.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toCsv' operation on an empty stack.\n", t.Line, t.Column))
					}
					var out string
					switch objTyped := obj.(type) {
					case *MShellList:
						out, err = rowsToCsv(objTyped)
					case *MShellGrid:
						out, err = gridToCsv(objTyped, nil)
					case *MShellGridView:
						out, err = gridToCsv(objTyped.Source, objTyped.Indices)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toCsv' on a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{out})
				case "toDict":
					// Convert a GridRow to a dictionary.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toDict' operation on an empty stack.\n", t.Line, t.Column))
					}

					gridRow, ok := obj.(*MShellGridRow)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a dictionary.\n", t.Line, t.Column, obj.TypeName()))
					}

					stack.Push(gridRow.ToDict())
				case "gridSetCell":
					// Set a single cell value: grid "colname" rowIdx value gridSetCell -> grid
					value, rowIdx, colName, gridObj, err := stack.Pop4(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					colNameStr, err := colName.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Column name must be a string, got %s.\n", t.Line, t.Column, colName.TypeName()))
					}

					rowIdxInt, ok := rowIdx.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Row index must be an integer, got %s.\n", t.Line, t.Column, rowIdx.TypeName()))
					}

					grid, ok := gridObj.(*MShellGrid)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot set cell in a %s.\n", t.Line, t.Column, gridObj.TypeName()))
					}

					col := grid.GetColumn(colNameStr)
					if col == nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colNameStr))
					}

					idx := rowIdxInt.Value
					if idx < 0 {
						idx = grid.RowCount + idx
					}
					if idx < 0 || idx >= grid.RowCount {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Row index %d out of range for grid with %d rows.\n", t.Line, t.Column, rowIdxInt.Value, grid.RowCount))
					}

					col.Set(idx, value)
					stack.Push(grid)
				case "gridCompact":
					// Materialize a GridView into a real Grid (copy filtered rows).
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'gridCompact' operation on an empty stack.\n", t.Line, t.Column))
					}

					switch objTyped := obj.(type) {
					case *MShellGrid:
						// Already a grid, just push it back
						stack.Push(objTyped)
					case *MShellGridView:
						// Create a new grid from the view
						newGrid := NewGrid()
						newGrid.Meta = objTyped.Source.Meta
						newGrid.RowCount = len(objTyped.Indices)

						for _, srcCol := range objTyped.Source.Columns {
							newCol := NewGridColumn(srcCol.Name, newGrid.RowCount)
							newCol.Meta = srcCol.Meta
							for i, srcIdx := range objTyped.Indices {
								newCol.GenericData[i] = srcCol.Get(srcIdx)
							}
							newGrid.AddColumn(newCol)
						}

						// Optimize column storage
						for _, col := range newGrid.Columns {
							optimizeColumnStorage(col)
						}

						stack.Push(newGrid)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot compact a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "gridAddCol":
					// Add a new column to a grid.
					// grid "colname" [values] gridAddCol -> grid
					// grid "colname" defaultValue gridAddCol -> grid
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					grid, ok := obj3.(*MShellGrid)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: gridAddCol requires a Grid, got %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					colName, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Column name must be a string, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					// Check if column already exists
					if grid.GetColumn(colName) != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' already exists in grid.\n", t.Line, t.Column, colName))
					}

					newCol := NewGridColumn(colName, grid.RowCount)

					// Check if obj1 is a list of values or a default value
					if list, ok := obj1.(*MShellList); ok {
						if len(list.Items) != grid.RowCount {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column values list has %d items but grid has %d rows.\n", t.Line, t.Column, len(list.Items), grid.RowCount))
						}
						for i, item := range list.Items {
							newCol.GenericData[i] = item
						}
					} else {
						// Use obj1 as default value for all rows
						for i := 0; i < grid.RowCount; i++ {
							newCol.GenericData[i] = obj1
						}
					}

					optimizeColumnStorage(newCol)
					grid.AddColumn(newCol)
					stack.Push(grid)
				case "gridRemoveCol":
					// Remove a column from a grid.
					// grid "colname" gridRemoveCol -> grid
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					colName, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Column name must be a string, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					grid, ok := obj2.(*MShellGrid)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: gridRemoveCol requires a Grid, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					colIdx, exists := grid.ColIndex[colName]
					if !exists {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
					}

					// Remove column from slice
					grid.Columns = append(grid.Columns[:colIdx], grid.Columns[colIdx+1:]...)

					// Rebuild ColIndex
					grid.ColIndex = make(map[string]int)
					for i, col := range grid.Columns {
						grid.ColIndex[col.Name] = i
					}

					stack.Push(grid)
				case "gridRenameCol":
					// Rename a column in a grid.
					// grid "oldname" "newname" gridRenameCol -> grid
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					newName, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: New column name must be a string, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					oldName, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Old column name must be a string, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					grid, ok := obj3.(*MShellGrid)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: gridRenameCol requires a Grid, got %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					colIdx, exists := grid.ColIndex[oldName]
					if !exists {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, oldName))
					}

					// Check if new name already exists
					if _, exists := grid.ColIndex[newName]; exists {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' already exists in grid.\n", t.Line, t.Column, newName))
					}

					// Rename column
					grid.Columns[colIdx].Name = newName
					delete(grid.ColIndex, oldName)
					grid.ColIndex[newName] = colIdx

					stack.Push(grid)
				case "updateCol":
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					quote, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol requires a quotation, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					colName, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol column name must be a string, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					grid, sourceIndices, err := getGridSourceAndIndices(obj3)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj3.TypeName()))
					}
					_, isGridView := obj3.(*MShellGridView)

					colIdx, exists := grid.ColIndex[colName]
					if !exists {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
					}

					oldCol := grid.Columns[colIdx]
					if isGridView {
						newGrid := NewGrid()
						newGrid.Meta = grid.Meta
						newGrid.RowCount = len(sourceIndices)

						for _, sourceCol := range grid.Columns {
							newCol := NewGridColumn(sourceCol.Name, len(sourceIndices))
							newCol.Meta = sourceCol.Meta
							newGrid.AddColumn(newCol)
						}

						var updateStack MShellStack
						for newRowIdx, sourceRowIdx := range sourceIndices {
							for oldColIdx, sourceCol := range grid.Columns {
								if oldColIdx == colIdx {
									continue
								}
								newGrid.Columns[oldColIdx].GenericData[newRowIdx] = sourceCol.Get(sourceRowIdx)
							}

							updateStack.resetTo(oldCol.Get(sourceRowIdx))

							result, err := state.EvaluateQuote(quote, &updateStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(updateStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol quotation must return exactly one value, found %d values.\n", t.Line, t.Column, len(updateStack)))
							}

							newVal, _ := updateStack.Pop()
							if isContainerType(newVal) {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol quotation cannot return a container type, got %s.\n", t.Line, t.Column, newVal.TypeName()))
							}
							newGrid.Columns[colIdx].GenericData[newRowIdx] = newVal
						}

						for _, newCol := range newGrid.Columns {
							optimizeColumnStorage(newCol)
						}

						stack.Push(newGrid)
						return SimpleSuccess()
					}

					newCol := NewGridColumn(oldCol.Name, grid.RowCount)
					newCol.Meta = oldCol.Meta

					var updateStack MShellStack
					for _, rowIdx := range sourceIndices {
						updateStack.resetTo(oldCol.Get(rowIdx))

						result, err := state.EvaluateQuote(quote, &updateStack, context, definitions)
						if err != nil {
							return state.CheckedFailure(err.Error())
						}
						if result.ShouldPassResultUpStack() {
							return result
						}
						if len(updateStack) != 1 {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol quotation must return exactly one value, found %d values.\n", t.Line, t.Column, len(updateStack)))
						}

						newVal, _ := updateStack.Pop()
						if isContainerType(newVal) {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: updateCol quotation cannot return a container type, got %s.\n", t.Line, t.Column, newVal.TypeName()))
						}
						newCol.GenericData[rowIdx] = newVal
					}

					// The quotes may have changed the grid (extend adds rows):
					// the new column then no longer fits it.
					if grid.RowCount != len(newCol.GenericData) || grid.ColIndex[colName] != colIdx {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: updateCol: the grid changed while the quotation ran on column '%s'.\n", t.Line, t.Column, colName))
					}
					optimizeColumnStorage(newCol)
					grid.Columns[colIdx] = newCol
					grid.ColIndex[colName] = colIdx
					stack.Push(grid)
				case "select":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					colList, ok := obj1.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: select requires a list of column names, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					sourceGrid, sourceIndices, err := getGridSourceAndIndices(obj2)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: select requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					colNames := make([]string, len(colList.Items))
					seenCols := make(map[string]struct{}, len(colList.Items))
					for i, item := range colList.Items {
						colName, err := item.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: select column names must be strings, got %s.\n", t.Line, t.Column, item.TypeName()))
						}
						if _, exists := seenCols[colName]; exists {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: select column '%s' was requested more than once.\n", t.Line, t.Column, colName))
						}
						if sourceGrid.GetColumn(colName) == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
						}
						seenCols[colName] = struct{}{}
						colNames[i] = colName
					}

					stack.Push(projectGridColumns(sourceGrid, sourceIndices, colNames))
				case "exclude":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					colList, ok := obj1.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: exclude requires a list of column names, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					sourceGrid, sourceIndices, err := getGridSourceAndIndices(obj2)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: exclude requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					excludedCols := make(map[string]struct{}, len(colList.Items))
					for _, item := range colList.Items {
						colName, err := item.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: exclude column names must be strings, got %s.\n", t.Line, t.Column, item.TypeName()))
						}
						if _, exists := excludedCols[colName]; exists {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: exclude column '%s' was requested more than once.\n", t.Line, t.Column, colName))
						}
						if sourceGrid.GetColumn(colName) == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
						}
						excludedCols[colName] = struct{}{}
					}

					colNames := make([]string, 0, len(sourceGrid.Columns)-len(excludedCols))
					for _, col := range sourceGrid.Columns {
						if _, excludeCol := excludedCols[col.Name]; !excludeCol {
							colNames = append(colNames, col.Name)
						}
					}

					stack.Push(projectGridColumns(sourceGrid, sourceIndices, colNames))
				case "derive":
					obj1, obj2, obj3, obj4, err := stack.Pop4(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					quote, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: derive requires a quotation, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					meta, ok := obj2.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: derive requires a column metadata dictionary, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					colName, err := obj3.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: derive column name must be a string, got %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					sourceGrid, sourceIndices, err := getGridSourceAndIndices(obj4)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: derive requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj4.TypeName()))
					}

					if sourceGrid.GetColumn(colName) != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' already exists in grid.\n", t.Line, t.Column, colName))
					}

					colNames := make([]string, len(sourceGrid.Columns))
					for i, col := range sourceGrid.Columns {
						colNames[i] = col.Name
					}
					newGrid := projectGridColumns(sourceGrid, sourceIndices, colNames)

					newCol := NewGridColumn(colName, len(sourceIndices))
					newCol.Meta = meta
					var deriveStack MShellStack
					for rowIdx, srcIdx := range sourceIndices {
						row := &MShellGridRow{Grid: sourceGrid, RowIndex: srcIdx}
						deriveStack.resetTo(row)

						result, err := state.EvaluateQuote(quote, &deriveStack, context, definitions)
						if err != nil {
							return state.CheckedFailure(err.Error())
						}
						if result.ShouldPassResultUpStack() {
							return result
						}
						if len(deriveStack) == 0 {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: derive quotation returned empty stack.\n", t.Line, t.Column))
						}
						if len(deriveStack) != 1 {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: derive quotation must return exactly one value, found %d values.\n", t.Line, t.Column, len(deriveStack)))
						}

						derivedVal, _ := deriveStack.Pop()
						newCol.GenericData[rowIdx] = derivedVal
					}

					optimizeColumnStorage(newCol)
					newGrid.AddColumn(newCol)
					stack.Push(newGrid)
				case "groupBy":
					if len(*stack) < 2 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'groupBy' operation on a stack with less than two items.\n", t.Line, t.Column))
					}

					top := (*stack)[len(*stack)-1]
					if quote, ok := top.(*MShellQuotation); ok {
						obj1, obj2, err := stack.Pop2(t)
						if err != nil {
							return state.TypeMismatch(err.Error())
						}

						list, ok := obj2.(*MShellList)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: list groupBy requires a list below the quotation, got %s.\n", t.Line, t.Column, obj2.TypeName()))
						}

						quote = obj1.(*MShellQuotation)
						groups := NewDict()
						var groupStack MShellStack
						for _, item := range list.Items {
							groupStack.resetTo(item)

							result, err := state.EvaluateQuote(quote, &groupStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(groupStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: list groupBy quotation must return exactly one value, found %d values.\n", t.Line, t.Column, len(groupStack)))
							}

							keyObj, _ := groupStack.Pop()
							key, err := keyObj.CastString()
							if err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: list groupBy quotation must return a string key, got %s.\n", t.Line, t.Column, keyObj.TypeName()))
							}

							groupList, ok := groups.Items[key].(*MShellList)
							if !ok {
								groupList = NewList(0)
								groups.Items[key] = groupList
							}
							groupList.Items = append(groupList.Items, item)
						}

						stack.Push(groups)
						return SimpleSuccess()
					}

					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					aggList, ok := obj1.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: grid groupBy requires a list of aggregation specs, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					keyList, ok := obj2.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: grid groupBy requires a list of key column names, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					sourceGrid, sourceIndices, err := getGridSourceAndIndices(obj3)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: grid groupBy requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					keyCols := make([]string, len(keyList.Items))
					seenKeyCols := make(map[string]struct{}, len(keyList.Items))
					for i, item := range keyList.Items {
						colName, err := item.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: groupBy key column names must be strings, got %s.\n", t.Line, t.Column, item.TypeName()))
						}
						if _, exists := seenKeyCols[colName]; exists {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: groupBy key column '%s' was requested more than once.\n", t.Line, t.Column, colName))
						}
						if sourceGrid.GetColumn(colName) == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
						}
						seenKeyCols[colName] = struct{}{}
						keyCols[i] = colName
					}

					aggSpecs, err := parseGridGroupByAggSpecs(aggList)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s.\n", t.Line, t.Column, err.Error()))
					}

					outputNames := make(map[string]struct{}, len(keyCols)+len(aggSpecs))
					for _, keyCol := range keyCols {
						outputNames[keyCol] = struct{}{}
					}
					for _, aggSpec := range aggSpecs {
						if _, exists := outputNames[aggSpec.Name]; exists {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: groupBy output column '%s' is duplicated or conflicts with a key column.\n", t.Line, t.Column, aggSpec.Name))
						}
						outputNames[aggSpec.Name] = struct{}{}
					}

					groupOrder, err := groupGridRows(sourceGrid, sourceIndices, keyCols)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s.\n", t.Line, t.Column, err.Error()))
					}

					newGrid := NewGrid()
					newGrid.Meta = sourceGrid.Meta
					newGrid.RowCount = len(groupOrder)

					for _, keyColName := range keyCols {
						sourceCol := sourceGrid.GetColumn(keyColName)
						newCol := NewGridColumn(keyColName, newGrid.RowCount)
						newCol.Meta = sourceCol.Meta
						newGrid.AddColumn(newCol)
					}
					for _, aggSpec := range aggSpecs {
						newCol := NewGridColumn(aggSpec.Name, newGrid.RowCount)
						newCol.Meta = aggSpec.Meta
						newGrid.AddColumn(newCol)
					}

					for rowIdx, groupIndices := range groupOrder {
						firstSrcIdx := groupIndices[0]
						for keyColIdx, keyColName := range keyCols {
							sourceCol := sourceGrid.GetColumn(keyColName)
							newGrid.Columns[keyColIdx].GenericData[rowIdx] = sourceCol.Get(firstSrcIdx)
						}

						groupView := &MShellGridView{Source: sourceGrid, Indices: groupIndices}
						var aggStack MShellStack
						for aggIdx, aggSpec := range aggSpecs {
							aggStack.resetTo(groupView)

							result, err := state.EvaluateQuote(aggSpec.Quote, &aggStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(aggStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: groupBy aggregation '%s' must return exactly one value, found %d values.\n", t.Line, t.Column, aggSpec.Name, len(aggStack)))
							}

							aggVal, _ := aggStack.Pop()
							if isContainerType(aggVal) {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: groupBy aggregation '%s' cannot return a container type, got %s.\n", t.Line, t.Column, aggSpec.Name, aggVal.TypeName()))
							}
							newGrid.Columns[len(keyCols)+aggIdx].GenericData[rowIdx] = aggVal
						}
					}

					for _, col := range newGrid.Columns {
						optimizeColumnStorage(col)
					}

					stack.Push(newGrid)
				case "pivot":
					if len(*stack) < 4 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'pivot' operation on a stack with less than four items.\n", t.Line, t.Column))
					}

					obj1, obj2, obj3, obj4, err := stack.Pop4(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					quote, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot requires a quotation on top of the stack, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					colKeyName, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot requires a string column-key name, got %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					rowKeyList, ok := obj3.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot requires a list of row-key column names, got %s.\n", t.Line, t.Column, obj3.TypeName()))
					}

					sourceGrid, sourceIndices, err := getGridSourceAndIndices(obj4)
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot requires a Grid or GridView, got %s.\n", t.Line, t.Column, obj4.TypeName()))
					}

					rowKeyCols := make([]string, len(rowKeyList.Items))
					seenRowKeyCols := make(map[string]struct{}, len(rowKeyList.Items))
					for i, item := range rowKeyList.Items {
						colName, err := item.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot row-key column names must be strings, got %s.\n", t.Line, t.Column, item.TypeName()))
						}
						if _, exists := seenRowKeyCols[colName]; exists {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: pivot row-key column '%s' was requested more than once.\n", t.Line, t.Column, colName))
						}
						if sourceGrid.GetColumn(colName) == nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colName))
						}
						seenRowKeyCols[colName] = struct{}{}
						rowKeyCols[i] = colName
					}

					if _, exists := seenRowKeyCols[colKeyName]; exists {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: pivot column-key '%s' cannot also be a row-key.\n", t.Line, t.Column, colKeyName))
					}

					colKeyCol := sourceGrid.GetColumn(colKeyName)
					if colKeyCol == nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Column '%s' not found in grid.\n", t.Line, t.Column, colKeyName))
					}

					type pivotBucketKey struct {
						rowGroupIdx int
						colName     string
					}

					rowGroupIds, rowGroupCount, rowKeyErr := gridGroupIds(sourceGrid, sourceIndices, rowKeyCols)
					if rowKeyErr != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: %s.\n", t.Line, t.Column, rowKeyErr.Error()))
					}
					rowFirstSrcIdx := make([]int, 0, rowGroupCount)
					colNameSet := make(map[string]struct{})
					buckets := make(map[pivotBucketKey][]int)

					for p, srcIdx := range sourceIndices {
						rowGroupIdx := int(rowGroupIds[p])
						if rowGroupIdx == len(rowFirstSrcIdx) {
							rowFirstSrcIdx = append(rowFirstSrcIdx, srcIdx)
						}

						colVal := colKeyCol.Get(srcIdx)
						colStr, ok := colVal.(MShellString)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot column-key column '%s' must contain only strings, found %s at row %d.\n", t.Line, t.Column, colKeyName, colVal.TypeName(), srcIdx))
						}

						colNameSet[colStr.Content] = struct{}{}
						bk := pivotBucketKey{rowGroupIdx: rowGroupIdx, colName: colStr.Content}
						buckets[bk] = append(buckets[bk], srcIdx)
					}

					pivotedColNames := make([]string, 0, len(colNameSet))
					for name := range colNameSet {
						pivotedColNames = append(pivotedColNames, name)
					}
					sort.Slice(pivotedColNames, func(i, j int) bool {
						return VersionSortComparer(pivotedColNames[i], pivotedColNames[j]) < 0
					})

					for _, name := range pivotedColNames {
						if _, exists := seenRowKeyCols[name]; exists {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: pivot column-key value '%s' collides with a row-key column name.\n", t.Line, t.Column, name))
						}
					}

					newGrid := NewGrid()
					newGrid.Meta = sourceGrid.Meta
					newGrid.RowCount = len(rowFirstSrcIdx)

					for _, keyColName := range rowKeyCols {
						sourceCol := sourceGrid.GetColumn(keyColName)
						newCol := NewGridColumn(keyColName, newGrid.RowCount)
						newCol.Meta = sourceCol.Meta
						for rowIdx, srcIdx := range rowFirstSrcIdx {
							newCol.GenericData[rowIdx] = sourceCol.Get(srcIdx)
						}
						newGrid.AddColumn(newCol)
					}

					for _, colName := range pivotedColNames {
						newCol := NewGridColumn(colName, newGrid.RowCount)
						var aggStack MShellStack
						for rowGroupIdx := 0; rowGroupIdx < newGrid.RowCount; rowGroupIdx++ {
							srcIndices, has := buckets[pivotBucketKey{rowGroupIdx: rowGroupIdx, colName: colName}]
							if !has {
								newCol.GenericData[rowGroupIdx] = &Maybe{obj: nil}
								continue
							}

							groupView := &MShellGridView{Source: sourceGrid, Indices: srcIndices}
							aggStack.resetTo(groupView)

							result, err := state.EvaluateQuote(quote, &aggStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(aggStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot aggregation for column '%s' must return exactly one value, found %d values.\n", t.Line, t.Column, colName, len(aggStack)))
							}

							aggVal, _ := aggStack.Pop()
							if isContainerType(aggVal) {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: pivot aggregation for column '%s' cannot return a container type, got %s.\n", t.Line, t.Column, colName, aggVal.TypeName()))
							}
							newCol.GenericData[rowGroupIdx] = aggVal
						}
						newGrid.AddColumn(newCol)
					}

					for _, col := range newGrid.Columns {
						optimizeColumnStorage(col)
					}

					stack.Push(newGrid)
				case "leftJoin":
					result := state.executeGridJoin(t, stack, joinLeft, context, definitions)
					if result.ShouldPassResultUpStack() {
						return result
					}
				case "outerJoin":
					result := state.executeGridJoin(t, stack, joinOuter, context, definitions)
					if result.ShouldPassResultUpStack() {
						return result
					}
				case "reMatch":
					// Match a regex against a string
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					regexStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot match a regex against a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					str, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot match a regex against a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}

					re, err := regexp.Compile(regexStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error compiling regex '%s': %s\n", t.Line, t.Column, regexStr, err.Error()))
					}

					matches := re.FindStringSubmatch(str)
					if matches == nil {
						stack.Push(MShellBool{false})
					} else {
						stack.Push(MShellBool{true})
					}
				case "reReplace":
					// Replace a regex in a string, fullString regex replacement
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					replacement, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a replacement string.\n", t.Line, t.Column, obj1.TypeName()))
					}

					regexStr, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a regex.\n", t.Line, t.Column, obj2.TypeName()))
					}

					str, err := obj3.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a string to replace in.\n", t.Line, t.Column, obj3.TypeName()))
					}

					re, err := regexp.Compile(regexStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error compiling regex '%s': %s\n", t.Line, t.Column, regexStr, err.Error()))
					}

					newStr := re.ReplaceAllString(str, replacement)
					stack.Push(MShellString{newStr})
				case "reFindAll":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					regexStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a regex.\n", t.Line, t.Column, obj1.TypeName()))
					}

					str, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a string to find all in.\n", t.Line, t.Column, obj2.TypeName()))
					}

					re, err := regexp.Compile(regexStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error compiling regex '%s': %s\n", t.Line, t.Column, regexStr, err.Error()))
					}

					matches := re.FindAllStringSubmatch(str, -1)
					matchList := NewList(0)
					for _, groupMatches := range matches {
						innerList := NewList(0)
						for _, groupMatch := range groupMatches {
							innerList.Items = append(innerList.Items, MShellString{groupMatch})
						}
						matchList.Items = append(matchList.Items, innerList)
					}

					stack.Push(matchList)
				case "reFindAllIndex":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					regexStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a regex.\n", t.Line, t.Column, obj1.TypeName()))
					}

					str, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a string to find all in.\n", t.Line, t.Column, obj2.TypeName()))
					}

					re, err := regexp.Compile(regexStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error compiling regex '%s': %s\n", t.Line, t.Column, regexStr, err.Error()))
					}

					matches := re.FindAllStringSubmatchIndex(str, -1)
					matchList := NewList(0)
					for _, groupMatches := range matches {
						innerList := NewList(0)
						for _, groupMatch := range groupMatches {
							innerList.Items = append(innerList.Items, MShellInt{groupMatch})
						}
						matchList.Items = append(matchList.Items, innerList)
					}

					stack.Push(matchList)
				case "reSplit":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					regexStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a regex.\n", t.Line, t.Column, obj1.TypeName()))
					}

					str, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot use a %s as a string to split.\n", t.Line, t.Column, obj2.TypeName()))
					}

					re, err := regexp.Compile(regexStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error compiling regex '%s': %s\n", t.Line, t.Column, regexStr, err.Error()))
					}

					parts := re.Split(str, -1)
					resultList := NewList(len(parts))
					for i, part := range parts {
						resultList.Items[i] = MShellString{part}
					}

					stack.Push(resultList)
				case "parseCsv":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'parseCsv' operation on an empty stack.\n", t.Line, t.Column))
					}

					// A path names a file, read as UTF-8; a string is the contents.
					var reader *csv.Reader
					var file *os.File
					switch obj1Typed := obj1.(type) {
					case MShellPath:
						path, _ := obj1.CastString()
						file, err = os.Open(path)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error opening file %s: %s\n", t.Line, t.Column, path, err.Error()))
						}
						reader = csv.NewReader(file)
					case MShellString:
						// Create a new CSV reader directly from the string contents
						reader = csv.NewReader(strings.NewReader(obj1Typed.Content))
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot parse a %s as CSV.\n", t.Line, t.Column, obj1.TypeName()))
					}
					reader.FieldsPerRecord = -1

					// Create a new list and add the records to it
					newOuterList := NewList(0)

					// TODO: They are going to force me to roll my own CSV parser.
					// For now, going to have to deal with the skipped empty lines.
					for {
						record, err := reader.Read()
						if err == io.EOF {
							break
						} else if err != nil {
							file.Close()
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading CSV: %s\n", t.Line, t.Column, err.Error()))
						}
						// Turn record into MShellList of strings
						newInnerList := NewList(len(record))
						for i, val := range record {
							newInnerList.Items[i] = MShellString{val}
						}

						newOuterList.Items = append(newOuterList.Items, newInnerList)
					}
					stack.Push(newOuterList)
					file.Close()
				case "toGrid":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toGrid' operation on an empty stack.\n", t.Line, t.Column))
					}

					rows, ok := obj.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: toGrid requires a list of rows, got %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					grid, err := buildGridFromStringRows(rows)
					if err != nil {
						return state.failErr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}

					stack.Push(grid)
				case "parseJson":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'parseJson' operation on an empty stack.\n", t.Line, t.Column))
					}

					// A path names a file, read as UTF-8; a string is the contents.
					var jsonData []byte
					switch obj1Typed := obj1.(type) {
					case MShellPath:
						path, _ := obj1.CastString()
						file, err := os.Open(path)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error opening file %s: %s\n", t.Line, t.Column, path, err.Error()))
						}

						jsonData, err = io.ReadAll(file)
						file.Close()
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file %s: %s\n", t.Line, t.Column, path, err.Error()))
						}

					case MShellString:
						// Create a new JSON reader directly from the string contents
						jsonData = []byte(obj1Typed.Content)
					case MShellBinary:
						binaryData := obj1Typed.Data
						if !utf8.Valid(binaryData) {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error parsing JSON: input is not valid UTF-8.\n", t.Line, t.Column))
						}
						jsonData = binaryData
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot parse a %s as JSON.\n", t.Line, t.Column, obj1.TypeName()))
					}

					parsedData, err := decodeJson(jsonData)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error parsing JSON: %s\n", t.Line, t.Column, err.Error()))
					}

					// Convert the parsed data to analgous MShell types
					resultObj := ParseJsonObjToMshell(parsedData)
					stack.Push(resultObj)
				case "parseToml":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'parseToml' operation on an empty stack.\n", t.Line, t.Column))
					}

					// A path names a file, read as UTF-8; a string is the contents.
					// Text that is not valid TOML gives err with why; a file that
					// cannot be read is still a failure.
					var tomlData string
					switch obj1Typed := obj1.(type) {
					case MShellPath:
						path, _ := obj1.CastString()
						data, err := os.ReadFile(path)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file %s: %s\n", t.Line, t.Column, path, err.Error()))
						}
						tomlData = string(data)
					case MShellString:
						tomlData = obj1Typed.Content
					case MShellBinary:
						tomlData = string(obj1Typed.Data)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot parse a %s as TOML.\n", t.Line, t.Column, obj1.TypeName()))
					}

					dict, err := decodeToml(tomlData)
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: err.Error()}))
					} else {
						stack.Push(newResult(true, dict))
					}
				case "parseExcel":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'parseExcel' operation on an empty stack.\n", t.Line, t.Column))
					}

					var xlsxData []byte
					switch obj1Typed := obj1.(type) {
					case MShellPath:
						p, _ := obj1.CastString()
						xlsxData, err = os.ReadFile(p)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file %s: %s\n", t.Line, t.Column, p, err.Error()))
						}
					case MShellBinary:
						xlsxData = obj1Typed.Data
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'parseExcel' expects a Path or Binary, got a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					sheets, err := parseExcelBytes(xlsxData)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error parsing Excel: %s\n", t.Line, t.Column, err.Error()))
					}
					stack.Push(sheets)
				case "toJson":
					// Convert an object to JSON
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toJson' operation on an empty stack.\n", t.Line, t.Column))
					}

					jsonStr, err := renderOrError(obj1, flavorJson)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{jsonStr})
				case "toJsonFractured":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toJsonFractured' operation on an empty stack.\n", t.Line, t.Column))
					}

					jsonStr, err := renderOrError(obj1, flavorJson)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}
					fractured, err := fracturedJson(jsonStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{fractured})
				case "toJsonLong":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'toJsonLong' operation on an empty stack.\n", t.Line, t.Column))
					}

					jsonStr, err := renderOrError(obj1, flavorJson)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}
					long, err := longJson(jsonStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{long})
				case "typeof":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'typeof' operation on an empty stack.\n", t.Line, t.Column))
					}

					stack.Push(MShellString{obj1.TypeName()})

				case "dbg":
					// Static-only checker hint; no runtime work.
				case "utcToCst":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'utcToCst' operation on an empty stack.\n", t.Line, t.Column))
					}

					// Convert the datetime to CST from assumed UTC
					dateTimeObj, ok := obj1.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to CST.\n", t.Line, t.Column, obj1.TypeName()))
					}

					// Convert to CST
					cstLocation, err := time.LoadLocation("America/Chicago")
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error loading CST location: %s\n", t.Line, t.Column, err.Error()))
					}

					// Push a new object: the input may be shared, such as a variable or a literal.
					stack.Push(&MShellDateTime{Time: dateTimeObj.Time.In(cstLocation)})
				case "cstToUtc":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'cstToUtc' operation on an empty stack.\n", t.Line, t.Column))
					}

					// Convert the datetime to UTC from assumed CST
					dateTimeObj, ok := obj1.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to UTC.\n", t.Line, t.Column, obj1.TypeName()))
					}

					cstLocation, err := time.LoadLocation("America/Chicago")
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error loading CST location: %s\n", t.Line, t.Column, err.Error()))
					}

					cstTime := time.Date(
						dateTimeObj.Time.Year(),
						dateTimeObj.Time.Month(),
						dateTimeObj.Time.Day(),
						dateTimeObj.Time.Hour(),
						dateTimeObj.Time.Minute(),
						dateTimeObj.Time.Second(),
						dateTimeObj.Time.Nanosecond(),
						cstLocation,
					)
					stack.Push(&MShellDateTime{Time: cstTime.In(time.UTC)})
				case "floor":
					// Round a number down to the nearest integer
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'floor' operation on an empty stack.\n", t.Line, t.Column))
					}

					if obj1.IsNumeric() {
						switch num := obj1.(type) {
						case MShellInt:
							stack.Push(num)
						case MShellFloat:
							stack.Push(MShellInt{int(math.Floor(num.Value))})
						default:
							floatVal := obj1.FloatNumeric()
							stack.Push(MShellInt{int(math.Floor(floatVal))})
						}
					} else {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot floor a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}
				case "ceil":
					// Round a number up to the nearest integer
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'ceil' operation on an empty stack.\n", t.Line, t.Column))
					}

					if obj1.IsNumeric() {
						switch num := obj1.(type) {
						case MShellInt:
							stack.Push(num)
						case MShellFloat:
							stack.Push(MShellInt{int(math.Ceil(num.Value))})
						default:
							floatVal := obj1.FloatNumeric()
							stack.Push(MShellInt{int(math.Ceil(floatVal))})
						}
					} else {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot ceil a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}
				case "round":
					// Round a float to the nearest integer
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'round' operation on an empty stack.\n", t.Line, t.Column))
					}

					if obj1.IsNumeric() {
						floatVal := obj1.FloatNumeric()
						rounded := int(math.Round(floatVal))
						stack.Push(MShellInt{rounded})
					} else {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot round a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}
				case "sin":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sin' operation on an empty stack.\n", t.Line, t.Column))
					}

					floatObj, ok := obj1.(MShellFloat)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The parameter in 'sin' is expected to be a float, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					stack.Push(MShellFloat{Value: math.Sin(floatObj.Value)})
				case "arctan":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'arctan' operation on an empty stack.\n", t.Line, t.Column))
					}

					floatObj, ok := obj1.(MShellFloat)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The parameter in 'arctan' is expected to be a float, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					stack.Push(MShellFloat{Value: math.Atan(floatObj.Value)})
				case "pow":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// obj1 is the exponent, obj2 is the base.
					switch exponent := obj1.(type) {
					case MShellInt:
						base, ok := obj2.(MShellInt)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot raise a %s to an integer exponent. Use 'toFloat' / 'toInt' to convert explicitly — 'pow' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
						}

						if exponent.Value < 0 {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot raise the integer %d to the negative exponent %d, the result is not an integer. Use floats instead.\n", t.Line, t.Column, base.Value, exponent.Value))
						}

						result := 1
						if base.Value == 0 || base.Value == 1 || base.Value == -1 {
							// These never overflow, so do not loop over a possibly huge exponent.
							if exponent.Value > 0 {
								result = base.Value
								if base.Value == -1 && exponent.Value%2 == 0 {
									result = 1
								}
							}
						} else {
							// The base is at least 2 in size, so this stops within 64 multiplications.
							for i := 0; i < exponent.Value; i++ {
								next := result * base.Value
								if next/base.Value != result {
									return state.CheckedFailure(fmt.Sprintf("%d:%d: %d to the power %d does not fit in an integer. Use floats instead.\n", t.Line, t.Column, base.Value, exponent.Value))
								}
								result = next
							}
						}

						stack.Push(MShellInt{Value: result})
					case MShellFloat:
						base, ok := obj2.(MShellFloat)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot raise a %s to a float exponent. Use 'toFloat' / 'toInt' to convert explicitly — 'pow' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
						}

						stack.Push(MShellFloat{Value: math.Pow(base.Value, exponent.Value)})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The exponent in 'pow' is expected to be an integer or a float, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}
				case "ln":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'ln' operation on an empty stack.\n", t.Line, t.Column))
					}

					floatObj, ok := obj1.(MShellFloat)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The parameter in 'ln' is expected to be a float, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					stack.Push(MShellFloat{Value: math.Log(floatObj.Value)})
				case "random":
					stack.Push(MShellFloat{Value: rand.Float64()})
				case "randomFixed":
					stack.Push(MShellFloat{Value: randomFixedRand.Float64()})
				case "sqrt":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sqrt' operation on an empty stack.\n", t.Line, t.Column))
					}

					floatObj, ok := obj1.(MShellFloat)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The parameter in 'sqrt' is expected to be a float, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					stack.Push(MShellFloat{Value: math.Sqrt(floatObj.Value)})
				case "abs":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'abs' operation on an empty stack.\n", t.Line, t.Column))
					}
					switch v := obj.(type) {
					case MShellInt:
						if v.Value < 0 {
							stack.Push(MShellInt{-v.Value})
						} else {
							stack.Push(v)
						}
					case MShellFloat:
						if v.Value < 0 {
							stack.Push(MShellFloat{-v.Value})
						} else {
							stack.Push(v)
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'abs' requires int or float, found a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "max2", "min2":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					takeFirst := false // whether to keep obj2 (first arg, deeper on stack)
					switch a := obj2.(type) {
					case MShellInt:
						b, ok := obj1.(MShellInt)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' requires both operands to be the same numeric type; got int and %s.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
						}
						if t.Lexeme == "max2" {
							takeFirst = a.Value >= b.Value
						} else {
							takeFirst = a.Value <= b.Value
						}
					case MShellFloat:
						b, ok := obj1.(MShellFloat)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' requires both operands to be the same numeric type; got float and %s.\n", t.Line, t.Column, t.Lexeme, obj1.TypeName()))
						}
						if t.Lexeme == "max2" {
							takeFirst = a.Value >= b.Value
						} else {
							takeFirst = a.Value <= b.Value
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' requires int or float, found a %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName()))
					}
					if takeFirst {
						stack.Push(obj2)
					} else {
						stack.Push(obj1)
					}
				case "max", "min", "sum":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}
					list, ok := obj.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' requires a list, found a %s.\n", t.Line, t.Column, t.Lexeme, obj.TypeName()))
					}
					if len(list.Items) == 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot '%s' an empty list.\n", t.Line, t.Column, t.Lexeme))
					}
					switch first := list.Items[0].(type) {
					case MShellInt:
						acc := first.Value
						for i, item := range list.Items[1:] {
							v, ok := item.(MShellInt)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' on int list found a %s at index %d.\n", t.Line, t.Column, t.Lexeme, item.TypeName(), i+1))
							}
							switch t.Lexeme {
							case "max":
								if v.Value > acc {
									acc = v.Value
								}
							case "min":
								if v.Value < acc {
									acc = v.Value
								}
							case "sum":
								acc += v.Value
							}
						}
						stack.Push(MShellInt{acc})
					case MShellFloat:
						acc := first.Value
						for i, item := range list.Items[1:] {
							v, ok := item.(MShellFloat)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' on float list found a %s at index %d.\n", t.Line, t.Column, t.Lexeme, item.TypeName(), i+1))
							}
							switch t.Lexeme {
							case "max":
								if v.Value > acc {
									acc = v.Value
								}
							case "min":
								if v.Value < acc {
									acc = v.Value
								}
							case "sum":
								acc += v.Value
							}
						}
						stack.Push(MShellFloat{acc})
					case *MShellDateTime:
						if t.Lexeme == "sum" {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' is not supported on a list of DateTime.\n", t.Line, t.Column, t.Lexeme))
						}
						acc := first
						for i, item := range list.Items[1:] {
							v, ok := item.(*MShellDateTime)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' on DateTime list found a %s at index %d.\n", t.Line, t.Column, t.Lexeme, item.TypeName(), i+1))
							}
							switch t.Lexeme {
							case "max":
								if v.Time.After(acc.Time) {
									acc = v
								}
							case "min":
								if v.Time.Before(acc.Time) {
									acc = v
								}
							}
						}
						stack.Push(acc)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' requires a list of int, float, or DateTime, found a list of %s.\n", t.Line, t.Column, t.Lexeme, first.TypeName()))
					}
				case "toFixed":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					obj1Int, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The number of decimal places parameter in toFixed is not an integer. Found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					if obj1Int.Value < 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: The number of decimal places in toFixed cannot be negative. Found %d.\n", t.Line, t.Column, obj1Int.Value))
					}

					if !obj2.IsNumeric() {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: For '%s', cannot convert a %s (%s) to a number.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj2.DebugString()))
					}

					floatVal := obj2.FloatNumeric()

					stack.Push(MShellString{fmt.Sprintf("%.*f", obj1Int.Value, floatVal)})
				case "countSubStr":
					// Count the number of times a substring appears in a string
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					subStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in countSubStr is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					str, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in countSubStr is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					count := strings.Count(str, subStr)
					stack.Push(MShellInt{count})
				case "uniq":
					// Remove duplicates from a list
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'uniq' operation on an empty stack.\n", t.Line, t.Column))
					}

					if _, ok := obj1.(*MShellList); !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot remove duplicates from a %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					listObj := obj1.(*MShellList)

					newList := NewList(0)
					stringsSeen := make(map[string]any)
					pathsSeen := make(map[string]any)
					intsSeen := make(map[int]any)
					floatsSeen := make(map[float64]any)
					dateTimesSeen := make(map[time.Time]any)

					for i, item := range listObj.Items {
						switch itemTyped := item.(type) {
						case MShellString:
							strItem := itemTyped
							if _, ok := stringsSeen[strItem.Content]; !ok {
								newList.Items = append(newList.Items, strItem)
								stringsSeen[strItem.Content] = nil
							}
						case MShellPath:
							pathItem := itemTyped
							if _, ok := pathsSeen[pathItem.Path]; !ok {
								newList.Items = append(newList.Items, pathItem)
								pathsSeen[pathItem.Path] = nil
							}
						case MShellInt:
							intItem := itemTyped
							if _, ok := intsSeen[intItem.Value]; !ok {
								newList.Items = append(newList.Items, intItem)
								intsSeen[intItem.Value] = nil
							}
						case MShellFloat:
							floatItem := itemTyped
							if _, ok := floatsSeen[floatItem.Value]; !ok {
								newList.Items = append(newList.Items, floatItem)
								floatsSeen[floatItem.Value] = nil
							}
						case *MShellDateTime:
							dateTimeItem := itemTyped
							if _, ok := dateTimesSeen[dateTimeItem.Time]; !ok {
								newList.Items = append(newList.Items, dateTimeItem)
								dateTimesSeen[dateTimeItem.Time] = nil
							}
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot remove duplicates from a list with a %s at index %d (%s).\n", t.Line, t.Column, item.TypeName(), i, item.DebugString()))
						}
					}

					stack.Push(newList)
				case "none":
					stack.Push(&Maybe{obj: nil})
				case "null":
					stack.Push(MShellNull{})
				case "just":
					o, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'just' operation on an empty stack.\n", t.Line, t.Column))
					}
					stack.Push(&Maybe{obj: o})
				case "findMap", "linearSearch":
					// Run the quote on each list element in order, each on its own
					// stack, and stop at the first match. findMap's quote returns a
					// Maybe and the first one that is not none is the result.
					// linearSearch's quote returns a bool and the result is the
					// first element it is true for.
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					fn, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in '%s' is expected to be a function, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj1.TypeName(), obj1.DebugString()))
					}
					listObj, ok := obj2.(*MShellList)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in '%s' is expected to be a list, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj2.DebugString()))
					}

					isFindMap := t.Lexeme == "findMap"
					var found MShellObject
					var searchStack MShellStack
					for _, item := range listObj.Items {
						searchStack.resetTo(item)
						result, err := state.EvaluateQuote(fn, &searchStack, context, definitions)
						if err != nil {
							return state.CheckedFailure(err.Error())
						}
						if result.ShouldPassResultUpStack() {
							return result
						}
						if len(searchStack) != 1 {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in '%s' did not return a single value, found %d values.\n", t.Line, t.Column, t.Lexeme, len(searchStack)))
						}

						if isFindMap {
							maybe, ok := searchStack[0].(*Maybe)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'findMap' did not return a Maybe, found a %s (%s).\n", t.Line, t.Column, searchStack[0].TypeName(), searchStack[0].DebugString()))
							}
							if maybe.obj != nil {
								found = maybe
								break
							}
						} else {
							matched, ok := searchStack[0].(MShellBool)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'linearSearch' did not return a bool, found a %s (%s).\n", t.Line, t.Column, searchStack[0].TypeName(), searchStack[0].DebugString()))
							}
							if matched.Value {
								found = &Maybe{obj: item}
								break
							}
						}
					}

					if found == nil {
						found = &Maybe{obj: nil}
					}
					stack.Push(found)
				case "filter":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					fn, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'filter' is expected to be a function, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					switch obj2Typed := obj2.(type) {
					case *MShellList:
						listObj := obj2Typed
						newList := NewList(0)

						var filterStack MShellStack
						filterStack = []MShellObject{}

						for _, item := range listObj.Items {
							filterStack.Push(item)
							result, err := state.EvaluateQuote(fn, &filterStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(filterStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'filter' did not return a single value, found %d values.\n", t.Line, t.Column, len(filterStack)))
							}

							filterResult, _ := filterStack.Pop()
							filterBool, ok := filterResult.(MShellBool)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'filter' did not return a bool, found a %s (%s).\n", t.Line, t.Column, filterResult.TypeName(), filterResult.DebugString()))
							}

							if filterBool.Value {
								newList.Items = append(newList.Items, item)
							}
						}
						stack.Push(newList)
					case *MShellDict:
						dictObj := obj2Typed
						newDict := &MShellDict{Items: make(map[string]MShellObject, len(dictObj.Items))}

						var filterStack MShellStack
						filterStack = []MShellObject{}

						for key, value := range dictObj.Items {
							filterStack.Push(value)
							result, err := state.EvaluateQuote(fn, &filterStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(filterStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'filter' did not return a single value, found %d values.\n", t.Line, t.Column, len(filterStack)))
							}

							filterResult, _ := filterStack.Pop()
							filterBool, ok := filterResult.(MShellBool)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'filter' did not return a bool, found a %s (%s).\n", t.Line, t.Column, filterResult.TypeName(), filterResult.DebugString()))
							}

							if filterBool.Value {
								newDict.Items[key] = value
							}
						}
						stack.Push(newDict)
					case *MShellGrid, *MShellGridView:
						var sourceGrid *MShellGrid
						var sourceIndices []int

						switch gridTyped := obj2Typed.(type) {
						case *MShellGrid:
							sourceGrid = gridTyped
							sourceIndices = make([]int, gridTyped.RowCount)
							for i := range sourceIndices {
								sourceIndices[i] = i
							}
						case *MShellGridView:
							sourceGrid = gridTyped.Source
							sourceIndices = gridTyped.Indices
						}

						var matchingIndices []int
						var filterStack MShellStack
						for _, idx := range sourceIndices {
							row := &MShellGridRow{Grid: sourceGrid, RowIndex: idx}

							filterStack.resetTo(row)
							result, err := state.EvaluateQuote(fn, &filterStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(filterStack) == 0 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: filter predicate returned empty stack.\n", t.Line, t.Column))
							}

							filterResult, _ := filterStack.Pop()
							filterBool, ok := filterResult.(MShellBool)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'filter' did not return a bool, found a %s (%s).\n", t.Line, t.Column, filterResult.TypeName(), filterResult.DebugString()))
							}

							if filterBool.Value {
								matchingIndices = append(matchingIndices, idx)
							}
						}

						stack.Push(&MShellGridView{Source: sourceGrid, Indices: matchingIndices})
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'filter' is expected to be a list, dictionary, Grid, or GridView, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}
				case "map":
					// Map a function over a list, Maybe, Grid, or GridView
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Check if obj1 is a function
					fn, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'map' is expected to be a function, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					// Check if obj2 is a list, Maybe, Grid, or GridView
					switch obj2Typed := obj2.(type) {
					case *MShellList:

						listObj := obj2Typed
						newList := NewList(len(listObj.Items))

						var mapStack MShellStack
						mapStack = []MShellObject{}

						for i, item := range listObj.Items {
							mapStack.Push(item)
							result, err := state.EvaluateQuote(fn, &mapStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(mapStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'map' did not return a single value, found %d values.\n", t.Line, t.Column, len(mapStack)))
							}
							mapResult, _ := mapStack.Pop()
							newList.Items[i] = mapResult
						}
						stack.Push(newList)
					case *Maybe:
						maybe := obj2Typed
						if maybe.obj == nil {
							stack.Push(maybe)
						} else {
							stack.Push(maybe.obj) // Push the object inside the Maybe
							preStackLen := len(*stack)
							result, err := state.EvaluateQuote(fn, stack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(*stack) != preStackLen {
								return state.TypeMismatch(quoteLeftMessage(t, "map", len(*stack)-preStackLen+1))
							}
							mapResult, _ := stack.Pop()
							stack.Push(&Maybe{obj: mapResult}) // Wrap the result back in a Maybe
						}
					case *MShellGrid, *MShellGridView:
						// Map over Grid or GridView
						var sourceGrid *MShellGrid
						var sourceIndices []int

						switch gridTyped := obj2Typed.(type) {
						case *MShellGrid:
							sourceGrid = gridTyped
							sourceIndices = make([]int, gridTyped.RowCount)
							for i := range sourceIndices {
								sourceIndices[i] = i
							}
						case *MShellGridView:
							sourceGrid = gridTyped.Source
							sourceIndices = gridTyped.Indices
						}

						// Collect mapped rows (as dicts or GridRows)
						mappedRows := make([]MShellObject, len(sourceIndices))
						var mapStack MShellStack
						for i, idx := range sourceIndices {
							row := &MShellGridRow{Grid: sourceGrid, RowIndex: idx}

							mapStack.resetTo(row)

							result, err := state.EvaluateQuote(fn, &mapStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}

							if result.ShouldPassResultUpStack() {
								return result
							}

							if len(mapStack) == 0 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: map transformation returned empty stack.\n", t.Line, t.Column))
							}

							mapResult, _ := mapStack.Pop()
							mappedRows[i] = mapResult
						}

						// If all results are GridRows or dicts with same columns, create a new Grid
						if len(mappedRows) == 0 {
							// No row ran the quote, so no column is known:
							// the result has none. The source's columns
							// would contradict the type the checker gives
							// the result, the columns of the quote's value.
							newGrid := NewGrid()
							newGrid.Meta = sourceGrid.Meta
							newGrid.RowCount = 0
							stack.Push(newGrid)
						} else {
							// Determine column structure from first row
							var colNames []string
							switch firstRow := mappedRows[0].(type) {
							case *MShellGridRow:
								for _, col := range firstRow.Grid.Columns {
									colNames = append(colNames, col.Name)
								}
							case *MShellDict:
								for k := range firstRow.Items {
									colNames = append(colNames, k)
								}
								// Sort for consistency
								sort.Strings(colNames)
							default:
								return state.TypeMismatch(fmt.Sprintf("%d:%d: map transformation on Grid must return a GridRow or dict, got %s.\n", t.Line, t.Column, firstRow.TypeName()))
							}

							newGrid := NewGrid()
							newGrid.Meta = sourceGrid.Meta
							newGrid.RowCount = len(mappedRows)

							for _, colName := range colNames {
								newCol := NewGridColumn(colName, newGrid.RowCount)
								newGrid.AddColumn(newCol)
							}

							// Fill in values
							for rowIdx, row := range mappedRows {
								switch rowTyped := row.(type) {
								case *MShellGridRow:
									for colIdx, colName := range colNames {
										val, ok := rowTyped.Get(colName)
										if !ok {
											return state.CheckedFailure(fmt.Sprintf("%d:%d: map on a grid: row %d has no column '%s', which the first row has.\n", t.Line, t.Column, rowIdx, colName))
										}
										newGrid.Columns[colIdx].GenericData[rowIdx] = val
									}
								case *MShellDict:
									for colIdx, colName := range colNames {
										val, ok := rowTyped.Items[colName]
										if !ok {
											return state.CheckedFailure(fmt.Sprintf("%d:%d: map on a grid: row %d has no key '%s', which the first row has.\n", t.Line, t.Column, rowIdx, colName))
										}
										newGrid.Columns[colIdx].GenericData[rowIdx] = val
									}
								}
							}

							// Optimize column storage
							for _, col := range newGrid.Columns {
								optimizeColumnStorage(col)
							}

							stack.Push(newGrid)
						}
					case *MShellDict:
						dictObj := obj2Typed
						newDict := &MShellDict{Items: make(map[string]MShellObject, len(dictObj.Items))}

						var mapStack MShellStack
						mapStack = []MShellObject{}

						for key, value := range dictObj.Items {
							mapStack.Push(value)

							result, err := state.EvaluateQuote(fn, &mapStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}

							if result.ShouldPassResultUpStack() {
								return result
							}
							if len(mapStack) != 1 {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'map' did not return a single value, found %d values.\n", t.Line, t.Column, len(mapStack)))
							}
							mapResult, _ := mapStack.Pop()
							newDict.Items[key] = mapResult
						}
						stack.Push(newDict)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot map over a %s.\n", t.Line, t.Column, obj2.TypeName()))
					}
				case "map2":
					// Allow a binary function over two maybes
					obj1, obj2, obj3, err := stack.Pop3(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Check if obj1 is a function
					fn, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'map2' is expected to be a quotation function, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					// Check if obj2 and obj3 are Maybe objects
					maybe1, ok1 := obj2.(*Maybe)
					maybe2, ok2 := obj3.(*Maybe)

					if !ok1 || !ok2 {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second and third parameters in 'map2' are expected to be Maybe objects, found a %s (%s) and a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString(), obj3.TypeName(), obj3.DebugString()))
					}

					if maybe1.obj == nil || maybe2.obj == nil {
						stack.Push(&Maybe{obj: nil}) // Both are None
					} else {
						// Push the objects inside the Maybe onto the stack
						preStackLen := len(*stack)

						stack.Push(maybe2.obj)
						stack.Push(maybe1.obj)

						result, err := state.EvaluateQuote(fn, stack, context, definitions)
						if err != nil {
							return state.CheckedFailure(err.Error())
						}

						if result.ShouldPassResultUpStack() {
							return result
						}

						if len(*stack) != preStackLen+1 {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'map2' did not return a single value, found %d values.\n", t.Line, t.Column, len(*stack)-preStackLen))
						}

						mapResult, _ := stack.Pop()
						stack.Push(&Maybe{obj: mapResult}) // Wrap the result back in a Maybe
					}
				case "each":
					// Iterate over a list, Grid, or GridView for side effects
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					quote, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: each requires a quotation, got %s.\n", t.Line, t.Column, obj1.TypeName()))
					}

					switch obj2Typed := obj2.(type) {
					case *MShellList:
						// Iterate over a list
						var eachStack MShellStack
						for _, item := range obj2Typed.Items {
							eachStack.resetTo(item)
							result, err := state.EvaluateQuote(quote, &eachStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
						}
					case *MShellGrid, *MShellGridView:
						// Iterate over Grid or GridView
						var sourceGrid *MShellGrid
						var sourceIndices []int

						switch gridTyped := obj2Typed.(type) {
						case *MShellGrid:
							sourceGrid = gridTyped
							sourceIndices = make([]int, gridTyped.RowCount)
							for i := range sourceIndices {
								sourceIndices[i] = i
							}
						case *MShellGridView:
							sourceGrid = gridTyped.Source
							sourceIndices = gridTyped.Indices
						}

						var eachStack MShellStack
						for _, idx := range sourceIndices {
							row := &MShellGridRow{Grid: sourceGrid, RowIndex: idx}

							eachStack.resetTo(row)
							result, err := state.EvaluateQuote(quote, &eachStack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}
							if result.ShouldPassResultUpStack() {
								return result
							}
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot iterate over a %s with each.\n", t.Line, t.Column, obj2.TypeName()))
					}
				case "isNone":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					if maybeObj, ok := obj.(*Maybe); ok {
						stack.Push(MShellBool{maybeObj.IsNone()})
					} else {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot check if a %s is None.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "maybe":
					// [Maybe] [default value]
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Check that obj2 is a Maybe
					maybeObj, ok := obj2.(*Maybe)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'maybe' is expected to be a Maybe, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					if maybeObj.obj == nil {
						stack.Push(obj1) // Push the default value
					} else {
						stack.Push(maybeObj.obj)
					}
				case "addDays":
					// Add days to a date
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					if !obj1.IsNumeric() {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'addDays' is expected to be numeric, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					if dt, ok := obj2.(*MShellDateTime); !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'addDays' is expected to be a date, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					} else {
						// Add the days to the date
						daysToAdd := obj1.FloatNumeric()
						newTime := dt.Time.Add(time.Duration(daysToAdd * float64(24*time.Hour)))
						newDateTime := &MShellDateTime{Time: newTime, OriginalString: ""}
						stack.Push(newDateTime)
					}
				case "isCmd":
					// Check if the top of the stack is a known command in the PATH
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					objStr, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot check if a %s is a command.\n", t.Line, t.Column, obj.TypeName()))
					}

					// Check if the command is in the PATH
					_, found := context.Pbm.Lookup(objStr)
					stack.Push(MShellBool{found})
				case "parseHtml":
					// Parse HTML from a string or file
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'parseHtml' operation on an empty stack.\n", t.Line, t.Column))
					}

					var reader io.Reader
					var file *os.File
					switch obj1Typed := obj1.(type) {
					case MShellPath:
						path, _ := obj1.CastString()
						file, err = os.Open(path)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error opening file %s: %s\n", t.Line, t.Column, path, err.Error()))
						}

						reader = file
					case MShellString:
						// Create a new HTML reader directly from the string contents
						reader = strings.NewReader(obj1Typed.Content)
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot parse a %s as HTML.\n", t.Line, t.Column, obj1.TypeName()))
					}

					// Parse file with html.Parse
					doc, err := html.Parse(reader)
					file.Close()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error parsing HTML: %s\n", t.Line, t.Column, err.Error()))
					}

					// Convert the parsed HTML document to a dictionary
					d := nodeToDict(doc)
					stack.Push(d)
				case "inc":
					// Increment an integer on the top of the stack, but do it as a reference.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'inc' operation on an empty stack.\n", t.Line, t.Column))
					}

					intObj, ok := obj.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot increment a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					// Increment the integer
					intObj.Value++
					stack.Push(intObj)
				case "keyValues":
					// Get the keys and values of a dictionary as a list of lists
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'keyValues' operation on an empty stack.\n", t.Line, t.Column))
					}

					dict, ok := obj.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the key-values of a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					// Create a new list and add the key-value pairs to it
					newList := NewList(len(dict.Items))

					// Get keys and sort them
					keys := make([]string, 0, len(dict.Items))
					for key := range dict.Items {
						keys = append(keys, key)
					}

					sort.Strings(keys)

					// Add each key-value pair as a dict with 'k' and 'v' keys
					for i, key := range keys {
						pairDict := NewDict()
						pairDict.Items["k"] = MShellString{key}
						pairDict.Items["v"] = dict.Items[key]
						newList.Items[i] = pairDict
					}

					stack.Push(newList)
				case "extend":
					// Extend a list with another list, or a grid/gridview with another grid/gridview, in place.
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					switch receiver := obj2.(type) {
					case *MShellList:
						listObj, ok := obj1.(*MShellList)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'extend' is expected to be a list, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
						}
						receiver.Items = append(receiver.Items, listObj.Items...)
						stack.Push(receiver)
					case *MShellGrid, *MShellGridView:
						switch obj1.(type) {
						case *MShellGrid, *MShellGridView:
							result, err := extendGrid(obj2, obj1)
							if err != nil {
								return state.failErr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
							}
							stack.Push(result)
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'extend' is expected to be a Grid or GridView, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second item on stack in 'extend' is expected to be a list or Grid/GridView, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}
				case "index", "lastIndexOf":
					// Find the first or last index of a substring in a string
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					subStr, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in '%s' is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj1.TypeName(), obj1.DebugString()))
					}

					str, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in '%s' is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj2.DebugString()))
					}

					index := strings.Index(str, subStr)
					if t.Lexeme == "lastIndexOf" {
						index = strings.LastIndex(str, subStr)
					}
					if index == -1 {
						stack.Push(&Maybe{obj: nil}) // No match found
					} else {
						stack.Push(&Maybe{obj: MShellInt{Value: index}})
					}
				case "absPath":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'absPath' operation on an empty stack.\n", t.Line, t.Column))
					}

					pathStr, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a path.\n", t.Line, t.Column, obj.TypeName()))
					}

					// Convert to absolute path
					absPath, err := filepath.Abs(pathStr)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error converting path '%s' to absolute path: %s\n", t.Line, t.Column, pathStr, err.Error()))
					}

					stack.Push(MShellPath{Path: absPath})
				case "bind":
					// Maybe monad bind
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Check if obj1 is a function
					fn, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'bind' is expected to be a function, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					// Check if obj2 is a Maybe
					maybeObj, ok := obj2.(*Maybe)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'bind' is expected to be a Maybe, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					if maybeObj.obj == nil {
						stack.Push(maybeObj) // Push the Maybe as is
					} else {
						stack.Push(maybeObj.obj) // Push the object inside the Maybe
						preStackLen := len(*stack)

						result, err := state.EvaluateQuote(fn, stack, context, definitions)
						if err != nil {
							return state.CheckedFailure(err.Error())
						}
						if result.ShouldPassResultUpStack() {
							return result
						}
						if len(*stack) != preStackLen {
							return state.TypeMismatch(quoteLeftMessage(t, "bind", len(*stack)-preStackLen+1))
						}
						mapResult, _ := stack.Pop()

						mapResultMaybe, ok := mapResult.(*Maybe)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'bind' did not return a Maybe, found a %s (%s).\n", t.Line, t.Column, mapResult.TypeName(), mapResult.DebugString()))
						}
						stack.Push(mapResultMaybe)
					}
				case "orElse":
					// A just or an ok is given back as is. On a none the
					// quote runs with nothing given to it; on an err it gets
					// the error. Either way it runs on the current stack and
					// its result is the result.
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					fn, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'orElse' is expected to be a function, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					var isMaybe bool
					switch v := obj2.(type) {
					case *Maybe:
						isMaybe = true
						if v.obj != nil {
							stack.Push(v)
							return SimpleSuccess()
						}
					case *MShellEnum:
						if v.EnumName != "Result" {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'orElse' is expected to be a Maybe or a Result, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
						}
						if v.Member == "ok" {
							stack.Push(v)
							return SimpleSuccess()
						}
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'orElse' is expected to be a Maybe or a Result, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					// A none or an err. The quote must leave one value
					// more than the stack has now: for an err, it is
					// given the error and must replace it.
					wantLen := len(*stack) + 1
					if !isMaybe {
						stack.Push(obj2.(*MShellEnum).Payload[0])
					}
					result, err := state.EvaluateQuote(fn, stack, context, definitions)
					if err != nil {
						return state.CheckedFailure(err.Error())
					}
					if result.ShouldPassResultUpStack() {
						return result
					}
					if len(*stack) != wantLen {
						return state.TypeMismatch(quoteLeftMessage(t, "orElse", len(*stack)-wantLen+1))
					}
					alt, _ := stack.Pop()
					if isMaybe {
						if _, ok := alt.(*Maybe); !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'orElse' did not return a Maybe, found a %s (%s).\n", t.Line, t.Column, alt.TypeName(), alt.DebugString()))
						}
					} else if r, ok := alt.(*MShellEnum); !ok || r.EnumName != "Result" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The function in 'orElse' did not return a Result, found a %s (%s).\n", t.Line, t.Column, alt.TypeName(), alt.DebugString()))
					}
					stack.Push(alt)
				case "md5":
					// Calculate the MD5 hash of a string
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'md5' operation on an empty stack.\n", t.Line, t.Column))
					}

					// Work either on string or path
					var data []byte
					switch objTyped := obj.(type) {
					case MShellString:
						data = []byte(objTyped.Content)
					case MShellBinary:
						data = objTyped.Data
					case MShellPath:
						pathStr, err := obj.CastString()
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a string for MD5 hashing.\n", t.Line, t.Column, obj.TypeName()))
						}
						file, err := os.Open(pathStr)
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error opening file %s for MD5 hashing: %s\n", t.Line, t.Column, pathStr, err.Error()))
						}
						data, err = io.ReadAll(file)
						// Don't defer, do it now, because we don't really exit this loop until all tokens are consumed.
						file.Close()

						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file %s for MD5 hashing: %s\n", t.Line, t.Column, pathStr, err.Error()))
						}

					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot calculate MD5 hash of a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					hash := md5.Sum(data)
					hashStr := hex.EncodeToString(hash[:])
					stack.Push(MShellString{hashStr})
				case "deepCopy":
					obj, err := stack.Pop1(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}
					copied, err := DeepCopy(obj)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: %s.\n", t.Line, t.Column, err.Error()))
					}
					stack.Push(copied)
				case "take":
					// Take the first n items from a list
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// obj1 should be an integer
					intObj, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'take' is expected to be an integer, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					if intObj.Value < 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot take a negative number of items.\n", t.Line, t.Column))
					}

					// obj2 should be a list, string or binary
					switch obj2Typed := obj2.(type) {
					case *MShellList:
						listObj := obj2Typed
						length := min(intObj.Value, len(listObj.Items)) // Adjust to max length
						newList := NewList(length)
						for i := range length {
							newList.Items[i] = listObj.Items[i]
						}

						stack.Push(newList)
					case MShellString:
						strObj := obj2Typed
						newStr, err := strObj.SliceEnd(min(intObj.Value, len(strObj.Content)))
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
						}
						stack.Push(newStr)
					case MShellBinary:
						// Shares the bytes, as a slice of a binary does.
						stack.Push(newBinary(obj2Typed.Data[:min(intObj.Value, len(obj2Typed.Data))]))
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'take' is expected to be a list, string or binary, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}
				case "skip":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// obj1 should be an integer
					intObj, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'skip' is expected to be an integer, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					if intObj.Value < 0 {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot skip a negative number of items.\n", t.Line, t.Column))
					}

					// obj2 should be a list, string or binary
					switch obj2Typed := obj2.(type) {
					case *MShellList:
						listObj := obj2Typed
						length := max(0, len(listObj.Items)-intObj.Value)

						newList := NewList(length)
						for i := range length {
							newList.Items[i] = listObj.Items[i+intObj.Value]
						}

						stack.Push(newList)
					case MShellString:
						strObj := obj2Typed
						newStr, err := strObj.SliceStart(min(intObj.Value, len(strObj.Content)))
						if err != nil {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
						}
						stack.Push(newStr)
					case MShellBinary:
						// Shares the bytes, as a slice of a binary does.
						stack.Push(newBinary(obj2Typed.Data[min(intObj.Value, len(obj2Typed.Data)):]))
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'skip' is expected to be a list, string or binary, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}
				case "setPrompt":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'setPrompt' operation on an empty stack.\n", t.Line, t.Column))
					}
					quote, ok := obj.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'setPrompt' takes a quotation, found a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
					state.PromptQuote = quote
				case "setRightPrompt":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'setRightPrompt' operation on an empty stack.\n", t.Line, t.Column))
					}
					quote, ok := obj.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'setRightPrompt' takes a quotation, found a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
					state.RightPromptQuote = quote
				case "setCursorShape":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'setCursorShape' operation on an empty stack.\n", t.Line, t.Column))
					}
					shape, ok := obj.(*MShellEnum)
					if !ok || shape.EnumName != "CursorShape" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: 'setCursorShape' takes a CursorShape, found a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
					state.CursorShape = shape.Member
				case "hostname":
					host, err := os.Hostname()
					if err != nil {
						stack.Push(MShellString{"unknown"})
					} else {
						stack.Push(MShellString{host})
					}
				case "uuid":
					s, err := NewUuidV4()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Failed to generate a UUID: %s\n", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{s})
				case "uuid7":
					s, err := NewUuidV7()
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Failed to generate a UUID: %s\n", t.Line, t.Column, err.Error()))
					}
					stack.Push(MShellString{s})
				case "removeWindowsVolumePrefix":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'removeWindowsVolumePrefix' operation on an empty stack.\n", t.Line, t.Column))
					}

					asStr, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a string for removing Windows volume prefix.\n", t.Line, t.Column, obj.TypeName()))
					}

					if runtime.GOOS == "windows" {
						stack.Push(MShellString{StripVolumePrefix(asStr)})
					} else {
						stack.Push(MShellString{asStr})
					}
				case "pop":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'pop' operation on an empty stack.\n", t.Line, t.Column))
					}

					if listObj, ok := obj.(*MShellList); ok {
						if len(listObj.Items) == 0 {
							stack.Push(&Maybe{obj: nil}) // No items to pop
						} else {
							item := listObj.Items[len(listObj.Items)-1]
							listObj.Items = listObj.Items[:len(listObj.Items)-1]
							stack.Push(&Maybe{obj: item}) // Push the popped item
						}
					} else {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot pop from a %s.\n", t.Line, t.Column, obj.TypeName()))
					}
				case "sortByCmp":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					quotation, ok := obj1.(*MShellQuotation)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack for 'sortByCmp' is expected to be a function, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					switch target := obj2.(type) {
					case *MShellList:
						sorted, evalRes := state.mergeSortMShellByQuotation(t, target.Items, quotation, context, definitions, "sortByCmp")
						if evalRes.ShouldPassResultUpStack() {
							return evalRes
						}
						target.Items = sorted
						stack.Push(target)
					case *MShellGrid, *MShellGridView:
						sourceGrid, sourceIndices, err := getGridSourceAndIndices(target)
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: %s\n", t.Line, t.Column, err.Error()))
						}
						rows := make([]MShellObject, len(sourceIndices))
						for i, idx := range sourceIndices {
							rows[i] = &MShellGridRow{Grid: sourceGrid, RowIndex: idx}
						}
						sorted, evalRes := state.mergeSortMShellByQuotation(t, rows, quotation, context, definitions, "sortByCmp")
						if evalRes.ShouldPassResultUpStack() {
							return evalRes
						}
						permutation := make([]int, len(sorted))
						for i, item := range sorted {
							permutation[i] = item.(*MShellGridRow).RowIndex
						}
						stack.Push(projectGridAllColumns(sourceGrid, permutation))
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The 2nd from top of stack in 'sortByCmp' is expected to be a list, Grid, or GridView, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}
				case "strCmp":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					str2, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'strCmp' is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					str1, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'strCmp' is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					stack.Push(MShellInt{Value: strings.Compare(str1, str2)})
				case "versionSortCmp":
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// objects should be castable as strings
					str2, err := obj1.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'versionSortCmp' is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}

					str1, err := obj2.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'versionSortCmp' is expected to be stringable, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					stack.Push(MShellInt{Value: VersionSortCmp(str1, str2)})
				case "httpGet", "httpPost":
					// Expect a dictionary on the stack
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					dict, ok := obj.(*MShellDict)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The parameter in '%s' is expected to be a dictionary, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj.TypeName(), obj.DebugString()))
					}

					urlStr, ok := dict.Items["url"]
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The dictionary in '%s' must contain a 'url' key.\n", t.Line, t.Column, t.Lexeme))
					}

					urlString, ok := urlStr.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The 'url' value in '%s' must be a string, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, urlStr.TypeName(), urlStr.DebugString()))
					}
					urlStrValue := urlString.Content

					// Create HTTP client
					client := &http.Client{}
					client.Timeout = 30 * time.Second

					// Check for optional time out in seconds
					timeoutValue, ok := dict.Items["timeout"]
					if ok {
						timeoutInt, ok := timeoutValue.(MShellInt)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The 'timeout' value in '%s' must be an integer, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, timeoutValue.TypeName(), timeoutValue.DebugString()))
						}

						if timeoutInt.Value <= 0 {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: The 'timeout' value in '%s' must be a positive integer, found %d.\n", t.Line, t.Column, t.Lexeme, timeoutInt.Value))
						}

						client.Timeout = time.Duration(timeoutInt.Value) * time.Second
					}

					// Check for optional 'followRedirects' (default true).
					followValue, ok := dict.Items["followRedirects"]
					if ok {
						followBool, ok := followValue.(MShellBool)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The 'followRedirects' value in '%s' must be a bool, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, followValue.TypeName(), followValue.DebugString()))
						}

						if !followBool.Value {
							client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
								return http.ErrUseLastResponse
							}
						}
					}

					// Create request
					var method string
					switch t.Lexeme {
					case "httpGet":
						method = "GET"
					case "httpPost":
						method = "POST"
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Unknown HTTP method '%s'.\n", t.Line, t.Column, t.Lexeme))
					}

					var body io.Reader
					// Doesn't make sense for GETs, but doesn't break anything?
					bodyStr, ok := dict.Items["body"]
					if ok {
						// Body should be a string
						bodyStrValue, err := bodyStr.CastString()
						// fmt.Fprintf(os.Stderr, "Body value in '%s': %s\n", t.Lexeme, bodyStrValue)
						if err != nil {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The 'body' value in '%s' must be stringable, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, bodyStr.TypeName(), bodyStr.DebugString()))
						}

						// Set the request body
						body = strings.NewReader(bodyStrValue)
					} else {
						body = nil
					}

					req, err := http.NewRequest(method, urlStrValue, body)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error creating HTTP request for '%s': %s\n", t.Line, t.Column, t.Lexeme, err.Error()))
					}

					headersList, ok := dict.Items["headers"]
					if ok {
						// Headers should be a dictionary of key-value pairs
						headersDict, ok := headersList.(*MShellDict)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: The 'headers' value in '%s' must be a dictionary, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, headersList.TypeName(), headersList.DebugString()))
						}
						// Create HTTP headers
						// reqHeaders := make(http.Header)
						for key, value := range headersDict.Items {
							strValue, err := value.CastString()
							if err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: The header value '%s' in '%s' must be stringable, found a %s (%s)\n", t.Line, t.Column, key, t.Lexeme, value.TypeName(), value.DebugString()))
							}

							req.Header.Add(key, strValue)
						}
					}

					var cookieJar *httpListCookieJar
					if jarValue, ok := dict.Items["cookieJar"]; ok {
						cookieJar, err = newHTTPListCookieJar(jarValue)
						if err != nil {
							return state.failErr(err, fmt.Sprintf("%d:%d: Invalid cookie jar in '%s': %s\n", t.Line, t.Column, t.Lexeme, err))
						}
						if _, present := req.Header["Cookie"]; present {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot combine 'cookieJar' with a 'Cookie' header in '%s'.\n", t.Line, t.Column, t.Lexeme))
						}
						client.Jar = cookieJar
					}

					// Dump the request to stderr for debugging
					// dump, _ := httputil.DumpRequestOut(req, true)
					// fmt.Fprintf(os.Stderr, "HTTP Request:\n%s\n", dump)

					// Make request
					resp, err := client.Do(req)

					// A request that gets no response, or whose body cannot be
					// read, gives err with why. Any status is a response.
					if err != nil {
						stack.Push(newResult(false, MShellString{Content: err.Error()}))
					} else {
						responseDict := NewDict()
						if cookieJar != nil {
							responseDict.Items["cookieJar"] = cookieJar.list
						}
						responseDict.Items["status"] = MShellInt{Value: resp.StatusCode}
						responseDict.Items["reason"] = MShellString{Content: resp.Status}
						responseHeaders := NewDict()
						for key, values := range resp.Header {
							valueList := NewList(len(values))
							for i, value := range values {
								valueList.Items[i] = MShellString{Content: value}
							}

							responseHeaders.Items[key] = valueList
						}
						responseDict.Items["headers"] = responseHeaders

						// Read body as a UTF-8 encoded string
						bodyBytes, err := io.ReadAll(resp.Body)
						resp.Body.Close()
						if err != nil {
							stack.Push(newResult(false, MShellString{Content: fmt.Sprintf("Error reading response body: %s", err.Error())}))
						} else {
							responseDict.Items["body"] = newBinary(bodyBytes)
							stack.Push(newResult(true, responseDict))
						}
					}
				case "urlEncode":
					// Top of stack should be dictionary or string.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					var encodedStr string
					switch typedObj := obj.(type) {
					case MShellString:
						// URL encode the string
						encodedStr = url.QueryEscape(typedObj.Content)
					case *MShellDict:
						// URL encode the dictionary
						values := url.Values{}

						for key, value := range typedObj.Items {
							// If the value is a list, handle that case by duplicating
							if list, ok := value.(*MShellList); ok {
								for _, item := range list.Items {
									strValue, err := item.CastString()
									if err != nil {
										return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot URL encode a %s in dictionary value for key '%s'.\n", t.Line, t.Column, item.TypeName(), key))
									}
									values.Add(key, strValue)
								}
							} else if strValue, err := value.CastString(); err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot URL encode a %s in dictionary value for key '%s'.\n", t.Line, t.Column, value.TypeName(), key))
							} else {
								values.Add(key, strValue)
							}
						}

						encodedStr = values.Encode()
					default:
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on a %s.\n", t.Line, t.Column, t.Lexeme, obj.TypeName()))
					}

					stack.Push(MShellString{Content: encodedStr})
				case "base64encode":
					// Convert binary data to a base64 string.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'base64encode' operation on an empty stack.\n", t.Line, t.Column))
					}

					binaryObj, ok := obj.(MShellBinary)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'base64encode' is expected to be a binary, found a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					encoded := base64.StdEncoding.EncodeToString(binaryObj.Data)
					stack.Push(MShellString{Content: encoded})
				case "base64decode":
					// Convert a base64 string to binary data.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'base64decode' operation on an empty stack.\n", t.Line, t.Column))
					}

					strObj, ok := obj.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'base64decode' is expected to be a string, found a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					decoded, err := base64.StdEncoding.DecodeString(strObj.Content)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error decoding base64 in 'base64decode': %s\n", t.Line, t.Column, err.Error()))
					}

					stack.Push(newBinary(decoded))
				case "hexDecode":
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'hexDecode' operation on an empty stack.\n", t.Line, t.Column))
					}

					strObj, ok := obj.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'hexDecode' is expected to be a string, found a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					decoded, err := hex.DecodeString(strObj.Content)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error decoding hex in 'hexDecode': %s\n", t.Line, t.Column, err.Error()))
					}

					stack.Push(newBinary(decoded))
				case "runes":
					// (str -- [rune]) the code points of a string.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'runes' operation on an empty stack.\n", t.Line, t.Column))
					}
					strObj, ok := obj.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'runes' operation on a %s (%s).\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}
					newList := NewList(utf8.RuneCountInString(strObj.Content))
					i := 0
					for _, r := range strObj.Content {
						newList.Items[i] = MShellRune{r}
						i++
					}
					stack.Push(newList)
				case "utf8Str":
					// Convert MShellBinary on the top of the stack to a UTF-8 string
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'utf8Str' operation on an empty stack.\n", t.Line, t.Column))
					}

					binaryObj, ok := obj.(MShellBinary)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'utf8Str' is expected to be a binary, found a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					// Convert binary to string
					strContent := string(binaryObj.Data)
					stack.Push(MShellString{Content: strContent})
				case "utf8Bytes":
					// Convert MShellString on the top of the stack to UTF-8 bytes
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'utf8Bytes' operation on an empty stack.\n", t.Line, t.Column))
					}

					strObj, ok := obj.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'utf8Bytes' is expected to be a string, found a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					// Convert string to bytes
					bytesContent := []byte(strObj.Content)
					stack.Push(newBinary(bytesContent))
				case "sleep":
					// Sleep float number of seconds.
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'sleep' operation on an empty stack.\n", t.Line, t.Column))
					}

					// Expect a float or int
					if !obj.IsNumeric() {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot sleep for a %s.\n", t.Line, t.Column, obj.TypeName()))
					}

					secs := obj.FloatNumeric()
					if secs < 0 {
						// Ignore
					} else {
						// Sleep for the specified number of seconds
						state.sleepUnlessCancelled(time.Duration(secs * float64(time.Second)))
					}
				case "parseLinkHeader":
					// Parse a string in the form of https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Link#specifications
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'parseLinkHeader' operation on an empty stack.\n", t.Line, t.Column))
					}

					strObj, ok := obj.(MShellString)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The top of stack in 'parseLinkHeader' is expected to be a string, found a %s (%s)\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
					}

					// Parse the link header
					links, err := ParseLinkHeaders(strObj.Content)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error parsing link header '%s': %s\n", t.Line, t.Column, strObj.Content, err.Error()))
					}

					// Create a new list to hold the parsed links
					linksList := NewList(len(links))
					for i, link := range links {
						linkDict := NewDict()
						linkDict.Items["url"] = MShellString{Content: link.Uri}
						linkDict.Items["rel"] = MShellString{Content: link.Rel}
						paramDict := NewDict()
						for key, value := range link.Params {
							paramDict.Items[key] = MShellString{Content: value}
						}
						linkDict.Items["params"] = paramDict
						linksList.Items[i] = linkDict
					}

					stack.Push(linksList)
				case "fileExists":
					// Check if a file exists
					obj, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'fileExists' operation on an empty stack.\n", t.Line, t.Column))
					}

					pathStr, err := obj.CastString()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert a %s to a string for checking file existence.\n", t.Line, t.Column, obj.TypeName()))
					}

					_, err = os.Lstat(pathStr)
					if err == nil {
						stack.Push(MShellBool{Value: true}) // File exists
					} else if os.IsNotExist(err) {
						stack.Push(MShellBool{Value: false}) // File definitely does not exist
					} else {
						// Something else went wrong (permissions, I/O error, etc.)
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error checking file existence for '%s': %s\n", t.Line, t.Column, pathStr, err.Error()))
					}
				case "floatCmp":
					// Implement compare function for floats
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Both objects should be floats
					float1, ok := obj1.(MShellFloat)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'floatCmp' is expected to be a float, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}
					float2, ok := obj2.(MShellFloat)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'floatCmp' is expected to be a float, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					// Compare the floats
					if float2.Value < float1.Value {
						stack.Push(MShellInt{Value: -1})
					} else if float2.Value > float1.Value {
						stack.Push(MShellInt{Value: 1})
					} else {
						stack.Push(MShellInt{Value: 0})
					}
				case "intCmp":
					// Implement compare function for ints
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Both objects should be ints
					int1, ok := obj1.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'intCmp' is expected to be an int, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}
					int2, ok := obj2.(MShellInt)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'intCmp' is expected to be an int, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					// Compare the ints
					if int2.Value < int1.Value {
						stack.Push(MShellInt{Value: -1})
					} else if int2.Value > int1.Value {
						stack.Push(MShellInt{Value: 1})
					} else {
						stack.Push(MShellInt{Value: 0})
					}
				case "dateTimeCmp":
					// Implement compare function for DateTimes
					obj1, obj2, err := stack.Pop2(t)
					if err != nil {
						return state.TypeMismatch(err.Error())
					}

					// Both objects should be DateTimes
					dt1, ok := obj1.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The second parameter in 'dateTimeCmp' is expected to be a DateTime, found a %s (%s)\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString()))
					}
					dt2, ok := obj2.(*MShellDateTime)
					if !ok {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: The first parameter in 'dateTimeCmp' is expected to be a DateTime, found a %s (%s)\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
					}

					// Compare the DateTimes
					if dt2.Time.Before(dt1.Time) {
						stack.Push(MShellInt{Value: -1})
					} else if dt2.Time.After(dt1.Time) {
						stack.Push(MShellInt{Value: 1})
					} else {
						stack.Push(MShellInt{Value: 0})
					}
				case "nullDevice":
					stack.Push(MShellPath{Path: nullDevice})
				case "and", "or":
					// Token Type
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
					}

					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on a stack with only one item.\n", t.Line, t.Column, t.Lexeme))
					}

					switch obj1.(type) {
					case MShellBool:
						switch obj2.(type) {
						case MShellBool:
							if t.Lexeme == "and" {
								stack.Push(MShellBool{obj2.(MShellBool).Value && obj1.(MShellBool).Value})
							} else {
								stack.Push(MShellBool{obj2.(MShellBool).Value || obj1.(MShellBool).Value})
							}
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s' to a %s and %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
						}
					case *MShellQuotation:
						leftBool, ok := obj2.(MShellBool)
						if !ok {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s' to a %s and %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
						}

						// 'and' stops on false, 'or' stops on true.
						if (t.Lexeme == "and") != leftBool.Value {
							stack.Push(MShellBool{leftBool.Value})
						} else {
							result, err := state.EvaluateQuote(obj1.(*MShellQuotation), stack, context, definitions)
							if err != nil {
								return state.CheckedFailure(err.Error())
							}

							// Pass break, return and failures up before touching the stack.
							if result.ShouldPassResultUpStack() {
								return result
							}

							secondObj, err := stack.Pop()
							if err != nil {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: After executing the quotation in %s, the stack was empty.\n", t.Line, t.Column, t.Lexeme))
							}

							seconObjBool, ok := secondObj.(MShellBool)
							if !ok {
								return state.TypeMismatch(fmt.Sprintf("%d:%d: Expected a boolean after executing the quotation in %s, received a %s.\n", t.Line, t.Column, t.Lexeme, secondObj.TypeName()))
							}

							stack.Push(MShellBool{seconObjBool.Value})
						}
					default:
						if r := state.evalBitwise(&t, stack, obj1, obj2); r != nil {
							return *r
						}
					}
				case "xor":
					obj1, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'xor' operation on an empty stack.\n", t.Line, t.Column))
					}
					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do 'xor' operation on a stack with only one item.\n", t.Line, t.Column))
					}
					if r := state.evalBitwise(&t, stack, obj1, obj2); r != nil {
						return *r
					}
				case "shl", "shr":
					if r := state.evalShift(&t, stack); r != nil {
						return *r
					}
				case "toBinary":
					if r := state.evalToBinary(&t, stack); r != nil {
						return *r
					}
				case "byteList":
					if r := state.evalByteList(&t, stack); r != nil {
						return *r
					}
				case "crc32":
					if r := state.evalCrc32(&t, stack); r != nil {
						return *r
					}
				case "cryptoRandom":
					if r := state.evalCryptoRandom(&t, stack); r != nil {
						return *r
					}
				case "encrypt":
					if r := state.evalEncrypt(&t, stack); r != nil {
						return *r
					}
				case "decrypt":
					if r := state.evalDecrypt(&t, stack); r != nil {
						return *r
					}
				case "compress":
					if r := state.evalCompress(&t, stack); r != nil {
						return *r
					}
				case "decompress":
					if r := state.evalDecompress(&t, stack); r != nil {
						return *r
					}
				case "abbrAdd":
					if r := state.evalAbbrAdd(&t, stack); r != nil {
						return *r
					}
				case "abbrErase":
					if r := state.evalAbbrErase(&t, stack); r != nil {
						return *r
					}
				case "abbrRename":
					if r := state.evalAbbrRename(&t, stack); r != nil {
						return *r
					}
				case "abbrList":
					if r := state.evalAbbrList(&t, stack); r != nil {
						return *r
					}
				case "bindingAdd":
					if r := state.shellKeymap().evalAdd(state, &t, stack); r != nil {
						return *r
					}
				case "bindingErase":
					if r := state.shellKeymap().evalErase(state, &t, stack); r != nil {
						return *r
					}
				case "bindingList":
					if r := state.shellKeymap().evalList(state, &t, stack); r != nil {
						return *r
					}
				case "fmBindingAdd":
					if r := state.fmKeymap().evalAdd(state, &t, stack); r != nil {
						return *r
					}
				case "fmBindingErase":
					if r := state.fmKeymap().evalErase(state, &t, stack); r != nil {
						return *r
					}
				case "fmBindingList":
					if r := state.fmKeymap().evalList(state, &t, stack); r != nil {
						return *r
					}

				default: // last new function
					// An enum member. It is looked up only after every
					// builtin has missed, so builtins never pay for the
					// lookup; no member can have a builtin's name
					// (TestBuiltinSwitchCasesAreListed).
					if info, ok := state.EnumMembers[t.Lexeme]; ok {
						if r := state.constructEnum(&t, info, stack); r != nil {
							return *r
						}
						return SimpleSuccess()
					}
					if strings.HasPrefix(t.Lexeme, "~/") {
						return state.evalTildeToken(&t, stack)
					}

					// A word that names nothing is an error everywhere, in
					// a list literal too: a string is quoted.
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Unknown word '%s'. If it is a string, quote it: '%s'. Otherwise ensure the definition is available.\n", t.Line, t.Column, t.Lexeme, t.Lexeme))
				}
			} else if t.Type == ASTERISK {
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				if asList, ok := obj1.(*MShellList); ok {
					if desc := asList.StdoutDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					asList.StdoutBehavior = STDOUT_COMPLETE
					stack.Push(asList)
				} else if asPipe, ok := obj1.(*MShellPipe); ok {
					if desc := asPipe.StdoutDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					asPipe.StdoutBehavior = STDOUT_COMPLETE
					stack.Push(asPipe)
				} else if _, ok := obj1.(*MShellQuotation); ok {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' capture is not supported on quotations; it would change the quotation's stack effect. Capture the individual command lists inside instead, or redirect the quotation to a file with '>'.\n", t.Line, t.Column, t.Lexeme))
				} else {
					obj2, err := stack.Pop()
					if err != nil {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on a stack with only one item.\n", t.Line, t.Column, t.Lexeme))
					}

					if !obj1.IsNumeric() || !obj2.IsNumeric() {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot multiply a %s and a %s. If you are looking for wildcard glob, you want `\"*\" glob`.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
					}

					switch obj1.(type) {
					case MShellInt:
						switch obj2.(type) {
						case MShellInt:
							stack.Push(MShellInt{obj2.(MShellInt).Value * obj1.(MShellInt).Value})
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot multiply a %s by an integer. Use 'toFloat' / 'toInt' to convert explicitly — '*' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
						}
					case MShellFloat:
						switch obj2.(type) {
						case MShellFloat:
							stack.Push(MShellFloat{obj2.(MShellFloat).Value * obj1.(MShellFloat).Value})
						default:
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot multiply a %s by a float. Use 'toFloat' / 'toInt' to convert explicitly — '*' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
						}
					}
				}
			} else if t.Type == ASTERISKBINARY {
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				switch objTyped := obj1.(type) {
				case *MShellList:
					if desc := objTyped.StdoutDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					objTyped.StdoutBehavior = STDOUT_BINARY
				case *MShellPipe:
					if desc := objTyped.StdoutDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					objTyped.StdoutBehavior = STDOUT_BINARY
				case *MShellQuotation:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' capture is not supported on quotations; it would change the quotation's stack effect. Capture the individual command lists inside instead, or redirect the quotation to a file with '>'.\n", t.Line, t.Column, t.Lexeme))
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot capture binary stdout for a %s.\n", t.Line, t.Column, obj1.TypeName()))
				}
				stack.Push(obj1)

			} else if t.Type == CARET {
				// '^' is analogous to '*', but for stderr
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				switch objTyped := obj1.(type) {
				case *MShellList:
					if desc := objTyped.StderrDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					objTyped.StderrBehavior = STDERR_COMPLETE
				case *MShellPipe:
					if desc := objTyped.StderrDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					objTyped.StderrBehavior = STDERR_COMPLETE
				case *MShellQuotation:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' capture is not supported on quotations; it would change the quotation's stack effect. Capture the individual command lists inside instead, or redirect the quotation to a file with '2>'.\n", t.Line, t.Column, t.Lexeme))
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot capture stderr for a %s.\n", t.Line, t.Column, obj1.TypeName()))
				}
				stack.Push(obj1)
			} else if t.Type == CARETBINARY {
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				switch objTyped := obj1.(type) {
				case *MShellList:
					if desc := objTyped.StderrDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					objTyped.StderrBehavior = STDERR_BINARY
				case *MShellPipe:
					if desc := objTyped.StderrDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					objTyped.StderrBehavior = STDERR_BINARY
				case *MShellQuotation:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: '%s' capture is not supported on quotations; it would change the quotation's stack effect. Capture the individual command lists inside instead, or redirect the quotation to a file with '2>'.\n", t.Line, t.Column, t.Lexeme))
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot capture binary stderr for a %s.\n", t.Line, t.Column, obj1.TypeName()))
				}
				stack.Push(obj1)
			} else if t.Type == STDAPPEND {
				redirectPath, obj2, err := stack.Pop2(t)
				if err != nil {
					return state.TypeMismatch(err.Error())
				}

				path, err := redirectPath.CastString()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot append to a %s.\n", t.Line, t.Column, redirectPath.TypeName()))
				}

				if containsNullByte(path) {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Found a null byte in the redirection file path. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column))
				}

				switch obj2Typed := obj2.(type) {
				case *MShellList:
					if desc := obj2Typed.StdoutDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					obj2Typed.StandardOutputFile = path
					obj2Typed.AppendOutput = true
					stack.Push(obj2Typed)
				case *MShellQuotation:
					if desc := obj2Typed.StdoutDestinationDesc(); desc != "" {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					obj2Typed.StandardOutputFile = path
					obj2Typed.AppendOutput = true
					stack.Push(obj2Typed)
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Second item on stack for %s should be a list or quotation, found a %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName()))
				}
			} else if t.Type == LEFT_SQUARE_BRACKET { // Token Type
				return state.TypeMismatch(fmt.Sprintf("%d:%d: Found unexpected left square bracket.\n", t.Line, t.Column))
			} else if t.Type == LEFT_PAREN { // Token Type
				return state.TypeMismatch(fmt.Sprintf("%d:%d: Found unexpected left parenthesis.\n", t.Line, t.Column))
			} else if t.Type == EXECUTE || t.Type == QUESTION || t.Type == BANG { // Token Type
				top, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				if maybe, ok := top.(*Maybe); ok {
					// If none, we fail and return all the way up the stack.
					if maybe.obj == nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Failed on '?' with None value.\n", t.Line, t.Column))
					} else {
						stack.Push(maybe.obj) // Push the object inside the Maybe
					}
					return SimpleSuccess()
				}

				// '?' on a Result pushes the value of an ok, and fails on
				// an err with the error's str as the message.
				if result, ok := top.(*MShellEnum); ok && t.Type == QUESTION && result.EnumName == "Result" {
					if result.Member == "err" {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Failed on '?' with err: %s\n", t.Line, t.Column, result.Payload[0].ToString()))
					}
					stack.Push(result.Payload[0])
					return SimpleSuccess()
				}

				// Switch on type
				var result EvalResult
				var exitCode int
				var stdout []byte
				var stderr []byte
				var stdoutBehavior StdoutBehavior
				var stderrBehavior StderrBehavior

				switch topTyped := top.(type) {
				case *MShellList:
					result, exitCode, stdout, stderr = RunProcess(*topTyped, context, state)
					stdoutBehavior = topTyped.StdoutBehavior
					stderrBehavior = topTyped.StderrBehavior
				case *MShellPipe:
					result, exitCode, stdout, stderr = state.RunPipeline(*topTyped, context, stack)
					stdoutBehavior = topTyped.StdoutBehavior
					stderrBehavior = topTyped.StderrBehavior
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot execute a non-list object. Found %s %s\n", t.Line, t.Column, top.TypeName(), top.DebugString()))
				}

				state.lastExitCode, state.ranProcess = exitCode, true

				if (state.StopOnError || (t.Type == BANG)) && exitCode != 0 {
					// Exit completely, with that exit code, don't need to print a different message. Usually the command itself will have printed an error.
					return EvalResult{false, false, -1, exitCode, false}
				}

				if !result.Success {
					return result
				}

				if stdoutBehavior == STDOUT_LINES {
					newMShellList := NewList(0)
					scanner := bufio.NewScanner(bytes.NewReader(stdout))
					for scanner.Scan() {
						newMShellList.Items = append(newMShellList.Items, MShellString{scanner.Text()})
					}
					stack.Push(newMShellList)
				} else if stdoutBehavior == STDOUT_STRIPPED {
					stripped := strings.TrimSpace(string(stdout))
					stack.Push(MShellString{stripped})
				} else if stdoutBehavior == STDOUT_COMPLETE {
					stack.Push(MShellString{string(stdout)})
				} else if stdoutBehavior == STDOUT_BINARY {
					stack.Push(newBinary(stdout))
				} else if stdoutBehavior != STDOUT_NONE {
					// panic for unhandled
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Unhandled stdout behavior %d.\n", t.Line, t.Column, stdoutBehavior))
				}

				if stderrBehavior == STDERR_LINES {
					newMShellList := NewList(0)
					scanner := bufio.NewScanner(bytes.NewReader(stderr))
					for scanner.Scan() {
						newMShellList.Items = append(newMShellList.Items, MShellString{scanner.Text()})
					}
					stack.Push(newMShellList)
				} else if stderrBehavior == STDERR_STRIPPED {
					stripped := strings.TrimSpace(string(stderr))
					stack.Push(MShellString{stripped})
				} else if stderrBehavior == STDERR_COMPLETE {
					stack.Push(MShellString{string(stderr)})
				} else if stderrBehavior == STDERR_BINARY {
					stack.Push(newBinary(stderr))
				} else if stderrBehavior != STDERR_NONE {
					// panic for unhandled
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Unhandled stderr behavior %d.\n", t.Line, t.Column, stderrBehavior))
				}

				// Push the exit code onto the stack if a question was used to execute
				if t.Type == QUESTION {
					stack.Push(MShellInt{exitCode})
				}
			} else if t.Type == TRUE { // Token Type
				if result := state.evalTrueToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == FALSE { // Token Type
				if result := state.evalFalseToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == INTEGER { // Token Type
				if result := state.evalIntegerToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == STRING { // Token Type
				if result := state.evalStringToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == SINGLEQUOTESTRING { // Token Type
				if result := state.evalSingleQuoteStringToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == PLUS { // Token Type
				if result := state.evalPlusToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == MINUS { // Token Type
				if result := state.evalMinusToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == NOT { // Token Type
				if result := state.evalNotToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == GREATERTHANOREQUAL || t.Type == LESSTHANOREQUAL { // Token Type
				if result := state.evalGreaterLessEqualToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == GREATERTHAN || t.Type == LESSTHAN { // Token Type
				if result := state.evalGreaterLessToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == STDERRREDIRECT || t.Type == STDERRAPPEND { // Token Type
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stderr on an empty stack.\n", t.Line, t.Column))
				}
				obj2, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stderr on a stack with only one item.\n", t.Line, t.Column))
				}

				redirectFile, err := obj1.CastString()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stderr to a %s.\n", t.Line, t.Column, obj1.TypeName()))
				}

				if containsNullByte(redirectFile) {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Found a null byte in the redirection file path. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column))
				}

				switch obj2Typed := obj2.(type) {
				case *MShellList:
					if desc := obj2Typed.StderrDestinationDesc(); desc != "" {
						return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					obj2Typed.StandardErrorFile = redirectFile
					obj2Typed.AppendError = t.Type == STDERRAPPEND
					stack.Push(obj2Typed)
				case *MShellQuotation:
					if desc := obj2Typed.StderrDestinationDesc(); desc != "" {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
					obj2Typed.StandardErrorFile = redirectFile
					obj2Typed.AppendError = t.Type == STDERRAPPEND
					stack.Push(obj2Typed)
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stderr to a %s.\n", t.Line, t.Column, obj2.TypeName()))
				}
			} else if t.Type == STDOUTANDSTDERRREDIRECT || t.Type == STDOUTANDSTDERRAPPEND { // Token Type
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stdout and stderr on an empty stack.\n", t.Line, t.Column))
				}
				obj2, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stdout and stderr on a stack with only one item.\n", t.Line, t.Column))
				}

				redirectFile, err := obj1.CastString()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stdout and stderr to a %s.\n", t.Line, t.Column, obj1.TypeName()))
				}

				if containsNullByte(redirectFile) {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Found a null byte in the redirection file path. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column))
				}

				appendMode := t.Type == STDOUTANDSTDERRAPPEND

				if desc := stdoutDestinationDescOf(obj2); desc != "" {
					return state.Fail(redirectConflictKind(obj2), fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
				}
				if desc := stderrDestinationDescOf(obj2); desc != "" {
					return state.Fail(redirectConflictKind(obj2), fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
				}

				switch obj2Typed := obj2.(type) {
				case *MShellList:
					obj2Typed.StandardOutputFile = redirectFile
					obj2Typed.AppendOutput = appendMode
					obj2Typed.StandardErrorFile = redirectFile
					obj2Typed.AppendError = appendMode
					stack.Push(obj2Typed)
				case *MShellQuotation:
					obj2Typed.StandardOutputFile = redirectFile
					obj2Typed.AppendOutput = appendMode
					obj2Typed.StandardErrorFile = redirectFile
					obj2Typed.AppendError = appendMode
					stack.Push(obj2Typed)
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot redirect stdout and stderr to a %s.\n", t.Line, t.Column, obj2.TypeName()))
				}
			} else if t.Type == INPLACEREDIRECT { // Token Type
				filePath, obj2, err := stack.Pop2(t)
				if err != nil {
					return state.TypeMismatch(err.Error())
				}

				// Require Path type
				pathObj, ok := filePath.(MShellPath)
				if !ok {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: In-place redirect (<>) requires a Path, found %s.\n",
						t.Line, t.Column, filePath.TypeName()))
				}

				// Only lists are supported (external commands have exit codes)
				list, ok := obj2.(*MShellList)
				if !ok {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: In-place redirect (<>) requires a List, found %s.\n",
						t.Line, t.Column, obj2.TypeName()))
				}

				if desc := list.StdoutDestinationDesc(); desc != "" {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
				}
				// stderr merged into stdout would write error text back into
				// the edited file; reject the combination.
				if list.StderrToStdout {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s': stderr is merged into stdout ('2>&1'), which would write stderr back into the edited file.\n", t.Line, t.Column, t.Lexeme))
				}

				// Read file contents immediately
				fileContents, err := os.ReadFile(pathObj.Path)
				if err != nil {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading file '%s': %s\n",
						t.Line, t.Column, pathObj.Path, err.Error()))
				}

				// Set stdin to file contents, track in-place file
				list.StdinBehavior = STDIN_BINARY
				list.StandardInputBinary = fileContents
				list.InPlaceFile = pathObj.Path
				stack.Push(list)
			} else if t.Type == STDERRTOSTDOUT || t.Type == STDOUTTOSTDERR { // Token Type
				obj, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				if t.Type == STDERRTOSTDOUT {
					if desc := stderrDestinationDescOf(obj); desc != "" {
						return state.Fail(redirectConflictKind(obj), fmt.Sprintf("%d:%d: Cannot apply '%s': stderr already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
				} else {
					if desc := stdoutDestinationDescOf(obj); desc != "" {
						return state.Fail(redirectConflictKind(obj), fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
					}
				}

				// The two merges together are circular: neither stream would
				// have a real destination.
				circularMsg := "%d:%d: Cannot apply '%s': the other stream is already merged with '%s'; merging both streams into each other is circular.\n"

				switch objTyped := obj.(type) {
				case *MShellList:
					if t.Type == STDERRTOSTDOUT {
						if objTyped.StdoutToStderr {
							return state.TypeMismatch(fmt.Sprintf(circularMsg, t.Line, t.Column, t.Lexeme, "1>&2"))
						}
						if objTyped.InPlaceFile != "" {
							return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s' with an in-place redirect ('<>'): stderr would be written back into the edited file.\n", t.Line, t.Column, t.Lexeme))
						}
						objTyped.StderrToStdout = true
					} else {
						if objTyped.StderrToStdout {
							return state.TypeMismatch(fmt.Sprintf(circularMsg, t.Line, t.Column, t.Lexeme, "2>&1"))
						}
						objTyped.StdoutToStderr = true
					}
					stack.Push(objTyped)
				case *MShellQuotation:
					if t.Type == STDERRTOSTDOUT {
						if objTyped.StdoutToStderr {
							return state.CheckedFailure(fmt.Sprintf(circularMsg, t.Line, t.Column, t.Lexeme, "1>&2"))
						}
						objTyped.StderrToStdout = true
					} else {
						if objTyped.StderrToStdout {
							return state.CheckedFailure(fmt.Sprintf(circularMsg, t.Line, t.Column, t.Lexeme, "2>&1"))
						}
						objTyped.StdoutToStderr = true
					}
					stack.Push(objTyped)
				default:
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot apply '%s' to a %s; expected a list or quotation.\n", t.Line, t.Column, t.Lexeme, obj.TypeName()))
				}
			} else if t.Type == ENVSTORE { // Token Type
				obj, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Nothing on stack to set into %s environment variable.\n", t.Line, t.Column, t.Lexeme))
				}

				// Strip off the leading '$' and trailing '!' for the environment variable name
				varName := t.Lexeme[1 : len(t.Lexeme)-1]

				varValue, err := obj.CastString()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot export a %s.\n", t.Line, t.Column, obj.TypeName()))
				}

				err = state.EnvironmentHistory().Set(varName, varValue, environmentSource(t))
				if err != nil {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Could not set the environment variable '%s' to '%s'.\n", t.Line, t.Column, varName, varValue))
				}

				// If it was the PATH, refresh all the binaries
				if varName == "PATH" {
					context.Pbm.Update()
				}
			} else if t.Type == ENVCHECK {
				// Strip off the leading '$' and trailing '!' for the environment variable name
				varName := t.Lexeme[1 : len(t.Lexeme)-1]
				_, found := os.LookupEnv(varName)
				stack.Push(MShellBool{found})
			} else if t.Type == ENVRETREIVE { // Token Type
				envVarName := t.Lexeme[1:len(t.Lexeme)]
				varValue, found := os.LookupEnv(envVarName)

				if !found {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Could not get the environment variable '%s'.\n", t.Line, t.Column, envVarName))
				}

				stack.Push(MShellString{varValue})

			} else if t.Type == VARSTORE { // Token Type
				if result := state.evalVarStoreToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == VARRETRIEVE { // Token Type
				if result := state.evalVarRetrieveToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == EQUALS { // Token Type
				if result := state.evalEqualsToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == POSITIONAL { // Token Type
				posNum := t.Lexeme[1:]
				posIndex, err := strconv.Atoi(posNum)
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing positional argument number: %s\n", t.Line, t.Column, err.Error()))
				}

				if posIndex == 0 {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Positional argument are 1-based, first argument is $1, not $0.\n", t.Line, t.Column))
				}

				if posIndex < 0 {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Positional argument numbers must be positive.\n", t.Line, t.Column))
				}

				if posIndex > len(state.PositionalArgs) {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: Positional argument %s is greater than the number of arguments provided.\n", t.Line, t.Column, t.Lexeme))
				}

				stack.Push(MShellString{state.PositionalArgs[posIndex-1]})
			} else if t.Type == PIPE { // Token Type
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
				}

				// obj1 should be a list
				list, ok := obj1.(*MShellList)
				if !ok {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot pipe a %s.\n", t.Line, t.Column, obj1.TypeName()))
				}

				// The pipe has its own storage: changing the list later does not
				// change the pipe (no two lists share storage).
				pipeList := *list
				pipeList.Items = slices.Clone(list.Items)
				stack.Push(&MShellPipe{pipeList, list.StdoutBehavior, list.StderrBehavior})
			} else if t.Type == READ { // Token Type
				var reader io.Reader
				// Check if what we are reading from is seekable. If so, we can do a buffered read and reset the position.
				// Else, we have to read byte by byte.

				isSeekable := false

				if context.StandardInput == nil {
					reader = os.Stdin
					_, err := reader.(*os.File).Seek(0, io.SeekCurrent)
					isSeekable = err == nil

				} else {
					reader = context.StandardInput
					_, err := reader.(*os.File).Seek(0, io.SeekCurrent)
					isSeekable = err == nil
				}

				if isSeekable {
					// Do a buffered read
					bufferedReader := bufio.NewReader(reader)
					line, err := bufferedReader.ReadString('\n')
					if err != nil {
						if err == io.EOF {
							stack.Push(MShellString{""})
							stack.Push(MShellBool{false})
						} else {
							return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading from stdin: %s\n", t.Line, t.Column, err.Error()))
						}
					} else {
						// Check if the last character is a '\r' and remove it if it is. Also remove the '\n' itself
						if len(line) > 0 && line[len(line)-1] == '\n' {
							line = line[:len(line)-1]
						}
						if len(line) > 0 && line[len(line)-1] == '\r' {
							line = line[:len(line)-1]
						}

						stack.Push(MShellString{line})
						stack.Push(MShellBool{true})
					}

					// Reset the position of the reader to the position after the read
					offset, err := reader.(*os.File).Seek(0, io.SeekCurrent)
					if err != nil {
						return state.CheckedFailure(fmt.Sprintf("%d:%d: Error resetting position of reader: %s\n", t.Line, t.Column, err.Error()))
					}
					remainingInBuffer := bufferedReader.Buffered()
					// fmt.Fprintf(os.Stderr, "Offset: %d, Remaining in buffer: %d\n", offset, remainingInBuffer)
					newPosition := offset - int64(remainingInBuffer)
					// fmt.Fprintf(os.Stderr, "New position: %d\n", newPosition)
					_, err = reader.(*os.File).Seek(newPosition, io.SeekStart)
				} else {
					// Do a byte by byte read
					var line strings.Builder
					for {
						b := make([]byte, 1)
						_, err := reader.Read(b)
						if err != nil {
							if err == io.EOF {
								// If nothing in line, then this was the end of the file
								if line.Len() == 0 {
									stack.Push(MShellString{""})
									stack.Push(MShellBool{false})
								} else {
									// Else, we have a final that wasn't terminated by a newline. Still try to remove '\r' if it's there
									builderStr := line.String()
									if len(builderStr) > 0 && builderStr[len(builderStr)-1] == '\r' {
										builderStr = builderStr[:len(builderStr)-1]
									}
									stack.Push(MShellString{builderStr})
									stack.Push(MShellBool{true})
								}
								break
							} else {
								return state.CheckedFailure(fmt.Sprintf("%d:%d: Error reading from stdin: %s\n", t.Line, t.Column, err.Error()))
							}
						}

						if b[0] == '\n' {
							builderStr := line.String()

							// Check if the last character is a '\r' and remove it if it is
							if len(builderStr) > 0 && builderStr[len(builderStr)-1] == '\r' {
								builderStr = builderStr[:len(builderStr)-1]
							}

							stack.Push(MShellString{builderStr})
							stack.Push(MShellBool{true})
							break
						} else {
							line.WriteByte(b[0])
						}
					}
				}
			} else if t.Type == STR { // Token Type
				obj, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot convert an empty stack to a string.\n", t.Line, t.Column))
				}

				// Values that hold no other values are written as renderValue
				// would write them, without setting up a renderer.
				switch v := obj.(type) {
				case MShellString:
					stack.Push(v)
					return SimpleSuccess()
				case MShellInt, MShellFloat, MShellBool, MShellPath, *MShellDateTime:
					stack.Push(MShellString{v.ToString()})
					return SimpleSuccess()
				}

				strVal, err := renderOrError(obj, flavorStr)
				if err != nil {
					return state.CheckedFailure(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
				}
				stack.Push(MShellString{strVal})
			} else if t.Type == INDEXER { // Token Type
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot index an empty stack.\n", t.Line, t.Column))
				}

				// Indexer is a digit between ':' and ':'. Remove ends and parse the number
				indexStr := t.Lexeme[1 : len(t.Lexeme)-1]
				index, err := strconv.Atoi(indexStr)
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing index: %s\n", t.Line, t.Column, err.Error()))
				}

				result, err := obj1.Index(index)
				if err != nil {
					return state.failErr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
				}
				stack.Push(result)
			} else if t.Type == ENDINDEXER || t.Type == STARTINDEXER { // Token Type
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot end index an empty stack.\n", t.Line, t.Column))
				}

				var indexStr string
				// Parse the index value
				if t.Type == ENDINDEXER {
					indexStr = t.Lexeme[1:]
				} else {
					indexStr = t.Lexeme[:len(t.Lexeme)-1]
				}

				index, err := strconv.Atoi(indexStr)
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing index: %s\n", t.Line, t.Column, err.Error()))
				}

				var result MShellObject
				if t.Type == ENDINDEXER {
					result, err = obj1.SliceEnd(index)
				} else {
					result, err = obj1.SliceStart(index)
				}

				if err != nil {
					return state.failErr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
				}
				stack.Push(result)
			} else if t.Type == SLICEINDEXER { // Token Type
				obj1, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot slice index an empty stack.\n", t.Line, t.Column))
				}

				// StartInc:EndExc
				parts := strings.Split(t.Lexeme, ":")
				startInt, err := strconv.Atoi(parts[0])
				endInt, err2 := strconv.Atoi(parts[1])

				if err != nil || err2 != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Error parsing slice indexes: %s\n", t.Line, t.Column, errors.Join(err, err2).Error()))
				}

				result, err := obj1.Slice(startInt, endInt)
				if err != nil {
					return state.failErr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
				}

				stack.Push(result)
			} else if t.Type == STOP_ON_ERROR { // Token Type
				state.StopOnError = true
			} else if t.Type == FLOAT { // Token Type
				if result := state.evalFloatToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == PATH { // Token Type
				if result := state.evalPathToken(&t, stack, &context); result != nil {
					return *result
				}
			} else if t.Type == DATETIME { // Token Type
				stack.Push(parseDateTimeLiteral(t.Lexeme))
			} else if t.Type == AMPERSAND { // Token Type
				obj, err := stack.Pop()
				if err != nil {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot get the address of an empty stack.\n", t.Line, t.Column))
				}
				// Obj should be a list for now.
				list, ok := obj.(*MShellList)
				if !ok {
					return state.TypeMismatch(fmt.Sprintf("%d:%d: Cannot execute '&' on a %s.\n", t.Line, t.Column, obj.TypeName()))
				}

				list.RunInBackground = true
				stack.Push(list)
			} else if t.Type == NOTEQUAL { // Token Type
				if result := state.evalNotEqualToken(&t, stack, &context); result != nil {
					return *result
				}
			} else {
				return state.TypeMismatch(fmt.Sprintf("%d:%d: We haven't implemented the token type '%s' ('%s') yet.\n", t.Line, t.Column, t.Type, t.Lexeme))
			}

	return EvalResult{true, false, -1, 0, false}
}

// evalSimpleToken evaluates the token kinds that only work on the stack and
// variables: literals, arithmetic, comparisons, and variable reads and
// writes. These are the most common tokens, and calling them directly
// avoids the cost of entering evaluateBuiltinToken. handled is false for every
// other kind of token.
func (state *EvalState) evalSimpleToken(t *Token, stack *MShellStack, context *ExecuteContext) (result *EvalResult, handled bool) {
	switch t.Type {
	case TRUE:
		return state.evalTrueToken(t, stack, context), true
	case FALSE:
		return state.evalFalseToken(t, stack, context), true
	case INTEGER:
		return state.evalIntegerToken(t, stack, context), true
	case STRING:
		return state.evalStringToken(t, stack, context), true
	case SINGLEQUOTESTRING:
		return state.evalSingleQuoteStringToken(t, stack, context), true
	case PLUS:
		return state.evalPlusToken(t, stack, context), true
	case MINUS:
		return state.evalMinusToken(t, stack, context), true
	case NOT:
		return state.evalNotToken(t, stack, context), true
	case GREATERTHANOREQUAL, LESSTHANOREQUAL:
		return state.evalGreaterLessEqualToken(t, stack, context), true
	case GREATERTHAN, LESSTHAN:
		return state.evalGreaterLessToken(t, stack, context), true
	case VARSTORE:
		return state.evalVarStoreToken(t, stack, context), true
	case VARRETRIEVE:
		return state.evalVarRetrieveToken(t, stack, context), true
	case EQUALS:
		return state.evalEqualsToken(t, stack, context), true
	case FLOAT:
		return state.evalFloatToken(t, stack, context), true
	case PATH:
		return state.evalPathToken(t, stack, context), true
	case NOTEQUAL:
		return state.evalNotEqualToken(t, stack, context), true
	}
	return nil, false
}

// evalTrueToken evaluates a TRUE token.
func (state *EvalState) evalTrueToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	stack.Push(MShellBool{true})
	return nil
}

// evalFalseToken evaluates a FALSE token.
func (state *EvalState) evalFalseToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	stack.Push(MShellBool{false})
	return nil
}

// evalIntegerToken evaluates a INTEGER token.
func (state *EvalState) evalIntegerToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	intVal, err := parseIntLiteral(t.Lexeme)
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing integer: %s\n", t.Line, t.Column, err.Error()))
	}

	stack.Push(MShellInt{intVal})
	return nil
}

// evalStringToken evaluates a STRING token.
func (state *EvalState) evalStringToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	parsedString, err := ParseRawString(t.Lexeme)
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing string: %s\n", t.Line, t.Column, err.Error()))
	}
	stack.Push(MShellString{parsedString})
	return nil
}

// evalSingleQuoteStringToken evaluates a SINGLEQUOTESTRING token.
func (state *EvalState) evalSingleQuoteStringToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	stack.Push(MShellString{t.Lexeme[1 : len(t.Lexeme)-1]})
	return nil
}

// evalPlusToken evaluates a PLUS token.
func (state *EvalState) evalPlusToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj1, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '+' operation on an empty stack.\n", t.Line, t.Column))
	}

	obj2, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '+' operation on a stack with only one item.\n", t.Line, t.Column))
	}

	switch obj1.(type) {
	case MShellInt:
		switch obj2.(type) {
		case MShellInt:
			stack.Push(MShellInt{obj2.(MShellInt).Value + obj1.(MShellInt).Value})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add an integer to a %s (%s). Use 'toFloat' / 'toInt' to convert explicitly — '+' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName(), obj2.DebugString()))
		}
	case MShellFloat:
		switch obj2.(type) {
		case MShellFloat:
			stack.Push(MShellFloat{obj2.(MShellFloat).Value + obj1.(MShellFloat).Value})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add a float to a %s. Use 'toFloat' / 'toInt' to convert explicitly — '+' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
		}
	case MShellString:
		switch obj2.(type) {
		case MShellString:
			stack.Push(MShellString{obj2.(MShellString).Content + obj1.(MShellString).Content})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add a string ('%s') to a %s (%s).\n", t.Line, t.Column, obj1.(MShellString).Content, obj2.TypeName(), obj2.DebugString()))
		}
	case *MShellList:
		switch obj2.(type) {
		case *MShellList:
			newList := NewList(len(obj2.(*MShellList).Items) + len(obj1.(*MShellList).Items))
			copy(newList.Items, obj2.(*MShellList).Items)
			copy(newList.Items[len(obj2.(*MShellList).Items):], obj1.(*MShellList).Items)
			stack.Push(newList)
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add a list to a %s.\n", t.Line, t.Column, obj2.TypeName()))
		}
	case MShellPath:
		switch obj2.(type) {
		case MShellPath:
			// Do string join, not path join. Concat the strings
			stack.Push(MShellPath{obj2.(MShellPath).Path + obj1.(MShellPath).Path})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add a path to a %s.\n", t.Line, t.Column, obj2.TypeName()))
		}
	case MShellBinary:
		switch obj2.(type) {
		case MShellBinary:
			stack.Push(concatBinary(obj2.(MShellBinary), obj1.(MShellBinary)))
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add a binary to a %s.\n", t.Line, t.Column, obj2.TypeName()))
		}
	case *MShellGrid, *MShellGridView:
		switch obj2.(type) {
		case *MShellGrid, *MShellGridView:
			newGrid, err := concatGrids(obj2, obj1)
			if err != nil {
				return state.checkedPtr(fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
			}
			stack.Push(newGrid)
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot add a %s to a %s.\n", t.Line, t.Column, obj1.TypeName(), obj2.TypeName()))
		}
	default:
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '+' between a %s and a %s.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
	}
	return nil
}

// evalMinusToken evaluates a MINUS token.
func (state *EvalState) evalMinusToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj1, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '-' operation on an empty stack.\n", t.Line, t.Column))
	}

	obj2, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '-' operation on a stack with only one item.\n", t.Line, t.Column))
	}

	switch obj1.(type) {
	case MShellInt:
		switch obj2.(type) {
		case MShellInt:
			stack.Push(MShellInt{obj2.(MShellInt).Value - obj1.(MShellInt).Value})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot subtract an integer from a %s. Use 'toFloat' / 'toInt' to convert explicitly — '-' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
		}
	case MShellFloat:
		switch obj2.(type) {
		case MShellFloat:
			stack.Push(MShellFloat{obj2.(MShellFloat).Value - obj1.(MShellFloat).Value})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot subtract a float from a %s. Use 'toFloat' / 'toInt' to convert explicitly — '-' does not coerce numeric types.\n", t.Line, t.Column, obj2.TypeName()))
		}
	case *MShellDateTime:
		switch obj2.(type) {
		case *MShellDateTime:
			// Return a float with the difference in days.
			days := obj2.(*MShellDateTime).Time.Sub(obj1.(*MShellDateTime).Time).Hours() / 24
			stack.Push(MShellFloat{days})
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot subtract a %s from a %s.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
		}
	default:
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '-' to a %s and %s.\n", t.Line, t.Column, obj2.TypeName(), obj1.TypeName()))
	}
	return nil
}

// evalNotToken evaluates a NOT token.
func (state *EvalState) evalNotToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
	}

	switch objTyped := obj.(type) {
	case MShellBool:
		stack.Push(MShellBool{!objTyped.Value})
	case MShellInt:
		if objTyped.Value == 0 {
			stack.Push(MShellBool{false})
		} else {
			stack.Push(MShellBool{true})
		}
	default:
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '%s' to a %s.\n", t.Line, t.Column, t.Lexeme, obj.TypeName()))
	}
	return nil
}

// evalGreaterLessEqualToken evaluates a GREATERTHANOREQUAL / LESSTHANOREQUAL token.
func (state *EvalState) evalGreaterLessEqualToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj1, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
	}

	obj2, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '%s' operation on a stack with only one item.\n", t.Line, t.Column, t.Lexeme))
	}

	if obj1.IsNumeric() && obj2.IsNumeric() {
		// No implicit numeric coercion: both must be the same type.
		obj1Int, isInt1 := obj1.(MShellInt)
		obj2Int, isInt2 := obj2.(MShellInt)
		obj1Flt, isFlt1 := obj1.(MShellFloat)
		obj2Flt, isFlt2 := obj2.(MShellFloat)
		switch {
		case isInt1 && isInt2:
			if t.Type == GREATERTHANOREQUAL {
				stack.Push(MShellBool{obj2Int.Value >= obj1Int.Value})
			} else {
				stack.Push(MShellBool{obj2Int.Value <= obj1Int.Value})
			}
		case isFlt1 && isFlt2:
			if t.Type == GREATERTHANOREQUAL {
				stack.Push(MShellBool{obj2Flt.Value >= obj1Flt.Value})
			} else {
				stack.Push(MShellBool{obj2Flt.Value <= obj1Flt.Value})
			}
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '%s' across numeric types %s and %s. Use 'toFloat' / 'toInt' to convert explicitly.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
		}
	} else {

		obj1Date, ok1 := obj1.(*MShellDateTime)
		obj2Date, ok2 := obj2.(*MShellDateTime)
		obj1Rune, isRune1 := obj1.(MShellRune)
		obj2Rune, isRune2 := obj2.(MShellRune)

		if isRune1 && isRune2 {
			if t.Type == GREATERTHANOREQUAL {
				stack.Push(MShellBool{obj2Rune.Value >= obj1Rune.Value})
			} else {
				stack.Push(MShellBool{obj2Rune.Value <= obj1Rune.Value})
			}
		} else if ok1 && ok2 {
			if t.Type == GREATERTHANOREQUAL {
				stack.Push(MShellBool{obj2Date.Time.After(obj1Date.Time) || obj2Date.Time.Equal(obj1Date.Time)})
			} else {
				stack.Push(MShellBool{obj2Date.Time.Before(obj1Date.Time) || obj2Date.Time.Equal(obj1Date.Time)})
			}
		} else {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '%s' to a %s and a %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
		}
	}
	return nil
}

// evalGreaterLessToken evaluates a GREATERTHAN / LESSTHAN token.
func (state *EvalState) evalGreaterLessToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	// This can either be normal comparison for numerics, or it's a redirect on a list or quotation.
	obj1, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '%s' operation on an empty stack.\n", t.Line, t.Column, t.Lexeme))
	}

	obj2, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '%s' operation on a stack with only one item.\n", t.Line, t.Column, t.Lexeme))
	}

	if obj1.IsNumeric() && obj2.IsNumeric() {
		// No implicit numeric coercion: both must be the same type.
		obj1Int, isInt1 := obj1.(MShellInt)
		obj2Int, isInt2 := obj2.(MShellInt)
		obj1Flt, isFlt1 := obj1.(MShellFloat)
		obj2Flt, isFlt2 := obj2.(MShellFloat)
		switch {
		case isInt1 && isInt2:
			if t.Type == GREATERTHAN {
				stack.Push(MShellBool{obj2Int.Value > obj1Int.Value})
			} else {
				stack.Push(MShellBool{obj2Int.Value < obj1Int.Value})
			}
		case isFlt1 && isFlt2:
			if t.Type == GREATERTHAN {
				stack.Push(MShellBool{obj2Flt.Value > obj1Flt.Value})
			} else {
				stack.Push(MShellBool{obj2Flt.Value < obj1Flt.Value})
			}
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '%s' across numeric types %s and %s. Use 'toFloat' / 'toInt' to convert explicitly.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
		}
	} else {
		if t.Type == GREATERTHAN {
			if desc := stdoutDestinationDescOf(obj2); desc != "" {
				return state.failPtrKind(redirectConflictKind(obj2), fmt.Sprintf("%d:%d: Cannot apply '%s': stdout already has %s. Each stream has exactly one destination.\n", t.Line, t.Column, t.Lexeme, desc))
			}
		}
		switch obj1.(type) {
		case MShellString:
			path := obj1.(MShellString).Content
			if containsNullByte(path) {
				return state.checkedPtr(fmt.Sprintf("%d:%d: Found a null byte in the redirection file path. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column))
			}
			switch obj2 := obj2.(type) {
			case *MShellList:
				if t.Type == GREATERTHAN {
					obj2.StandardOutputFile = path
				} else { // LESSTHAN, input redirection
					obj2.StdinBehavior = STDIN_CONTENT
					obj2.StandardInputContents = path
				}
				stack.Push(obj2)
			case *MShellQuotation:
				if t.Type == GREATERTHAN {
					obj2.StandardOutputFile = path
				} else { // LESSTHAN, input redirection
					obj2.StdinBehavior = STDIN_CONTENT
					obj2.StandardInputContents = path
				}
				stack.Push(obj2)
			case *MShellPipe:
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot redirect a string (%s) to a Pipe (%s). Add the redirection to the final item in the pipeline.\n", t.Line, t.Column, obj1.DebugString(), obj2.DebugString()))
			default:
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot redirect a string (%s) to a %s (%s).\n", t.Line, t.Column, obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
			}
		case MShellBinary:
			if t.Type == LESSTHAN {
				switch obj2.(type) {
				case *MShellList:
					obj2.(*MShellList).StdinBehavior = STDIN_BINARY
					obj2.(*MShellList).StandardInputBinary = obj1.(MShellBinary).Data
					obj2.(*MShellList).StandardInputContents = ""
					obj2.(*MShellList).StandardInputFile = ""
					stack.Push(obj2)
				case *MShellQuotation:
					obj2.(*MShellQuotation).StdinBehavior = STDIN_BINARY
					obj2.(*MShellQuotation).StandardInputBinary = obj1.(MShellBinary).Data
					obj2.(*MShellQuotation).StandardInputContents = ""
					obj2.(*MShellQuotation).StandardInputFile = ""
					stack.Push(obj2)
				case *MShellPipe:
					return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot redirect binary data (%s) to a Pipe (%s). Add the redirection to the final item in the pipeline.\n", t.Line, t.Column, obj1.DebugString(), obj2.DebugString()))
				default:
					return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot redirect binary data (%s) to a %s (%s).\n", t.Line, t.Column, obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
				}
			} else {
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot redirect binary data (%s) to a %s (%s). Use '<' for input redirection.\n", t.Line, t.Column, obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
			}
		case MShellPath:
			path := obj1.(MShellPath).Path
			if containsNullByte(path) {
				return state.checkedPtr(fmt.Sprintf("%d:%d: Found a null byte in the redirection file path. This is almost certainly not intended. You may have built the file name from UTF-16. Please ensure that your string is UTF-8 for the most predictable results.\n", t.Line, t.Column))
			}
			switch obj2 := obj2.(type) {
			case *MShellList:
				if t.Type == GREATERTHAN {
					obj2.StandardOutputFile = path
				} else { // LESSTHAN, input redirection
					obj2.StdinBehavior = STDIN_FILE
					obj2.StandardInputFile = path
				}
				stack.Push(obj2)
			case *MShellQuotation:
				if t.Type == GREATERTHAN {
					obj2.StandardOutputFile = path
				} else {
					obj2.StdinBehavior = STDIN_FILE
					obj2.StandardInputFile = path
				}
				stack.Push(obj2)
			default:
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot redirect a path (%s) to a %s (%s).\n", t.Line, t.Column, obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
			}
		case *MShellDateTime:
			switch obj2.(type) {
			case *MShellDateTime:
				if t.Type == GREATERTHAN {
					stack.Push(MShellBool{obj2.(*MShellDateTime).Time.After(obj1.(*MShellDateTime).Time)})
				} else {
					stack.Push(MShellBool{obj2.(*MShellDateTime).Time.Before(obj1.(*MShellDateTime).Time)})
				}
			default:
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot %s a datetime (%s) to a %s (%s).\n", t.Line, t.Column, t.Lexeme, obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
			}
		case MShellRune:
			obj2Rune, ok := obj2.(MShellRune)
			if !ok {
				return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot %s a rune (%s) to a %s (%s).\n", t.Line, t.Column, t.Lexeme, obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
			}
			if t.Type == GREATERTHAN {
				stack.Push(MShellBool{obj2Rune.Value > obj1.(MShellRune).Value})
			} else {
				stack.Push(MShellBool{obj2Rune.Value < obj1.(MShellRune).Value})
			}
		default:
			return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do a %s operation with a %s (%s) and a %s (%s).\n", t.Line, t.Column, t.Lexeme, obj1.TypeName(), obj1.DebugString(), obj2.TypeName(), obj2.DebugString()))
		}
	}
	return nil
}

// evalVarStoreToken evaluates a VARSTORE token.
func (state *EvalState) evalVarStoreToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj, err := stack.Pop()
	varName := t.Lexeme[0 : len(t.Lexeme)-1] // Remove the trailing !

	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Nothing on stack to store into variable %s.\n", t.Line, t.Column, varName))
	}

	context.Variables[varName] = obj
	return nil
}

// evalVarRetrieveToken evaluates a VARRETRIEVE token.
func (state *EvalState) evalVarRetrieveToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	name := t.Lexeme[1:] // Remove the leading @
	obj, found_mshell_variable := context.Variables[name]
	if found_mshell_variable {
		stack.Push(obj)
	} else {
		var message strings.Builder
		fmt.Fprintf(&message, "%d:%d: Variable %s not found.\n", t.Line, t.Column, name)
		message.WriteString("Variables:\n")
		for key := range context.Variables {
			fmt.Fprintf(&message, "  %s\n", key)
		}
		return state.checkedPtr(message.String())
	}
	return nil
}

// evalEqualsToken evaluates a EQUALS token.
func (state *EvalState) evalEqualsToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj1, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '=' operation on an empty stack.\n", t.Line, t.Column))
	}
	obj2, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '=' operation on a stack with only one item.\n", t.Line, t.Column))
	}

	doesEqual, err := objectsEqual(obj1, obj2)
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot compare '=' between %s (%s) and %s (%s): %s\n", t.Line, t.Column, obj1.TypeName(), obj1.DebugString(), obj2.TypeName(), obj2.DebugString(), err.Error()))
	}

	stack.Push(MShellBool{doesEqual})
	return nil
}

// evalFloatToken evaluates a FLOAT token.
func (state *EvalState) evalFloatToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	floatVal, err := strconv.ParseFloat(t.Lexeme, 64)
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Error parsing float: %s\n", t.Line, t.Column, err.Error()))
	}
	stack.Push(MShellFloat{floatVal})
	return nil
}

// evalPathToken evaluates a PATH token.
func (state *EvalState) evalPathToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	stack.Push(MShellPath{t.Lexeme[1 : len(t.Lexeme)-1]})
	return nil
}

// evalNotEqualToken evaluates a NOTEQUAL token.
func (state *EvalState) evalNotEqualToken(t *Token, stack *MShellStack, context *ExecuteContext) *EvalResult {
	obj1, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '!=' operation on an empty stack.\n", t.Line, t.Column))
	}

	obj2, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do '!=' operation on a stack with only one item.\n", t.Line, t.Column))
	}

	doesEqual, err := objectsEqual(obj1, obj2)
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot compare '!=' between %s and %s: %s\n", t.Line, t.Column, obj1.TypeName(), obj2.TypeName(), err.Error()))
	}

	stack.Push(MShellBool{!doesEqual})
	return nil
}


// readLimitEnvVar names the environment variable that caps how many bytes a
// bulk read into memory (the `stdin` builtin) will accept before failing,
// and how many bytes `decompress` gives before it gives an err.
const readLimitEnvVar = "MSH_READ_LIMIT"

// defaultReadLimit is the cap used when MSH_READ_LIMIT is unset: 100 MiB.
const defaultReadLimit int64 = 100 * 1024 * 1024

// parseReadLimit parses a MSH_READ_LIMIT value: a whole number of bytes.
// A value of 0 removes the limit.
func parseReadLimit(value string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a whole number of bytes, got '%s'", readLimitEnvVar, value)
	}
	return n, nil
}

// readLimit returns the effective bulk-read cap in bytes, or 0 for no limit.
// The environment is consulted on every call so that `setenv` within a script
// takes effect immediately.
func readLimit() (int64, error) {
	value, ok := os.LookupEnv(readLimitEnvVar)
	if !ok {
		return defaultReadLimit, nil
	}
	return parseReadLimit(value)
}

// errReadLimitExceeded is returned by readAllBounded when the input holds more
// bytes than the limit allows.
type errReadLimitExceeded struct {
	limit int64
}

func (e errReadLimitExceeded) Error() string {
	return fmt.Sprintf("input exceeds the %s of %d bytes", readLimitEnvVar, e.limit)
}

// readAllBounded reads r until EOF, failing as soon as more than limit bytes
// have been seen. It reads at most limit+1 bytes, so an overflowing or
// nonterminating stream never grows memory past the cap. A limit of 0 means
// no limit. Input of exactly limit bytes succeeds.
func readAllBounded(r io.Reader, limit int64) ([]byte, error) {
	var buffer bytes.Buffer
	if limit <= 0 {
		_, err := buffer.ReadFrom(r)
		return buffer.Bytes(), err
	}

	n, err := buffer.ReadFrom(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, errReadLimitExceeded{limit}
	}
	return buffer.Bytes(), nil
}

// cutOnce splits s at the first sep, as strings.SplitN(s, sep, 2) does,
// but without allocating a slice for the two parts. An empty sep splits
// after the first character, as 'split' does; SplitN would count every
// character of s to do that.
func cutOnce(s, sep string) (before, after string, found bool) {
	if sep == "" {
		_, size := utf8.DecodeRuneInString(s)
		if size == 0 || size == len(s) {
			return "", "", false
		}
		return s[:size], s[size:], true
	}
	return strings.Cut(s, sep)
}
