package xmlda

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestValidText pins the characters of XML 1.0 (§2.2).
func TestValidText(t *testing.T) {
	for s, want := range map[string]bool{
		"":                        true,
		"a\tb\r\nc €\u0085\uFFFD": true,
		"\U0010FFFF":              true,
		"\x00":                    false,
		"\x1F":                    false,
		"\uFFFE":                  false,
		"\uFFFF":                  false,
		"K\xF6ln":                 false, // ISO-8859-1
		"\xED\xA0\x80":            false, // a surrogate
	} {
		if got := ValidText(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
		if err := NewString(s).CheckEncodable(); (err == nil) != want {
			t.Errorf("CheckEncodable of %q: %v", s, err)
		}
	}
}

// TestValidText_IsWhatXMLAllows compares it with the plain definition, for
// texts in which every kind of character comes at every offset.
func TestValidText_IsWhatXMLAllows(t *testing.T) {
	plain := func(s string) bool {
		for _, r := range s {
			if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
				return false
			}
		}
		return utf8.ValidString(s)
	}
	pieces := []string{"a", "a", "a", "a", " ", "~", "\x7f", "\t", "\n", "é", "€", "😀", "\ufffd", "\x1f", "\x00", "\x80", "\xff", "\ufffe", "\xe2\x82"}
	rnd := rand.New(rand.NewPCG(1, 2))
	valid := 0
	for range 200_000 {
		var b strings.Builder
		usable := len(pieces)
		if rnd.IntN(2) == 0 {
			usable = 13 // only the valid ones
		}
		for range rnd.IntN(24) {
			b.WriteString(pieces[rnd.IntN(usable)])
		}
		s := b.String()
		if got, want := ValidText(s), plain(s); got != want {
			t.Fatalf("ValidText(%q) = %v", s, got)
		} else if got {
			valid++
		}
	}
	if valid < 50_000 || valid > 150_000 {
		t.Errorf("%d of 200000 texts were valid, too few of one kind", valid)
	}
}
