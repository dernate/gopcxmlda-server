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
