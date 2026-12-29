package wire

import (
	"strings"
	"testing"
	"unicode/utf16"
)

// BenchmarkNormalizeDocument: what deciding about the encoding of a request
// of about 1 MB takes, with the encoding named as a client would.
func BenchmarkNormalizeDocument(b *testing.B) {
	text := "<a>" + strings.Repeat("plain text with an ü now and then ", 1<<20/34) + "</a>"
	latin1 := []byte(strings.ReplaceAll(text, "ü", "\xfc"))
	wide := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(`<?xml version="1.0" encoding="UTF-16"?>` + text)) {
		wide = append(wide, byte(u), byte(u>>8))
	}
	for _, c := range []struct {
		name     string
		raw      []byte
		charsets []string
	}{
		{"UTF-8", []byte(`<?xml version="1.0" encoding="UTF-8"?>` + text), []string{"utf-8"}},
		{"ISO-8859-1", append([]byte(`<?xml version="1.0" encoding="ISO-8859-1"?>`), latin1...), []string{"iso-8859-1"}},
		{"UTF-16", wide, []string{"utf-16"}},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(c.raw)))
			b.ReportAllocs()
			for range b.N {
				if _, use, err := normalizeDocument(c.raw, c.charsets, 0); err != nil || use.refusal != nil {
					b.Fatal(err, use.refusal)
				}
			}
		})
	}
}
