package lexical

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// dateTimeLayouts are the accepted lexical forms of an xsd:dateTime.
//
// The list is wider than RFC 3339 on purpose. xsd:dateTime's timezone
// offset is OPTIONAL (XSD Part 2 §3.2.7: a value with no offset denotes
// an unspecified/local zone), and a date alone is accepted as an interop
// tolerance for peers that shorten a midnight value. That one is for the
// attributes that say how a request is to be processed (RequestDeadline,
// HoldTime): a value to be written and its Timestamp have to be a literal, see
// IsCalendar. Go's own
// time.Time.UnmarshalText — which encoding/xml calls for any time.Time
// field — accepts only RFC 3339 and so rejects a conforming offsetless
// value outright; that is why no dateTime of a request is
// decoded through a plain time.Time field. See wireTime in package wire.
var dateTimeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02Z07:00",
	"2006-01-02",
}

// normalizeEndOfDay rewrites the xsd:dateTime end-of-day form
// "<date>T24:00:00" into the equivalent "<date+1>T00:00:00", reporting
// whether it did. XSD Part 2 defines 24:00:00 as a synonym for midnight
// of the following day; Go's time.Parse rejects hour 24 outright, so a
// conforming peer using that form would otherwise fault the request.
//
// The rewrite only applies when the matched text is the whole time
// component — what follows must be either nothing or a timezone
// designator — so a value that merely contains those digits elsewhere is
// left alone.
func normalizeEndOfDay(s string) (string, bool) {
	const endOfDay = "T24:00:00"
	i := strings.Index(s, endOfDay)
	if i < 0 {
		return s, false
	}
	rest := s[i+len(endOfDay):]
	if fraction, ok := strings.CutPrefix(rest, ".0"); ok {
		rest = strings.TrimLeft(fraction, "0")
	}
	if rest != "" && rest != "Z" && !strings.HasPrefix(rest, "+") && !strings.HasPrefix(rest, "-") {
		return s, false
	}
	return s[:i] + "T00:00:00" + rest, true
}

// ParseDateTime parses an xsd:dateTime literal. One without a timezone
// is taken for UTC, which is what the specification uses throughout.
func ParseDateTime(s string) (time.Time, error) {
	t, err := ParseDateTimeZone(s)
	if t.Location() == NoTimezone {
		t = t.UTC()
	}
	return t, err
}

// ParseDateTimeZone is ParseDateTime, except that the result is in
// NoTimezone if the literal has none.
func ParseDateTimeZone(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	base, endOfDay := normalizeEndOfDay(s)
	t, err := parseLayouts(base, dateTimeLayouts)
	if err != nil {
		return time.Time{}, fmt.Errorf("xmlda: %q is not a valid xsd:dateTime value: %w", s, err)
	}
	if endOfDay {
		t = t.AddDate(0, 0, 1)
	}
	return t, nil
}

// NoTimezone is the location of a time that came from a literal without a
// timezone. It is xmlda.NoTimezone, where its use is described.
var NoTimezone = time.FixedZone("unspecified", 0)

// parseLayouts parses s by the first of layouts that fits. The result is
// in NoTimezone if that layout has no timezone.
func parseLayouts(s string, layouts []string) (time.Time, error) {
	var lastErr error
	for _, layout := range layouts {
		var t time.Time
		var err error
		if strings.HasSuffix(layout, "Z07:00") {
			t, err = time.Parse(layout, s)
		} else {
			t, err = time.ParseInLocation(layout, s, NoTimezone)
		}
		if err == nil {
			return t, nil
		}
		lastErr = err
	}
	return time.Time{}, lastErr
}

// maxTimezoneOffset is the largest offset a timezone may have, in seconds
// (XSD Part 2 §3.2.7.3).
const maxTimezoneOffset = 14 * 60 * 60

// HasTimezone reports whether t's offset is one XML Schema can express:
// whole minutes, and no more than 14 hours either way.
func HasTimezone(t time.Time) bool {
	_, offset := t.Zone()
	return offset%60 == 0 && -maxTimezoneOffset <= offset && offset <= maxTimezoneOffset
}

