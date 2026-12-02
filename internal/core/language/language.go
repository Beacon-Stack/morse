// Package language normalises the many ways subtitle languages are written
// ("en", "eng", "English", "pt-BR", "Portuguese (Brazil)") into one code.
//
// Morse's canonical form is a lower-case BCP 47 tag: a two-letter base
// language where one exists ("en"), plus a region or script only when it
// was given and matters ("pt-br", "zh-hant").
package language

import (
	"fmt"
	"strings"
	"sync"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

// Code is a canonical language code, e.g. "en" or "pt-br".
type Code string

// String returns the code as a plain string.
func (c Code) String() string { return string(c) }

// Base returns the language without region or script: "pt" for "pt-br".
func (c Code) Base() Code {
	if i := strings.IndexByte(string(c), '-'); i > 0 {
		return c[:i]
	}
	return c
}

// Name returns the English name of the language, e.g. "Brazilian Portuguese".
func (c Code) Name() string {
	tag, err := language.Parse(string(c))
	if err != nil {
		return string(c)
	}
	return display.English.Tags().Name(tag)
}

// IETF returns the code in conventional BCP 47 casing, e.g. "pt-BR".
func (c Code) IETF() string {
	tag, err := language.Parse(string(c))
	if err != nil {
		return string(c)
	}
	return tag.String()
}

// Matches reports whether a subtitle in language other satisfies a request
// for c. A request for a bare language ("pt") accepts any variant
// ("pt-br"); a request for a variant accepts only that variant.
func (c Code) Matches(other Code) bool {
	if c == other {
		return true
	}
	return c == c.Base() && c == other.Base()
}

// aliases are names and codes that golang.org/x/text does not resolve the
// way subtitle sites use them.
var aliases = map[string]Code{
	"pb":                      "pt-br", // OpenSubtitles / Addic7ed code
	"pob":                     "pt-br",
	"brazilian":               "pt-br",
	"portuguese (brazil)":     "pt-br",
	"portuguese (brazilian)":  "pt-br",
	"portuguese-br":           "pt-br",
	"chinese (simplified)":    "zh-hans",
	"chinese (traditional)":   "zh-hant",
	"chs":                     "zh-hans",
	"cht":                     "zh-hant",
	"zht":                     "zh-hant",
	"zhe":                     "zh-hans",
	"spanish (latin america)": "es-419",
	"spanish (spain)":         "es-es",
	"ea":                      "es-419",
	"french (canada)":         "fr-ca",
	"french (canadian)":       "fr-ca",
	"greek":                   "el",
	"farsi":                   "fa",
	"serbian (latin)":         "sr-latn",
	"serbian (cyrillic)":      "sr-cyrl",
	"norwegian":               "no",
	"scc":                     "sr",
	"scr":                     "hr",
	"gre":                     "el",
	"cze":                     "cs",
	"ger":                     "de",
	"fre":                     "fr",
	"dut":                     "nl",
	"rum":                     "ro",
	"slo":                     "sk",
	"chi":                     "zh",
	"per":                     "fa",
	"may":                     "ms",
	"ice":                     "is",
	"alb":                     "sq",
	"arm":                     "hy",
	"baq":                     "eu",
	"bur":                     "my",
	"geo":                     "ka",
	"mac":                     "mk",
	"wel":                     "cy",
	"tib":                     "bo",
}

var (
	namesOnce sync.Once
	names     map[string]Code
)

// englishNames maps lower-cased English language names ("french") to codes,
// built once from every two-letter language x/text knows.
func englishNames() map[string]Code {
	namesOnce.Do(func() {
		names = make(map[string]Code, 200)
		namer := display.English.Languages()
		for a := 'a'; a <= 'z'; a++ {
			for b := 'a'; b <= 'z'; b++ {
				code := string([]rune{a, b})
				base, err := language.ParseBase(code)
				if err != nil || base.String() != code {
					continue
				}
				name := strings.ToLower(namer.Name(base))
				if name == "" || name == code {
					continue
				}
				if _, taken := names[name]; !taken {
					names[name] = Code(code)
				}
			}
		}
	})
	return names
}

// Parse normalises a language written as a code ("en", "eng", "pt-BR",
// "pt_BR") or an English name ("English", "Portuguese (Brazil)").
func Parse(s string) (Code, error) {
	in := strings.ToLower(strings.TrimSpace(s))
	if in == "" {
		return "", fmt.Errorf("language is empty")
	}
	if c, ok := aliases[in]; ok {
		return c, nil
	}
	if c, ok := englishNames()[in]; ok {
		return c, nil
	}
	// "und" (undetermined), "mis" and "zxx" (no linguistic content) parse
	// as valid tags but are not languages a person can ask for.
	switch in {
	case "und", "mis", "mul", "zxx", "unk", "unknown":
		return "", fmt.Errorf("unknown language %q", s)
	}
	tag, err := language.Parse(strings.ReplaceAll(in, "_", "-"))
	if err != nil {
		return "", fmt.Errorf("unknown language %q", s)
	}
	base, script, region := tag.Raw()
	if base.String() == "und" {
		return "", fmt.Errorf("unknown language %q", s)
	}
	code := base.String()
	// Keep a script or region only when the caller wrote one; x/text
	// would otherwise report the likely defaults (Latn, US) as "known".
	if strings.ContainsAny(in, "-_") {
		if s := script.String(); s != "Zzzz" {
			code += "-" + strings.ToLower(s)
		}
		if r := region.String(); r != "ZZ" {
			code += "-" + strings.ToLower(r)
		}
	}
	return Code(code), nil
}

// MustParse is Parse for constants in tests and tables; it panics on error.
func MustParse(s string) Code {
	c, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return c
}

// ParseList normalises several languages, dropping duplicates and keeping
// the first-seen order (which is the order of preference).
func ParseList(in []string) ([]Code, error) {
	out := make([]Code, 0, len(in))
	seen := make(map[Code]bool, len(in))
	for _, s := range in {
		c, err := Parse(s)
		if err != nil {
			return nil, err
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out, nil
}
