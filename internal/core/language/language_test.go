package language

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string]Code{
		// Two- and three-letter codes, any case.
		"en": "en", "EN": "en", "eng": "en", "fr": "fr", "fra": "fr", "fre": "fr",
		"de": "de", "deu": "de", "ger": "de", "es": "es", "spa": "es",
		"nl": "nl", "dut": "nl", "cs": "cs", "cze": "cs", "el": "el", "gre": "el",
		"zh": "zh", "chi": "zh", "zho": "zh", "ja": "ja", "jpn": "ja",
		// English names, as Gestdown and Podnapisi return them.
		"English": "en", "french": "fr", "German": "de", " Spanish ": "es",
		"Dutch": "nl", "Greek": "el", "Japanese": "ja", "Norwegian": "no",
		// Regional variants in every spelling seen in the wild.
		"pt-BR": "pt-br", "pt_BR": "pt-br", "pt-br": "pt-br", "pb": "pt-br", "pob": "pt-br",
		"Portuguese (Brazil)": "pt-br", "Portuguese (Brazilian)": "pt-br",
		"pt": "pt", "por": "pt", "Portuguese": "pt",
		"zh-Hant": "zh-hant", "zh-TW": "zh-tw", "Chinese (Traditional)": "zh-hant",
		"es-419": "es-419", "fr-CA": "fr-ca", "sr-Latn": "sr-latn",
	}
	for in, want := range cases {
		got, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q) error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("Parse(%q) = %q; want %q", in, got, want)
		}
	}
}

// A bare code must not grow a guessed region or script: "en" stays "en",
// not "en-latn-us".
func TestParse_DoesNotInventRegion(t *testing.T) {
	for _, in := range []string{"en", "pt", "zh", "sr", "es"} {
		if got, _ := Parse(in); got.String() != in {
			t.Errorf("Parse(%q) = %q; want it unchanged", in, got)
		}
	}
}

func TestParse_Rejects(t *testing.T) {
	for _, in := range []string{"", "  ", "und", "zxx", "unknown", "klingonese", "e", "12", "../etc"} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %q; want an error", in, got)
		}
	}
}

func TestCodeHelpers(t *testing.T) {
	if got := Code("pt-br").Base(); got != "pt" {
		t.Errorf("Base = %q", got)
	}
	if got := Code("en").Base(); got != "en" {
		t.Errorf("Base = %q", got)
	}
	if got := Code("pt-br").IETF(); got != "pt-BR" {
		t.Errorf("IETF = %q; want pt-BR", got)
	}
	if got := Code("en").Name(); got != "English" {
		t.Errorf("Name = %q; want English", got)
	}
	if got := Code("pt-br").Name(); got != "Brazilian Portuguese" {
		t.Errorf("Name = %q; want Brazilian Portuguese", got)
	}
}

func TestMatches(t *testing.T) {
	cases := []struct {
		want, have Code
		ok         bool
	}{
		{"en", "en", true},
		{"pt", "pt-br", true},  // any Portuguese will do
		{"pt-br", "pt", false}, // asked for Brazilian specifically
		{"pt-br", "pt-pt", false},
		{"pt-br", "pt-br", true},
		{"en", "fr", false},
	}
	for _, c := range cases {
		if got := c.want.Matches(c.have); got != c.ok {
			t.Errorf("%q.Matches(%q) = %v; want %v", c.want, c.have, got, c.ok)
		}
	}
}

func TestParseList(t *testing.T) {
	got, err := ParseList([]string{"eng", "fr", "English", "pt-BR"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []Code{"en", "fr", "pt-br"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseList = %v; want %v", got, want)
	}
	if _, err := ParseList([]string{"en", "nope-nope-nope"}); err == nil {
		t.Fatal("expected an error for an unknown language in the list")
	}
}
