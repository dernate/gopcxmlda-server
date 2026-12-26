package xmlda

import (
	"errors"
	"testing"
)

// TestConvertTo_DateLiterals holds strings against the lexical rules of XML
// Schema Part 2: §3.2.6 duration, §3.2.7 dateTime, §3.2.8 time, §3.2.9 date.
// A timezone is at most 14:00 away from UTC and has minutes below 60.
func TestConvertTo_DateLiterals(t *testing.T) {
	zones := map[string]bool{
		"": true, "Z": true, "+00:00": true, "-00:00": true, "+05:30": true, "-13:59": true, "+14:00": true, "-14:00": true,
		"+14:01": false, "-14:01": false, "+14:30": false, "+15:00": false, "-24:00": false, "+05:60": false,
		"z": false, "+5:30": false, "+0530": false, "+05": false, "05:30": false, " Z": false, "+05:30:00": false, "UTC": false,
	}
	check := func(target ScalarType, literal string, want bool) {
		t.Helper()
		got, err := NewString(literal).ConvertTo(target)
		if want && err != nil || !want && !errors.Is(err, ErrNotConvertible) {
			t.Errorf("%q to %s: %v, %v; valid: %v", literal, target, got.scalar, err, want)
		}
	}
	for zone, want := range zones {
		check(TypeTime, "12:00:00"+zone, want)
		check(TypeDate, "2026-03-14"+zone, want)
		check(TypeDateTime, "2026-03-14T12:00:00"+zone, want)
	}
	for target, literals := range map[ScalarType]map[string]bool{
		TypeTime: {
			"00:00:00": true, "23:59:59.999": true, "12:00:00.123456789012": true, "24:00:00": true, "24:00:00.000Z": true, " 12:00:00\n": true,
			"24:00:01": false, "24:01:00": false, "25:00:00": false, "12:60:00": false, "12:00:60": false, "12:00": false,
			"1:00:00": false, "12:00:00.": false, "12:00:00,5": false, "T12:00:00": false, "2026-03-14T12:00:00": false, "-12:00:00": false,
		},
		TypeDate: {
			"2024-02-29": true, "0001-01-01": true, "9999-12-31": true,
			"2026-02-29": false, "2026-02-30": false, "2026-00-01": false, "2026-13-01": false, "2026-01-00": false, "2026-04-31": false,
			"0000-01-01": false, "26-03-14": false, "2026-3-14": false, "20260314": false, "2026-03": false, "2026-03-14T00:00:00": false,
		},
		TypeDateTime: {
			"2026-03-14T24:00:00Z": true, "2024-02-29T00:00:00": true, "2026-03-14T12:00:00.5": true,
			"2026-03-14T24:00:00.1Z": false, "2026-02-30T00:00:00Z": false, "2026-03-14T12:00:60Z": false, "0000-01-01T00:00:00Z": false,
			"2026-03-14 12:00:00": false, "2026-03-14t12:00:00": false, "2026-03-14": false, "2026-03-14T12:00": false, "2026-03-14T12:00:00.Z": false,
		},
		TypeDuration: {
			"P1Y2M3DT4H5M6.7S": true, "-P1D": true, "PT0S": true, "P0Y": true, "PT36H": true, "P400D": true, " P1D ": true, "PT0.5S": true,
			"": false, "P": false, "PT": false, "-P": false, "P1DT": false, "1D": false, "+P1D": false, "P-1D": false, "P1H": false, "P1S": false,
			"PT1D": false, "P1M2Y": false, "PT1S2M": false, "P1.5D": false, "PT.5S": false, "PT1.S": false, "PT1,5S": false, "p1d": false,
			"P1W": false, "P 1D": false, "P1D\u00a0": false, "P\u0661D": false,
		},
	} {
		for literal, want := range literals {
			check(target, literal, want)
		}
	}
}
