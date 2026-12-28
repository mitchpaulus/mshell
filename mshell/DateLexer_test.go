package main

import (
	"testing"
	"time"
)

// TestParseDateTime checks single dates, each with no date order learned
// before it unless order says so. tests/success/todt_parse.msh has the
// common forms; these are the ones around them.
func TestParseDateTime(t *testing.T) {
	const bad = "" // does not parse
	const base = "2026-08-17T15:00:32"
	cases := []struct {
		in    string
		order DateOrder
		want  string // as 2006-01-02T15:04:05.999999999
	}{
		// Year, month and day.
		{"Jun 5, 2027", ORDER_UNSET, "2027-06-05T00:00:00"},
		{"2025 March 3", ORDER_UNSET, "2025-03-03T00:00:00"},
		{"1 august 23", ORDER_UNSET, "2023-08-01T00:00:00"},
		{"12/16/25", ORDER_UNSET, "2025-12-16T00:00:00"},
		{"16/06/2025", ORDER_UNSET, "2025-06-16T00:00:00"},
		{"45-06-16", ORDER_UNSET, "2045-06-16T00:00:00"},
		{"16 Sep 5", ORDER_UNSET, "2016-09-05T00:00:00"},
		// Two readings: no result until an order is known.
		{"24 Sep. 23", ORDER_UNSET, bad},
		{"16 5 06", ORDER_UNSET, bad},
		{"10/2/2022", ORDER_UNSET, bad},
		{"10/2/2022", ORDER_MDY, "2022-10-02T00:00:00"},
		{"1/2/25", ORDER_MDY, "2025-01-02T00:00:00"},
		{"2026-123-17", ORDER_UNSET, bad},

		// AM and PM.
		{"12/16/25 2:56 PM", ORDER_UNSET, "2025-12-16T14:56:00"},
		{"1/12/2025 12:56:13 AM", ORDER_MDY, "2025-01-12T00:56:13"},
		{"1/12/2025 12:56:13 PM", ORDER_MDY, "2025-01-12T12:56:13"},
		{"1/12/2025 2:56:13 PM", ORDER_MDY, "2025-01-12T14:56:13"},
		{"2026-08-17 5 PM", ORDER_UNSET, "2026-08-17T17:00:00"},
		{"2026-08-17 5PM", ORDER_UNSET, "2026-08-17T17:00:00"},
		{"2026-08-17 5 p.m.", ORDER_UNSET, "2026-08-17T17:00:00"},
		{"2026-08-17 5 AM", ORDER_UNSET, "2026-08-17T05:00:00"},
		{"2026-08-17 12 AM", ORDER_UNSET, "2026-08-17T00:00:00"},
		{"2026-08-17 12 PM", ORDER_UNSET, "2026-08-17T12:00:00"},
		{"Aug 17, 2026 11 PM", ORDER_UNSET, "2026-08-17T23:00:00"},
		{"2026-08-17 5 PM -05:00", ORDER_UNSET, "2026-08-17T17:00:00"},
		{"2026-08-17 5 PM +0530", ORDER_UNSET, "2026-08-17T17:00:00"},
		{"8/17/2026 3:00:32\u202FPM", ORDER_UNSET, base}, // narrow no-break space
		// A number with no sign after the AM/PM is an error.
		{"2026-08-17 5 PM 30", ORDER_UNSET, bad},
		{"2026-08-17 5:30 PM 30", ORDER_UNSET, bad},

		// A number too long for the part of the time it is in.
		{"2026-08-17 123:00", ORDER_UNSET, bad},
		{"2026-08-17 15:123", ORDER_UNSET, bad},
		{"2026-08-17 15:00:123", ORDER_UNSET, bad},

		// Fractions of a second. 1, 2 and 4 digits matter most: those
		// lengths are also the day, month and year tokens.
		{"2026-08-17T15:00:32.1", ORDER_UNSET, base + ".1"},
		{"2026-08-17T15:00:32.14", ORDER_UNSET, base + ".14"},
		{"2026-08-17T15:00:32.146", ORDER_UNSET, base + ".146"},
		{"2026-08-17T15:00:32.1463", ORDER_UNSET, base + ".1463"},
		{"2026-08-17T15:00:32.14630", ORDER_UNSET, base + ".1463"},
		{"2026-08-17T15:00:32.146300", ORDER_UNSET, base + ".1463"},
		{"2026-08-17T15:00:32.1463007Z", ORDER_UNSET, base + ".1463007"},
		{"2026-08-17T15:00:32.14630078", ORDER_UNSET, base + ".14630078"},
		{"2026-08-17T15:00:32.146300789Z", ORDER_UNSET, base + ".146300789"},
		{"2026-08-17T15:00:32.1463007891", ORDER_UNSET, base + ".146300789"}, // the rest is dropped
		{"2026-08-17T15:00:32.05Z", ORDER_UNSET, base + ".05"},
		{"2026-08-17T15:00:32.0005Z", ORDER_UNSET, base + ".0005"},
		{"2026-08-17 15:00:32,1463", ORDER_UNSET, base + ".1463"},
		{"2026-08-17 15:00:32 05", ORDER_UNSET, base + ".05"},
		{"8/17/2026 3:00:32.1463 PM", ORDER_UNSET, base + ".1463"},
		{"8/17/2026 12:00:32.14 AM", ORDER_UNSET, "2026-08-17T00:00:32.14"},
		{"8/17/2026 3:00:32 PM", ORDER_UNSET, base},
		// Anything after it is ignored.
		{"2026-08-17T15:00:32.1463 99", ORDER_UNSET, base + ".1463"},
		{"2026-08-17T15:00:32.1463 PM 99 Aug 2027", ORDER_UNSET, base + ".1463"},
		{"8/17/2026 3:00:32 PM 99", ORDER_UNSET, base},

		// A UTC offset is never applied, and never read as the fraction.
		{"2026-08-17T15:00:32+05:30", ORDER_UNSET, base},
		{"2026-08-17T15:00:32-05:00", ORDER_UNSET, base},
		{"2026-08-17T15:00:32+0530", ORDER_UNSET, base},
		{"2026-08-17T15:00:32-0500", ORDER_UNSET, base},
		{"2026-08-17T15:00:32+05", ORDER_UNSET, base},
		{"2026-08-17T15:00:32-05", ORDER_UNSET, base},
		{"2026-08-17 15:00:32 +05:30", ORDER_UNSET, base},
		{"2026-08-17 15:00:32 - 05:00", ORDER_UNSET, base},
		{"2026-08-17 15:00:32 UTC+5", ORDER_UNSET, base},
		{"2026-08-17 15:00:32 GMT+5:30", ORDER_UNSET, base},
		{"2026-08-17T15:00:32.1463+05:30", ORDER_UNSET, base + ".1463"},
		{"2026-08-17T15:00:32,1463-05:00", ORDER_UNSET, base + ".1463"},
		{"2026-08-17 15:00:32.1463+00", ORDER_UNSET, base + ".1463"},        // PostgreSQL
		{"2026-08-17 15:00:32.1463 +0000 UTC", ORDER_UNSET, base + ".1463"}, // Go time.String()
		{"Mon, 17 Aug 2026 15:00:32 +0000", ORDER_UNSET, base},              // email
		{"Mon Aug 17 2026 15:00:32 GMT+0530 (India Standard Time)", ORDER_UNSET, base}, // JavaScript Date.toString()
		{"8/17/2026 3:00:32 PM -05:00", ORDER_UNSET, base},
		{"8/17/2026 3:00:32.5 PM +05:30", ORDER_UNSET, base + ".5"},
		{"2026-08-17T15:00:32\u221205:00", ORDER_UNSET, base}, // minus sign
		{"2026-08-17T15:00:32\u201305:00", ORDER_UNSET, base}, // en dash
		{"2026-08-17T15:00:32\uFF0D05:00", ORDER_UNSET, base}, // fullwidth hyphen-minus
		{"2026-08-17T15:00:32\uFF0B05:30", ORDER_UNSET, base}, // fullwidth plus sign
		{"2026-08-17T15:00:32 \u2212 05:00", ORDER_UNSET, base},
		// After a time with no seconds, only an hour, and only a date.
		{"2026-08-17T15:00+05:30", ORDER_UNSET, "2026-08-17T15:00:00"},
		{"2026-08-17T15:00-05:00", ORDER_UNSET, "2026-08-17T15:00:00"},
		{"8/17/2026 3:00 PM -05:00", ORDER_UNSET, "2026-08-17T15:00:00"},
		{"8/17/2026 3:00 PM +0530", ORDER_UNSET, "2026-08-17T15:00:00"},
		{"2026-08-17T15+05:30", ORDER_UNSET, "2026-08-17T15:00:00"},
		{"2026-08-17+05:30", ORDER_UNSET, "2026-08-17T00:00:00"},

		// In a file name '-' is between the parts of the time, so it does
		// not start an offset.
		{"2026-08-17T15-00-32", ORDER_UNSET, base},
		{"2026-08-17_15-00-32-146", ORDER_UNSET, base + ".146"},
		{"2026-08-17_15-00-32+05", ORDER_UNSET, base},
		{"2026-08-17T15-05", ORDER_UNSET, "2026-08-17T15:05:00"},
		{"2026-08-17-15-05-09", ORDER_UNSET, "2026-08-17T15:05:09"},
	}
	for _, tc := range cases {
		order := tc.order
		got := bad
		if parsed, err := ParseDateTime(tc.in, &order); err == nil {
			got = parsed.Format("2006-01-02T15:04:05.999999999")
		}
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTokensPastMaxAreIgnored(t *testing.T) {
	// The lexer stops after maxDateTokens tokens. That is only right if no later token can
	// change the result, so try every sequence of tokens one and two longer than that.
	// One token of each kind the parser tells apart is enough. For a number that is whether
	// it is 1 or 2 digits, and whether a '+' or '-' came before it.
	kinds := []DateToken{
		{Lexeme: "08", Value: 8, Type: DATEINT2},
		{Lexeme: "08", Value: 8, Type: DATEINT2, Prev: '+'},
		{Lexeme: "08", Value: 8, Type: DATEINT2, Prev: '-'},
		{Lexeme: "146", Value: 146, Type: DATEINTN},
		{Lexeme: "146", Value: 146, Type: DATEINTN, Prev: '+'},
		{Lexeme: "146", Value: 146, Type: DATEINTN, Prev: '-'},
		{Lexeme: "PM", Type: DATEPM},
		{Lexeme: "Aug", Type: DATEAUG},
	}
	date := []DateToken{
		{Lexeme: "2026", Value: 2026, Type: DATEINT4},
		{Lexeme: "08", Value: 8, Type: DATEINT2, Prev: '-'},
		{Lexeme: "17", Value: 17, Type: DATEINT2, Prev: '-'},
	}

	for length := maxDateTokens + 1; length <= maxDateTokens+2; length++ {
		tokens := make([]DateToken, length)
		copy(tokens, date)
		choice := make([]int, length-len(date))
		for {
			for i, kind := range choice {
				tokens[len(date)+i] = kinds[kind]
			}
			all, allErr := ParseDateTimeTokens(tokens, nil)
			kept, keptErr := ParseDateTimeTokens(tokens[:maxDateTokens], nil)
			if !all.Equal(kept) || allErr != keptErr {
				t.Fatalf("%v: all the tokens give %v %v, the first %d give %v %v", tokens, all, allErr, maxDateTokens, kept, keptErr)
			}

			// Step to the next sequence, like counting up a number with one digit per token.
			i := 0
			for i < len(choice) && choice[i] == len(kinds)-1 {
				choice[i] = 0
				i++
			}
			if i == len(choice) {
				break
			}
			choice[i]++
		}
	}
}

func TestDateOrderLearning(t *testing.T) {
	// Ambiguous with nothing learned: fails.
	order := new(DateOrder)
	if _, err := ParseDateTime("06/05/2025", order); err == nil {
		t.Errorf("Expected ambiguous date to fail with no learned order")
	}

	// ISO does not teach anything.
	if _, err := ParseDateTime("2025-06-16", order); err != nil {
		t.Errorf("ISO failed: %v", err)
	}
	if *order != ORDER_UNSET {
		t.Errorf("ISO date should not set the order, got %d", *order)
	}

	// A day > 12 first teaches d/m/y, then the ambiguous date resolves that way.
	if _, err := ParseDateTime("16/06/2025", order); err != nil {
		t.Errorf("d/m/y failed: %v", err)
	}
	if *order != ORDER_DMY {
		t.Errorf("Expected DMY order, got %d", *order)
	}
	got, err := ParseDateTime("06/05/2025", order)
	if err != nil || got.Month() != time.May || got.Day() != 6 {
		t.Errorf("Expected 6 May 2025 under DMY, got %v %v", got, err)
	}

	// Last unambiguous date wins: an m/d/y-only date flips the order.
	if _, err := ParseDateTime("06/16/2025", order); err != nil {
		t.Errorf("Unambiguous m/d/y date should parse: %v", err)
	}
	if *order != ORDER_MDY {
		t.Errorf("Order should now be MDY, got %d", *order)
	}
	got, err = ParseDateTime("06/05/2025", order)
	if err != nil || got.Month() != time.June || got.Day() != 5 {
		t.Errorf("Expected June 5 2025 under MDY, got %v %v", got, err)
	}

	// Fresh evaluation, learn m/d/y instead.
	order = new(DateOrder)
	if _, err := ParseDateTime("12/16/25", order); err != nil {
		t.Errorf("m/d/y failed: %v", err)
	}
	if *order != ORDER_MDY {
		t.Errorf("Expected MDY order, got %d", *order)
	}
	got, err = ParseDateTime("06/05/2025", order)
	if err != nil || got.Month() != time.June || got.Day() != 5 {
		t.Errorf("Expected June 5 2025 under MDY, got %v %v", got, err)
	}
}
