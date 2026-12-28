package main

import "testing"

// An overlay grows on its own and leaves its base unchanged: a check
// interns names without copying the base's.
func TestNameTableOverlay(t *testing.T) {
	base := NewNameTable()
	foo := base.Intern("foo")
	o := base.Overlay()
	if o.Intern("foo") != foo {
		t.Errorf("an overlay should find its base's names")
	}
	bar := o.Intern("bar")
	if bar < base.Len() || o.Name(bar) != "bar" || o.Name(foo) != "foo" {
		t.Errorf("overlay names: bar=%d (base len %d) %q %q", bar, base.Len(), o.Name(bar), o.Name(foo))
	}
	if _, ok := base.Lookup("bar"); ok {
		t.Errorf("an overlay must not change its base")
	}
	if o2 := base.Overlay(); o2.Intern("baz") != bar {
		t.Errorf("two overlays of one base should number their names alike")
	}
}

// Equal types have one id, however they were built: the checker compares ids.
// The order and nesting of members show in other tests; repeats only here.
func TestUnionDropsRepeats(t *testing.T) {
	a := NewTypeArena()
	if a.MakeUnion([]TypeId{TidInt, TidStr, TidInt}) != a.MakeUnion([]TypeId{TidInt, TidStr}) {
		t.Errorf("int | str | int is not int | str")
	}
}

// TestFormatRecordRemainders pins how messages and hover print what a
// record says about keys it does not name (plan question 19): a written
// shape type prints as written; a literal's exact type is marked `exact`,
// which is never written; a grid's known schema needs no mark.
func TestFormatRecordRemainders(t *testing.T) {
	a, names := NewTypeArena(), NewNameTable()
	fa := RecordField{Name: names.Intern("a"), Status: FieldRequired, Type: TidInt}
	open := a.MakeRecord([]RecordField{fa}, RecordField{Status: FieldOpen})
	exact := a.MakeRecord([]RecordField{fa}, RecordField{Status: FieldAbsent})
	cases := []struct {
		t    TypeId
		want string
	}{
		{open, "{a: int}"},
		{exact, "exact {a: int}"},
		{a.MakeRecord(nil, RecordField{Status: FieldOpen}), "{}"},
		{a.MakeRecord(nil, RecordField{Status: FieldAbsent}), "exact {}"},
		{a.MakeRecord([]RecordField{fa}, RecordField{Status: FieldOptional, Type: TidStr}), "{a: int, *: str}"},
		{a.MakeStrDict(TidInt), "{str: int}"},
		{a.MakeGridOf(TKGrid, exact), "Grid{a: int}"},
		{a.MakeGridOf(TKGrid, open), "Grid{a: int, ...}"},
		{a.MakeMaybeEnum(TidBottom), "none"},
		{a.MakeList(a.MakeMaybeEnum(TidBottom)), "[none]"},
		{a.MakeMaybeEnum(TidInt), "Maybe[int]"},
		{a.MakeVar(7), "_"},
	}
	for _, c := range cases {
		if got := FormatType(a, names, c.t); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}
