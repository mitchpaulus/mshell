package main

import (
	"reflect"
	"testing"
)

func TestParseLinkHeaders(t *testing.T) {
	for input, want := range map[string][]LinkHeader{
		` <https://api.example.com/v1?page=2>; rel="next",<https://api.example.com/v1?page=5>; rel="last" `: {
			{Uri: "https://api.example.com/v1?page=2", Rel: "next", Params: map[string]string{}},
			{Uri: "https://api.example.com/v1?page=5", Rel: "last", Params: map[string]string{}},
		},
		`<https://example.com/first>; rel="prev"; title="The \"best\" example"; type=json; hreflang="en-US"`: {
			{Uri: "https://example.com/first", Rel: "prev", Params: map[string]string{"title": `The "best" example`, "type": "json", "hreflang": "en-US"}},
		},
	} {
		if got, err := ParseLinkHeaders(input); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, %v, want %+v", input, got, err, want)
		}
	}
}

func TestParseLinkHeadersErrors(t *testing.T) {
	for name, input := range map[string]string{
		"missing angle brackets":      `https://example.com>; rel="next"`,
		"missing rel parameter":       `<https://example.com>; title="no rel"`,
		"missing parameter value":     `<https://example.com>; rel=`,
		"unterminated quoted string":  `<https://example.com>; rel="next"; title="unterminated`,
		"missing comma between links": `<https://example.com>; rel="next" <https://example.com>; rel="last"`,
	} {
		if _, err := ParseLinkHeaders(input); err == nil {
			t.Errorf("%s: no error for %q", name, input)
		}
	}
}
