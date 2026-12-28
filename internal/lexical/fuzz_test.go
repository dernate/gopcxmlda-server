package lexical

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"math/big"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzScanners: no scanner of literals panics, and what one accepts is what
// it says it is.
func FuzzScanners(f *testing.F) {
	raw, err := os.ReadFile("../../testdata/literals.json")
	if err != nil {
		f.Fatal(err)
	}
	var byType map[string]struct{ Valid, Invalid []string }
	if err := json.Unmarshal(raw, &byType); err != nil {
		f.Fatal(err)
	}
	for _, l := range byType {
		for _, s := range append(l.Valid, l.Invalid...) {
			f.Add(s)
		}
	}
	f.Add("P1Y2M3DT4H5M6.7S")
	f.Add("-P0D")
	f.Add("a:b")
	f.Fuzz(func(t *testing.T, s string) {
		for _, scan := range []func(string) bool{
			IsAnyText, IsInteger, IsNonPositiveInteger, IsNegativeInteger, IsNonNegativeInteger, IsPositiveInteger,
			IsDecimal, IsFloatNumber, IsFloat, IsBoolean, IsBase64Binary, IsQName, IsHexBinary, IsLanguage,
			IsNMTOKEN, IsNMTOKENS, IsName, IsNCNameLiteral, IsAnyURI, IsNCName, IsDuration, ValidText,
		} {
			scan(s)
		}
		for _, form := range []string{"dateTime", "date", "time", "gYearMonth", "gYear", "gMonthDay", "gDay", "gMonth"} {
			IsCalendar(form, s)
			Calendar(form)(s)
		}
		HasMarkup([]byte(s))
		c := Collapse(s)
		if Collapse(c) != c {
			t.Errorf("Collapse is not idempotent: %q", s)
		}
		if IsInteger(c) {
			n, ok := new(big.Int).SetString(strings.TrimPrefix(c, "+"), 10)
			if !ok {
				t.Fatalf("IsInteger(%q), but it is no number", c)
			}
			for name, want := range map[string]bool{
				"nonPositive": n.Sign() <= 0, "negative": n.Sign() < 0, "nonNegative": n.Sign() >= 0, "positive": n.Sign() > 0,
			} {
				got := map[string]func(string) bool{
					"nonPositive": IsNonPositiveInteger, "negative": IsNegativeInteger,
					"nonNegative": IsNonNegativeInteger, "positive": IsPositiveInteger,
				}[name](c)
				if got != want {
					t.Errorf("%q is %s: %v, want %v", c, name, got, want)
				}
			}
			if !IsDecimal(c) {
				t.Errorf("%q is an integer but no decimal", c)
			}
		}
		if IsDecimal(c) {
			if _, ok := new(big.Rat).SetString(strings.TrimSuffix(strings.TrimPrefix(c, "+"), ".")); !ok {
				t.Errorf("IsDecimal(%q), but it is no number", c)
			}
			if !IsFloatNumber(c) {
				t.Errorf("%q is a decimal but no float", c)
			}
		}
		if IsFloatNumber(c) && !IsFloat(c) {
			t.Errorf("%q: IsFloatNumber without IsFloat", c)
		}
		if IsFloat(c) && c != "INF" && c != "-INF" && c != "NaN" {
			// A range error is a number that is too large.
			if _, err := strconv.ParseFloat(c, 64); err != nil && err.(*strconv.NumError).Err != strconv.ErrRange {
				t.Errorf("IsFloat(%q): %v", c, err)
			}
		}
		if IsBase64Binary(s) {
			clean := strings.Map(func(r rune) rune {
				if strings.ContainsRune(Space, r) {
					return -1
				}
				return r
			}, s)
			if _, err := base64.StdEncoding.Strict().DecodeString(clean); err != nil {
				t.Errorf("IsBase64Binary(%q): %v", s, err)
			}
		}
		if IsHexBinary(c) {
			if _, err := hex.DecodeString(c); err != nil {
				t.Errorf("IsHexBinary(%q): %v", c, err)
			}
		}
		if IsNCName(c) {
			if !IsName(c) || !IsQName(c) || !IsNMTOKEN(c) || strings.Contains(c, ":") {
				t.Errorf("NCName %q: Name %v, QName %v, NMTOKEN %v", c, IsName(c), IsQName(c), IsNMTOKEN(c))
			}
		}
		if IsQName(c) {
			prefix, local, found := strings.Cut(c, ":")
			if found && (!IsNCName(prefix) || !IsNCName(local)) || !found && !IsNCName(c) {
				t.Errorf("IsQName(%q) with parts that are no NCNames", c)
			}
		}
		if IsAnyURI(c) && utf8.ValidString(c) && !strings.ContainsAny(c, " {}<>\"\\^`|[]") && ValidText(c) {
			if _, err := url.PathUnescape(c); err != nil {
				t.Errorf("IsAnyURI(%q): %v", c, err)
			}
		}
		if ValidText(s) {
			// It can be written into a document and read back as it is.
			var b strings.Builder
			if err := xml.EscapeText(&b, []byte(s)); err != nil {
				t.Fatal(err)
			}
			var back string
			if err := xml.Unmarshal([]byte("<a>"+b.String()+"</a>"), &back); err != nil || back != s {
				t.Errorf("ValidText(%q), but it reads back as %q, %v", s, back, err)
			}
		}
		// At most 256 bytes of s, and "..." where something is missing.
		if short := Shortened(s); len(short) > 256+len("...") || utf8.ValidString(s) && !strings.HasPrefix(s, strings.TrimSuffix(short, "...")) ||
			utf8.ValidString(s) && !utf8.ValidString(short) {
			t.Errorf("Shortened(%q) = %q", s, short)
		}
	})
}
