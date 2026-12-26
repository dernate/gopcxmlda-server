package xmlda

import "testing"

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
