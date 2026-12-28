package lexical

import (
	"testing"
	"time"
)

// What the scanners accept is compared with xmllint's verdict, type by type,
// in the tests of internal/schemacheck and of the decoder. Here is what no
// value of a request shows.

func TestTimezone(t *testing.T) {
	offset := func(d time.Duration) *time.Location { return time.FixedZone("", int(d/time.Second)) }
	at := func(loc *time.Location) time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, loc) }
	for name, tc := range map[string]struct {
		loc        *time.Location
		ok         bool
		time, date string
	}{
		"none":          {NoTimezone, true, "03:04:05", "2026-01-02"},
		"UTC":           {time.UTC, true, "03:04:05Z", "2026-01-02Z"},
		"14 hours":      {offset(14 * time.Hour), true, "03:04:05+14:00", "2026-01-02+14:00"},
		"over 14":       {offset(14*time.Hour + time.Minute), false, "13:03:05Z", ""},
		"-over 14":      {offset(-14*time.Hour - time.Minute), false, "17:05:05Z", ""},
		"with a second": {offset(time.Hour + time.Second), false, "02:04:04Z", ""},
	} {
		if got := HasTimezone(at(tc.loc)); got != tc.ok {
			t.Errorf("%s: HasTimezone = %v", name, got)
		}
		if got := FormatTime(at(tc.loc)); got != tc.time {
			t.Errorf("%s: FormatTime = %s, want %s", name, got, tc.time)
		}
		if got := FormatDate(at(tc.loc)); tc.ok && got != tc.date {
			t.Errorf("%s: FormatDate = %s, want %s", name, got, tc.date)
		}
	}
}

func TestParseDateTimeZone_KeepsThatThereIsNone(t *testing.T) {
	without, err := ParseDateTimeZone("2026-01-02T24:00:00")
	if err != nil || without.Location() != NoTimezone || without.Day() != 3 {
		t.Errorf("%v in %v, %v", without, without.Location(), err)
	}
	with, err := ParseDateTimeZone("2026-01-02T24:00:00Z")
	if err != nil || with.Location() == NoTimezone || !with.Equal(without) {
		t.Errorf("%v in %v, %v", with, with.Location(), err)
	}
	utc, err := ParseDateTime("2026-01-02T24:00:00")
	if err != nil || utc.Location() != time.UTC || !utc.Equal(without) {
		t.Errorf("%v in %v, %v", utc, utc.Location(), err)
	}
}

func TestShortened(t *testing.T) {
	long := ""
	for len(long) <= 256 {
		long += "abé" // 4 bytes, so that byte 256 ends one
	}
	if got := Shortened("a" + long); len(got) != 255+3 || !ValidText(got) {
		t.Errorf("%d bytes, %q", len(got), got[len(got)-6:])
	}
	if got := Shortened(long[:256]); got != long[:256] {
		t.Errorf("a text of 256 bytes became %q", got)
	}
}

// TestParseXSDDateTime_AcceptsFullLexicalSpace pins the forms
// encoding/xml's own time.Time handling rejects. xsd:dateTime (XSD Part 2
// §3.2.7) makes the timezone offset OPTIONAL and admits the end-of-day
// form T24:00:00; time.Time.UnmarshalText accepts only RFC 3339, so every
// dateTime that reached a plain time.Time field used to fault the whole
// request.
func TestParseXSDDateTime_AcceptsFullLexicalSpace(t *testing.T) {
	cases := []struct {
		in   string
		want time.Time
	}{
		{"2026-08-30T12:00:00Z", time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)},
		{"2026-08-30T12:00:00.500Z", time.Date(2026, 8, 30, 12, 0, 0, 500000000, time.UTC)},
		// No offset at all: legal xsd:dateTime, rejected by RFC 3339.
		{"2026-08-30T12:00:00", time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)},
		{"2026-08-30T12:00:00.250", time.Date(2026, 8, 30, 12, 0, 0, 250000000, time.UTC)},
		// Surrounding whitespace: XSD collapses it for a dateTime.
		{"  2026-08-30T12:00:00Z  ", time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)},
		// End-of-day: a synonym for midnight the next day.
		{"2026-08-30T24:00:00Z", time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)},
		{"2026-08-30T24:00:00.000Z", time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)},
		{"2026-08-30T24:00:00", time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)},
		// A date alone, and a date with an offset.
		{"2026-08-30", time.Date(2026, 8, 30, 0, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		got, err := ParseDateTime(c.in)
		if err != nil {
			t.Errorf("ParseDateTime(%q): %v", c.in, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("ParseDateTime(%q) = %v, want %v", c.in, got, c.want)
		}
	}

	// An offset is still honored where present, rather than silently
	// treated as UTC.
	got, err := ParseDateTime("2026-08-30T12:00:00+02:00")
	if err != nil {
		t.Fatalf("offset form: %v", err)
	}
	if !got.Equal(time.Date(2026, 8, 30, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("offset was not applied: %v", got)
	}

	for _, bad := range []string{"", "junk", "2026-13-01T00:00:00Z", "2026-08-30T25:00:00Z", "2026-08-30T24:30:00Z"} {
		if _, err := ParseDateTime(bad); err == nil {
			t.Errorf("ParseDateTime(%q) unexpectedly succeeded", bad)
		}
	}
}