// FormatTimezone renders t's timezone the way an xsd:time or xsd:date
// literal ends in it.
func FormatTimezone(t time.Time) string {
	if t.Location() == NoTimezone {
		return ""
	}
	return t.Format("Z07:00")
}

// timeLayouts are the accepted lexical forms of a standalone xsd:time
// literal (OQ-12): an optional fractional-second component, and an
// optional timezone (either "Z" or a numeric offset) — tried most-specific
// first since time.Parse requires the whole string to match one layout
// exactly (no partial/leftover match).
var timeLayouts = []string{
	"15:04:05.999999999Z07:00",
	"15:04:05Z07:00",
	"15:04:05.999999999",
	"15:04:05",
}

// ParseTime parses a standalone xsd:time literal. Go's time.Parse fills
// in the fields absent from the layout (year 0, month 1, day 1) — exactly
// the "drop the component this type doesn't carry" behavior xsd:time
// needs, with no separate zeroing step. For the timezone see parseLayouts.
// 24:00:00 is midnight here as well, and without a date the same as 00:00:00.
func ParseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	normalized, _ := normalizeEndOfDay("T" + s)
	t, err := parseLayouts(normalized[1:], timeLayouts)
	if err != nil {
		return time.Time{}, fmt.Errorf("xmlda: %q is not a valid xsd:time value: %w", s, err)
	}
	return t, nil
}

// dateLayouts are the accepted lexical forms of a standalone xsd:date
// literal (OQ-12): the Calendar date, with an optional (and, per real
// traffic, non-conformant but tolerated) timezone suffix.
var dateLayouts = []string{
	"2006-01-02Z07:00",
	"2006-01-02",
}

// ParseDate parses a standalone xsd:date literal, dropping any
// time-of-day component the same way ParseTime drops the date.
func ParseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	t, err := parseLayouts(s, dateLayouts)
	if err != nil {
		return time.Time{}, fmt.Errorf("xmlda: %q is not a valid xsd:date value: %w", s, err)
	}
	return t, nil
}

// FormatFloat renders a float (bitSize 32) or a double (64) as its literal.
func FormatFloat(f float64, bitSize int) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "INF"
	case math.IsInf(f, -1):
		return "-INF"
	default:
		return strconv.FormatFloat(f, 'g', -1, bitSize)
	}
}

// wireTimeLayout is the xsd:dateTime form this library emits everywhere:
// UTC, fixed millisecond precision, with Go's "Z" spelling of the zero
// offset (e.g. RcvTime="2026-08-24T18:22:45.921Z"). The real captured
// traffic under testdata/responses/ spells the same instant
// "…921+00:00"; both are the identical xsd:dateTime value, and "Z" is
// what Go's Z07:00 layout produces for UTC.
//
// The previous time.RFC3339Nano emitted the process's local offset and a
// variable-length fractional part ("…12:06:56.123718397+02:00"). Both are
// legal xsd:dateTime, but neither is what peers expect: the specification
// treats item timestamps as UTC throughout (property 108, timeZone, is
// defined as the offset "between the item's UTC Timestamp and…"), and
// clients that compare or subtract timestamps naively — without applying
// the offset — silently read a server in a non-UTC zone as hours off.
const wireTimeLayout = "2006-01-02T15:04:05.000Z07:00"

// FormatDateTime renders t as an xsd:dateTime in this library's single
// canonical wire form. Used for every dateTime the server emits:
// ReplyBase's RcvTime/ReplyTime, ItemValue's Timestamp, Status's
// StartTime, and dateTime-typed Values.
func FormatDateTime(t time.Time) string {
	return t.UTC().Format(wireTimeLayout)
}

// FormatTime renders the time of day of t as an xsd:time literal.
//
// Only that is ever on the wire: Format simply ignores the date fields of t
// (which xmlda.NewTime keeps as originally passed, e.g. a caller's "now"),
// symmetric with ParseTime dropping them on decode.
func FormatTime(t time.Time) string {
	if !HasTimezone(t) {
		t = t.UTC() // the same point in time, in a timezone that can be written
	}
	return t.Format("15:04:05.999999999") + FormatTimezone(t)
}

// FormatDate renders the date of t as an xsd:date literal.
func FormatDate(t time.Time) string {
	return t.Format("2006-01-02") + FormatTimezone(t)
}
